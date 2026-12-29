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
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentorcav1alpha1 "github.com/heddles/agent-orca/api/v1alpha1"
	"github.com/heddles/agent-orca/internal/tenancy"
)

const (
	invitesSecretName     = "agentorca-tenant-invites"
	defaultInviteTTL      = 24 * time.Hour
	maxInviteTTL          = 30 * 24 * time.Hour
	defaultInviteMaxUses  = 1
	maxInviteMaxUses      = 100
	defaultOperatorNS     = "agent-orca-system"
	invitePersonalQuotaPC = "20"
)

var slugSanitizer = regexp.MustCompile(`[^a-z0-9-]+`)

type storedInvite struct {
	ID              string `json:"id"`
	TokenHash       string `json:"tokenHash"`
	Tenant          string `json:"tenant,omitempty"`
	TenantNamespace string `json:"tenantNamespace,omitempty"`
	NewTenant       bool   `json:"newTenant,omitempty"`
	BudgetPerDayUSD string `json:"budgetPerDayUSD,omitempty"`
	Role            string `json:"role"`
	MaxUses         int    `json:"maxUses"`
	Uses            int    `json:"uses"`
	ExpiresAt       string `json:"expiresAt"`
	Revoked         bool   `json:"revoked,omitempty"`
	CreatedBy       string `json:"createdBy,omitempty"`
	CreatedAt       string `json:"createdAt"`
}

// inviteSummary is the public/admin metadata view of an invite (never includes TokenHash).
type inviteSummary struct {
	ID              string `json:"id"`
	Tenant          string `json:"tenant,omitempty"`
	NewTenant       bool   `json:"newTenant,omitempty"`
	BudgetPerDayUSD string `json:"budgetPerDayUSD,omitempty"`
	Role            string `json:"role"`
	MaxUses         int    `json:"maxUses"`
	Uses            int    `json:"uses"`
	ExpiresAt       string `json:"expiresAt"`
	Revoked         bool   `json:"revoked,omitempty"`
	Expired         bool   `json:"expired,omitempty"`
	Exhausted       bool   `json:"exhausted,omitempty"`
	CreatedBy       string `json:"createdBy,omitempty"`
	CreatedAt       string `json:"createdAt"`
}

func (inv *storedInvite) summary(now time.Time) inviteSummary {
	exp, _ := time.Parse(time.RFC3339, inv.ExpiresAt)
	return inviteSummary{
		ID:              inv.ID,
		Tenant:          inv.Tenant,
		NewTenant:       inv.NewTenant,
		BudgetPerDayUSD: inv.BudgetPerDayUSD,
		Role:            inv.Role,
		MaxUses:         inv.MaxUses,
		Uses:            inv.Uses,
		ExpiresAt:       inv.ExpiresAt,
		Revoked:         inv.Revoked,
		Expired:         !exp.IsZero() && now.After(exp),
		Exhausted:       inv.Uses >= inv.MaxUses,
		CreatedBy:       inv.CreatedBy,
		CreatedAt:       inv.CreatedAt,
	}
}

func (inv *storedInvite) usable(now time.Time) (bool, string) {
	if inv.Revoked {
		return false, "invite has been revoked"
	}
	if exp, err := time.Parse(time.RFC3339, inv.ExpiresAt); err == nil && now.After(exp) {
		return false, "invite has expired"
	}
	if inv.Uses >= inv.MaxUses {
		return false, "invite has reached its maximum uses"
	}
	return true, ""
}

func (s *UIServer) registerInviteRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/tenants/invites", s.handleTenantInvitesCollection)
	mux.HandleFunc("/api/tenants/invites/{id}", s.handleTenantInviteItem)
	mux.HandleFunc("/api/tenants/mine", s.handleMyTenants)
	mux.HandleFunc("/api/tenants/switch", s.handleSwitchTenant)
	mux.HandleFunc("/api/invites/{token}", s.handleInvitePreview)
	mux.HandleFunc("/api/invites/{token}/accept", s.handleInviteAccept)
}

