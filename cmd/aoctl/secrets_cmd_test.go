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
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestSecretsCommands(t *testing.T) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		seen = append(seen, strings.TrimSpace(r.Method+" "+r.URL.RequestURI()+" "+string(body)))
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/secrets":
			_, _ = io.WriteString(w, `{"secrets":[{"name":"openai-key","namespace":"tenant-a","keys":["api-key"]}]}`)
		case r.Method == http.MethodPut && r.URL.Path == "/api/secrets/tenant-a/openai-key":
			var req struct {
				Data map[string]string `json:"data"`
			}
			_ = json.Unmarshal(body, &req)
			if req.Data["api-key"] != "sk-secret" {
				http.Error(w, "bad secret", http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"name":"openai-key","namespace":"tenant-a","keys":["api-key"]}`)
		case r.Method == http.MethodDelete && r.URL.Path == "/api/secrets/tenant-a/openai-key":
			_, _ = io.WriteString(w, `{"status":"deleted"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	base := []string{"--token", "tok", "--ui-endpoint", srv.URL}

	out, _, err := runCLI(t, nil, append(base, "secrets", "list", "-n", "tenant-a")...)
	if err != nil || !strings.Contains(out, "openai-key") {
		t.Fatalf("list: out=%q err=%v", out, err)
	}

	secretFile := t.TempDir() + "/key.txt"
	if err := os.WriteFile(secretFile, []byte("sk-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, _, err = runCLI(t, nil,
		append(base, "secrets", "set", "openai-key", "-n", "tenant-a", "--key", "api-key", "--from-file", secretFile)...)
	if err != nil || !strings.Contains(out, "tenant-a/openai-key") || strings.Contains(out, "sk-secret") {
		t.Fatalf("set: out=%q err=%v", out, err)
	}

	out, _, err = runCLI(t, nil, append(base, "secrets", "delete", "openai-key", "-n", "tenant-a")...)
	if err != nil || !strings.Contains(out, "Deleted secret tenant-a/openai-key") {
		t.Fatalf("delete: out=%q err=%v", out, err)
	}

	if len(seen) != 3 {
		t.Fatalf("expected 3 requests, got %v", seen)
	}
}
