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
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentorcav1alpha1 "github.com/heddles/agent-orca/api/v1alpha1"
	"github.com/heddles/agent-orca/internal/postgresql"
	"github.com/heddles/agent-orca/internal/tenancy"
)

const (
	// labelManagedSecret marks Secrets created through the self-service UI API.
	// Unmanaged Secrets (system, TLS, GitOps) are never listed, updated, or deleted.
	labelManagedSecret = "agentorca.io/managed-secret"
	maxSecretBodyBytes = 1 << 20 // 1 MiB
	maxSecretKeys      = 50
)

type secretSummary struct {
	Name         string   `json:"name"`
	Namespace    string   `json:"namespace"`
	Keys         []string `json:"keys"`
	UpdatedAt    string   `json:"updatedAt,omitempty"`
	UpdatedBy    string   `json:"updatedBy,omitempty"`
	ReferencedBy []string `json:"referencedBy,omitempty"`
}

type secretOption struct {
	Name      string   `json:"name"`
	Namespace string   `json:"namespace"`
	Keys      []string `json:"keys"`
}

type putSecretRequest struct {
	Data    map[string]string `json:"data"`
	Replace bool              `json:"replace,omitempty"`
}

func (s *UIServer) registerSecretRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/secrets", s.handleSecretsCollection)
	mux.HandleFunc("/api/secrets/{ns}/{name}", s.handleSecretItem)
}

func (s *UIServer) handleSecretsCollection(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !requireRole(w, r, tenancy.RoleViewer) {
		return
	}
	if s.crdClient == nil {
		jsonError(w, "the cluster is not available", http.StatusServiceUnavailable)
		return
	}
	ns := r.URL.Query().Get("namespace")
	if ns != "" && !namespaceAllowed(r.Context(), ns) {
		jsonError(w, "namespace not allowed", http.StatusForbidden)
		return
	}
	items, err := s.listManagedSecrets(r.Context(), ns)
	if err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	refs := s.secretReferences(r.Context(), ns)
	out := make([]secretSummary, 0, len(items))
	for i := range items {
		sum := toSecretSummary(&items[i])
		if rlist := refs[items[i].Namespace+"/"+items[i].Name]; len(rlist) > 0 {
			sort.Strings(rlist)
			sum.ReferencedBy = rlist
		}
		out = append(out, sum)
	}
	jsonResponse(w, map[string]any{"secrets": out})
}