func (s *UIServer) inviteStoreNamespace() string {
	if ns := strings.TrimSpace(os.Getenv("POD_NAMESPACE")); ns != "" {
		return ns
	}
	return defaultOperatorNS
}

func (s *UIServer) loadInvitesSecret(ctx context.Context) (*corev1.Secret, map[string]storedInvite, error) {
	if s.k8s == nil {
		return nil, nil, errors.New("kubernetes client unavailable")
	}
	ns := s.inviteStoreNamespace()
	sec, err := s.k8s.CoreV1().Secrets(ns).Get(ctx, invitesSecretName, metav1.GetOptions{})
	if k8serrors.IsNotFound(err) {
		return nil, map[string]storedInvite{}, nil
	}
	if err != nil {
		return nil, nil, err
	}
	out := make(map[string]storedInvite, len(sec.Data))
	for k, v := range sec.Data {
		var inv storedInvite
		if err := json.Unmarshal(v, &inv); err == nil && inv.ID != "" {
			out[k] = inv
		}
	}
	return sec, out, nil
}

func (s *UIServer) saveInvitesSecret(ctx context.Context, existing *corev1.Secret, invites map[string]storedInvite) error {
	ns := s.inviteStoreNamespace()
	data := make(map[string][]byte, len(invites))
	for k, inv := range invites {
		b, err := json.Marshal(inv)
		if err != nil {
			return err
		}
		data[k] = b
	}
	if existing == nil {
		sec := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      invitesSecretName,
				Namespace: ns,
				Labels: map[string]string{
					"app.kubernetes.io/managed-by": "agent-orca",
					"agentorca.io/purpose":         "tenant-invites",
				},
			},
			Type: corev1.SecretTypeOpaque,
			Data: data,
		}
		_, err := s.k8s.CoreV1().Secrets(ns).Create(ctx, sec, metav1.CreateOptions{})
		return err
	}
	updated := existing.DeepCopy()
	updated.Data = data
	_, err := s.k8s.CoreV1().Secrets(ns).Update(ctx, updated, metav1.UpdateOptions{})
	return err
}

func hashInviteToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func generateInviteToken() (id string, token string, err error) {
	var idBytes [8]byte
	if _, err = rand.Read(idBytes[:]); err != nil {
		return "", "", err
	}
	var tokBytes [32]byte
	if _, err = rand.Read(tokBytes[:]); err != nil {
		return "", "", err
	}
	return "inv_" + hex.EncodeToString(idBytes[:]), base64.RawURLEncoding.EncodeToString(tokBytes[:]), nil
}

func findInviteByToken(invites map[string]storedInvite, token string) (string, storedInvite, bool) {
	want := hashInviteToken(token)
	for k, inv := range invites {
		if subtle.ConstantTimeCompare([]byte(inv.TokenHash), []byte(want)) == 1 {
			return k, inv, true
		}
	}
	return "", storedInvite{}, false
}

// inviteManagedBy reports whether caller may list or revoke inv: only invites
// that join the caller's active tenant. Invites that create a new tenant are
// never managed through the tenant invite API.
func inviteManagedBy(caller *TenantIdentity, inv storedInvite) bool {
	if caller == nil || caller.TenantName == "" || inv.NewTenant {
		return false
	}
	return inv.Tenant == caller.TenantName
}

func (s *UIServer) handleTenantInvitesCollection(w http.ResponseWriter, r *http.Request) {
	if !requireRole(w, r, tenancy.RoleAdmin) {
		return
	}
	switch r.Method {
	case http.MethodGet:
		s.listTenantInvites(w, r)
	case http.MethodPost:
		s.createTenantInvite(w, r)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *UIServer) listTenantInvites(w http.ResponseWriter, r *http.Request) {
	_, invites, err := s.loadInvitesSecret(r.Context())
	if err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	now := time.Now().UTC()
	id, _ := TenantFromContext(r.Context())
	out := make([]inviteSummary, 0, len(invites))
	for _, inv := range invites {
		if !inviteManagedBy(id, inv) {
			continue
		}
		out = append(out, inv.summary(now))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt > out[j].CreatedAt })
	jsonResponse(w, map[string]any{"invites": out})
}

