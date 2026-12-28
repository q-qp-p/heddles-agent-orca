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
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	agentorcav1alpha1 "github.com/heddles/agent-orca/api/v1alpha1"
	"github.com/heddles/agent-orca/internal/tenancy"
)

func newSecretsTestServer(t *testing.T, objs ...client.Object) (*UIServer, client.Client) {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := agentorcav1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
	return &UIServer{crdClient: cl}, cl
}

func withTenantRoles(r *http.Request, roles ...tenancy.Role) *http.Request {
	rs := make([]string, len(roles))
	for i, role := range roles {
		rs[i] = string(role)
	}
	id := &TenantIdentity{
		TenantID:   "tnt-1",
		TenantName: "steiger",
		Namespace:  "tenant-steiger",
		Namespaces: []string{"tenant-steiger"},
		UserID:     "friend@example.com",
		Roles:      rs,
	}
	return r.WithContext(context.WithValue(r.Context(), tenantIdentityKey, id))
}

func TestManagedSecretsCRUDAndIsolation(t *testing.T) {
	unmanaged := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "system-secret", Namespace: "tenant-steiger"},
		Data:       map[string][]byte{"token": []byte("super-secret-system-val")},
	}
	otherNS := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "homelab-key",
			Namespace: "agent-orca-system",
			Labels:    map[string]string{labelManagedSecret: claimTrue},
		},
		Data: map[string][]byte{"api-key": []byte("homelab-secret")},
	}
	provider := &agentorcav1alpha1.ModelProvider{
		ObjectMeta: metav1.ObjectMeta{Name: "openai", Namespace: "tenant-steiger"},
		Spec: agentorcav1alpha1.ModelProviderSpec{
			CredentialsRef: agentorcav1alpha1.SecretKeyRef{Name: "openai-key", Key: "api-key"},
		},
	}
	srv, cl := newSecretsTestServer(t, unmanaged, otherNS, provider)
	h := srv.Handler()

	// 1. PUT creates managed secret (201), never returns value in body.
	body := `{"data":{"api-key":"sk-live-secret-123"}}`
	req := withTenantRoles(
		httptest.NewRequest(http.MethodPut, "/api/secrets/tenant-steiger/openai-key", strings.NewReader(body)),
		tenancy.RoleViewer, tenancy.RoleRunner, tenancy.RoleBuilder,
	)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("PUT create: status=%d body=%q", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "sk-live-secret-123") {
		t.Fatalf("PUT response leaked secret value: %s", rec.Body.String())
	}

	// 2. GET lists only managed secrets in tenant's namespace (never unmanaged, never other NS, never values).
	req = withTenantRoles(
		httptest.NewRequest(http.MethodGet, "/api/secrets", nil),
		tenancy.RoleViewer,
	)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET list: status=%d body=%q", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "sk-live-secret-123") ||
		strings.Contains(rec.Body.String(), "super-secret-system-val") {
		t.Fatalf("GET leaked secret value: %s", rec.Body.String())
	}
	var listed struct {
		Secrets []secretSummary `json:"secrets"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Secrets) != 1 || listed.Secrets[0].Name != "openai-key" {
		t.Fatalf("expected only openai-key, got %+v", listed.Secrets)
	}
	if len(listed.Secrets[0].ReferencedBy) != 1 || listed.Secrets[0].ReferencedBy[0] != "ModelProvider/openai" {
		t.Fatalf("expected ReferencedBy=[ModelProvider/openai], got %+v", listed.Secrets[0].ReferencedBy)
	}

	// 3. PUT merges/rotates keys on existing managed secret (200).
	req = withTenantRoles(
		httptest.NewRequest(http.MethodPut, "/api/secrets/tenant-steiger/openai-key",
			strings.NewReader(`{"data":{"org-id":"org-42"}}`)),
		tenancy.RoleViewer, tenancy.RoleRunner, tenancy.RoleBuilder,
	)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT update: status=%d body=%q", rec.Code, rec.Body.String())
	}
	var stored corev1.Secret
	key := client.ObjectKey{Namespace: "tenant-steiger", Name: "openai-key"}
	if err := cl.Get(context.Background(), key, &stored); err != nil {
		t.Fatal(err)
	}
	if string(stored.Data["api-key"]) != "sk-live-secret-123" || string(stored.Data["org-id"]) != "org-42" {
		t.Fatalf("expected merged keys, got %v", stored.Data)
	}

	// 4. PUT/DELETE on unmanaged system secret -> 409 Conflict.
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		req = withTenantRoles(
			httptest.NewRequest(method, "/api/secrets/tenant-steiger/system-secret",
				strings.NewReader(`{"data":{"token":"hijack"}}`)),
			tenancy.RoleViewer, tenancy.RoleRunner, tenancy.RoleBuilder,
		)
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusConflict {
			t.Fatalf("%s unmanaged: status=%d, want 409", method, rec.Code)
		}
	}

	// 5. Viewer cannot PUT or DELETE -> 403 Forbidden.
	req = withTenantRoles(
		httptest.NewRequest(http.MethodPut, "/api/secrets/tenant-steiger/new-key",
			strings.NewReader(`{"data":{"api-key":"x"}}`)),
		tenancy.RoleViewer,
	)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("viewer PUT: status=%d, want 403", rec.Code)
	}

	// 6. Cross-namespace PUT -> 403 Forbidden.
	req = withTenantRoles(
		httptest.NewRequest(http.MethodPut, "/api/secrets/agent-orca-system/evil-key",
			strings.NewReader(`{"data":{"api-key":"x"}}`)),
		tenancy.RoleViewer, tenancy.RoleRunner, tenancy.RoleBuilder,
	)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-ns PUT: status=%d, want 403", rec.Code)
	}

	// 7. DELETE removes managed secret (200).
	req = withTenantRoles(
		httptest.NewRequest(http.MethodDelete, "/api/secrets/tenant-steiger/openai-key", nil),
		tenancy.RoleViewer, tenancy.RoleRunner, tenancy.RoleBuilder,
	)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE managed: status=%d body=%q", rec.Code, rec.Body.String())
	}
}
