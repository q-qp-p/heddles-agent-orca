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

package tenancy

import (
	"slices"

	agentorcav1alpha1 "github.com/heddles/agent-orca/api/v1alpha1"
)

// Role is what a caller may do inside a tenant. Roles are cumulative: each
// includes every role below it.
type Role string

// The roles, lowest to highest.
const (
	RoleViewer  Role = "viewer"
	RoleRunner  Role = "runner"
	RoleBuilder Role = "builder"
	RoleAdmin   Role = "admin"
)

// roleOrder is the roles lowest first.
var roleOrder = []Role{RoleViewer, RoleRunner, RoleBuilder, RoleAdmin}

// DefaultRole is the role of a signed-in user when a tenant sets no roles: the
// behaviour from before roles existed, where anyone in the tenant could run
// agents but not change resources.
const DefaultRole = RoleRunner

// ParseRole returns the role named s, or false.
func ParseRole(s string) (Role, bool) {
	r := Role(s)
	return r, slices.Contains(roleOrder, r)
}

// rank is the position of r in the order; -1 for an unknown role.
func (r Role) rank() int { return slices.Index(roleOrder, r) }

// Includes reports whether holding r grants the permissions of want.
func (r Role) Includes(want Role) bool {
	return r.rank() >= 0 && want.rank() >= 0 && r.rank() >= want.rank()
}

// Expand returns the role and every role below it, lowest first. An unknown
// role expands to nothing.
func (r Role) Expand() []string {
	i := r.rank()
	if i < 0 {
		return nil
	}
	out := make([]string, 0, i+1)
	for _, lower := range roleOrder[:i+1] {
		out = append(out, string(lower))
	}
	return out
}

// RolesFor resolves the roles of a signed-in user from their groups against a
// tenant's spec.roles. The result is cumulative and lowest first; empty means
// no access.
//
//   - roles unset: DefaultRole.
//   - a group in several role lists: the highest of them.
//   - no group listed: spec.roles.defaultRole, or no access when that is unset.
func RolesFor(spec *agentorcav1alpha1.TenantRoles, groups []string) []string {
	if spec == nil {
		return DefaultRole.Expand()
	}
	in := func(list []string) bool {
		return slices.ContainsFunc(groups, func(g string) bool { return slices.Contains(list, g) })
	}
	switch {
	case in(spec.Admin):
		return RoleAdmin.Expand()
	case in(spec.Builder):
		return RoleBuilder.Expand()
	case in(spec.Runner):
		return RoleRunner.Expand()
	case in(spec.Viewer):
		return RoleViewer.Expand()
	}
	if r, ok := ParseRole(spec.DefaultRole); ok {
		return r.Expand()
	}
	return nil
}

// MemberRoleFor returns the highest explicit role granted to any of the
// supplied subject identifiers (e.g. userID, email, sub) in members.
// Matches are case-insensitive and ignore empty inputs.
func MemberRoleFor(members []agentorcav1alpha1.TenantMember, subjects ...string) (Role, bool) {
	var best Role
	found := false
	for _, m := range members {
		r, ok := ParseRole(m.Role)
		if !ok || m.Subject == "" {
			continue
		}
		for _, sub := range subjects {
			if sub == "" {
				continue
			}
			if equalFoldTrim(m.Subject, sub) {
				if !found || r.rank() > best.rank() {
					best = r
					found = true
				}
				break
			}
		}
	}
	return best, found
}

// MergeRoles returns whichever expanded role slice grants the higher role.
func MergeRoles(a, b []string) []string {
	if len(b) > len(a) {
		return b
	}
	return a
}

func equalFoldTrim(a, b string) bool {
	// Fast path without importing strings in this helper if trimmed already;
	// ASCII case-insensitive comparison covers email/sub matching safely.
	if len(a) != len(b) {
		return false
	}
	for i := range len(a) {
		ca, cb := a[i], b[i]
		if ca >= 'A' && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if cb >= 'A' && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}

// MachineRoles is the roles of a caller with no user behind it (a service
// account token or an issued client-credentials token): the operator-wide
// machine default. An unknown value falls back to DefaultRole.
func MachineRoles(machineDefault string) []string {
	if r, ok := ParseRole(machineDefault); ok {
		return r.Expand()
	}
	return DefaultRole.Expand()
}

// AgentAllowed reports whether a tenant's spec.allowedAgents lets it run the
// named agent. With no agents listed (the field omitted or empty), every agent
// in the tenant's namespaces is allowed. With agents listed, only those are.
// Every check of a tenant's allow list goes through here.
func AgentAllowed(allowed []string, name string) bool {
	if len(allowed) == 0 {
		return true
	}
	return slices.Contains(allowed, name)
}

// GroupListed reports whether any of the groups is named by one of the tenant's
// roles. It is the test for belonging to the tenant: defaultRole says what a
// caller already inside the tenant gets, so it does not count.
func GroupListed(spec *agentorcav1alpha1.TenantRoles, groups []string) bool {
	if spec == nil {
		return false
	}
	listed := *spec
	listed.DefaultRole = ""
	return len(RolesFor(&listed, groups)) > 0
}
