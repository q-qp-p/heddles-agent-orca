package apiserver

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/heddles/agent-orca/internal/tenancy"
)

func TestTenantApprovalSettingIsChangedOnlyByAnAdminSession(t *testing.T) {
	put := func(s *UIServer, role tenancy.Role, via, body string) int {
		req := httptest.NewRequest(http.MethodPut, "/api/tenant/approvals", bytes.NewBufferString(body))
		req = req.WithContext(context.WithValue(req.Context(), tenantIdentityKey, &TenantIdentity{TenantName: "team-a", Namespace: "team-a", UserID: "a@example.com", Roles: role.Expand(), Via: via}))
		rec := httptest.NewRecorder()
		s.handleTenantApprovals(rec, req)
		return rec.Code
	}
	enabled := func(s *UIServer) bool {
		tc, _ := s.findTenantConfigByName(context.Background(), "team-a")
		return tc.Spec.Approvals != nil && tc.Spec.Approvals.RequireUI
	}

	s, _ := newTestInviteServer(t, inviteTenantConfig("team-a"))
	for name, c := range map[string]struct {
		role tenancy.Role
		via  string
		want int
	}{
		"bearer admin":     {tenancy.RoleAdmin, identityViaBearer, http.StatusForbidden},
		"unrecorded admin": {tenancy.RoleAdmin, "", http.StatusForbidden},
		"builder session":  {tenancy.RoleBuilder, identityViaSession, http.StatusForbidden},
		"missing field":    {tenancy.RoleAdmin, identityViaSession, http.StatusBadRequest},
	} {
		body := `{"requireUI":true}`
		if name == "missing field" {
			body = `{}`
		}
		if code := put(s, c.role, c.via, body); code != c.want {
			t.Errorf("%s: %d, want %d", name, code, c.want)
		}
		if enabled(s) {
			t.Fatalf("%s changed the setting", name)
		}
	}
	if code := put(s, tenancy.RoleAdmin, identityViaSession, `{"requireUI":true}`); code != http.StatusOK || !enabled(s) {
		t.Fatalf("admin session: %d, enabled=%v", code, enabled(s))
	}
	// The same session turns it off again; a bearer cannot.
	if code := put(s, tenancy.RoleAdmin, identityViaBearer, `{"requireUI":false}`); code != http.StatusForbidden || !enabled(s) {
		t.Fatalf("bearer turning it off: %d, enabled=%v", code, enabled(s))
	}
	if code := put(s, tenancy.RoleAdmin, identityViaSession, `{"requireUI":false}`); code != http.StatusOK || enabled(s) {
		t.Fatalf("admin session turning it off: %d, enabled=%v", code, enabled(s))
	}
}

func TestTenantApprovalSettingOfAGitOpsTenantIsChangedInGit(t *testing.T) {
	tc := inviteTenantConfig("team-a")
	tc.Annotations = map[string]string{"argocd.argoproj.io/tracking-id": "app:agentorca.io/TenantConfig:team-a/team-a"}
	s, _ := newTestInviteServer(t, tc)
	req := httptest.NewRequest(http.MethodPut, "/api/tenant/approvals", bytes.NewBufferString(`{"requireUI":true}`))
	req = req.WithContext(context.WithValue(req.Context(), tenantIdentityKey, &TenantIdentity{TenantName: "team-a", UserID: "a@example.com", Roles: tenancy.RoleAdmin.Expand(), Via: identityViaSession}))
	rec := httptest.NewRecorder()
	s.handleTenantApprovals(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("GitOps tenant: %d, want 409", rec.Code)
	}
	got, _ := s.findTenantConfigByName(context.Background(), "team-a")
	if got.Spec.Approvals != nil {
		t.Fatal("a GitOps tenant was changed from the UI")
	}
}
