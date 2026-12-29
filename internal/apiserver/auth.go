/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package apiserver

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	gooidc "github.com/coreos/go-oidc/v3/oidc"
	"github.com/golang-jwt/jwt/v5"

	authv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentorcav1alpha1 "github.com/heddles/agent-orca/api/v1alpha1"
	"github.com/heddles/agent-orca/internal/security/oidc"
	"github.com/heddles/agent-orca/internal/tenancy"
)

const (
	// ExternalAPITokenAudience is the audience for K8s SA tokens on the external API.
	ExternalAPITokenAudience = "agentorca/external-api"

	// jwtIssuer is the issuer claim for agent-orca-issued JWTs.
	jwtIssuer = "agentorca"

	// jwtDefaultExpiry is the default expiry for issued tokens.
	jwtDefaultExpiry = 1 * time.Hour

	// authModeFederated is the TenantConfig authMode for federated OIDC tenants.
	authModeFederated = "federated"
)

// TenantIdentity is the resolved identity of an authenticated external API caller.
type TenantIdentity struct {
	// TenantID is the tenant's stable, never reused identifier ("tnt_" plus a
	// UUIDv7), the "tid" claim. Authorization keys on it; TenantName is a label an
	// operator can reuse. Empty only for K8s ServiceAccount callers and for
	// legacy tokens of a tenant not yet registered.
	TenantID string
	// TenantName is the TenantConfig CR name.
	TenantName string
	// Namespace is the tenant's primary (first) authorized namespace. Kept as a
	// single string for backward compatibility with the "namespace" bearer/session
	// JWT claim and single-namespace consumers; the full authorized set is in
	// Namespaces below.
	Namespace string
	// Namespaces is the full set of Kubernetes namespaces this tenant is
	// authorized to access (spec.allowedNamespaces). Agent/run lookups resolve to
	// the resource's own namespace within this set; lists span the whole set.
	Namespaces []string
	// AllowedAgents is the list of agents this tenant may invoke. Empty means all.
	AllowedAgents []string

	// UserID is the authenticated user's stable identifier (e.g. the IdP sub or
	// email claim). Populated from the bearer/session token's "userid" claim.
	// Empty for client_credentials and K8s SA callers (tenant-level, not user-level).
	// +optional
	UserID string
	// Groups are the user's group memberships (e.g. from an IdP "groups" claim).
	// They are mapped to Roles through the tenant's spec.roles.
	// +optional
	Groups []string
	// Issuer is the OIDC issuer that vouched for UserID and Groups. Empty for
	// callers no identity provider signed.
	// +optional
	Issuer string
	// Roles are the caller's roles inside the tenant, cumulative and lowest
	// first (see tenancy.Role). They are resolved on every request from Groups
	// and the tenant's live TenantConfig, never read from a token, so a change to
	// spec.roles reaches sessions already issued. Empty means no access.
	Roles []string

	// Quota fields below are populated from the tenant's TenantConfig (if any) and
	// are only set for issued/federated tenants — never for in-cluster K8s SA callers,
	// which assert their own namespace identity and are not rate/budget limited here.
	//
	// RateLimitRPM is RequestsPerMinute from TenantConfig.spec.rateLimit.
	RateLimitRPM int
	// ConcurrentRuns is spec.rateLimit.concurrentRuns.
	ConcurrentRuns int
	// BudgetPerDayUSD is spec.budgetPerDayUSD.
	BudgetPerDayUSD string

	// Via is how the UI API authenticated the request: identityViaSession (the
	// signed-in browser cookie) or identityViaBearer (an Authorization header).
	// Empty where it is not recorded.
	Via string
}

// claimSub is the standard OIDC subject claim.
const claimSub = "sub"

// How the UI API authenticated a request (TenantIdentity.Via).
const (
	identityViaSession = "session"
	identityViaBearer  = "bearer"
)

// contextKey is an unexported type for context keys to avoid collisions.
type contextKey int

const tenantIdentityKey contextKey = iota

// TenantFromContext retrieves the TenantIdentity from the request context.
func TenantFromContext(ctx context.Context) (*TenantIdentity, bool) {
	t, ok := ctx.Value(tenantIdentityKey).(*TenantIdentity)
	return t, ok
}

// ExternalAuth handles authentication for the external API.
// It supports three modes checked in order:
//  1. agent-orca-issued JWTs (for authMode: issued tenants)
//  2. Federated OIDC JWTs (for authMode: federated tenants)
//  3. Kubernetes ServiceAccount tokens (for in-cluster callers)
type ExternalAuth struct {
	k8s       kubernetes.Interface
	crdClient client.Client

	// signingKey is the RSA private key used to sign issued tokens.
	signingKey *rsa.PrivateKey

	// mu protects tenantCache, tenantByName, and oidcVerifiers.
	mu            sync.RWMutex
	tenantCache   map[string]*agentorcav1alpha1.TenantConfig // clientID -> TenantConfig
	tenantByName  map[string]*agentorcav1alpha1.TenantConfig // TenantConfig.name -> TenantConfig
	oidcVerifiers map[string]*gooidc.IDTokenVerifier         // issuerURL -> verifier
	// tenantsLoaded is set by the first successful RefreshTenants; the
	// readiness check (TenantsLoaded) waits for it.
	tenantsLoaded atomic.Bool

	// rateLimiter enforces per-tenant request rate limits on token submission.
	rateLimiter *RateLimiter

	// tidMu protects tenantRegistry and tidCache; see tenant_resolve.go.
	tidMu          sync.Mutex
	tenantRegistry tenancy.Registry
	tidCache       map[string]tenantCacheEntry
	// machineDefaultRole is the role of a caller with no user behind it (a
	// service-account token or an issued client-credentials token). Empty means
	// tenancy.DefaultRole.
	machineDefaultRole string
	// rejectLegacyTokens refuses tokens without a tid claim. Inverted so the
	// zero value keeps the one-release bridge open.
	rejectLegacyTokens bool
}