type createInviteRequest struct {
	Tenant          string `json:"tenant,omitempty"`
	NewTenant       bool   `json:"newTenant,omitempty"`
	BudgetPerDayUSD string `json:"budgetPerDayUSD,omitempty"`
	Role            string `json:"role,omitempty"`
	ExpiresIn       string `json:"expiresIn,omitempty"`
	MaxUses         int    `json:"maxUses,omitempty"`
}

func (s *UIServer) createTenantInvite(w http.ResponseWriter, r *http.Request) {
	if s.crdClient == nil || s.k8s == nil {
		jsonError(w, "cluster client unavailable", http.StatusServiceUnavailable)
		return
	}
	var req createInviteRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		jsonError(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	roleStr := strings.TrimSpace(req.Role)
	if roleStr == "" {
		if req.NewTenant {
			roleStr = string(tenancy.RoleAdmin)
		} else {
			roleStr = string(tenancy.RoleBuilder)
		}
	}
	if _, ok := tenancy.ParseRole(roleStr); !ok {
		jsonError(w, "role must be one of admin, builder, runner, viewer", http.StatusBadRequest)
		return
	}
	ttl := defaultInviteTTL
	if strings.TrimSpace(req.ExpiresIn) != "" {
		d, err := time.ParseDuration(strings.TrimSpace(req.ExpiresIn))
		if err != nil || d < time.Minute || d > maxInviteTTL {
			jsonError(w, "expiresIn must be between 1m and 720h", http.StatusBadRequest)
			return
		}
		ttl = d
	}
	maxUses := req.MaxUses
	if maxUses == 0 {
		maxUses = defaultInviteMaxUses
	}
	if maxUses < 1 || maxUses > maxInviteMaxUses {
		jsonError(w, "maxUses must be between 1 and 100", http.StatusBadRequest)
		return
	}

	caller, _ := TenantFromContext(r.Context())
	var targetTenantNS string
	targetTenant := strings.TrimSpace(req.Tenant)
	// Invites are managed for the caller's active tenant only. Invites that
	// provision a new tenant are not available through this endpoint.
	if req.NewTenant {
		jsonError(w, "invites that create a new tenant are not available", http.StatusForbidden)
		return
	}
	if caller == nil || caller.TenantName == "" {
		jsonError(w, "an active tenant is required to create invites", http.StatusForbidden)
		return
	}
	if targetTenant == "" {
		targetTenant = caller.TenantName
	}
	if targetTenant != caller.TenantName {
		jsonError(w, "invites can only be created for your active tenant", http.StatusForbidden)
		return
	}
	tc, err := s.findTenantConfigByName(r.Context(), targetTenant)
	if err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if tc == nil {
		jsonError(w, fmt.Sprintf("tenant %q not found", targetTenant), http.StatusNotFound)
		return
	}
	// A same-named TenantConfig that is a different tenant is not the
	// caller's active tenant.
	if tid := tc.Status.TenantID; caller.TenantID != "" && tid != "" && tid != caller.TenantID {
		jsonError(w, "invites can only be created for your active tenant", http.StatusForbidden)
		return
	}
	targetTenantNS = tc.Namespace

	invID, rawToken, err := generateInviteToken()
	if err != nil {
		jsonError(w, "failed to generate invite token", http.StatusInternalServerError)
		return
	}
	now := time.Now().UTC()
	createdBy := ""
	if caller != nil {
		createdBy = caller.UserID
	}
	inv := storedInvite{
		ID:              invID,
		TokenHash:       hashInviteToken(rawToken),
		Tenant:          targetTenant,
		TenantNamespace: targetTenantNS,
		NewTenant:       req.NewTenant,
		BudgetPerDayUSD: strings.TrimSpace(req.BudgetPerDayUSD),
		Role:            roleStr,
		MaxUses:         maxUses,
		Uses:            0,
		ExpiresAt:       now.Add(ttl).Format(time.RFC3339),
		CreatedBy:       createdBy,
		CreatedAt:       now.Format(time.RFC3339),
	}

	sec, invites, err := s.loadInvitesSecret(r.Context())
	if err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	invites[inv.ID] = inv
	if err := s.saveInvitesSecret(r.Context(), sec, invites); err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusCreated)
	jsonResponse(w, map[string]any{
		"invite": inv.summary(now),
		"token":  rawToken,
		"url":    "/invite/" + rawToken,
	})
}

