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
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	agentorcav1alpha1 "github.com/heddles/agent-orca/api/v1alpha1"
	"github.com/heddles/agent-orca/internal/security/oidc"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// fakeProvider implements oidc.PrincipalProvider for tests (no network/K8s).
type fakeProvider struct {
	principal *oidc.IDTokenPrincipal
	err       error
}

func (f *fakeProvider) AuthCodeURL(_, _ string) (string, string) {
	return "https://idp.example.com/authorize", "test-verifier"
}
func (f *fakeProvider) ExchangeAndVerify(_ context.Context, _, _, _ string) (*oidc.IDTokenPrincipal, error) {
	return f.principal, f.err
}

func testRSAKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generating key: %v", err)
	}
	return k
}

// testAuth builds an ExternalAuth with a real signing key and one login-capable
// federated tenant cached; enough for MintSessionForIdentity/verifySession and the
// picker/callback tests without K8s or network.
func testAuth(t *testing.T, key *rsa.PrivateKey, tc *agentorcav1alpha1.TenantConfig) *ExternalAuth {
	t.Helper()
	return &ExternalAuth{
		signingKey:   key,
		tenantCache:  map[string]*agentorcav1alpha1.TenantConfig{"federated:" + tc.Spec.Federated.IssuerURL + ":" + tc.Spec.Federated.MatchValue: tc},
		tenantByName: map[string]*agentorcav1alpha1.TenantConfig{tc.Name: tc},
	}
}

// loginTenant builds a login-capable federated tenant (has a clientSecretRef so
// the picker lists it). matchClaim/matchValue may be empty (issuer-only trust).
func loginTenant(name, matchClaim, matchValue string) *agentorcav1alpha1.TenantConfig {
	return &agentorcav1alpha1.TenantConfig{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "agent-orca-system"},
		Spec: agentorcav1alpha1.TenantConfigSpec{
			AuthMode:          "federated",
			AllowedNamespaces: []string{"default"},
			Federated: &agentorcav1alpha1.FederatedAuthConfig{
				IssuerURL:   "https://idp.example.com",
				ClientID:    "agent-orca-dev",
				MatchClaim:  matchClaim,
				MatchValue:  matchValue,
				RedirectURI: "http://localhost:8083/oauth/callback",
				ClientSecretRef: agentorcav1alpha1.SecretKeyRef{
					Name: "oidc-client-secret", Key: "client-secret",
				},
			},
		},
	}
}

// factoryReturning returns a providerFactory whose provider yields the given
// principal (or error). This is the test seam that avoids K8s secret reads.
func factoryReturning(principal *oidc.IDTokenPrincipal, err error) providerFactory {
	// Always returns a (fake) provider; `err` drives ExchangeAndVerify failure so
	// the callback returns 401 (an unrecoverable provider error would be tested via
	// NewProviderForTenant in an integration test against a real IdP).
	return func(_ *agentorcav1alpha1.TenantConfig) (oidc.PrincipalProvider, error) {
		return &fakeProvider{principal: principal, err: err}, nil
	}
}

func newHandler(auth *ExternalAuth, p *oidc.IDTokenPrincipal) *OIDCLoginHandler {
	return NewOIDCLoginHandler(auth,
		WithOIDCCookieSecure(false),
		WithOIDCRedirectURI("/"),
		WithOIDCProviderFactory(factoryReturning(p, nil)))
}

// loginFlow runs /oauth/login?tenant= and returns the state and sealed
// pending-login cookies the browser would carry to the callback.
func loginFlow(t *testing.T, h *OIDCLoginHandler, tenant string) (state, sealed string) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.handleLogin(rec, httptest.NewRequest("GET", "/oauth/login?tenant="+tenant, nil))
	if rec.Code != http.StatusFound {
		t.Fatalf("login status = %d, want 302", rec.Code)
	}
	return getCookie(rec, oidcStateCookie), getCookie(rec, oidcLoginCookie)
}