const (
	// signingKeySecretName is the name of the Kubernetes Secret used to persist the
	// JWT signing key across operator restarts.
	signingKeySecretName = "agentorca-jwt-signing-key"
	signingKeySecretKey  = "private-key.pem"

	// authNetworkTimeout bounds network calls made during token validation
	// (K8s TokenReview and OIDC JWKS discovery). Without this, an unreachable
	// API server or OIDC provider causes handlers to block indefinitely,
	// surfacing as 504 Gateway Time-outs behind an ingress.
	authNetworkTimeout = 10 * time.Second
)

// NewExternalAuth creates a new ExternalAuth middleware.
// The signing key is loaded from a Kubernetes Secret if it exists, otherwise a new
// key is generated and persisted so that issued tokens survive operator restarts.
func NewExternalAuth(k8s kubernetes.Interface, crdClient client.Client) (*ExternalAuth, error) {
	namespace := os.Getenv("POD_NAMESPACE")
	if namespace == "" {
		namespace = "agent-orca-system" //nolint:goconst

	}

	key, err := loadOrCreateSigningKey(context.Background(), k8s, namespace)
	if err != nil {
		return nil, fmt.Errorf("initializing signing key: %w", err)
	}

	return &ExternalAuth{
		k8s:           k8s,
		crdClient:     crdClient,
		signingKey:    key,
		tenantCache:   make(map[string]*agentorcav1alpha1.TenantConfig),
		tenantByName:  make(map[string]*agentorcav1alpha1.TenantConfig),
		oidcVerifiers: make(map[string]*gooidc.IDTokenVerifier),
		rateLimiter:   NewRateLimiter(),
	}, nil
}

// SetMachineDefaultRole sets the role of callers with no user behind them
// (operator.machineDefaultRole). An unknown value is rejected.
func (a *ExternalAuth) SetMachineDefaultRole(role string) error {
	if _, ok := tenancy.ParseRole(role); !ok {
		return fmt.Errorf("machine default role %q is not one of viewer, runner, builder, admin", role)
	}
	a.mu.Lock()
	a.machineDefaultRole = role
	a.mu.Unlock()
	return nil
}

// withRoles resolves id.Roles from the tenant's live TenantConfig. A caller
// with a user ID is a person: their groups map through spec.roles. A caller
// without one (service account, client credentials) is a machine and gets the
// machine default role, whatever the groups.
func (a *ExternalAuth) withRoles(id *TenantIdentity, tc *agentorcav1alpha1.TenantConfig) *TenantIdentity {
	if id == nil {
		return id
	}
	if id.UserID == "" {
		a.mu.RLock()
		def := a.machineDefaultRole
		a.mu.RUnlock()
		id.Roles = tenancy.MachineRoles(def)
		return id
	}
	var spec *agentorcav1alpha1.TenantRoles
	var members []agentorcav1alpha1.TenantMember
	if tc != nil {
		spec = tc.Spec.Roles
		members = tc.Spec.Members
	}
	roles := tenancy.RolesFor(spec, id.Groups)
	if r, ok := tenancy.MemberRoleFor(members, id.UserID); ok {
		roles = tenancy.MergeRoles(roles, r.Expand())
	}
	id.Roles = roles
	return id
}

// loadOrCreateSigningKey loads an RSA private key from the named Secret. If the
// Secret does not exist, a new 2048-bit key is generated, stored, and returned.
func loadOrCreateSigningKey(ctx context.Context, k8s kubernetes.Interface, namespace string) (*rsa.PrivateKey, error) {
	secret, err := k8s.CoreV1().Secrets(namespace).Get(ctx, signingKeySecretName, metav1.GetOptions{})
	if err == nil {
		// Secret exists — parse the PEM-encoded private key.
		pemData, ok := secret.Data[signingKeySecretKey]
		if ok && len(pemData) > 0 {
			block, _ := pem.Decode(pemData)
			if block != nil {
				key, parseErr := x509.ParsePKCS8PrivateKey(block.Bytes)
				if parseErr == nil {
					if rsaKey, ok := key.(*rsa.PrivateKey); ok {
						slog.Info("Loaded JWT signing key from Secret", "secret", signingKeySecretName)
						return rsaKey, nil
					}
				}
				slog.Warn("Failed to parse signing key from Secret, generating new key", "err", parseErr)
			}
		}
	} else if !k8serrors.IsNotFound(err) {
		return nil, fmt.Errorf("fetching signing key secret: %w", err)
	}

	// Generate a new key and persist it.
	newKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, fmt.Errorf("generating signing key: %w", err)
	}

	derBytes, err := x509.MarshalPKCS8PrivateKey(newKey)
	if err != nil {
		return nil, fmt.Errorf("marshaling signing key: %w", err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: derBytes})

	newSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      signingKeySecretName,
			Namespace: namespace,
			Labels: map[string]string{
				"app.kubernetes.io/managed-by": "agent-orca",
				"app.kubernetes.io/component":  "jwt-signing-key",
			},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{
			signingKeySecretKey: pemBytes,
		},
	}
	if _, createErr := k8s.CoreV1().Secrets(namespace).Create(ctx, newSecret, metav1.CreateOptions{}); createErr != nil {
		if k8serrors.IsAlreadyExists(createErr) {
			// Race with another replica — reload.
			return loadOrCreateSigningKey(ctx, k8s, namespace)
		}
		return nil, fmt.Errorf("persisting signing key secret: %w", createErr)
	}

	slog.Info("Generated and persisted new JWT signing key", "secret", signingKeySecretName)
	return newKey, nil
}

