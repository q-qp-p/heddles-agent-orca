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
	"testing"

	authv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	agentorcav1alpha1 "github.com/heddles/agent-orca/api/v1alpha1"
	"github.com/heddles/agent-orca/internal/security"
)

func TestVerifyRunCaller(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := agentorcav1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	agent := &agentorcav1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "coder", Namespace: "team-a"},
		Spec:       agentorcav1alpha1.AgentSpec{},
	}
	run := &agentorcav1alpha1.AgentRun{
		ObjectMeta: metav1.ObjectMeta{Name: "run-1", Namespace: "team-a"},
		Spec:       agentorcav1alpha1.AgentRunSpec{AgentRef: "coder", Input: "hello"},
	}
	crd := fake.NewClientBuilder().WithScheme(scheme).WithObjects(agent, run).Build()

	tokenToUser := map[string]string{
		"tok-owner":    "system:serviceaccount:team-a:" + security.AgentSAName("coder"),
		"tok-other-sa": "system:serviceaccount:team-a:" + security.AgentSAName("other"),
		"tok-other-ns": "system:serviceaccount:team-b:" + security.AgentSAName("coder"),
		"tok-human":    "alice@example.com",
	}
	k8s := k8sfake.NewClientset()
	k8s.PrependReactor("create", "tokenreviews", func(action k8stesting.Action) (bool, runtime.Object, error) {
		tr := action.(k8stesting.CreateAction).GetObject().(*authv1.TokenReview)
		if user, ok := tokenToUser[tr.Spec.Token]; ok {
			tr.Status = authv1.TokenReviewStatus{
				Authenticated: true,
				User:          authv1.UserInfo{Username: user},
			}
		}
		return true, tr, nil
	})

	// Boards deliberately nil: verify-caller must work even when boards are disabled.
	srv := New(k8s, crd)
	h := srv.Handler()

	cases := []struct {
		name   string
		path   string
		bearer string
		want   int
	}{
		{"matching run owner SA", "/agentrun/team-a/run-1/verify-caller", "tok-owner", http.StatusNoContent},
		{"missing bearer", "/agentrun/team-a/run-1/verify-caller", "", http.StatusUnauthorized},
		{"invalid bearer", "/agentrun/team-a/run-1/verify-caller", "bad-token", http.StatusUnauthorized},
		{"different SA same namespace", "/agentrun/team-a/run-1/verify-caller", "tok-other-sa", http.StatusForbidden},
		{"cross namespace SA", "/agentrun/team-a/run-1/verify-caller", "tok-other-ns", http.StatusForbidden},
		{"non-serviceaccount user", "/agentrun/team-a/run-1/verify-caller", "tok-human", http.StatusForbidden},
		{"missing run", "/agentrun/team-a/no-such-run/verify-caller", "tok-owner", http.StatusNotFound},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			if tc.bearer != "" {
				req.Header.Set("Authorization", "Bearer "+tc.bearer)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d (body=%q)", rec.Code, tc.want, rec.Body.String())
			}
		})
	}
}
