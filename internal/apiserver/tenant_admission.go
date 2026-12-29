package apiserver

import (
	"context"
	"errors"
	"net/http"
	"strings"

	agentorcav1alpha1 "github.com/heddles/agent-orca/api/v1alpha1"
	"github.com/heddles/agent-orca/internal/tenancy"
)

// Who belongs to a federated tenant is decided here, for bearer tokens, the
// browser login and the tenant switcher alike:
//
//   - the tenant's matchClaim value,
//   - a direct member (spec.members),
//   - a group listed in spec.roles (spec.roles.defaultRole alone admits nobody), or
//   - issuer-only trust: no matchClaim and no members.
//
// Groups and member identities mean something only to the identity provider that
// issued them, so none of this crosses from one issuer to another.

// requestedTenantHeader names the tenant a bearer token is to act in, for a
// caller who belongs to more than one.
const requestedTenantHeader = "X-Orca-Tenant"

type requestedTenantKeyType struct{}

var requestedTenantKey requestedTenantKeyType

func requestedTenant(ctx context.Context) string {
	name, _ := ctx.Value(requestedTenantKey).(string)
	return name
}

var errNotRequestedTenant = errors.New("token does not belong to the requested tenant")

// ValidateRequestToken validates a bearer token for r, honouring the tenant the
// request names. A token that cannot act in that tenant is refused rather than
// used in another one.
func (a *ExternalAuth) ValidateRequestToken(r *http.Request, token string) (*TenantIdentity, error) {
	want := strings.TrimSpace(r.Header.Get(requestedTenantHeader))
	identity, err := a.ValidateToken(context.WithValue(r.Context(), requestedTenantKey, want), token)
	if err != nil {
		return nil, err
	}
	if want != "" && identity.TenantName != want {
		return nil, errNotRequestedTenant
	}
	return identity, nil
}

// requestedTenantAllows reports whether identity is in the tenant r names, if it
// names one.
func requestedTenantAllows(r *http.Request, identity *TenantIdentity) bool {
	want := strings.TrimSpace(r.Header.Get(requestedTenantHeader))
	return want == "" || identity.TenantName == want
}

// fedGroupsMatch reports whether the claims name a user in a group that one of
// the tenant's roles lists.
func fedGroupsMatch(tc *agentorcav1alpha1.TenantConfig, claims map[string]any) bool {
	if tc.Spec.Federated == nil {
		return false
	}
	userClaim, groupsClaim := tc.Spec.Federated.ClaimMappings.UserID, tc.Spec.Federated.ClaimMappings.Groups
	if userClaim == "" {
		userClaim = claimSub
	}
	if groupsClaim == "" {
		groupsClaim = "groups"
	}
	// A token with no user claim is a machine caller: it has no memberships.
	if user, _ := claims[userClaim].(string); user == "" {
		return false
	}
	return tenancy.GroupListed(tc.Spec.Roles, claimStringSlice(claims[groupsClaim]))
}

// identityIssuer is the OIDC issuer that vouched for caller. Sessions minted
// before the issuer was recorded fall back to their tenant's issuer.
func identityIssuer(caller *TenantIdentity, tenants []agentorcav1alpha1.TenantConfig) string {
	if caller.Issuer != "" {
		return caller.Issuer
	}
	for i := range tenants {
		if tenants[i].Name == caller.TenantName {
			return tenantIssuer(&tenants[i])
		}
	}
	return ""
}

func tenantIssuer(tc *agentorcav1alpha1.TenantConfig) string {
	if tc == nil || tc.Spec.Federated == nil {
		return ""
	}
	return tc.Spec.Federated.IssuerURL
}