// RefreshTenants reloads all TenantConfig CRs into the cache.
// Called on every replica by controller.TenantCacheReconciler.
func (a *ExternalAuth) RefreshTenants(ctx context.Context) error {
	var list agentorcav1alpha1.TenantConfigList
	if err := a.crdClient.List(ctx, &list); err != nil {
		return fmt.Errorf("listing TenantConfigs: %w", err)
	}

	cache := make(map[string]*agentorcav1alpha1.TenantConfig, len(list.Items))
	byName := make(map[string]*agentorcav1alpha1.TenantConfig, len(list.Items))
	for i := range list.Items {
		tc := &list.Items[i]
		byName[tc.Name] = tc
		switch tc.Spec.AuthMode {
		case "issued":
			if tc.Spec.Issued != nil {
				cache["issued:"+tc.Spec.Issued.ClientID] = tc
			}
		case authModeFederated:
			if tc.Spec.Federated != nil {
				cache["federated:"+tc.Namespace+"/"+tc.Name] = tc
			}
		}
	}

	a.mu.Lock()
	a.tenantCache = cache
	a.tenantByName = byName
	// Reset OIDC verifiers so they are re-created with potentially updated config.
	a.oidcVerifiers = make(map[string]*gooidc.IDTokenVerifier)
	a.mu.Unlock()
	a.resetTenantCache()
	a.tenantsLoaded.Store(true)

	slog.Info("Refreshed tenant cache", "count", len(cache))
	return nil
}

// errTenantsNotLoaded is the readiness failure until the first tenant load.
var errTenantsNotLoaded = errors.New("tenant cache not loaded yet")

// TenantsLoaded is a readiness check (healthz.Checker): it fails until the
// tenant cache has been loaded once, so no request is routed to a replica that
// would answer every tenant with 401.
func (a *ExternalAuth) TenantsLoaded(_ *http.Request) error {
	if !a.tenantsLoaded.Load() {
		return errTenantsNotLoaded
	}
	return nil
}

// Middleware returns an http.Handler that authenticates requests and injects TenantIdentity.
func (a *ExternalAuth) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Skip auth for publicly-discoverable endpoints (token exchange,
		// OpenAPI contract, liveness probe). Resolving the set from a table
		// (rather than an else-if chain) keeps it consistent for every server
		// that shares this middleware.
		if publicPaths[r.URL.Path] {
			next.ServeHTTP(w, r)
			return
		}

		token := extractBearer(r)
		if token == "" {
			http.Error(w, `{"error":"missing Authorization header"}`, http.StatusUnauthorized)
			return
		}

		// Try agent-orca-issued JWT first (fast, local signature check).
		if identity, err := a.validateIssuedToken(token); err == nil && requestedTenantAllows(r, identity) {
			ctx := context.WithValue(r.Context(), tenantIdentityKey, identity)
			if !requireViewer(w, r.WithContext(ctx)) {
				return
			}
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		} else {
			slog.Debug("issued token validation failed", "path", r.URL.Path, "err", err)
		}

		// Try federated OIDC and K8s SA validation concurrently — either may
		// be the correct method, and neither should block the other. A slow
		// or unreachable OIDC provider or K8s API server would otherwise hold
		// the request open until its timeout before the other method is even
		// attempted, causing 504 Gateway Time-outs behind an ingress.
		want := strings.TrimSpace(r.Header.Get(requestedTenantHeader))
		tokenCtx := context.WithValue(r.Context(), requestedTenantKey, want)
		if identity, err := a.validateTokenParallel(tokenCtx, token); err == nil && requestedTenantAllows(r, identity) {
			ctx := context.WithValue(r.Context(), tenantIdentityKey, identity)
			if !requireViewer(w, r.WithContext(ctx)) {
				return
			}
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		} else {
			slog.Warn("token validation failed", "path", r.URL.Path, "err", err)
		}

		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
	})
}

// validateTokenParallel runs federated OIDC and K8s SA token validation
// concurrently, returning the first successful identity. This prevents a
// slow/unreachable IdP or K8s API server from delaying the other auth method,
// which was the root cause of 504 Gateway Time-outs when one validation path's
// network call blocked until timeout before the other could be attempted.
//
// Both validateFederatedToken and validateK8sToken already apply their own
// authNetworkTimeout (10 s); the parent context deadline (from
// requestTimeoutMiddleware, 30–60 s) bounds the overall wait.
func (a *ExternalAuth) validateTokenParallel(ctx context.Context, token string) (*TenantIdentity, error) {
	type authResult struct {
		identity *TenantIdentity
		err      error
	}

	fedCh := make(chan authResult, 1)
	k8sCh := make(chan authResult, 1)

	go func() {
		identity, err := a.validateFederatedToken(ctx, token)
		fedCh <- authResult{identity, err}
	}()
	go func() {
		identity, err := a.validateK8sToken(ctx, token)
		k8sCh <- authResult{identity, err}
	}()

	var fedErr, k8sErr error
	for range 2 {
		select {
		case res := <-fedCh:
			if res.err == nil {
				return res.identity, nil
			}
			slog.Debug("federated token validation failed", "err", res.err)
			fedErr = res.err
		case res := <-k8sCh:
			if res.err == nil {
				return res.identity, nil
			}
			slog.Debug("k8s token validation failed", "err", res.err)
			k8sErr = res.err
		case <-ctx.Done():
			return nil, fmt.Errorf("auth validation timed out: %w (federated: %v, k8s: %v)", ctx.Err(), fedErr, k8sErr)
		}
	}

	return nil, fmt.Errorf("no auth method succeeded (federated: %w; k8s: %v)", fedErr, k8sErr)
}

