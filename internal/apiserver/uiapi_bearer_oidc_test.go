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
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestUIAuthBearerWithOIDCLogin(t *testing.T) {
	key := testRSAKey(t)
	tc := loginTenant("acme", "email", "alice@acme.test")
	tc.Status.TenantID = "acme"
	auth := testAuth(t, key, tc)
	oidcHandler := NewOIDCLoginHandler(auth)

	srv := &UIServer{
		authEnabled:  true,
		externalAuth: auth,
		oidcLogin:    oidcHandler,
	}

	var gotTenant *TenantIdentity
	handler := srv.requireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotTenant, _ = TenantFromContext(r.Context())
		w.WriteHeader(http.StatusOK)
	}))

	// 1. No cookie and no Bearer header -> 401 directing browser to /oauth/login.
	req := httptest.NewRequest(http.MethodGet, "/api/costs", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "/oauth/login") {
		t.Fatalf("no auth: status=%d body=%q, want 401 with /oauth/login", rec.Code, rec.Body.String())
	}

	// 2. Invalid Bearer header -> 401 invalid or expired token.
	req = httptest.NewRequest(http.MethodGet, "/api/costs", nil)
	req.Header.Set("Authorization", "Bearer not-a-jwt")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "invalid or expired token") {
		t.Fatalf("bad bearer: status=%d body=%q, want 401 invalid or expired token", rec.Code, rec.Body.String())
	}

	// 3. Valid tenant Bearer token -> 200 OK with TenantIdentity populated.
	tok, err := auth.MintSessionForIdentity(&TenantIdentity{
		TenantID:   "acme",
		TenantName: "acme",
		Namespace:  "default",
		Namespaces: []string{"default"},
		UserID:     "alice@acme.test",
	})
	if err != nil {
		t.Fatalf("mint token: %v", err)
	}
	req = httptest.NewRequest(http.MethodGet, "/api/costs", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid bearer: status=%d body=%q, want 200", rec.Code, rec.Body.String())
	}
	if gotTenant == nil || gotTenant.TenantName != "acme" || gotTenant.UserID != "alice@acme.test" {
		t.Fatalf("unexpected tenant identity: %+v", gotTenant)
	}
}
