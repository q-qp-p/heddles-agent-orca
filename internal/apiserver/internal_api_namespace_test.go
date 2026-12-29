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

	authv1 "k8s.io/api/authentication/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"
)

// The internal API honours a path namespace only for service accounts of that
// namespace.
func TestInternalAPIRequiresCallerInPathNamespace(t *testing.T) {
	s, _ := budgetServer(t)
	s.k8s.(*k8sfake.Clientset).PrependReactor("create", "tokenreviews", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, &authv1.TokenReview{Status: authv1.TokenReviewStatus{
			Authenticated: true, User: authv1.UserInfo{Username: routerSA}, // team-a
		}}, nil
	})
	h := s.Handler()

	cases := []struct {
		method, path string
	}{
		{http.MethodPost, "/agentrun/team-b"},
		{http.MethodGet, "/agentrun/team-b/run-1"},
		{http.MethodPost, "/agentrun/team-b/run-1/tool-approval"},
		{http.MethodPost, "/agentrun/team-b/run-1/mcp-token"},
		{http.MethodPost, "/workflow/team-b"},
		{http.MethodGet, "/workflow/team-b"},
		{http.MethodGet, "/workflow/team-b/wf-1"},
		{http.MethodPost, "/workflow/team-b/wf-1/approve-proposal"},
		{http.MethodPost, "/knowledgebase/team-b/kb-1/search"},
		{http.MethodPost, "/knowledgebase/team-b/kb-1/ingest"},
	}
	for _, c := range cases {
		req := httptest.NewRequest(c.method, c.path, strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer tok")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s %s from team-a: expected 403, got %d", c.method, c.path, rec.Code)
		}
	}

	// Own namespace passes the namespace check (and fails later for other reasons).
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/agentrun/team-a/missing"},
		{http.MethodGet, "/workflow/team-a/missing"},
	} {
		req := httptest.NewRequest(c.method, c.path, nil)
		req.Header.Set("Authorization", "Bearer tok")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code == http.StatusForbidden || rec.Code == http.StatusUnauthorized {
			t.Errorf("%s %s from team-a: namespace check refused own namespace (%d)", c.method, c.path, rec.Code)
		}
	}
}