func (s *UIServer) handleTenantInviteItem(w http.ResponseWriter, r *http.Request) {
	if !requireRole(w, r, tenancy.RoleAdmin) {
		return
	}
	if r.Method != http.MethodDelete {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	invID := r.PathValue("id")
	sec, invites, err := s.loadInvitesSecret(r.Context())
	if err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	inv, ok := invites[invID]
	caller, _ := TenantFromContext(r.Context())
	if !ok || !inviteManagedBy(caller, inv) {
		// Invites of other tenants are indistinguishable from missing ones.
		jsonError(w, "invite not found", http.StatusNotFound)
		return
	}
	inv.Revoked = true
	invites[invID] = inv
	if err := s.saveInvitesSecret(r.Context(), sec, invites); err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	jsonResponse(w, map[string]any{"revoked": invID})
}

// resolveInviteCaller extracts an authenticated user identity from the OIDC
// session cookie or Bearer token WITHOUT requiring RoleViewer (so newly
// registered users without a tenant role yet can preview and accept invites).
func (s *UIServer) resolveInviteCaller(r *http.Request) *TenantIdentity {
	if id, ok := TenantFromContext(r.Context()); ok && id != nil && id.UserID != "" {
		return id
	}
	if s.oidcLogin != nil {
		if id, ok := s.oidcLogin.verifySession(r); ok && id != nil && id.UserID != "" {
			return id
		}
	}
	if token := extractBearer(r); token != "" && s.externalAuth != nil {
		if id, err := s.externalAuth.ValidateToken(r.Context(), token); err == nil && id != nil && id.UserID != "" {
			return id
		}
	}
	return nil
}

func (s *UIServer) handleInvitePreview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	token := r.PathValue("token")
	_, invites, err := s.loadInvitesSecret(r.Context())
	if err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	_, inv, ok := findInviteByToken(invites, token)
	if !ok {
		jsonError(w, "invite not found", http.StatusNotFound)
		return
	}
	now := time.Now().UTC()
	usable, reason := inv.usable(now)
	caller := s.resolveInviteCaller(r)
	resp := map[string]any{
		"valid":         usable,
		"reason":        reason,
		"tenant":        inv.Tenant,
		"newTenant":     inv.NewTenant,
		"role":          inv.Role,
		"expiresAt":     inv.ExpiresAt,
		"authenticated": caller != nil,
	}
	if caller != nil {
		resp["user"] = caller.UserID
	}
	jsonResponse(w, resp)
}