func (s *UIServer) handleSecretItem(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPut:
		s.putManagedSecret(w, r)
	case http.MethodDelete:
		s.deleteManagedSecret(w, r)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *UIServer) putManagedSecret(w http.ResponseWriter, r *http.Request) {
	if !requireRole(w, r, tenancy.RoleBuilder) {
		return
	}
	if s.crdClient == nil {
		jsonError(w, "the cluster is not available", http.StatusServiceUnavailable)
		return
	}
	ns, name := r.PathValue("ns"), r.PathValue("name")
	if !namespaceAllowed(r.Context(), ns) {
		jsonError(w, "namespace not allowed", http.StatusForbidden)
		return
	}
	if errs := validation.IsDNS1123Subdomain(name); len(errs) > 0 {
		jsonError(w, "invalid secret name: "+errs[0], http.StatusBadRequest)
		return
	}
	req, ok := readPutSecretBody(w, r)
	if !ok {
		return
	}

	var existing corev1.Secret
	err := s.crdClient.Get(r.Context(), client.ObjectKey{Namespace: ns, Name: name}, &existing)
	if err != nil && !k8serrors.IsNotFound(err) {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	now := time.Now().UTC()
	actor := actorOf(r.Context())

	if k8serrors.IsNotFound(err) {
		sec := buildManagedSecret(ns, name, req.Data, actor, now)
		if err := s.crdClient.Create(r.Context(), sec); err != nil {
			jsonError(w, err.Error(), http.StatusInternalServerError)
			return
		}
		keys := secretKeyNames(sec.Data)
		s.recordAudit(w, r, auditEventFor(postgresql.AuditCreate, "Secret", ns, name, sec.ResourceVersion,
			fmt.Sprintf("created managed secret %s/%s (keys: %s)", ns, name, strings.Join(keys, ", "))))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(toSecretSummary(sec))
		return
	}

	if existing.Labels[labelManagedSecret] != claimTrue {
		writeConflict(w, fmt.Sprintf("secret %s/%s already exists and is not managed by agent-orca", ns, name), "")
		return
	}
	if existing.Data == nil || req.Replace {
		existing.Data = make(map[string][]byte, len(req.Data))
	}
	for k, v := range req.Data {
		existing.Data[k] = []byte(v)
	}
	if len(existing.Data) > maxSecretKeys {
		jsonError(w, fmt.Sprintf("a managed secret may hold at most %d keys", maxSecretKeys), http.StatusBadRequest)
		return
	}
	stampSecretMeta(&existing, actor, now)
	if err := s.crdClient.Update(r.Context(), &existing); err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	keys := secretKeyNames(existing.Data)
	s.recordAudit(w, r, auditEventFor(postgresql.AuditUpdate, "Secret", ns, name, existing.ResourceVersion,
		fmt.Sprintf("updated managed secret %s/%s (keys: %s)", ns, name, strings.Join(keys, ", "))))
	jsonResponse(w, toSecretSummary(&existing))
}

func (s *UIServer) deleteManagedSecret(w http.ResponseWriter, r *http.Request) {
	if !requireRole(w, r, tenancy.RoleBuilder) {
		return
	}
	if s.crdClient == nil {
		jsonError(w, "the cluster is not available", http.StatusServiceUnavailable)
		return
	}
	ns, name := r.PathValue("ns"), r.PathValue("name")
	if !namespaceAllowed(r.Context(), ns) {
		jsonError(w, "namespace not allowed", http.StatusForbidden)
		return
	}
	var existing corev1.Secret
	if err := s.crdClient.Get(r.Context(), client.ObjectKey{Namespace: ns, Name: name}, &existing); err != nil {
		notFoundOr(w, err)
		return
	}
	if existing.Labels[labelManagedSecret] != claimTrue {
		writeConflict(w, fmt.Sprintf("secret %s/%s is not managed by agent-orca", ns, name), "")
		return
	}
	if err := s.crdClient.Delete(r.Context(), &existing); err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.recordAudit(w, r, auditEventFor(postgresql.AuditDelete, "Secret", ns, name, existing.ResourceVersion,
		fmt.Sprintf("deleted managed secret %s/%s", ns, name)))
	jsonResponse(w, map[string]string{"status": "deleted"})
}

func readPutSecretBody(w http.ResponseWriter, r *http.Request) (putSecretRequest, bool) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxSecretBodyBytes))
	if err != nil {
		jsonError(w, "secret payload too large", http.StatusRequestEntityTooLarge)
		return putSecretRequest{}, false
	}
	var req putSecretRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		jsonError(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
		return putSecretRequest{}, false
	}
	if len(req.Data) == 0 {
		jsonError(w, "data must contain at least one key", http.StatusBadRequest)
		return putSecretRequest{}, false
	}
	if len(req.Data) > maxSecretKeys {
		jsonError(w, fmt.Sprintf("data may contain at most %d keys", maxSecretKeys), http.StatusBadRequest)
		return putSecretRequest{}, false
	}
	for k, v := range req.Data {
		if errs := validation.IsConfigMapKey(k); len(errs) > 0 {
			jsonError(w, fmt.Sprintf("invalid secret key %q: %s", k, errs[0]), http.StatusBadRequest)
			return putSecretRequest{}, false
		}
		if v == "" {
			jsonError(w, fmt.Sprintf("value for key %q must not be empty", k), http.StatusBadRequest)
			return putSecretRequest{}, false
		}
	}
	return req, true
}

func buildManagedSecret(ns, name string, data map[string]string, actor string, now time.Time) *corev1.Secret {
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: ns,
			Labels:    map[string]string{labelManagedSecret: claimTrue},
		},
		Type: corev1.SecretTypeOpaque,
		Data: make(map[string][]byte, len(data)),
	}
	for k, v := range data {
		sec.Data[k] = []byte(v)
	}
	stampSecretMeta(sec, actor, now)
	return sec
}