func TestOIDCLogin_PickerListsLoginCapableTenants(t *testing.T) {
	key := testRSAKey(t)
	login := loginTenant("github-oidc", "repository_owner", "floppyfish14")
	// A bearer-only tenant (no clientSecretRef AND no redirectURI) must NOT appear.
	bearer := loginTenant("bearer-only", "", "")
	bearer.Spec.Federated.ClientSecretRef = agentorcav1alpha1.SecretKeyRef{}
	bearer.Spec.Federated.RedirectURI = ""
	auth := &ExternalAuth{
		signingKey:   key,
		tenantByName: map[string]*agentorcav1alpha1.TenantConfig{login.Name: login, bearer.Name: bearer},
		tenantCache:  map[string]*agentorcav1alpha1.TenantConfig{},
	}
	// Stub the logo resolver so the picker test stays network-free and deterministic.
	h := NewOIDCLoginHandler(auth,
		WithOIDCProviderFactory(factoryReturning(nil, nil)),
		WithOIDCLogoResolver(func(_ context.Context, _ string) string { return "" }),
		WithOIDCCookieSecure(false))

	rec := httptest.NewRecorder()
	h.handleLogin(rec, httptest.NewRequest("GET", "/oauth/login", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("picker status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()

	// Esthetic: branded, dark-themed, design-system page.
	if !strings.Contains(body, "Sign in to agent-orca") {
		t.Fatalf("picker missing branded heading")
	}
	if !strings.Contains(body, "Choose your identity provider") {
		t.Fatalf("picker missing subtitle")
	}
	if rec.Header().Get("Content-Security-Policy") == "" {
		t.Fatalf("picker missing CSP header")
	}

	// Login-capable tenant is listed with a working sign-in link.
	if !strings.Contains(body, "github-oidc") {
		t.Fatalf("picker missing login-capable tenant: %s", body)
	}
	if !strings.Contains(body, `/oauth/login?tenant=github-oidc`) {
		t.Fatalf("picker missing sign-in link for tenant")
	}
	if !strings.Contains(body, "https://idp.example.com") {
		t.Fatalf("picker missing issuer URL")
	}
	// A bearer-only tenant must never appear on the login picker.
	if strings.Contains(body, "bearer-only") {
		t.Fatalf("picker should not list bearer-only tenant: %s", body)
	}
}

func TestOIDCLogin_LoginRedirectsToIdP(t *testing.T) {
	key := testRSAKey(t)
	auth := testAuth(t, key, loginTenant("github-oidc", "", ""))
	h := newHandler(auth, &oidc.IDTokenPrincipal{Issuer: "https://idp.example.com"})

	state, sealed := loginFlow(t, h, "github-oidc")
	if state == "" || sealed == "" {
		t.Fatal("expected state and sealed login cookies after login redirect")
	}
	if len(sealed) > 1024 {
		t.Fatalf("sealed cookie is %d bytes, want well under 4 KB", len(sealed))
	}
	st, err := h.sealer.open(sealed, state)
	if err != nil || st.Tenant != "github-oidc" || st.Nonce == "" || st.CodeVerifier == "" {
		t.Fatalf("sealed login not as expected: %+v err=%v", st, err)
	}
}

func TestOIDCLogin_LoginUnknownTenant(t *testing.T) {
	key := testRSAKey(t)
	auth := testAuth(t, key, loginTenant("github-oidc", "", ""))
	h := newHandler(auth, nil)
	rec := httptest.NewRecorder()
	h.handleLogin(rec, httptest.NewRequest("GET", "/oauth/login?tenant=nope", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 for unknown tenant", rec.Code)
	}
}

func TestOIDCLogin_CallbackMintsVerifiableSession(t *testing.T) {
	key := testRSAKey(t)
	tc := loginTenant("github-oidc", "repository_owner", "floppyfish14")
	auth := testAuth(t, key, tc)
	principal := &oidc.IDTokenPrincipal{
		Issuer: "https://idp.example.com",
		UserID: "sub-123",
		Groups: []string{"org:engineering"},
		Claims: map[string]any{
			"repository_owner": "floppyfish14",
			"email":            "matt@example.com",
			"email_verified":   true,
		},
	}
	h := newHandler(auth, principal)

	state, sealed := loginFlow(t, h, "github-oidc")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/oauth/callback?code=x&state="+state, nil)
	req.AddCookie(&http.Cookie{Name: oidcStateCookie, Value: state})
	req.AddCookie(&http.Cookie{Name: oidcLoginCookie, Value: sealed})
	h.handleCallback(rec, req)
	if rec.Code != http.StatusFound {
		t.Fatalf("callback status = %d, want 302", rec.Code)
	}
	session := getCookie(rec, oidcSessionCookie)
	if session == "" {
		t.Fatal("expected session cookie after callback")
	}
	req2 := httptest.NewRequest("GET", "/api/runs", nil)
	req2.AddCookie(&http.Cookie{Name: oidcSessionCookie, Value: session})
	ident, ok := h.verifySession(req2)
	if !ok {
		t.Fatal("verifySession rejected a valid session")
	}
	if ident.UserID != "sub-123" || ident.Namespace != "default" || ident.TenantName != "github-oidc" {
		t.Fatalf("unexpected identity: %+v", ident)
	}
	if !equalStrings(ident.Groups, []string{"org:engineering"}) {
		t.Fatalf("Groups = %v", ident.Groups)
	}
}

func TestOIDCLogin_Callback_RejectsUnverifiedEmail(t *testing.T) {
	key := testRSAKey(t)
	auth := testAuth(t, key, loginTenant("github-oidc", "", ""))
	principal := &oidc.IDTokenPrincipal{
		Issuer: "https://idp.example.com",
		Claims: map[string]any{"email_verified": false, "repository_owner": "floppyfish14"},
	}
	h := newHandler(auth, principal)
	state, sealed := loginFlow(t, h, "github-oidc")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/oauth/callback?code=x&state="+state, nil)
	req.AddCookie(&http.Cookie{Name: oidcStateCookie, Value: state})
	req.AddCookie(&http.Cookie{Name: oidcLoginCookie, Value: sealed})
	h.handleCallback(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 for unverified email", rec.Code)
	}
	if getCookie(rec, oidcSessionCookie) != "" {
		t.Fatal("session cookie must not be set when email is not verified")
	}
}

func TestOIDCLogin_Callback_GoogleStyle(t *testing.T) {
	key := testRSAKey(t)
	// Issuer-only trust (empty matchClaim); email mapped to UserID.
	auth := testAuth(t, key, loginTenant("google-oidc", "", ""))
	auth.tenantByName["google-oidc"].Spec.Federated.IssuerURL = "https://accounts.google.com"
	auth.tenantCache = map[string]*agentorcav1alpha1.TenantConfig{
		"federated:https://accounts.google.com:": auth.tenantByName["google-oidc"],
	}
	principal := &oidc.IDTokenPrincipal{
		Issuer: "https://accounts.google.com",
		UserID: "matt@example.com",
		Email:  "matt@example.com",
		Groups: []string{"org:engineering"},
		Claims: map[string]any{
			"iss": "https://accounts.google.com", "sub": "google-sub-123",
			"email": "matt@example.com", "email_verified": true,
		},
	}
	h := newHandler(auth, principal)
	state, sealed := loginFlow(t, h, "google-oidc")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/oauth/callback?code=x&state="+state, nil)
	req.AddCookie(&http.Cookie{Name: oidcStateCookie, Value: state})
	req.AddCookie(&http.Cookie{Name: oidcLoginCookie, Value: sealed})
	h.handleCallback(rec, req)
	if rec.Code != http.StatusFound {
		t.Fatalf("callback status = %d, want 302", rec.Code)
	}
	session := getCookie(rec, oidcSessionCookie)
	if session == "" {
		t.Fatal("expected session cookie")
	}
	req2 := httptest.NewRequest("GET", "/api/runs", nil)
	req2.AddCookie(&http.Cookie{Name: oidcSessionCookie, Value: session})
	ident, ok := h.verifySession(req2)
	if !ok {
		t.Fatal("verifySession rejected a valid Google session")
	}
	if ident.UserID != "matt@example.com" || ident.TenantName != "google-oidc" {
		t.Fatalf("unexpected identity: %+v", ident)
	}
	if !equalStrings(ident.Groups, []string{"org:engineering"}) {
		t.Fatalf("Groups = %v", ident.Groups)
	}
}

func TestOIDCLogin_Callback_ExchangeFailed(t *testing.T) {
	key := testRSAKey(t)
	auth := testAuth(t, key, loginTenant("github-oidc", "", ""))
	h := NewOIDCLoginHandler(auth,
		WithOIDCCookieSecure(false), WithOIDCRedirectURI("/"),
		WithOIDCProviderFactory(factoryReturning(nil, errors.New("token exchange failed"))))
	state, sealed := loginFlow(t, h, "github-oidc")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/oauth/callback?code=x&state="+state, nil)
	req.AddCookie(&http.Cookie{Name: oidcStateCookie, Value: state})
	req.AddCookie(&http.Cookie{Name: oidcLoginCookie, Value: sealed})
	h.handleCallback(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 on exchange failure", rec.Code)
	}
}

func TestOIDCLogin_Callback_WrongState(t *testing.T) {
	key := testRSAKey(t)
	auth := testAuth(t, key, loginTenant("github-oidc", "", ""))
	h := newHandler(auth, &oidc.IDTokenPrincipal{})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/oauth/callback?code=x&state=not-the-state", nil)
	req.AddCookie(&http.Cookie{Name: oidcStateCookie, Value: "the-real-state"})
	h.handleCallback(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 for wrong state", rec.Code)
	}
}

func TestUIRunAuth_OIDCEnabledIgnoresBearerToken(t *testing.T) {
	key := testRSAKey(t)
	auth := testAuth(t, key, loginTenant("github-oidc", "", ""))
	h := newHandler(auth, &oidc.IDTokenPrincipal{Issuer: "https://idp.example.com"})
	ui := NewUIServer(nil, nil, false, nil, true, auth, nil, nil)
	ui.SetOIDCLogin(h)
	called := false
	next := http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) { called = true })
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/runs", nil)
	req.Header.Set("Authorization", "Bearer some-bearer-token")
	ui.requireAuth(next).ServeHTTP(rec, req)
	if called {
		t.Fatal("next handler must NOT be called without a session cookie (OIDC login required)")
	}
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 (no UI without login)", rec.Code)
	}
}

func TestUIRunAuth_AcceptsSessionCookie(t *testing.T) {
	key := testRSAKey(t)
	auth := testAuth(t, key, loginTenant("github-oidc", "", ""))
	h := newHandler(auth, &oidc.IDTokenPrincipal{Issuer: "https://idp.example.com"})
	ui := NewUIServer(nil, nil, false, nil, true, auth, nil, nil)
	ui.SetOIDCLogin(h)
	ident := &TenantIdentity{Roles: testAdminRoles, TenantName: "github-oidc", Namespace: "default", UserID: "sub-1", Groups: []string{"g"}}
	signed, err := auth.MintSessionForIdentity(ident)
	if err != nil {
		t.Fatalf("minting: %v", err)
	}
	var got *TenantIdentity
	next := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if ti, ok := TenantFromContext(r.Context()); ok {
			got = ti
		}
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/runs", nil)
	req.AddCookie(&http.Cookie{Name: oidcSessionCookie, Value: signed})
	ui.requireAuth(next).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got == nil || got.UserID != "sub-1" {
		t.Fatalf("identity not injected into context: %+v", got)
	}
}

func TestSafeLogoURL(t *testing.T) {
	issuer, err := url.Parse("https://idp.example.com")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		logo string
		want bool
	}{
		{"https://idp.example.com/favicon.ico", true},
		{"https://idp.example.com/brand.png", true},
		{"http://idp.example.com/favicon.ico", false}, // must be HTTPS
		{"https://evil.com/track.png", false},         // cross-host: tracking risk
		{"javascript:alert(1)", false},                // scripty scheme
		{"https://idp.example.com/x\"y", false},       // quote breakout
		{"https://idp.example.com/x;y", false},        // semicolon
		{"https://idp.example.com/x(y)", false},       // parentheses
		{"", false},                                   // empty
		{"/favicon.ico", false},                       // relative (no scheme/host)
	}
	for _, c := range cases {
		if got := safeLogoURL(issuer, c.logo); got != c.want {
			t.Errorf("safeLogoURL(%q) = %v, want %v", c.logo, got, c.want)
		}
	}
}

