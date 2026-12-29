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

package router

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/heddles/agent-orca/internal/state"
)

func newTraceIngestTestRouter(t *testing.T, opURL, saName, thinkingMode string) (*Router, *testStore) {
	t.Helper()
	nop, _ := state.NewStoreFromConfig(state.Config{})
	store := &testStore{Store: nop}
	cfg := &Config{
		RunName:               "run-1",
		RunNamespace:          "default",
		AgentSAName:           saName,
		OperatorAPIURL:        opURL,
		TelemetryThinkingMode: thinkingMode,
		Providers:             []ProviderConfig{{Name: "p1"}},
	}
	r, err := New(cfg, store, nil, nil)
	if err != nil {
		t.Fatalf("router.New: %v", err)
	}
	return r, store
}

func TestHandleTraceEvents_RunScopedCallerAuth(t *testing.T) {
	var seenPath string
	op := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		seenPath = req.URL.Path
		switch ExtractBearerToken(req) {
		case "valid-run-token":
			w.WriteHeader(http.StatusNoContent)
		case "other-run-token":
			http.Error(w, "forbidden", http.StatusForbidden)
		default:
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		}
	}))
	defer op.Close()

	r, store := newTraceIngestTestRouter(t, op.URL, "agent-coder", thinkingModeTokensOnly)
	body := `{"type":"harness","kind":"tool_use","tool":"Bash","eventId":"ev-1"}`

	post := func(token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/trace-events", strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		r.HandleTraceEvents(rec, req)
		return rec
	}

	if rec := post(""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing token status = %d, want 401", rec.Code)
	}
	if rec := post("bad-token"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad token status = %d, want 401", rec.Code)
	}
	if rec := post("other-run-token"); rec.Code != http.StatusForbidden {
		t.Fatalf("wrong run SA status = %d, want 403", rec.Code)
	}
	if rec := post("valid-run-token"); rec.Code != http.StatusOK {
		t.Fatalf("valid run token status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	if seenPath != "/agentrun/default/run-1/verify-caller" {
		t.Errorf("verify path = %q", seenPath)
	}
	if len(store.traceEvents) != 1 {
		t.Fatalf("stored trace events = %d, want 1", len(store.traceEvents))
	}

	// Fail closed when AgentSAName is set but OperatorAPIURL is empty.
	closedRouter, _ := newTraceIngestTestRouter(t, "", "agent-coder", "")
	req := httptest.NewRequest(http.MethodPost, "/v1/trace-events", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer valid-run-token")
	rec := httptest.NewRecorder()
	closedRouter.HandleTraceEvents(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("missing OperatorAPIURL status = %d, want 503", rec.Code)
	}
}

func TestHandleTraceEvents_RedactsDeduplicatesAndEnforcesThinkingPolicy(t *testing.T) {
	r, store := newTraceIngestTestRouter(t, "", "", thinkingModeTokensOnly)
	secret := "ghp_1234567890abcdefghij1234567890abcdef"
	batch := map[string]any{
		"events": []map[string]any{
			{
				"type":           "harness",
				"kind":           "thinking",
				"eventId":        "ev-think-1",
				"thinkingTokens": 64,
				"text":           "raw private reasoning",
			},
			{
				"type":    "harness",
				"kind":    "tool_use",
				"eventId": "ev-tool-1",
				"tool":    "Bash",
				"input":   `{"command":"echo ` + secret + `"}`,
			},
			{
				// Duplicate eventId in same batch.
				"type":    "harness",
				"kind":    "tool_use",
				"eventId": "ev-tool-1",
				"tool":    "Bash",
			},
		},
	}
	raw, _ := json.Marshal(batch)
	req := httptest.NewRequest(http.MethodPost, "/v1/trace-events", bytes.NewReader(raw))
	rec := httptest.NewRecorder()
	r.HandleTraceEvents(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Accepted     int `json:"accepted"`
		Deduplicated int `json:"deduplicated"`
		Dropped      int `json:"dropped"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Accepted != 2 || resp.Deduplicated != 1 || resp.Dropped != 0 {
		t.Fatalf("resp = %+v, want accepted=2 deduplicated=1 dropped=0", resp)
	}
	if len(store.traceEvents) != 2 {
		t.Fatalf("stored events = %d, want 2", len(store.traceEvents))
	}
	if strings.Contains(store.traceEvents[0], "raw private reasoning") || !strings.Contains(store.traceEvents[0], `"thinkingRedacted":true`) {
		t.Errorf("tokens_only thinking event = %s", store.traceEvents[0])
	}
	if strings.Contains(store.traceEvents[1], secret) || !strings.Contains(store.traceEvents[1], "[REDACTED]") {
		t.Errorf("unredacted secret in event = %s", store.traceEvents[1])
	}
}

func TestHandleTraceEvents_RejectsControlTypesAndHonorsThinkingSummaryAndOff(t *testing.T) {
	// Control/terminal types must never be accepted from a sandbox.
	r, _ := newTraceIngestTestRouter(t, "", "", thinkingModeOff)
	for _, bad := range []string{
		`{"type":"done","output":"spoofed"}`,
		`{"type":"fail","reason":"spoofed"}`,
		`{"type":"routing","model":"spoofed"}`,
		`{"type":"toolApproval","state":"approved","tool":"deploy"}`,
		`{"type":"harness","kind":"bogus"}`,
	} {
		req := httptest.NewRequest(http.MethodPost, "/v1/trace-events", strings.NewReader(bad))
		rec := httptest.NewRecorder()
		r.HandleTraceEvents(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("payload %s status = %d, want 400", bad, rec.Code)
		}
	}

	// ThinkingOff drops thinking events without storing them.
	req := httptest.NewRequest(http.MethodPost, "/v1/trace-events", strings.NewReader(`{"type":"harness","kind":"thinking","text":"nope"}`))
	rec := httptest.NewRecorder()
	r.HandleTraceEvents(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"dropped":1`) {
		t.Fatalf("off mode = %d %s", rec.Code, rec.Body.String())
	}

	// ThinkingSummary keeps redacted truncated text.
	rs, store := newTraceIngestTestRouter(t, "", "", thinkingModeSummary)
	req = httptest.NewRequest(http.MethodPost, "/v1/trace-events", strings.NewReader(`{"type":"harness","kind":"thinking","text":"summarized reasoning"}`))
	rec = httptest.NewRecorder()
	rs.HandleTraceEvents(rec, req)
	if rec.Code != http.StatusOK || len(store.traceEvents) != 1 || !strings.Contains(store.traceEvents[0], "summarized reasoning") {
		t.Fatalf("summary mode = %d %v", rec.Code, store.traceEvents)
	}
}