func (s *UIServer) handleInviteAccept(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.crdClient == nil || s.k8s == nil {
		jsonError(w, "cluster client unavailable", http.StatusServiceUnavailable)
		return
	}
	caller := s.resolveInviteCaller(r)
	if caller == nil || caller.UserID == "" {
		jsonError(w, "sign in required to accept an invite", http.StatusUnauthorized)
		return
	}
	token := r.PathValue("token")
	sec, invites, err := s.loadInvitesSecret(r.Context())
	if err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	key, inv, ok := findInviteByToken(invites, token)
	if !ok {
		jsonError(w, "invite not found", http.StatusNotFound)
		return
	}
	now := time.Now().UTC()
	if usable, reason := inv.usable(now); !usable {
		jsonError(w, reason, http.StatusGone)
		return
	}

	var tc *agentorcav1alpha1.TenantConfig
	if inv.NewTenant {
		tc, err = s.provisionPersonalTenant(r.Context(), caller.UserID, inv, now)
	} else {
		tc, err = s.addMemberToTenant(r.Context(), inv, caller.UserID, now)
	}
	if err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}

	inv.Uses++
	invites[key] = inv
	if err := s.saveInvitesSecret(r.Context(), sec, invites); err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if s.externalAuth != nil {
		_ = s.externalAuth.RefreshTenants(r.Context())
		if s.oidcLogin != nil {
			newIdent := s.externalAuth.withRoles(attachQuotaFields(&TenantIdentity{
				TenantID:      tc.Status.TenantID,
				TenantName:    tc.Name,
				Namespace:     firstNamespace(tc.Spec.AllowedNamespaces),
				Namespaces:    tc.Spec.AllowedNamespaces,
				AllowedAgents: tc.Spec.AllowedAgents,
				UserID:        caller.UserID,
				Groups:        groupsFor(caller, tc),
				Issuer:        caller.Issuer,
			}, tc), tc)
			if signed, err := s.externalAuth.MintSessionForIdentity(newIdent); err == nil {
				http.SetCookie(w, &http.Cookie{
					Name: oidcSessionCookie, Value: signed, Path: "/",
					MaxAge: int(jwtDefaultExpiry.Seconds()), HttpOnly: true,
					SameSite: http.SameSiteLaxMode, Secure: s.oidcLogin.cookieSecure,
				})
			}
		}
	}

	jsonResponse(w, map[string]any{
		"tenant":    tc.Name,
		"namespace": firstNamespace(tc.Spec.AllowedNamespaces),
		"role":      inv.Role,
	})
}

func (s *UIServer) findTenantConfigByName(ctx context.Context, name string) (*agentorcav1alpha1.TenantConfig, error) {
	var list agentorcav1alpha1.TenantConfigList
	if err := s.crdClient.List(ctx, &list); err != nil {
		return nil, err
	}
	for i := range list.Items {
		if list.Items[i].Name == name {
			return &list.Items[i], nil
		}
	}
	return nil, nil
}

func (s *UIServer) addMemberToTenant(ctx context.Context, inv storedInvite, subject string, now time.Time) (*agentorcav1alpha1.TenantConfig, error) {
	tc, err := s.findTenantConfigByName(ctx, inv.Tenant)
	if err != nil {
		return nil, err
	}
	if tc == nil {
		return nil, fmt.Errorf("tenant %q no longer exists", inv.Tenant)
	}
	updated := tc.DeepCopy()
	replaced := false
	for i := range updated.Spec.Members {
		if strings.EqualFold(updated.Spec.Members[i].Subject, subject) {
			updated.Spec.Members[i].Role = inv.Role
			updated.Spec.Members[i].AddedBy = inv.CreatedBy
			updated.Spec.Members[i].AddedAt = now.Format(time.RFC3339)
			replaced = true
			break
		}
	}
	if !replaced {
		updated.Spec.Members = append(updated.Spec.Members, agentorcav1alpha1.TenantMember{
			Subject: subject,
			Role:    inv.Role,
			AddedBy: inv.CreatedBy,
			AddedAt: now.Format(time.RFC3339),
		})
	}
	if err := s.crdClient.Update(ctx, updated); err != nil {
		return nil, fmt.Errorf("updating TenantConfig %q: %w", tc.Name, err)
	}
	return updated, nil
}