func TestPickerRendersIssuerLogo(t *testing.T) {
	key := testRSAKey(t)
	tc := loginTenant("acme-oidc", "repository_owner", "acme")
	tc.Spec.Federated.IssuerURL = "https://acme.okta.com"
	auth := testAuth(t, key, tc)
	wantLogo := "https://acme.okta.com/brand.svg"
	h := NewOIDCLoginHandler(auth,
		WithOIDCProviderFactory(factoryReturning(nil, nil)),
		WithOIDCLogoResolver(func(_ context.Context, issuer string) string {
			if issuer == tc.Spec.Federated.IssuerURL {
				return wantLogo
			}
			return ""
		}),
		WithOIDCCookieSecure(false))

	rec := httptest.NewRecorder()
	h.handleLogin(rec, httptest.NewRequest("GET", "/oauth/login", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("picker status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `background-image:url('`+wantLogo+`')`) {
		t.Fatalf("picker did not render issuer logo as background-image:\n%s", body)
	}
	if !strings.Contains(body, `/oauth/login?tenant=acme-oidc`) {
		t.Fatalf("picker missing sign-in link for tenant")
	}
	// The picker must also set the hardening headers.
	if rec.Header().Get("Content-Security-Policy") == "" {
		t.Fatalf("picker missing CSP header")
	}
}

func TestDefaultLogoResolverDiscovery(t *testing.T) {
	// A TLS test server plays the IdP: its well-known doc advertises a logo
	// hosted on the issuer's own origin.
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/openid-configuration" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"issuer":"` + srv.URL + `","logo_uri":"/brand/logo.png"}`))
	}))
	defer srv.Close()

	// The discovery client is a package var so we can point it at the test server.
	oldClient := logoHTTP
	logoHTTP = srv.Client()
	t.Cleanup(func() { logoHTTP = oldClient })

	// The test-server URL is unique per run, so the per-issuer cache is cold.
	logo := defaultLogoResolver(context.Background(), srv.URL)
	want := srv.URL + "/brand/logo.png"
	if logo != want {
		t.Fatalf("defaultLogoResolver = %q, want %q (discovery logo)", logo, want)
	}

	// When discovery is unavailable (404 on a different issuer path), we must
	// still return a safe favicon-derived URL rather than erroring.
	noLogo := defaultLogoResolver(context.Background(), srv.URL+"/tenant/x")
	if !strings.HasPrefix(noLogo, "https://") || !strings.HasSuffix(noLogo, "/favicon.ico") {
		t.Fatalf("favicon fallback = %q, want an https issuer favicon", noLogo)
	}
}

