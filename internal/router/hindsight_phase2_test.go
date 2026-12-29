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
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type capturedHindsightRetain struct {
	Path       string
	DocumentID string
	Content    string
	Metadata   map[string]string
	Tags       []string
}

func newRecordingHindsightServer(t *testing.T, recallReply string) (*httptest.Server, *[]capturedHindsightRetain, *[]string, *sync.Mutex) {
	t.Helper()
	var mu sync.Mutex
	var retains []capturedHindsightRetain
	var recallQueries []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		switch {
		case req.Method == http.MethodPut && strings.Contains(req.URL.Path, "/banks/"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(stubBankProfileJSON))
		case req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/memories/recall"):
			var payload struct {
				Query string `json:"query"`
			}
			_ = json.Unmarshal(body, &payload)
			mu.Lock()
			recallQueries = append(recallQueries, payload.Query)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if recallReply != "" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"results": []map[string]any{{"id": "m1", "text": recallReply}},
				})
			} else {
				_, _ = w.Write([]byte(`{"results":[]}`))
			}
		case req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/memories"):
			var payload struct {
				Items []struct {
					DocumentID string            `json:"document_id"`
					Content    string            `json:"content"`
					Metadata   map[string]string `json:"metadata"`
					Tags       []string          `json:"tags"`
				} `json:"items"`
			}
			_ = json.Unmarshal(body, &payload)
			mu.Lock()
			for _, item := range payload.Items {
				retains = append(retains, capturedHindsightRetain{
					Path:       req.URL.Path,
					DocumentID: item.DocumentID,
					Content:    item.Content,
					Metadata:   item.Metadata,
					Tags:       item.Tags,
				})
			}
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"success":true,"bank_id":"ok","items_count":1,"async":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &retains, &recallQueries, &mu
}