// ValidateToken attempts to validate a bearer token against all three supported
// auth modes and returns the resolved TenantIdentity. This is the single-token
// variant of Middleware, used by the UI API server as a fallback after K8s SA
// token validation fails (enabling OIDC tenant JWT login from the browser).
func (a *ExternalAuth) ValidateToken(ctx context.Context, token string) (*TenantIdentity, error) {
	// Try agent-orca-issued JWT first (fast, local signature check).
	if identity, err := a.validateIssuedToken(token); err == nil {
		return identity, nil
	} else {
		slog.Debug("issued token validation failed", "err", err)
	}

	// Try federated OIDC and K8s SA validation concurrently.
	return a.validateTokenParallel(ctx, token)
}

// HandleTokenRequest handles POST /oauth/token for client_credentials grant.
func (a *ExternalAuth) HandleTokenRequest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}

	if err := r.ParseForm(); err != nil {
		http.Error(w, `{"error":"invalid form data"}`, http.StatusBadRequest)
		return
	}

	grantType := r.FormValue("grant_type")
	if grantType != "client_credentials" {
		http.Error(w, `{"error":"unsupported_grant_type"}`, http.StatusBadRequest)
		return
	}

	clientID := r.FormValue("client_id")
	clientSecret := r.FormValue("client_secret")
	if clientID == "" || clientSecret == "" {
		http.Error(w, `{"error":"invalid_client"}`, http.StatusUnauthorized)
		return
	}

	// Look up the tenant by client ID.
	a.mu.RLock()
	tc, ok := a.tenantCache["issued:"+clientID]
	a.mu.RUnlock()
	if !ok {
		http.Error(w, `{"error":"invalid_client"}`, http.StatusUnauthorized)
		return
	}

	// Validate client secret against the referenced Kubernetes Secret.
	secretNS := tc.Namespace
	if tc.Spec.Issued.ClientSecretRef.Namespace != "" {
		secretNS = tc.Spec.Issued.ClientSecretRef.Namespace
	}
	secret, err := a.k8s.CoreV1().Secrets(secretNS).Get(r.Context(),
		tc.Spec.Issued.ClientSecretRef.Name, metav1.GetOptions{})
	if err != nil {
		slog.Error("failed to fetch client secret", "tenant", tc.Name, "err", err)
		http.Error(w, `{"error":"server_error"}`, http.StatusInternalServerError)
		return
	}
	expectedSecret := string(secret.Data[tc.Spec.Issued.ClientSecretRef.Key])
	if clientSecret != expectedSecret {
		http.Error(w, `{"error":"invalid_client"}`, http.StatusUnauthorized)
		return
	}

	// Issue a signed JWT (MintSessionJWT is shared with the OIDC login callback).
	now := time.Now()
	claims := jwt.MapClaims{
		"iss":            jwtIssuer,
		"sub":            tc.Name,
		"aud":            ExternalAPITokenAudience,
		"iat":            now.Unix(),
		"exp":            now.Add(jwtDefaultExpiry).Unix(),
		"tenant":         tc.Name,
		"namespace":      firstNamespace(tc.Spec.AllowedNamespaces),
		"namespaces":     tc.Spec.AllowedNamespaces,
		"allowed_agents": tc.Spec.AllowedAgents,
	}
	if tc.Status.TenantID != "" {
		claims["tid"] = tc.Status.TenantID
	}
	signed, err := a.MintSessionJWT(claims)
	if err != nil {
		slog.Error("failed to sign JWT", "err", err)
		http.Error(w, `{"error":"server_error"}`, http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token": signed,
		"token_type":   "Bearer",
		"expires_in":   int(jwtDefaultExpiry.Seconds()),
	})
}

