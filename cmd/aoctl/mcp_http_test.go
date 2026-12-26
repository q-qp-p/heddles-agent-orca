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
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMCPHTTP(t *testing.T) {
	base, seen := fakeOrca(t)
	base.token = "" // the server has no credential of its own
	srv := httptest.NewServer(mcpHTTPHandler(base, "X-Orca-Token"))
	t.Cleanup(srv.Close)

	send := func(method, token, body string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(method, srv.URL+"/", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			req.Header.Set("X-Orca-Token", token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	call := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_agent","arguments":{"agent":"a"}}}`

	cases := []struct {
		name, method, token, body string
		status                    int
		want                      string
	}{
		{"no token", http.MethodPost, "", call, http.StatusUnauthorized, "no user token"},
		{"two tokens", http.MethodPost, "a,b", call, http.StatusUnauthorized, "no user token"},
		{"the caller's token", http.MethodPost, testToken, call, http.StatusOK, `"text":"{}"`},
		{"someone else's token", http.MethodPost, "other", call, http.StatusOK, "returned 401"},
		{"notification", http.MethodPost, testToken, `{"jsonrpc":"2.0","method":"notifications/initialized"}`,
			http.StatusAccepted, ""},
		{"not json", http.MethodPost, testToken, "nope", http.StatusBadRequest, "-32700"},
		{"too large", http.MethodPost, testToken, strings.Repeat("x", mcpMaxRequest+1),
			http.StatusRequestEntityTooLarge, ""},
		{"get", http.MethodGet, testToken, "", http.StatusMethodNotAllowed, ""},
	}
	for _, tc := range cases {
		status, body := send(tc.method, tc.token, tc.body)
		if status != tc.status || !strings.Contains(body, tc.want) {
			t.Errorf("%s: %d %q, want %d %q", tc.name, status, body, tc.status, tc.want)
		}
	}
	if got := seen(); len(got) != 2 {
		t.Errorf("API calls = %v, want one for each request that had one token", got)
	}
}

func TestMCPRequestTokenBearer(t *testing.T) {
	for header, want := range map[string]string{"Bearer abc": "abc", "abc": "", "Basic abc": ""} {
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		r.Header.Set("Authorization", header)
		if got := mcpRequestToken(r, "authorization"); got != want {
			t.Errorf("token from %q = %q, want %q", header, got, want)
		}
	}
}

func TestServeMCPHTTPStops(t *testing.T) {
	base, _ := fakeOrca(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serveMCPHTTP(ctx, listener, mcpHTTPHandler(base, "Authorization")) }()
	resp, err := http.Get("http://" + listener.Addr().String() + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