func TestHindsightBoundaryAwareRecall_Turn0AndPostClarifyOnly(t *testing.T) {
	srv, _, recallQueries, mu := newRecordingHindsightServer(t, "remembered deployment fact")

	cfg := &Config{
		RunName:      "run-recall-boundaries",
		RunNamespace: "default",
		AgentName:    "helper",
		Providers:    []ProviderConfig{{Name: "p1", LiteLLMModel: "m"}},
		Hindsight: HindsightConfig{
			Enabled:           true,
			URL:               srv.URL,
			BankIDTemplate:    "{namespace}--{agent-name}",
			RecallBudget:      5,
			RecallMaxTokens:   512,
			RetainOnEveryTurn: false,
			RecallTimeout:     time.Second,
		},
	}

	r, err := New(cfg, nil, nil, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// Turn 0 triggers Hindsight recall once.
	p0 := r.buildPreamble(context.Background(), "how do we deploy?")
	// Turn 1 and Turn 2 must reuse cached recall block without hitting Hindsight again.
	p1 := r.buildPreamble(context.Background(), "second turn question")
	p2 := r.buildPreamble(context.Background(), "third turn question")

	mu.Lock()
	gotQueries := append([]string(nil), (*recallQueries)...)
	mu.Unlock()

	if len(gotQueries) != 1 || gotQueries[0] != "how do we deploy?" {
		t.Fatalf("recall queries = %v, want single turn-0 query", gotQueries)
	}

	for idx, preamble := range [][]Message{p0, p1, p2} {
		found := false
		for _, m := range preamble {
			if s, ok := m.Content.(string); ok && strings.Contains(s, "remembered deployment fact") {
				found = true
			}
		}
		if !found {
			t.Errorf("turn %d preamble missing cached hindsight recall: %+v", idx, preamble)
		}
	}
}

type answerTestStore struct {
	*testStore
	answers map[string]string
}

func newAnswerTestStore(t *testing.T) *answerTestStore {
	t.Helper()
	return &answerTestStore{testStore: newTestStore(t), answers: map[string]string{}}
}

func (s *answerTestStore) SaveAnswer(_ context.Context, key, answer string, _ time.Duration) error {
	s.answers[key] = answer
	return nil
}

func (s *answerTestStore) LoadAnswer(_ context.Context, key string) (string, error) {
	return s.answers[key], nil
}

func (s *answerTestStore) DeleteKey(_ context.Context, key string) error {
	delete(s.answers, key)
	return nil
}

func TestHindsightClarifyResume_RetainsQAAndRecallsWithAnswer(t *testing.T) {
	srv, retains, recallQueries, mu := newRecordingHindsightServer(t, "post-clarify memory")
	store := newAnswerTestStore(t)

	// Seed checkpoint with assistant _clarify tool call + human answer in store.
	clarifyMsg, _ := json.Marshal(Message{
		Role: "assistant",
		ToolCalls: []ToolCall{{
			ID:   "call-clarify-1",
			Type: "function",
			Function: FunctionCall{
				Name:      "_clarify",
				Arguments: `{"question":"Which environment should I target?"}`,
			},
		}},
	})
	userMsg, _ := json.Marshal(Message{Role: "user", Content: "Please roll out the patch"})
	_ = store.SaveAnswer(context.Background(), "clarify-answer:default:run-clarify-1", "staging cluster", time.Minute)

	cfg := &Config{
		RunName:      "run-clarify-1",
		RunNamespace: "default",
		AgentName:    "ops",
		Providers:    []ProviderConfig{{Name: "p1", LiteLLMModel: "m"}},
		Hindsight: HindsightConfig{
			Enabled:           true,
			URL:               srv.URL,
			BankIDTemplate:    "{namespace}--{agent-name}",
			RecallBudget:      5,
			RecallMaxTokens:   512,
			RetainOnEveryTurn: false,
		},
	}

	r, err := New(cfg, store, []json.RawMessage{userMsg, clarifyMsg}, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	r.waitHindsight()

	// Post-clarify first buildPreamble recalls using both task + clarify answer.
	_ = r.buildPreamble(context.Background(), "Please roll out the patch")
	// Next turn does not recall again.
	_ = r.buildPreamble(context.Background(), "follow up")

	mu.Lock()
	gotRetains := append([]capturedHindsightRetain(nil), (*retains)...)
	gotQueries := append([]string(nil), (*recallQueries)...)
	mu.Unlock()

	if len(gotRetains) != 1 {
		t.Fatalf("expected 1 clarify retain, got %d: %+v", len(gotRetains), gotRetains)
	}
	ret := gotRetains[0]
	if ret.DocumentID != "run:run-clarify-1:clarify:1" {
		t.Errorf("DocumentID = %q, want run:run-clarify-1:clarify:1", ret.DocumentID)
	}
	if ret.Metadata["boundary"] != hindsightBoundaryClarify {
		t.Errorf("boundary metadata = %q, want %q", ret.Metadata["boundary"], hindsightBoundaryClarify)
	}
	if !strings.Contains(ret.Content, "Which environment should I target?") || !strings.Contains(ret.Content, "staging cluster") {
		t.Errorf("clarify retain content missing Q&A: %q", ret.Content)
	}
	if len(gotQueries) != 1 || !strings.Contains(gotQueries[0], "staging cluster") || !strings.Contains(gotQueries[0], "Please roll out the patch") {
		t.Errorf("post-clarify recall queries = %v, want single query combining task and clarify answer", gotQueries)
	}
}

func TestHindsightHandoffAndConfirmFix_RetainBoundaries(t *testing.T) {
	srv, retains, _, mu := newRecordingHindsightServer(t, "")

	var opCalls atomic.Int32
	opSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		opCalls.Add(1)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer opSrv.Close()

	tokenPath := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenPath, []byte("sa-token"), 0o600); err != nil {
		t.Fatalf("write sa token: %v", err)
	}

	cfg := &Config{
		RunName:        "run-boundary-1",
		RunNamespace:   "ops",
		AgentName:      "triage",
		SessionID:      "sess/42",
		Repo:           "heddles/agent-orca",
		OperatorAPIURL: opSrv.URL,
		SATokenFile:    tokenPath,
		Providers:      []ProviderConfig{{Name: "p1", LiteLLMModel: "m"}},
		Hindsight: HindsightConfig{
			Enabled:           true,
			URL:               srv.URL,
			BankIDTemplate:    "{namespace}--{repo}--{sessionId}",
			RetainOnEveryTurn: false,
		},
	}

	r, err := New(cfg, nil, nil, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// Verify {repo} and {sessionId} bank ID sanitization.
	if got := r.hindsightBankID(); got != "ops--heddles-agent-orca--sess-42" {
		t.Fatalf("hindsightBankID() = %q, want ops--heddles-agent-orca--sess-42", got)
	}

	// 1) Handoff boundary.
	out := r.executeHandoff(context.Background(), `{"targetAgent":"specialist","contextSummary":"DB pool exhausted on shard 3"}`)
	if !strings.Contains(out, `"handed_off"`) {
		t.Fatalf("executeHandoff = %s", out)
	}

	// 2) Confirmed fix boundary.
	r.retainConfirmedFix(stagedFix{
		ProposalID:    "fix-12345678",
		KnowledgeBase: "runbooks",
		Documents: []stagedDocument{
			{ID: "doc-1", Content: "Increase max_connections to 200 and bounce pgbouncer"},
		},
	})
	r.waitHindsight()

	mu.Lock()
	gotRetains := append([]capturedHindsightRetain(nil), (*retains)...)
	mu.Unlock()

	if len(gotRetains) != 2 {
		t.Fatalf("expected 2 boundary retains (handoff + confirm_fix), got %d: %+v", len(gotRetains), gotRetains)
	}

	byBoundary := map[string]capturedHindsightRetain{}
	for _, ret := range gotRetains {
		byBoundary[ret.Metadata["boundary"]] = ret
		if !strings.Contains(ret.Path, "/banks/ops--heddles-agent-orca--sess-42/memories") {
			t.Errorf("retain path = %q, want sanitized repo+session bank", ret.Path)
		}
	}

	hf, ok := byBoundary[hindsightBoundaryHandoff]
	if !ok {
		t.Fatalf("missing handoff retain: %+v", gotRetains)
	}
	if hf.DocumentID != "run:run-boundary-1:handoff:1" || !strings.Contains(hf.Content, "DB pool exhausted on shard 3") {
		t.Errorf("unexpected handoff retain: %+v", hf)
	}

	cf, ok := byBoundary[hindsightBoundaryConfirmFix]
	if !ok {
		t.Fatalf("missing confirm_fix retain: %+v", gotRetains)
	}
	if cf.DocumentID != "run:run-boundary-1:confirm_fix:1" || !strings.Contains(cf.Content, "Increase max_connections to 200") {
		t.Errorf("unexpected confirm_fix retain: %+v", cf)
	}
}

func TestHindsightRecall_RespectsConfiguredTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/memories/recall") {
			select {
			case <-time.After(120 * time.Millisecond):
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"results":[{"id":"m1","text":"remembered fact"}]}`))
			case <-req.Context().Done():
			}
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	// Tight timeout cancels before the 120ms backend responds.
	rShort, err := New(&Config{
		RunNamespace: "ns",
		AgentName:    "agent",
		Providers:    []ProviderConfig{{Name: "p1", LiteLLMModel: "m"}},
		Hindsight: HindsightConfig{
			Enabled:         true,
			URL:             srv.URL,
			RecallBudget:    5,
			RecallMaxTokens: 1024,
			RecallTimeout:   40 * time.Millisecond,
		},
	}, nil, nil, nil)
	if err != nil {
		t.Fatalf("New rShort: %v", err)
	}
	if _, _, _, outcome, err := rShort.hindsightRecallDetailed(context.Background(), "query"); err == nil || outcome != hindsightOutcomeTimeout {
		t.Fatalf("short timeout: outcome=%q err=%v, want timeout error", outcome, err)
	}

	// Generous timeout completes cleanly.
	rLong, err := New(&Config{
		RunNamespace: "ns",
		AgentName:    "agent",
		Providers:    []ProviderConfig{{Name: "p1", LiteLLMModel: "m"}},
		Hindsight: HindsightConfig{
			Enabled:         true,
			URL:             srv.URL,
			RecallBudget:    5,
			RecallMaxTokens: 1024,
			RecallTimeout:   500 * time.Millisecond,
		},
	}, nil, nil, nil)
	if err != nil {
		t.Fatalf("New rLong: %v", err)
	}
	out, count, _, outcome, err := rLong.hindsightRecallDetailed(context.Background(), "query")
	if err != nil || outcome != hindsightOutcomeOK || count != 1 || !strings.Contains(out, "remembered fact") {
		t.Fatalf("long timeout: out=%q count=%d outcome=%q err=%v, want ok with remembered fact", out, count, outcome, err)
	}
}