func slugForUser(subject string) string {
	norm := strings.ToLower(strings.TrimSpace(subject))
	base := norm
	if at := strings.IndexByte(base, '@'); at > 0 {
		base = base[:at]
	}
	base = slugSanitizer.ReplaceAllString(base, "-")
	base = strings.Trim(base, "-")
	if base == "" {
		base = "workspace"
	}
	if len(base) > 30 {
		base = strings.TrimRight(base[:30], "-")
	}
	sum := sha256.Sum256([]byte(norm))
	suffix := hex.EncodeToString(sum[:3]) // 6 hex chars of full subject
	return "user-" + base + "-" + suffix
}

const (
	personalTenantOwnerLabel = "agentorca.io/owner"
	personalTenantOwnerUI    = "ui"
)

// isPersonalTenantConfig reports whether tc is a personal workspace created
// through an invite, by structure rather than by name: its namespace is its own
// name, that is its only allowed namespace, and it carries the UI owner label.
func isPersonalTenantConfig(tc *agentorcav1alpha1.TenantConfig) bool {
	return tc.Namespace == tc.Name &&
		len(tc.Spec.AllowedNamespaces) == 1 && tc.Spec.AllowedNamespaces[0] == tc.Name &&
		tc.Labels[personalTenantOwnerLabel] == personalTenantOwnerUI
}

