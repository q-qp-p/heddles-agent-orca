package apiserver

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	agentorcav1alpha1 "github.com/heddles/agent-orca/api/v1alpha1"
)

func TestFindFederatedTenantByGroup(t *testing.T) {
	const issuer = "https://idp.example.com"
	tenant := func(name, claimValue string, roles *agentorcav1alpha1.TenantRoles) *agentorcav1alpha1.TenantConfig {
		return &agentorcav1alpha1.TenantConfig{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec: agentorcav1alpha1.TenantConfigSpec{
				Federated: &agentorcav1alpha1.FederatedAuthConfig{IssuerURL: issuer, MatchClaim: "org", MatchValue: claimValue},
				Roles:     roles,
			},
		}
	}
	a := &ExternalAuth{tenantCache: map[string]*agentorcav1alpha1.TenantConfig{
		"federated:a": tenant("a", "a", &agentorcav1alpha1.TenantRoles{Runner: []string{"a-users"}}),
		"federated:b": tenant("b", "b", &agentorcav1alpha1.TenantRoles{Runner: []string{"b-users"}, DefaultRole: "viewer"}),
	}}
	both := map[string]any{"sub": "u", "org": "a", "groups": []any{"a-users", "b-users"}}

	for _, tc := range []struct {
		name   string
		claims map[string]any
		want   string // requested tenant
		got    string
	}{
		{name: "claim value first", claims: both, got: "a"},
		{name: "another tenant by group", claims: both, want: "b", got: "b"},
		{name: "group alone", claims: map[string]any{"sub": "u", "groups": []any{"b-users"}}, got: "b"},
		{name: "defaultRole admits nobody", claims: map[string]any{"sub": "u", "groups": []any{"x"}}, want: "b"},
		{name: "machine token has no memberships", claims: map[string]any{"groups": []any{"b-users"}}},
		{name: "requested tenant not held", claims: map[string]any{"sub": "u", "groups": []any{"a-users"}}, want: "b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ""
			if m := a.findFederatedTenantNamed(issuer, tc.claims, tc.want); m != nil {
				got = m.Name
			}
			if got != tc.got {
				t.Errorf("tenant = %q, want %q", got, tc.got)
			}
		})
	}
}