func TestDefaultLogoResolverRejectsNonHTTPSIssuer(t *testing.T) {
	// Local-dev HTTP issuers must never emit an image URL (no mixed content,
	// no tracking over plain HTTP); the picker falls back to an inline icon.
	for _, issuer := range []string{"http://idp.example.com", "not-a-url", ""} {
		if got := defaultLogoResolver(context.Background(), issuer); got != "" {
			t.Errorf("defaultLogoResolver(%q) = %q, want empty (icon fallback)", issuer, got)
		}
	}
}

func getCookie(rec *httptest.ResponseRecorder, name string) string {
	for _, c := range rec.Result().Cookies() {
		if c.Name == name {
			return c.Value
		}
	}
	return ""
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestOIDCHandlerCLIConfig(t *testing.T) {
	tc := &agentorcav1alpha1.TenantConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "acme", Namespace: "acme"},
		Spec: agentorcav1alpha1.TenantConfigSpec{
			AuthMode:          "federated",
			AllowedNamespaces: []string{"acme"},
			Federated: &agentorcav1alpha1.FederatedAuthConfig{
				IssuerURL:   "https://idp.acme.example.com",
				ClientID:    "agent-orca-cli",
				RedirectURI: "https://orca.acme.example.com/oauth/callback",
				ClientSecretRef: agentorcav1alpha1.SecretKeyRef{
					Name: "idp-secret",
					Key:  "client-secret",
				},
			},
		},
	}
	auth := testAuth(t, testRSAKey(t), tc)
	h := NewOIDCLoginHandler(auth)
	mux := http.NewServeMux()
	h.Register(mux)

	req := httptest.NewRequest(http.MethodGet, "/api/auth/cli-config", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Providers []cliOIDCProvider `json:"providers"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(body.Providers) != 1 || body.Providers[0].Tenant != "acme" || body.Providers[0].ClientID != "agent-orca-cli" {
		t.Fatalf("unexpected providers: %+v", body.Providers)
	}
	if strings.Contains(rec.Body.String(), "idp-secret") {
		t.Fatalf("cli-config must never leak secret references")
	}
}

func callbackStatus(t *testing.T, tc *agentorcav1alpha1.TenantConfig, principal *oidc.IDTokenPrincipal) (int, string) {
	t.Helper()
	h := newHandler(testAuth(t, testRSAKey(t), tc), principal)
	state, sealed := loginFlow(t, h, tc.Name)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/oauth/callback?code=x&state="+state, nil)
	req.AddCookie(&http.Cookie{Name: oidcStateCookie, Value: state})
	req.AddCookie(&http.Cookie{Name: oidcLoginCookie, Value: sealed})
	h.handleCallback(rec, req)
	return rec.Code, getCookie(rec, oidcSessionCookie)
}

// The tenant is named by the browser; the callback applies the tenant's own
// admission rules to the verified login.
func TestOIDCLogin_Callback_AppliesTheTenantsAdmissionRules(t *testing.T) {
	principal := func(userID, owner string) *oidc.IDTokenPrincipal {
		return &oidc.IDTokenPrincipal{
			Issuer: "https://idp.example.com", UserID: userID, Subject: userID,
			Claims: map[string]any{"repository_owner": owner, "email_verified": true},
		}
	}

	// matchClaim set: only a login carrying the value is admitted.
	tc := loginTenant("shared", "repository_owner", "acme")
	if code, session := callbackStatus(t, tc, principal("u1", "someone-else")); code != http.StatusForbidden || session != "" {
		t.Errorf("non-matching claim: %d, session %q; want 403 and no session", code, session)
	}
	if code, session := callbackStatus(t, tc, principal("u1", "acme")); code != http.StatusFound || session == "" {
		t.Errorf("matching claim: %d, session %q; want 302 and a session", code, session)
	}

	// No matchClaim but direct members: only a member is admitted.
	members := loginTenant("personal", "", "")
	members.Spec.Members = []agentorcav1alpha1.TenantMember{{Subject: "owner-sub", Role: "admin"}}
	if code, session := callbackStatus(t, members, principal("intruder", "acme")); code != http.StatusForbidden || session != "" {
		t.Errorf("non-member of a members-only tenant: %d, session %q; want 403 and no session", code, session)
	}
	if code, session := callbackStatus(t, members, principal("owner-sub", "acme")); code != http.StatusFound || session == "" {
		t.Errorf("member: %d, session %q; want 302 and a session", code, session)
	}

	// The callback and the bearer matcher agree.
	for _, c := range []struct {
		tc     *agentorcav1alpha1.TenantConfig
		claims map[string]any
	}{
		{tc, map[string]any{"repository_owner": "acme"}},
		{tc, map[string]any{"repository_owner": "x"}},
		{members, map[string]any{"sub": "owner-sub"}},
		{members, map[string]any{"sub": "other"}},
		{loginTenant("open", "", ""), map[string]any{"sub": "anyone"}},
	} {
		a := testAuth(t, testRSAKey(t), c.tc)
		a.tenantCache = map[string]*agentorcav1alpha1.TenantConfig{"federated:" + c.tc.Name: c.tc}
		want := a.findFederatedTenant("https://idp.example.com", c.claims) != nil
		if got := federatedTenantAdmits(c.tc, c.claims); got != want {
			t.Errorf("tenant %s claims %v: callback admits=%v, bearer matcher=%v", c.tc.Name, c.claims, got, want)
		}
	}
}