func (s *UIServer) provisionPersonalTenant(ctx context.Context, subject string, inv storedInvite, now time.Time) (*agentorcav1alpha1.TenantConfig, error) {
	nsName := slugForUser(subject)
	// Ensure namespace exists (idempotent if user re-provisions or namespace exists).
	_, err := s.k8s.CoreV1().Namespaces().Get(ctx, nsName, metav1.GetOptions{})
	if k8serrors.IsNotFound(err) {
		nsObj := &corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{
				Name: nsName,
				Labels: map[string]string{
					"app.kubernetes.io/managed-by": "agent-orca",
					"agentorca.io/tenant":          nsName,
				},
			},
		}
		if _, err := s.k8s.CoreV1().Namespaces().Create(ctx, nsObj, metav1.CreateOptions{}); err != nil && !k8serrors.IsAlreadyExists(err) {
			return nil, fmt.Errorf("creating namespace %q: %w", nsName, err)
		}
	} else if err != nil {
		return nil, fmt.Errorf("checking namespace %q: %w", nsName, err)
	}

	// Apply baseline ResourceQuota for personal workspace safety.
	quota := &corev1.ResourceQuota{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "agent-orca-workspace-quota",
			Namespace: nsName,
		},
		Spec: corev1.ResourceQuotaSpec{
			Hard: corev1.ResourceList{
				corev1.ResourcePods:           resource.MustParse(invitePersonalQuotaPC),
				corev1.ResourceRequestsCPU:    resource.MustParse("4"),
				corev1.ResourceRequestsMemory: resource.MustParse("8Gi"),
				corev1.ResourceLimitsCPU:      resource.MustParse("8"),
				corev1.ResourceLimitsMemory:   resource.MustParse("16Gi"),
			},
		},
	}
	if _, err := s.k8s.CoreV1().ResourceQuotas(nsName).Create(ctx, quota, metav1.CreateOptions{}); err != nil && !k8serrors.IsAlreadyExists(err) {
		return nil, fmt.Errorf("creating ResourceQuota in %q: %w", nsName, err)
	}

	// Apply a default LimitRange so containers without explicit requests/limits
	// satisfy the namespace ResourceQuota automatically.
	limitRange := &corev1.LimitRange{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "agent-orca-workspace-limits",
			Namespace: nsName,
		},
		Spec: corev1.LimitRangeSpec{
			Limits: []corev1.LimitRangeItem{{
				Type: corev1.LimitTypeContainer,
				Default: corev1.ResourceList{
					corev1.ResourceCPU:    resource.MustParse("500m"),
					corev1.ResourceMemory: resource.MustParse("512Mi"),
				},
				DefaultRequest: corev1.ResourceList{
					corev1.ResourceCPU:    resource.MustParse("100m"),
					corev1.ResourceMemory: resource.MustParse("128Mi"),
				},
			}},
		},
	}
	_, err = s.k8s.CoreV1().LimitRanges(nsName).Create(ctx, limitRange, metav1.CreateOptions{})
	if err != nil && !k8serrors.IsAlreadyExists(err) {
		return nil, fmt.Errorf("creating LimitRange in %q: %w", nsName, err)
	}

	// Copy federated IdP config from an existing federated TenantConfig if present.
	var fedCfg *agentorcav1alpha1.FederatedAuthConfig
	if s.externalAuth != nil {
		if tenants := s.externalAuth.FederatedLoginTenants(); len(tenants) > 0 && tenants[0].Spec.Federated != nil {
			f := tenants[0].Spec.Federated.DeepCopy()
			// The workspace admits its owner only: the login claim that
			// identifies the user (default sub) must carry the owner's ID.
			f.MatchClaim = f.ClaimMappings.UserID
			if f.MatchClaim == "" {
				f.MatchClaim = claimSub
			}
			f.MatchValue = subject
			fedCfg = f
		}
	}

	tenantID, err := tenancy.NewID()
	if err != nil {
		return nil, err
	}
	tc := &agentorcav1alpha1.TenantConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:      nsName,
			Namespace: nsName,
			Labels: map[string]string{
				personalTenantOwnerLabel: personalTenantOwnerUI,
			},
		},
		Spec: agentorcav1alpha1.TenantConfigSpec{
			AuthMode:          authModeFederated,
			Federated:         fedCfg,
			AllowedNamespaces: []string{nsName},
			BudgetPerDayUSD:   inv.BudgetPerDayUSD,
			TenantID:          tenantID,
			// An explicit, empty roles block (not nil): the workspace has members
			// only. A nil block would make every signed-in user of the IdP a
			// runner and hide a member's lower role.
			Roles: &agentorcav1alpha1.TenantRoles{},
			Members: []agentorcav1alpha1.TenantMember{
				{
					Subject: subject,
					// The workspace belongs to its creator.
					Role:    string(tenancy.RoleAdmin),
					AddedBy: inv.CreatedBy,
					AddedAt: now.Format(time.RFC3339),
				},
			},
		},
	}
	if err := s.crdClient.Create(ctx, tc); err != nil {
		if !k8serrors.IsAlreadyExists(err) {
			return nil, fmt.Errorf("creating TenantConfig %q: %w", nsName, err)
		}
		var existing agentorcav1alpha1.TenantConfig
		if getErr := s.crdClient.Get(ctx, client.ObjectKey{Namespace: nsName, Name: nsName}, &existing); getErr != nil {
			return nil, getErr
		}
		if _, owned := tenancy.MemberRoleFor(existing.Spec.Members, subject); !owned {
			return nil, fmt.Errorf("workspace %q belongs to another user", nsName)
		}
		return &existing, nil
	}
	return tc, nil
}

type accessibleTenant struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
	Role      string `json:"role"`
}