// MintSessionJWT signs a JWT with the operator's signing key. It is shared by the
// client_credentials token exchange (HandleTokenRequest) and the OIDC login callback
// so that an OIDC-logged-in user receives an agent-orca-issued session JWT that the
// existing validateIssuedToken middleware already accepts. Identity claims such as
// "userid"/"groups"/"roles" are carried through so a future RBAC layer can consume
// them (see TenantIdentity).
func (a *ExternalAuth) MintSessionJWT(claims jwt.MapClaims) (string, error) {
	if a.signingKey == nil {
		return "", errors.New("oidc: no signing key configured")
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	return tok.SignedString(a.signingKey)
}

// MintSessionForIdentity mints an agent-orca-issued session JWT for an
// authenticated principal (e.g. the result of an OIDC login). The token is
// accepted by validateIssuedToken and carries the per-user identity claims
// (userid/groups/roles) needed by the future RBAC layer.
func (a *ExternalAuth) MintSessionForIdentity(ident *TenantIdentity) (string, error) {
	if ident == nil {
		return "", errors.New("oidc: nil identity")
	}
	now := time.Now()
	claims := jwt.MapClaims{
		"iss":            jwtIssuer,
		"sub":            ident.UserID,
		"aud":            ExternalAPITokenAudience,
		"iat":            now.Unix(),
		"exp":            now.Add(jwtDefaultExpiry).Unix(),
		"tenant":         ident.TenantName,
		"namespace":      ident.Namespace,
		"namespaces":     ident.Namespaces,
		"allowed_agents": ident.AllowedAgents,
		"userid":         ident.UserID,
		"groups":         ident.Groups,
		"roles":          ident.Roles,
	}
	if ident.Issuer != "" {
		claims["idp"] = ident.Issuer
	}
	if ident.TenantID != "" {
		claims["tid"] = ident.TenantID
	}
	return a.MintSessionJWT(claims)
}

// validateIssuedToken verifies an agent-orca-issued JWT.
func (a *ExternalAuth) validateIssuedToken(tokenString string) (*TenantIdentity, error) {
	if a.signingKey == nil {
		return nil, fmt.Errorf("no signing key configured")
	}
	token, err := jwt.Parse(tokenString, func(t *jwt.Token) (any, error) {
		if _, ok := t.Method.(*jwt.SigningMethodRSA); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", t.Header["alg"])
		}
		return &a.signingKey.PublicKey, nil
	}, jwt.WithValidMethods([]string{"RS256"}),
		jwt.WithIssuer(jwtIssuer),
		jwt.WithAudience(ExternalAPITokenAudience))
	if err != nil {
		return nil, err
	}

	claims, ok := token.Claims.(jwt.MapClaims)
	if !ok || !token.Valid {
		return nil, fmt.Errorf("invalid token claims")
	}

	tenant, _ := claims["tenant"].(string)
	namespace, _ := claims["namespace"].(string)
	namespaces := claimStringSlice(claims["namespaces"])
	if len(namespaces) == 0 && namespace != "" {
		// Legacy tokens only carry the primary namespace; synthesize the single-
		// element authorized set so multi-namespace resolution still works.
		namespaces = []string{namespace}
	}
	if tenant == "" || namespace == "" {
		return nil, fmt.Errorf("missing tenant or namespace claim")
	}

	var allowedAgents []string
	if agents, ok := claims["allowed_agents"].([]any); ok {
		for _, a := range agents {
			if s, ok := a.(string); ok {
				allowedAgents = append(allowedAgents, s)
			}
		}
	}

	// OIDC login sessions mint issued JWTs carrying per-user identity claims so the
	// RBAC layer (future) can consume them; client_credentials and SA tokens omit
	// these, leaving the fields empty.
	userID, _ := claims["userid"].(string)
	groups := claimStringSlice(claims["groups"])
	idp, _ := claims["idp"].(string)

	// A recreated tenant reuses the name but not the ID, so the tid claim is what
	// ends the old tenant's sessions.
	tid, _ := claims["tid"].(string)
	if err := a.checkTenant(tid, tenant); err != nil {
		return nil, err
	}
	tc := a.tenantConfigFor(tenant)
	if tid == "" && tc != nil {
		tid = tc.Status.TenantID // legacy token: report the tenant's current ID
	}
	// Namespaces and allowed agents come from the live TenantConfig of the
	// token's tenant, so a change to the TenantConfig reaches tokens already
	// issued instead of waiting for them to expire. The claims remain only as the
	// fallback for legacy tokens that carry no tid.
	if claimTID, _ := claims["tid"].(string); claimTID != "" {
		live := a.tenantConfigByID(claimTID)
		if live == nil {
			return nil, errTenantInactive
		}
		tc = live
		namespaces = slices.Clone(live.Spec.AllowedNamespaces)
		allowedAgents = slices.Clone(live.Spec.AllowedAgents)
		if !slices.Contains(namespaces, namespace) {
			namespace = firstNamespace(namespaces)
		}
	}

	return a.withRoles(attachQuotaFields(&TenantIdentity{
		TenantID:      tid,
		TenantName:    tenant,
		Namespace:     namespace,
		Namespaces:    namespaces,
		AllowedAgents: allowedAgents,
		UserID:        userID,
		Groups:        groups,
		Issuer:        idp,
	}, tc), tc), nil
}

