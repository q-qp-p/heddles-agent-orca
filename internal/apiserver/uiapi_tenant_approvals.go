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
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"

	"sigs.k8s.io/controller-runtime/pkg/client"

	agentorcav1alpha1 "github.com/heddles/agent-orca/api/v1alpha1"
	"github.com/heddles/agent-orca/internal/postgresql"
	"github.com/heddles/agent-orca/internal/tenancy"
)

// gitOpsManagedAnnotation marks a TenantConfig whose spec is owned by Git.
const gitOpsManagedAnnotation = "agentorca.io/managed-by"

// tenantConfigIsGitOpsManaged reports whether tc is reconciled from Git (an
// Argo CD tracked object, or one marked agentorca.io/managed-by: gitops). The
// UI does not write the spec of such a tenant: a change made there would be
// reverted, and Git is the record of it.
func tenantConfigIsGitOpsManaged(tc *agentorcav1alpha1.TenantConfig) bool {
	if tc.Annotations["argocd.argoproj.io/tracking-id"] != "" || tc.Labels["argocd.argoproj.io/instance"] != "" {
		return true
	}
	return tc.Annotations[gitOpsManagedAnnotation] == "gitops"
}

// handleTenantApprovals serves GET and PUT /api/tenant/approvals: the active
// tenant's spec.approvals.requireUI. Changing it takes a tenant admin in a
// signed-in browser session; no bearer token may, so a token that is refused
// the right to decide approvals cannot lift the refusal. Tenants managed from
// Git change it in Git.
func (s *UIServer) handleTenantApprovals(w http.ResponseWriter, r *http.Request) {
	if !requireRole(w, r, tenancy.RoleAdmin) {
		return
	}
	tenant, ok := TenantFromContext(r.Context())
	if !ok || tenant == nil || tenant.TenantName == "" {
		http.Error(w, "an active tenant is required", http.StatusForbidden)
		return
	}
	if s.crdClient == nil {
		jsonError(w, "cluster client unavailable", http.StatusServiceUnavailable)
		return
	}
	tc := s.externalAuth.tenantConfigByID(tenant.TenantID)
	if tc == nil {
		var err error
		if tc, err = s.findTenantConfigByName(r.Context(), tenant.TenantName); err != nil {
			jsonError(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}
	if tc == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	current := tc.Spec.Approvals != nil && tc.Spec.Approvals.RequireUI
	switch r.Method {
	case http.MethodGet:
		jsonResponse(w, map[string]any{"requireUI": current, "gitOpsManaged": tenantConfigIsGitOpsManaged(tc)})
	case http.MethodPut:
		if tenant.Via != identityViaSession {
			http.Error(w, `{"error":"this setting can only be changed from a signed-in browser session"}`, http.StatusForbidden)
			return
		}
		if tenantConfigIsGitOpsManaged(tc) {
			http.Error(w, `{"error":"this tenant is managed from Git; change spec.approvals.requireUI there"}`, http.StatusConflict)
			return
		}
		var body struct {
			RequireUI *bool `json:"requireUI"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&body); err != nil || body.RequireUI == nil {
			jsonError(w, "body must be {\"requireUI\": true|false}", http.StatusBadRequest)
			return
		}
		updated := tc.DeepCopy()
		updated.Spec.Approvals = &agentorcav1alpha1.TenantApprovals{RequireUI: *body.RequireUI}
		if err := s.crdClient.Patch(r.Context(), updated, client.MergeFrom(tc)); err != nil {
			slog.Error("updating tenant approvals setting", "tenant", tc.Name, "err", err)
			jsonError(w, "updating the tenant failed", http.StatusInternalServerError)
			return
		}
		s.recordAudit(w, r, auditEventFor(postgresql.AuditUpdate, "TenantConfig", tc.Namespace, tc.Name, "",
			fmt.Sprintf("set approvals.requireUI=%t (was %t)", *body.RequireUI, current)))
		jsonResponse(w, map[string]any{"requireUI": *body.RequireUI, "gitOpsManaged": false})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}