func (s *UIServer) accessibleTenantsFor(ctx context.Context, caller *TenantIdentity) ([]accessibleTenant, error) {
	if s.crdClient == nil || caller == nil {
		return nil, nil
	}
	var list agentorcav1alpha1.TenantConfigList
	if err := s.crdClient.List(ctx, &list); err != nil {
		return nil, err
	}
	out := make([]accessibleTenant, 0, len(list.Items))
	issuer := identityIssuer(caller, list.Items)
	for i := range list.Items {
		tc := &list.Items[i]
		roles := tenancy.RolesFor(tc.Spec.Roles, caller.Groups)
		memberRole, isMember := tenancy.MemberRoleFor(tc.Spec.Members, caller.UserID)
		if isMember {
			roles = tenancy.MergeRoles(roles, memberRole.Expand())
		}
		// The current tenant, or another of the same issuer that lists the
		// caller as a member or names one of their groups in a role.
		sameIssuer := issuer != "" && tenantIssuer(tc) == issuer
		belongs := sameIssuer && (isMember || tenancy.GroupListed(tc.Spec.Roles, caller.Groups))
		if tc.Name != caller.TenantName && !belongs {
			continue
		}
		topRole := string(tenancy.RoleViewer)
		if len(roles) > 0 {
			topRole = roles[len(roles)-1]
		}
		out = append(out, accessibleTenant{
			Name:      tc.Name,
			Namespace: firstNamespace(tc.Spec.AllowedNamespaces),
			Role:      topRole,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (s *UIServer) handleMyTenants(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !requireRole(w, r, tenancy.RoleViewer) {
		return
	}
	caller, _ := TenantFromContext(r.Context())
	tenants, err := s.accessibleTenantsFor(r.Context(), caller)
	if err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	current := ""
	if caller != nil {
		current = caller.TenantName
	}
	jsonResponse(w, map[string]any{"current": current, "tenants": tenants})
}

func (s *UIServer) handleSwitchTenant(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !requireRole(w, r, tenancy.RoleViewer) {
		return
	}
	caller, _ := TenantFromContext(r.Context())
	if caller == nil || caller.UserID == "" {
		jsonError(w, "authenticated user session required", http.StatusUnauthorized)
		return
	}
	var req struct {
		Tenant string `json:"tenant"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<14)).Decode(&req); err != nil {
		jsonError(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	target := strings.TrimSpace(req.Tenant)
	if target == "" {
		jsonError(w, "tenant is required", http.StatusBadRequest)
		return
	}
	allowed, err := s.accessibleTenantsFor(r.Context(), caller)
	if err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	permitted := false
	for _, t := range allowed {
		if t.Name == target {
			permitted = true
			break
		}
	}
	if !permitted {
		jsonError(w, "access to tenant denied", http.StatusForbidden)
		return
	}
	tc, err := s.findTenantConfigByName(r.Context(), target)
	if err != nil || tc == nil {
		jsonError(w, "tenant not found", http.StatusNotFound)
		return
	}
	if s.externalAuth != nil && s.oidcLogin != nil {
		var all agentorcav1alpha1.TenantConfigList
		if err := s.crdClient.List(r.Context(), &all); err != nil {
			jsonError(w, err.Error(), http.StatusInternalServerError)
			return
		}
		issuer := identityIssuer(caller, all.Items)
		newIdent := s.externalAuth.withRoles(attachQuotaFields(&TenantIdentity{
			TenantID:      tc.Status.TenantID,
			TenantName:    tc.Name,
			Namespace:     firstNamespace(tc.Spec.AllowedNamespaces),
			Namespaces:    tc.Spec.AllowedNamespaces,
			AllowedAgents: tc.Spec.AllowedAgents,
			UserID:        caller.UserID,
			Groups:        caller.Groups,
			Issuer:        issuer,
		}, tc), tc)
		signed, err := s.externalAuth.MintSessionForIdentity(newIdent)
		if err != nil {
			jsonError(w, "failed to mint session", http.StatusInternalServerError)
			return
		}
		http.SetCookie(w, &http.Cookie{
			Name: oidcSessionCookie, Value: signed, Path: "/",
			MaxAge: int(jwtDefaultExpiry.Seconds()), HttpOnly: true,
			SameSite: http.SameSiteLaxMode, Secure: s.oidcLogin.cookieSecure,
		})
	}
	jsonResponse(w, map[string]any{
		"tenant":    tc.Name,
		"namespace": firstNamespace(tc.Spec.AllowedNamespaces),
	})
}

// groupsFor is the caller's groups as they apply to tc: another issuer's group
// names mean nothing there.
func groupsFor(caller *TenantIdentity, tc *agentorcav1alpha1.TenantConfig) []string {
	if caller.Issuer != "" && tenantIssuer(tc) != caller.Issuer {
		return nil
	}
	return caller.Groups
}
