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
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	agentorcav1alpha1 "github.com/heddles/agent-orca/api/v1alpha1"
	"github.com/heddles/agent-orca/internal/tenancy"
)

func newTestInviteServer(t *testing.T, objs ...runtime.Object) (*UIServer, *k8sfake.Clientset) {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := agentorcav1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("add to scheme: %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("add core to scheme: %v", err)
	}
	crdClient := fake.NewClientBuilder().WithScheme(scheme).WithRuntimeObjects(objs...).Build()
	k8s := k8sfake.NewClientset()
	s := NewUIServer(k8s, crdClient, false, nil, false, nil, nil, nil)
	return s, k8s
}

func TestInviteJoinExistingTenantLifecycle(t *testing.T) {
	tc := &agentorcav1alpha1.TenantConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "team-alpha", Namespace: "team-alpha"},
		Spec: agentorcav1alpha1.TenantConfigSpec{
			AuthMode:          "federated",
			AllowedNamespaces: []string{"team-alpha"},
			Federated: &agentorcav1alpha1.FederatedAuthConfig{
				IssuerURL: "https://idp.example.com",
				ClientID:  "agent-orca",
			},
		},
	}
	s, k8s := newTestInviteServer(t, tc)
	handler := s.Handler()

	adminID := &TenantIdentity{TenantName: "team-alpha", Namespace: "team-alpha", UserID: "admin@example.com", Roles: tenancy.RoleAdmin.Expand()}
	viewerID := &TenantIdentity{TenantName: "team-alpha", Namespace: "team-alpha", UserID: "viewer@example.com", Roles: tenancy.RoleViewer.Expand()}
	newUserID := &TenantIdentity{UserID: "friend@example.com"}

	// Non-admin cannot create invite.
	req := httptest.NewRequest(http.MethodPost, "/api/tenants/invites", bytes.NewBufferString(`{"tenant":"team-alpha","role":"builder"}`))
	req = req.WithContext(context.WithValue(req.Context(), tenantIdentityKey, viewerID))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin create, got %d: %s", rec.Code, rec.Body.String())
	}

	// Admin creates invite.
	req = httptest.NewRequest(http.MethodPost, "/api/tenants/invites", bytes.NewBufferString(`{"tenant":"team-alpha","role":"builder","expiresIn":"2h","maxUses":1}`))
	req = req.WithContext(context.WithValue(req.Context(), tenantIdentityKey, adminID))
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 for admin create, got %d: %s", rec.Code, rec.Body.String())
	}
	var created struct {
		Invite inviteSummary `json:"invite"`
		Token  string        `json:"token"`
		URL    string        `json:"url"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	if created.Token == "" || created.Invite.ID == "" || created.URL != "/invite/"+created.Token {
		t.Fatalf("unexpected create payload: %+v", created)
	}

	// Verify Secret does NOT store plaintext token.
	sec, err := k8s.CoreV1().Secrets(defaultOperatorNS).Get(context.Background(), invitesSecretName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("expected invites secret: %v", err)
	}
	if strings.Contains(string(sec.Data[created.Invite.ID]), created.Token) {
		t.Fatalf("plaintext invite token must never be stored in Secret")
	}

	// Admin list returns metadata without tokenHash.
	req = httptest.NewRequest(http.MethodGet, "/api/tenants/invites", nil)
	req = req.WithContext(context.WithValue(req.Context(), tenantIdentityKey, adminID))
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on list, got %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "tokenHash") || strings.Contains(rec.Body.String(), created.Token) {
		t.Fatalf("list response leaked token or hash: %s", rec.Body.String())
	}

	// Preview invite works even before sign-in.
	req = httptest.NewRequest(http.MethodGet, "/api/invites/"+created.Token, nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on preview, got %d: %s", rec.Code, rec.Body.String())
	}
	var preview map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &preview); err != nil {
		t.Fatalf("decode preview: %v", err)
	}
	if preview["valid"] != true || preview["tenant"] != "team-alpha" || preview["authenticated"] != false {
		t.Fatalf("unexpected preview: %+v", preview)
	}

	// Unauthenticated accept fails with 401.
	req = httptest.NewRequest(http.MethodPost, "/api/invites/"+created.Token+"/accept", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on unauthenticated accept, got %d", rec.Code)
	}

	// Authenticated user with no tenant role yet accepts invite.
	req = httptest.NewRequest(http.MethodPost, "/api/invites/"+created.Token+"/accept", nil)
	req = req.WithContext(context.WithValue(req.Context(), tenantIdentityKey, newUserID))
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on accept, got %d: %s", rec.Code, rec.Body.String())
	}

	// Verify TenantConfig now has friend@example.com as builder.
	updatedTC, err := s.findTenantConfigByName(context.Background(), "team-alpha")
	if err != nil || updatedTC == nil {
		t.Fatalf("refetch TenantConfig: %v", err)
	}
	role, ok := tenancy.MemberRoleFor(updatedTC.Spec.Members, "FRIEND@example.com")
	if !ok || role != tenancy.RoleBuilder {
		t.Fatalf("expected builder role for invited member, got %v (%v)", role, ok)
	}

	// Second accept fails with 410 Gone (maxUses=1 exhausted).
	req = httptest.NewRequest(http.MethodPost, "/api/invites/"+created.Token+"/accept", nil)
	req = req.WithContext(context.WithValue(req.Context(), tenantIdentityKey, newUserID))
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusGone {
		t.Fatalf("expected 410 on second accept, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestInviteProvisionPersonalTenantAndRevoke(t *testing.T) {
	s, k8s := newTestInviteServer(t)
	handler := s.Handler()
	newUserID := &TenantIdentity{UserID: "alice.dev@example.com"}

	// Invites that create a workspace can no longer be minted through the
	// API; seed one directly to keep covering the accept path.
	created := struct {
		Invite inviteSummary `json:"invite"`
		Token  string        `json:"token"`
	}{Token: "tok-personal-1"}
	created.Invite.ID = "inv_personal1"
	seedInvite(t, s, storedInvite{ID: created.Invite.ID, TokenHash: hashInviteToken(created.Token), NewTenant: true, BudgetPerDayUSD: "5.00", Role: "admin", MaxUses: 1, ExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})

	// Accept provisions Namespace + ResourceQuota + TenantConfig.
	req := httptest.NewRequest(http.MethodPost, "/api/invites/"+created.Token+"/accept", nil)
	req = req.WithContext(context.WithValue(req.Context(), tenantIdentityKey, newUserID))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on personal accept, got %d: %s", rec.Code, rec.Body.String())
	}
	nsName := slugForUser("alice.dev@example.com")
	if !strings.HasPrefix(nsName, "user-alice-dev-") || len(nsName) != len("user-alice-dev-")+6 {
		t.Fatalf("expected hashed user slug, got %q", nsName)
	}
	if slugForUser("alice.dev@example.com") == slugForUser("alice.dev@other.org") {
		t.Fatalf("different domains with same local-part must not collide")
	}
	if _, err := k8s.CoreV1().Namespaces().Get(context.Background(), nsName, metav1.GetOptions{}); err != nil {
		t.Fatalf("expected namespace %s to be created: %v", nsName, err)
	}
	if _, err := k8s.CoreV1().ResourceQuotas(nsName).Get(context.Background(), "agent-orca-workspace-quota", metav1.GetOptions{}); err != nil {
		t.Fatalf("expected ResourceQuota in %s: %v", nsName, err)
	}
	if _, err := k8s.CoreV1().LimitRanges(nsName).Get(context.Background(), "agent-orca-workspace-limits", metav1.GetOptions{}); err != nil {
		t.Fatalf("expected LimitRange in %s: %v", nsName, err)
	}
	tc, err := s.findTenantConfigByName(context.Background(), nsName)
	if err != nil || tc == nil {
		t.Fatalf("expected TenantConfig %s: %v", nsName, err)
	}
	if tc.Spec.BudgetPerDayUSD != "5.00" || len(tc.Spec.Members) != 1 || tc.Spec.Members[0].Role != "admin" {
		t.Fatalf("unexpected provisioned TenantConfig: %+v", tc.Spec)
	}

}

func seedInvite(t *testing.T, s *UIServer, inv storedInvite) {
	t.Helper()
	sec, invites, err := s.loadInvitesSecret(context.Background())
	if err != nil {
		t.Fatalf("load invites: %v", err)
	}
	invites[inv.ID] = inv
	if err := s.saveInvitesSecret(context.Background(), sec, invites); err != nil {
		t.Fatalf("save invites: %v", err)
	}
}

func inviteTenantConfig(name string) *agentorcav1alpha1.TenantConfig {
	return &agentorcav1alpha1.TenantConfig{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: name},
		Spec: agentorcav1alpha1.TenantConfigSpec{
			AuthMode:          "federated",
			AllowedNamespaces: []string{name},
			Federated:         &agentorcav1alpha1.FederatedAuthConfig{IssuerURL: "https://idp.example.com", ClientID: "agent-orca"},
		},
	}
}

func inviteReq(t *testing.T, h http.Handler, method, path, body string, id *TenantIdentity) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	req = req.WithContext(context.WithValue(req.Context(), tenantIdentityKey, id))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestInviteAPIIsScopedToActiveTenant(t *testing.T) {
	s, _ := newTestInviteServer(t, inviteTenantConfig("team-a"), inviteTenantConfig("team-b"))
	h := s.Handler()
	adminA := &TenantIdentity{TenantName: "team-a", Namespace: "team-a", UserID: "a@example.com", Roles: tenancy.RoleAdmin.Expand()}
	adminB := &TenantIdentity{TenantName: "team-b", Namespace: "team-b", UserID: "b@example.com", Roles: tenancy.RoleAdmin.Expand()}
	exp := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	seedInvite(t, s, storedInvite{ID: "inv_b", TokenHash: "h1", Tenant: "team-b", TenantNamespace: "team-b", Role: "admin", MaxUses: 1, ExpiresAt: exp})
	seedInvite(t, s, storedInvite{ID: "inv_new", TokenHash: "h2", NewTenant: true, Role: "admin", MaxUses: 1, ExpiresAt: exp})

	// POST: another tenant, a new tenant, and an empty active tenant are refused.
	for name, tc := range map[string]struct {
		body string
		id   *TenantIdentity
	}{
		"other tenant":               {`{"tenant":"team-b","role":"admin"}`, adminA},
		"new tenant":                 {`{"newTenant":true}`, adminA},
		"new tenant with tenant set": {`{"newTenant":true,"tenant":"team-a"}`, adminA},
		"no active tenant":           {`{"tenant":"team-a"}`, &TenantIdentity{UserID: "x@example.com", Roles: tenancy.RoleAdmin.Expand()}},
	} {
		if rec := inviteReq(t, h, http.MethodPost, "/api/tenants/invites", tc.body, tc.id); rec.Code != http.StatusForbidden {
			t.Errorf("POST %s: expected 403, got %d: %s", name, rec.Code, rec.Body.String())
		}
	}
	_, invites, _ := s.loadInvitesSecret(context.Background())
	if len(invites) != 2 {
		t.Fatalf("refused POSTs must not store invites, have %d", len(invites))
	}

	// POST for the active tenant still works, with or without naming it.
	for _, body := range []string{`{"role":"builder"}`, `{"tenant":"team-a","role":"builder"}`} {
		if rec := inviteReq(t, h, http.MethodPost, "/api/tenants/invites", body, adminA); rec.Code != http.StatusCreated {
			t.Errorf("POST %s: expected 201, got %d: %s", body, rec.Code, rec.Body.String())
		}
	}

	// GET: only the caller's own tenant's invites, never other tenants' or workspace invites.
	rec := inviteReq(t, h, http.MethodGet, "/api/tenants/invites", "", adminA)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET: %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), `"inv_b"`) || strings.Contains(rec.Body.String(), `"inv_new"`) {
		t.Fatalf("GET leaked invites of other tenants: %s", rec.Body.String())
	}
	var list struct {
		Invites []inviteSummary `json:"invites"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if len(list.Invites) != 2 {
		t.Fatalf("expected the 2 invites of team-a, got %d", len(list.Invites))
	}
	if rec := inviteReq(t, h, http.MethodGet, "/api/tenants/invites", "", &TenantIdentity{UserID: "x@example.com", Roles: tenancy.RoleAdmin.Expand()}); strings.Contains(rec.Body.String(), "inv_") {
		t.Fatalf("GET without an active tenant must list nothing: %s", rec.Body.String())
	}

	// DELETE: other tenant's and workspace invites are not revocable by team-a.
	for _, id := range []string{"inv_b", "inv_new", "inv_missing"} {
		if rec := inviteReq(t, h, http.MethodDelete, "/api/tenants/invites/"+id, "", adminA); rec.Code != http.StatusNotFound {
			t.Errorf("DELETE %s: expected 404, got %d", id, rec.Code)
		}
	}
	_, invites, _ = s.loadInvitesSecret(context.Background())
	if invites["inv_b"].Revoked || invites["inv_new"].Revoked {
		t.Fatal("refused DELETE must not revoke")
	}
	// The owning tenant can revoke its own invite.
	if rec := inviteReq(t, h, http.MethodDelete, "/api/tenants/invites/inv_b", "", adminB); rec.Code != http.StatusOK {
		t.Fatalf("own-tenant DELETE: expected 200, got %d", rec.Code)
	}
}