func stampSecretMeta(sec *corev1.Secret, actor string, now time.Time) {
	if sec.Labels == nil {
		sec.Labels = map[string]string{}
	}
	sec.Labels[labelManagedSecret] = claimTrue
	if sec.Annotations == nil {
		sec.Annotations = map[string]string{}
	}
	sec.Annotations[tenancy.AnnotationOwner] = tenancy.OwnerUI
	sec.Annotations[tenancy.AnnotationLastModifiedBy] = actor
	sec.Annotations[tenancy.AnnotationLastModifiedAt] = now.Format(time.RFC3339)
}

func toSecretSummary(sec *corev1.Secret) secretSummary {
	updatedAt := sec.Annotations[tenancy.AnnotationLastModifiedAt]
	if updatedAt == "" && !sec.CreationTimestamp.IsZero() {
		updatedAt = sec.CreationTimestamp.UTC().Format(time.RFC3339)
	}
	return secretSummary{
		Name:      sec.Name,
		Namespace: sec.Namespace,
		Keys:      secretKeyNames(sec.Data),
		UpdatedAt: updatedAt,
		UpdatedBy: sec.Annotations[tenancy.AnnotationLastModifiedBy],
	}
}

func secretKeyNames(data map[string][]byte) []string {
	keys := make([]string, 0, len(data))
	for k := range data {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func (s *UIServer) listManagedSecrets(ctx context.Context, ns string) ([]corev1.Secret, error) {
	namespaces := secretListNamespaces(ctx, ns)
	if namespaces == nil {
		// Unscoped (no tenant identity and no namespace filter).
		var list corev1.SecretList
		if err := s.crdClient.List(ctx, &list, client.MatchingLabels{labelManagedSecret: claimTrue}); err != nil {
			return nil, err
		}
		sortSecrets(list.Items)
		return list.Items, nil
	}
	var all []corev1.Secret
	for _, targetNS := range namespaces {
		var list corev1.SecretList
		opts := []client.ListOption{
			client.InNamespace(targetNS),
			client.MatchingLabels{labelManagedSecret: claimTrue},
		}
		if err := s.crdClient.List(ctx, &list, opts...); err != nil {
			return nil, err
		}
		all = append(all, list.Items...)
	}
	sortSecrets(all)
	return all, nil
}

func secretListNamespaces(ctx context.Context, ns string) []string {
	if tenant, ok := TenantFromContext(ctx); ok && tenant != nil {
		allowed := tenantNamespaces(tenant)
		if ns != "" {
			if slices.Contains(allowed, ns) {
				return []string{ns}
			}
			return []string{}
		}
		return allowed
	}
	if ns != "" {
		return []string{ns}
	}
	return nil
}

func sortSecrets(items []corev1.Secret) {
	sort.Slice(items, func(i, j int) bool {
		if items[i].Namespace != items[j].Namespace {
			return items[i].Namespace < items[j].Namespace
		}
		return items[i].Name < items[j].Name
	})
}

// secretReferences scans ModelProviders and MCPServers in the caller's
// namespaces to show which resources reference each managed Secret.
func (s *UIServer) secretReferences(ctx context.Context, ns string) map[string][]string {
	refs := map[string][]string{}
	add := func(namespace, secretName, owner string) {
		if secretName == "" {
			return
		}
		key := namespace + "/" + secretName
		if !slices.Contains(refs[key], owner) {
			refs[key] = append(refs[key], owner)
		}
	}

	var providers agentorcav1alpha1.ModelProviderList
	if err := listCRDsMultiNamespace(ctx, s.crdClient, &providers, ns); err == nil {
		for i := range providers.Items {
			p := &providers.Items[i]
			add(p.Namespace, p.Spec.CredentialsRef.Name, "ModelProvider/"+p.Name)
		}
	}
	var mcps agentorcav1alpha1.MCPServerList
	if err := listCRDsMultiNamespace(ctx, s.crdClient, &mcps, ns); err == nil {
		for i := range mcps.Items {
			m := &mcps.Items[i]
			if m.Spec.Auth != nil && m.Spec.Auth.BearerToken != nil {
				add(m.Namespace, m.Spec.Auth.BearerToken.Name, "MCPServer/"+m.Name)
			}
		}
	}
	return refs
}
