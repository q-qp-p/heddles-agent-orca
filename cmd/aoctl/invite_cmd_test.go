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

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTenantInviteCommands(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == invitesPath:
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"invite": map[string]any{
					"id":        "inv_1234",
					"tenant":    "team-a",
					"role":      "builder",
					"maxUses":   1,
					"uses":      0,
					"expiresAt": "2026-12-30T00:00:00Z",
				},
				"token": "secret-token",
				"url":   "/invite/secret-token",
			})
		case r.Method == http.MethodGet && r.URL.Path == invitesPath:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"invites": []map[string]any{{
					"id":        "inv_1234",
					"tenant":    "team-a",
					"role":      "builder",
					"maxUses":   1,
					"uses":      0,
					"expiresAt": "2026-12-30T00:00:00Z",
				}},
			})
		case r.Method == http.MethodDelete && r.URL.Path == invitesPath+"/inv_1234":
			_ = json.NewEncoder(w).Encode(map[string]string{"revoked": "inv_1234"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	var out bytes.Buffer
	s := &settings{out: &out, errw: &bytes.Buffer{}, token: "tok", ui: srv.URL}
	root := newTenantCommand(s)
	root.SetOut(&out)
	root.SetArgs([]string{"invite", "create", "--tenant", "team-a", "--role", "builder", "--ui-endpoint", srv.URL})
	if err := root.Execute(); err != nil {
		t.Fatalf("create failed: %v", err)
	}
	if !strings.Contains(out.String(), "/invite/secret-token") {
		t.Fatalf("expected invite URL in output, got: %s", out.String())
	}

	out.Reset()
	root.SetArgs([]string{"invite", "list", "--ui-endpoint", srv.URL})
	if err := root.Execute(); err != nil {
		t.Fatalf("list failed: %v", err)
	}
	if !strings.Contains(out.String(), "inv_1234") || !strings.Contains(out.String(), "team-a") {
		t.Fatalf("expected invite row in output, got: %s", out.String())
	}

	out.Reset()
	root.SetArgs([]string{"invite", "revoke", "inv_1234", "--ui-endpoint", srv.URL})
	if err := root.Execute(); err != nil {
		t.Fatalf("revoke failed: %v", err)
	}
	if !strings.Contains(out.String(), "Revoked invite inv_1234") {
		t.Fatalf("expected revoke confirmation, got: %s", out.String())
	}
}