func TestTenantListAndSwitch(t *testing.T) {
	tc1 := &agentorcav1alpha1.TenantConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "homelab", Namespace: "agent-orca-system"},
		Spec: agentorcav1alpha1.TenantConfigSpec{
			AuthMode:          "federated",
			AllowedNamespaces: []string{"agent-orca-system"},
			Federated:         &agentorcav1alpha1.FederatedAuthConfig{IssuerURL: "https://idp.example.com"},
			Roles:             &agentorcav1alpha1.TenantRoles{Admin: []string{"admins"}},
		},
	}
	tc2 := &agentorcav1alpha1.TenantConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "user-alice-123456", Namespace: "user-alice-123456"},
		Spec: agentorcav1alpha1.TenantConfigSpec{
			AuthMode:          "federated",
			AllowedNamespaces: []string{"user-alice-123456"},
			Federated:         &agentorcav1alpha1.FederatedAuthConfig{IssuerURL: "https://idp.example.com"},
			Members:           []agentorcav1alpha1.TenantMember{{Subject: "alice@example.com", Role: "admin"}},
		},
	}
	tcOther := &agentorcav1alpha1.TenantConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "secret-tenant", Namespace: "secret-tenant"},
		Spec: agentorcav1alpha1.TenantConfigSpec{
			AuthMode:          "federated",
			AllowedNamespaces: []string{"secret-tenant"},
			Federated:         &agentorcav1alpha1.FederatedAuthConfig{IssuerURL: "https://idp.example.com"},
			Members:           []agentorcav1alpha1.TenantMember{{Subject: "bob@example.com", Role: "admin"}},
		},
	}
	// Neither another issuer's group of the same name nor a defaultRole lets a
	// caller in from outside.
	otherIssuer := &agentorcav1alpha1.TenantConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "elsewhere", Namespace: "elsewhere"},
		Spec: agentorcav1alpha1.TenantConfigSpec{
			AuthMode:          "federated",
			AllowedNamespaces: []string{"elsewhere"},
			Federated:         &agentorcav1alpha1.FederatedAuthConfig{IssuerURL: "https://other.example.com"},
			Roles:             &agentorcav1alpha1.TenantRoles{Admin: []string{"admins"}},
		},
	}
	defaultOnly := &agentorcav1alpha1.TenantConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "defaulted", Namespace: "defaulted"},
		Spec: agentorcav1alpha1.TenantConfigSpec{
			AuthMode:          "federated",
			AllowedNamespaces: []string{"defaulted"},
			Federated:         &agentorcav1alpha1.FederatedAuthConfig{IssuerURL: "https://idp.example.com"},
			Roles:             &agentorcav1alpha1.TenantRoles{Admin: []string{"their-admins"}, DefaultRole: "viewer"},
		},
	}
	s, _ := newTestInviteServer(t, tc1, tc2, tcOther, otherIssuer, defaultOnly)
	handler := s.Handler()
	caller := &TenantIdentity{
		TenantName: "homelab",
		Namespace:  "agent-orca-system",
		UserID:     "alice@example.com",
		Groups:     []string{"admins"},
		Roles:      tenancy.RoleAdmin.Expand(),
	}

	req := httptest.NewRequest(http.MethodGet, "/api/tenants/mine", nil)
	req = req.WithContext(context.WithValue(req.Context(), tenantIdentityKey, caller))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/tenants/mine, got %d: %s", rec.Code, rec.Body.String())
	}
	var mine struct {
		Current string             `json:"current"`
		Tenants []accessibleTenant `json:"tenants"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &mine); err != nil {
		t.Fatalf("decode mine: %v", err)
	}
	if mine.Current != "homelab" || len(mine.Tenants) != 2 {
		t.Fatalf("expected 2 accessible tenants, got %+v", mine)
	}

	// Switching to allowed tenant succeeds.
	req = httptest.NewRequest(http.MethodPost, "/api/tenants/switch", bytes.NewBufferString(`{"tenant":"user-alice-123456"}`))
	req = req.WithContext(context.WithValue(req.Context(), tenantIdentityKey, caller))
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 switching to personal tenant, got %d: %s", rec.Code, rec.Body.String())
	}

	// Switching to unauthorized tenant returns 403.
	req = httptest.NewRequest(http.MethodPost, "/api/tenants/switch", bytes.NewBufferString(`{"tenant":"secret-tenant"}`))
	req = req.WithContext(context.WithValue(req.Context(), tenantIdentityKey, caller))
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 switching to unauthorized tenant, got %d", rec.Code)
	}
}

// A provisioned personal workspace admits its owner only and has an explicit
// empty roles block, a pinned tenant ID and an admin owner, whatever role the
// invite named.
func TestProvisionedPersonalTenantIsClosed(t *testing.T) {
	shared := loginTenant("shared", "repository_owner", "acme")
	s, _ := newTestInviteServer(t)
	s.externalAuth = testAuth(t, testRSAKey(t), shared)

	tc, err := s.provisionPersonalTenant(context.Background(), "alice-sub", storedInvite{NewTenant: true, Role: "viewer"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if tc.Spec.Roles == nil || tc.Spec.Roles.Admin != nil || tc.Spec.Roles.DefaultRole != "" {
		t.Errorf("roles = %+v, want an explicit empty block", tc.Spec.Roles)
	}
	if !tenancy.ValidID(tc.Spec.TenantID) {
		t.Errorf("tenantID = %q, want a pinned valid ID", tc.Spec.TenantID)
	}
	if len(tc.Spec.Members) != 1 || tc.Spec.Members[0].Role != "admin" || tc.Spec.Members[0].Subject != "alice-sub" {
		t.Errorf("members = %+v", tc.Spec.Members)
	}
	fed := tc.Spec.Federated
	if fed == nil || fed.MatchClaim != "sub" || fed.MatchValue != "alice-sub" {
		t.Errorf("federated = %+v, want matchClaim sub = owner", fed)
	}
	if !isPersonalTenantConfig(tc) {
		t.Error("provisioned workspace not recognised as personal")
	}
	// Another user of the same IdP is not admitted, even if the owner is removed.
	tc.Spec.Members = nil
	if federatedTenantAdmits(tc, map[string]any{"sub": "bob-sub"}) {
		t.Error("another user was admitted to a personal workspace")
	}
	if !federatedTenantAdmits(tc, map[string]any{"sub": "alice-sub"}) {
		t.Error("the owner was not admitted")
	}
	// Only the owner's workspace exists; it is not offered by the login picker.
	s.externalAuth.tenantByName[tc.Name] = tc
	for _, l := range s.externalAuth.FederatedLoginTenants() {
		if l.Name == tc.Name {
			t.Error("personal workspace listed as a login tenant")
		}
	}
}