// claimStringSlice normalizes a JWT claim that may be a []any, []string, or a
// single string into a []string. Returns nil for absent/non-string values.
func claimStringSlice(v any) []string {
	switch t := v.(type) {
	case []string:
		return t
	case []any:
		out := make([]string, 0, len(t))
		for _, e := range t {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case string:
		return []string{t}
	}
	return nil
}

// getOrCreateVerifier returns a cached OIDC verifier for the given issuer, or creates
// one by fetching the provider's JWKS discovery document. Caller must NOT hold a.mu.
func (a *ExternalAuth) getOrCreateVerifier(ctx context.Context, issuerURL, clientID string) (*gooidc.IDTokenVerifier, error) {
	a.mu.RLock()
	v, ok := a.oidcVerifiers[issuerURL]
	a.mu.RUnlock()
	if ok {
		return v, nil
	}

	provider, err := gooidc.NewProvider(ctx, issuerURL)
	if err != nil {
		return nil, fmt.Errorf("discovering OIDC provider %q: %w", issuerURL, err)
	}
	verifier := provider.Verifier(&gooidc.Config{
		ClientID: clientID,
	})

	a.mu.Lock()
	a.oidcVerifiers[issuerURL] = verifier
	a.mu.Unlock()

	slog.Info("Created OIDC verifier", "issuer", issuerURL, "audience", clientID)
	return verifier, nil
}

// validateFederatedToken verifies a JWT from an external OIDC provider using
// the issuer's JWKS for cryptographic signature verification.
func (a *ExternalAuth) validateFederatedToken(ctx context.Context, tokenString string) (*TenantIdentity, error) {
	// Bound the OIDC discovery / JWKS fetch so an unreachable IdP doesn't hold
	// the request open past the ingress timeout (504).
	ctx, cancel := context.WithTimeout(ctx, authNetworkTimeout)
	defer cancel()

	// Parse without verification to inspect the issuer claim only — we need
	// it to look up the matching TenantConfig before we can verify.
	parser := jwt.NewParser(jwt.WithoutClaimsValidation())
	token, _, err := parser.ParseUnverified(tokenString, jwt.MapClaims{})
	if err != nil {
		return nil, fmt.Errorf("parsing federated token: %w", err)
	}

	claims, ok := token.Claims.(jwt.MapClaims)
	if !ok {
		return nil, fmt.Errorf("invalid claims type")
	}

	issuer, _ := claims["iss"].(string)
	if issuer == "" || issuer == jwtIssuer {
		return nil, fmt.Errorf("not a federated token")
	}

	// Search for a matching TenantConfig. A tenant with empty matchClaim/matchValue
	// trusts any token validly signed by IssuerURL with the expected audience
	// (issuer-only / default-allow); otherwise the configured claim must match.
	matchedTC := a.findFederatedTenantNamed(issuer, claims, requestedTenant(ctx))
	if matchedTC == nil {
		return nil, fmt.Errorf("no matching federated tenant for issuer %q", issuer)
	}

	// Verify the token signature using the issuer's JWKS.
	fed := matchedTC.Spec.Federated
	verifier, err := a.getOrCreateVerifier(ctx, fed.IssuerURL, fed.ClientID)
	if err != nil {
		return nil, fmt.Errorf("getting OIDC verifier: %w", err)
	}
	if _, err := verifier.Verify(ctx, tokenString); err != nil {
		return nil, fmt.Errorf("OIDC token verification failed: %w", err)
	}

	// The IdP token cannot carry our tid; the matched TenantConfig supplies it.
	if err := a.checkTenant(matchedTC.Status.TenantID, matchedTC.Name); err != nil {
		return nil, err
	}

	// The verified token's user and groups, through the same claim mappings the
	// interactive login uses (defaults: userid=sub, groups=groups). A token with no
	// user claim is a machine caller.
	userClaim, groupsClaim := fed.ClaimMappings.UserID, fed.ClaimMappings.Groups
	if userClaim == "" {
		userClaim = claimSub
	}
	if groupsClaim == "" {
		groupsClaim = "groups"
	}
	userID, _ := claims[userClaim].(string)

	return a.withRoles(attachQuotaFields(&TenantIdentity{
		TenantID:      matchedTC.Status.TenantID,
		TenantName:    matchedTC.Name,
		Namespace:     firstNamespace(matchedTC.Spec.AllowedNamespaces),
		Namespaces:    matchedTC.Spec.AllowedNamespaces,
		AllowedAgents: matchedTC.Spec.AllowedAgents,
		UserID:        userID,
		Groups:        claimStringSlice(claims[groupsClaim]),
		Issuer:        issuer,
	}, matchedTC), matchedTC), nil
}

// findFederatedTenant returns the tenant of the supplied issuer that admits the
// claims (see tenant_admission.go), preferring a matchClaim value, then a direct
// member, then a listed group, then issuer-only trust. Within one of those the
// first tenant by name wins, so the answer does not change between requests.
// This is the shared matcher used by both bearer-token validation
// (validateFederatedToken) and the OIDC login callback (ResolveFederatedTenant,
// which skips re-verification since the provider already verified the ID token).
// Caller must NOT hold a.mu.
func (a *ExternalAuth) findFederatedTenant(issuer string, claims map[string]any) *agentorcav1alpha1.TenantConfig {
	return a.findFederatedTenantNamed(issuer, claims, "")
}

// findFederatedTenantNamed is findFederatedTenant limited to the tenant called
// name, or to any tenant when name is empty.
func (a *ExternalAuth) findFederatedTenantNamed(issuer string, claims map[string]any, name string) *agentorcav1alpha1.TenantConfig {
	a.mu.RLock()
	defer a.mu.RUnlock()
	rules := []func(*agentorcav1alpha1.TenantConfig) bool{
		func(tc *agentorcav1alpha1.TenantConfig) bool { return fedClaimMatches(tc.Spec.Federated, claims) },
		func(tc *agentorcav1alpha1.TenantConfig) bool { return fedMemberMatches(tc, claims) },
		func(tc *agentorcav1alpha1.TenantConfig) bool { return fedGroupsMatch(tc, claims) },
		fedIssuerOnly,
	}
	matches := make([]*agentorcav1alpha1.TenantConfig, len(rules))
	for key, tc := range a.tenantCache {
		if !strings.HasPrefix(key, "federated:") || tenantIssuer(tc) != issuer || (name != "" && tc.Name != name) {
			continue
		}
		for i, rule := range rules {
			if rule(tc) && (matches[i] == nil || tc.Name < matches[i].Name) {
				matches[i] = tc
			}
		}
	}
	for _, tc := range matches {
		if tc != nil {
			return tc
		}
	}
	return nil
}

// fedClaimMatches reports whether the claims carry the tenant's matchClaim value.
func fedClaimMatches(fed *agentorcav1alpha1.FederatedAuthConfig, claims map[string]any) bool {
	if fed.MatchClaim == "" {
		return false
	}
	claimValue, _ := claims[fed.MatchClaim].(string)
	return claimValue == fed.MatchValue
}

// fedMemberMatches reports whether the claims identify one of the tenant's
// direct members.
func fedMemberMatches(tc *agentorcav1alpha1.TenantConfig, claims map[string]any) bool {
	if len(tc.Spec.Members) == 0 || tc.Spec.Federated == nil {
		return false
	}
	email, _ := claims["email"].(string)
	sub, _ := claims[claimSub].(string)
	var mapped string
	if userClaim := tc.Spec.Federated.ClaimMappings.UserID; userClaim != "" {
		mapped, _ = claims[userClaim].(string)
	}
	_, ok := tenancy.MemberRoleFor(tc.Spec.Members, mapped, email, sub)
	return ok
}

// fedIssuerOnly reports whether the tenant trusts any token from its issuer:
// no matchClaim and no direct members.
func fedIssuerOnly(tc *agentorcav1alpha1.TenantConfig) bool {
	return tc.Spec.Federated != nil && tc.Spec.Federated.MatchClaim == "" && len(tc.Spec.Members) == 0
}

// federatedTenantAdmits reports whether a verified login with these claims is
// admitted to tc by the same rules findFederatedTenant applies to bearer
// tokens: the matchClaim value, a direct member, a listed group, or
// issuer-only trust.
func federatedTenantAdmits(tc *agentorcav1alpha1.TenantConfig, claims map[string]any) bool {
	if tc == nil || tc.Spec.Federated == nil {
		return false
	}
	return fedClaimMatches(tc.Spec.Federated, claims) || fedMemberMatches(tc, claims) ||
		fedGroupsMatch(tc, claims) || fedIssuerOnly(tc)
}

// ResolveFederatedTenant resolves the federated tenant for an already-verified OIDC
// token (e.g. one minted by the login callback). Unlike validateFederatedToken it
// does NOT re-verify the signature — the caller is responsible for that — and so it
// is the bridge from the browser auth-code flow into the existing tenant cache.
func (a *ExternalAuth) ResolveFederatedTenant(issuer string, claims map[string]any) (*agentorcav1alpha1.TenantConfig, error) {
	if tc := a.findFederatedTenant(issuer, claims); tc != nil {
		return tc, nil
	}
	return nil, fmt.Errorf("no matching federated tenant for issuer %q", issuer)
}

// FederatedLoginTenants returns federated TenantConfigs configured for the
// interactive (authorization-code) login flow — i.e. whose FederatedAuthConfig
// carries a ClientSecretRef or RedirectURI — other than personal workspaces.
// Used to render the /oauth/login picker.
func (a *ExternalAuth) FederatedLoginTenants() []*agentorcav1alpha1.TenantConfig {
	a.mu.RLock()
	defer a.mu.RUnlock()
	var out []*agentorcav1alpha1.TenantConfig
	for _, tc := range a.tenantByName {
		if tc.Spec.AuthMode != authModeFederated || tc.Spec.Federated == nil || !fedIsLoginCapable(tc.Spec.Federated) {
			continue
		}
		// Personal workspaces are reached by their owner, not picked from a list.
		if isPersonalTenantConfig(tc) {
			continue
		}
		out = append(out, tc)
	}
	return out
}

// NewProviderForTenant builds an OIDC provider from a federated tenant's config,
// reading its OAuth2 client_secret from the tenant's first allowed namespace
// (spec.allowedNamespaces[0], or ClientSecretRef.Namespace when set). PKCE is
// enabled for the browser flow. The login handler only calls this for
// login-capable tenants (see isLoginCapable).
func (a *ExternalAuth) NewProviderForTenant(ctx context.Context, tc *agentorcav1alpha1.TenantConfig) (*oidc.Provider, error) {
	if tc == nil || tc.Spec.Federated == nil {
		return nil, errors.New("oidc: tenant has no federated config")
	}
	fed := tc.Spec.Federated
	secret := ""
	if fed.ClientSecretRef.Name != "" {
		if a.k8s == nil {
			return nil, errors.New("oidc: no kubernetes client to read client secret")
		}
		ns := firstNamespace(tc.Spec.AllowedNamespaces)
		if fed.ClientSecretRef.Namespace != "" {
			ns = fed.ClientSecretRef.Namespace
		}
		sec, err := a.k8s.CoreV1().Secrets(ns).Get(ctx, fed.ClientSecretRef.Name, metav1.GetOptions{})
		if err != nil {
			return nil, fmt.Errorf("reading OIDC client secret %s/%s: %w", ns, fed.ClientSecretRef.Name, err)
		}
		secret = string(sec.Data[fed.ClientSecretRef.Key])
	}
	cfg := oidc.Config{
		IssuerURL:    fed.IssuerURL,
		ClientID:     fed.ClientID,
		ClientSecret: secret,
		RedirectURI:  fed.RedirectURI,
		PKCE:         true,
	}
	// PR 67: honor tenant-scoped scopes (e.g. "offline_access" for refresh
	// tokens, "groups" for group-based RBAC). When empty, the OIDC package falls
	// back to its default ["openid","email","profile"].
	if len(fed.Scopes) > 0 {
		cfg.Scopes = fed.Scopes
	}
	if fed.ClaimMappings.UserID != "" {
		cfg.ClaimMappings.UserID = fed.ClaimMappings.UserID
	}
	if fed.ClaimMappings.Groups != "" {
		cfg.ClaimMappings.Groups = fed.ClaimMappings.Groups
	}
	if fed.ClaimMappings.Email != "" {
		cfg.ClaimMappings.Email = fed.ClaimMappings.Email
	}
	return oidc.NewProvider(ctx, cfg)
}

// fedIsLoginCapable reports whether the federated config drives the interactive
// (authorization-code) login flow (has a client secret or redirect URI). A tenant
// with neither is bearer/federated-only: its JWTs are validated via JWKS, but it
// cannot be used for browser login.
func fedIsLoginCapable(fed *agentorcav1alpha1.FederatedAuthConfig) bool {
	return fed != nil && (fed.ClientSecretRef.Name != "" || fed.RedirectURI != "")
}

// attachQuotaFields copies the rate-limit and budget settings from a tenant's
// TenantConfig into the resolved identity so callers can enforce them. nil tc
// (e.g. in-cluster K8s SA callers) is tolerated and leaves quotas unset.
func attachQuotaFields(id *TenantIdentity, tc *agentorcav1alpha1.TenantConfig) *TenantIdentity {
	if id == nil {
		return id
	}
	id.RateLimitRPM = 0
	id.ConcurrentRuns = 0
	id.BudgetPerDayUSD = ""
	if tc == nil {
		return id
	}
	if rl := tc.Spec.RateLimit; rl != nil {
		id.RateLimitRPM = rl.RequestsPerMinute
		id.ConcurrentRuns = rl.ConcurrentRuns
	}
	id.BudgetPerDayUSD = tc.Spec.BudgetPerDayUSD
	return id
}

// RateLimiter returns the per-tenant request-rate limiter the API servers use, so
// the operator's own request sources (the evaluation runner) draw on the same
// buckets. Nil when a is nil.
func (a *ExternalAuth) RateLimiter() *RateLimiter {
	if a == nil {
		return nil
	}
	return a.rateLimiter
}

// tenantConfigFor returns the live TenantConfig for a tenant name, or nil.
func (a *ExternalAuth) tenantConfigFor(name string) *agentorcav1alpha1.TenantConfig {
	if a == nil || name == "" {
		return nil
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.tenantByName[name]
}

// validateK8sToken authenticates a Kubernetes ServiceAccount token.
func (a *ExternalAuth) validateK8sToken(ctx context.Context, token string) (*TenantIdentity, error) {
	if a.k8s == nil {
		return nil, fmt.Errorf("no kubernetes client configured for K8s token validation")
	}
	// Bound the TokenReview call so an unreachable API server doesn't hold the
	// request open past the ingress timeout (504).
	ctx, cancel := context.WithTimeout(ctx, authNetworkTimeout)
	defer cancel()
	tr := &authv1.TokenReview{
		Spec: authv1.TokenReviewSpec{
			Token:     token,
			Audiences: []string{ExternalAPITokenAudience},
		},
	}
	result, err := a.k8s.AuthenticationV1().TokenReviews().Create(ctx, tr, metav1.CreateOptions{})
	if err != nil {
		return nil, fmt.Errorf("TokenReview failed: %w", err)
	}
	if !result.Status.Authenticated {
		return nil, fmt.Errorf("token not authenticated")
	}

	// Extract namespace from SA username: "system:serviceaccount:<ns>:<name>"
	parts := strings.Split(result.Status.User.Username, ":")
	if len(parts) != 4 || parts[0] != "system" || parts[1] != "serviceaccount" {
		return nil, fmt.Errorf("unexpected SA username format: %q", result.Status.User.Username)
	}

	tc, err := a.resolveServiceAccountTenant(parts[2], parts[3])
	if err != nil {
		return nil, err
	}
	tid := tenancy.TenantIDOf(tc)
	if tid == "" {
		// A service account has no legacy token to fall back on: without an ID
		// its requests could not be scoped to a tenant.
		return nil, fmt.Errorf("service account %s/%s: tenant %q has no ID yet", parts[2], parts[3], tc.Name)
	}
	if err := a.checkTenant(tid, tc.Name); err != nil {
		return nil, err
	}
	return a.withRoles(&TenantIdentity{
		TenantID:      tid,
		TenantName:    tc.Name,
		Namespace:     parts[2],
		Namespaces:    []string{parts[2]},
		AllowedAgents: slices.Clone(tc.Spec.AllowedAgents),
	}, tc), nil
}

// resolveServiceAccountTenant maps a ServiceAccount to its tenant. A
// ServiceAccount belongs to the tenant whose spec.allowedNamespaces lists the
// ServiceAccount's namespace. When several tenants share that namespace, the
// one named like the ServiceAccount wins. A ServiceAccount in a namespace no
// tenant claims, or in a shared namespace and named like none of its tenants,
// is rejected: without a tenant it has no ID to scope its requests by. The
// resulting identity is limited to the ServiceAccount's own namespace.
func (a *ExternalAuth) resolveServiceAccountTenant(namespace, saName string) (*agentorcav1alpha1.TenantConfig, error) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	var claimants []*agentorcav1alpha1.TenantConfig
	for _, tc := range a.tenantByName {
		if tc.DeletionTimestamp.IsZero() && slices.Contains(tc.Spec.AllowedNamespaces, namespace) {
			claimants = append(claimants, tc)
		}
	}
	switch len(claimants) {
	case 0:
		return nil, fmt.Errorf("service account %s/%s: no TenantConfig claims namespace %q", namespace, saName, namespace)
	case 1:
		return claimants[0], nil
	}
	for _, tc := range claimants {
		if tc.Name == saName {
			return tc, nil
		}
	}
	return nil, fmt.Errorf("service account %s/%s: namespace %q is shared by several tenants and the service account is named like none of them", namespace, saName, namespace)
}

// tenantConfigByID returns the live TenantConfig with the given tenant ID.
func (a *ExternalAuth) tenantConfigByID(id string) *agentorcav1alpha1.TenantConfig {
	if a == nil || id == "" {
		return nil
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	for _, tc := range a.tenantByName {
		if tc.DeletionTimestamp.IsZero() && tenancy.TenantIDOf(tc) == id {
			return tc
		}
	}
	return nil
}
