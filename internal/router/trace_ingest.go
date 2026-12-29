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
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	thinkingModeOff        = "off"
	thinkingModeTokensOnly = "tokens_only"
	thinkingModeSummary    = "summary"
)

func normalizeTraceThinkingMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case thinkingModeOff:
		return thinkingModeOff
	case thinkingModeSummary:
		return thinkingModeSummary
	default:
		return thinkingModeTokensOnly
	}
}

const (
	// maxTraceIngestBodyBytes caps a single POST /v1/trace-events request body.
	maxTraceIngestBodyBytes = 256 * 1024
	// maxTraceIngestBatch caps the number of events accepted in one request.
	maxTraceIngestBatch = 100
	// maxTraceIngestPerRun caps total accepted pushed events for a single run.
	maxTraceIngestPerRun = 2000
	// maxTraceDedupEntries bounds the per-run eventId deduplication ring.
	maxTraceDedupEntries = 4096
	// maxTraceFieldBytes caps general text/input/query/reason fields.
	maxTraceFieldBytes = 2000
	// maxTraceThinkingBytes caps thinking summary text when summary mode is enabled.
	maxTraceThinkingBytes = 4000
	// traceCallerCacheTTL caches positive run-scoped caller verification briefly.
	traceCallerCacheTTL = 60 * time.Second
)

const (
	traceIngestStatusAccepted     = "accepted"
	traceIngestStatusDeduplicated = "deduplicated"
	traceIngestStatusDropped      = "dropped"
	traceIngestStatusRejected     = "rejected"
)

var allowedIngestTypes = map[string]bool{
	"harness":   true,
	"hindsight": true,
	"ragResult": true,
	"thought":   true,
}

const (
	harnessKindThinking = "thinking"
)

var allowedHarnessKinds = map[string]bool{
	"init":              true,
	"message":           true,
	harnessKindThinking: true,
	"tool_use":          true,
	"tool_result":       true,
	"result":            true,
	"rate_limit":        true,
}

type traceIngestState struct {
	mu          sync.Mutex
	accepted    int
	seen        map[string]struct{}
	ring        []string
	ringPos     int
	callerCache map[[sha256.Size]byte]time.Time
	httpClient  *http.Client
	now         func() time.Time
}

func (s *traceIngestState) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.accepted = 0
	s.seen = nil
	s.ring = nil
	s.ringPos = 0
	s.callerCache = nil
}

func (s *traceIngestState) nowTime() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *traceIngestState) client() *http.Client {
	if s.httpClient != nil {
		return s.httpClient
	}
	return &http.Client{Timeout: 10 * time.Second}
}

// HandleTraceEvents accepts structured harness/memory/KB trace events pushed
// from the run's sandbox (POST /v1/trace-events) for low-latency live streaming
// and transcript enrichment (such as agy transcript.jsonl thinking/model data).
//
// Security & safety boundary:
//   - Authenticated with a run-scoped caller check against the operator API
//     (GET /agentrun/{ns}/{name}/verify-caller).
//   - Only non-control event types (harness, hindsight, ragResult, thought) are
//     accepted; terminal/control types (done, fail, routing, budget, guardrail,
//     toolApproval) are rejected so a sandbox cannot spoof control-plane state.
//   - Enforces the agent's thinking capture policy (tokens_only by default).
//   - Deduplicates by eventId, bounds payload sizes and per-run volume, and
//     scrubs secrets via emitTraceEventBoth (redact.TraceEvent).
func (r *Router) HandleTraceEvents(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		writeTraceIngestError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !r.authorizeTraceCaller(w, req) {
		return
	}

	req.Body = http.MaxBytesReader(w, req.Body, maxTraceIngestBodyBytes)
	rawBody, err := io.ReadAll(req.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeTraceIngestError(w, http.StatusRequestEntityTooLarge, "request body exceeds maximum size")
			return
		}
		writeTraceIngestError(w, http.StatusBadRequest, "failed to read request body")
		return
	}

	rawEvents, err := decodeTraceEventBatch(rawBody)
	if err != nil {
		writeTraceIngestError(w, http.StatusBadRequest, err.Error())
		return
	}
	if len(rawEvents) == 0 {
		writeTraceIngestError(w, http.StatusBadRequest, "at least one event is required")
		return
	}
	if len(rawEvents) > maxTraceIngestBatch {
		writeTraceIngestError(w, http.StatusBadRequest, fmt.Sprintf("batch exceeds maximum of %d events", maxTraceIngestBatch))
		return
	}

	thinkingMode := thinkingModeTokensOnly
	if r.cfg != nil && r.cfg.TelemetryThinkingMode != "" {
		thinkingMode = normalizeTraceThinkingMode(r.cfg.TelemetryThinkingMode)
	}

	// Validate and sanitize every event before emitting so a malformed item in a
	// batch fails fast with 400 rather than emitting partial garbage.
	prepared := make([]preparedTraceEvent, 0, len(rawEvents))
	dropped := 0
	for i, raw := range rawEvents {
		ev, keep, verr := sanitizeIngestedEvent(raw, thinkingMode)
		if verr != nil {
			r.metrics.IncTraceIngest("invalid", traceIngestStatusRejected)
			writeTraceIngestError(w, http.StatusBadRequest, fmt.Sprintf("event[%d]: %v", i, verr))
			return
		}
		if !keep {
			dropped++
			r.metrics.IncTraceIngest(ev.eventType, traceIngestStatusDropped)
			continue
		}
		prepared = append(prepared, ev)
	}

	accepted, deduplicated, capExceeded := r.commitTraceEvents(prepared)
	if capExceeded && accepted == 0 && deduplicated == 0 {
		writeTraceIngestError(w, http.StatusTooManyRequests, "per-run trace event limit reached")
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"accepted":     accepted,
		"deduplicated": deduplicated,
		"dropped":      dropped,
	})
}

type preparedTraceEvent struct {
	eventType string
	eventID   string
	payload   string
}

func (r *Router) commitTraceEvents(prepared []preparedTraceEvent) (accepted, deduplicated int, capExceeded bool) {
	var toEmit []preparedTraceEvent
	r.traceIngest.mu.Lock()
	for _, ev := range prepared {
		if ev.eventID != "" {
			if _, exists := r.traceIngest.seen[ev.eventID]; exists {
				deduplicated++
				continue
			}
		}
		if r.traceIngest.accepted >= maxTraceIngestPerRun {
			capExceeded = true
			break
		}
		r.traceIngest.accepted++
		if ev.eventID != "" {
			r.traceIngest.recordEventIDLocked(ev.eventID)
		}
		toEmit = append(toEmit, ev)
	}
	r.traceIngest.mu.Unlock()

	for _, ev := range toEmit {
		r.emitTraceEventBoth(ev.payload)
		r.metrics.IncTraceIngest(ev.eventType, traceIngestStatusAccepted)
		accepted++
	}
	if deduplicated > 0 {
		for range deduplicated {
			r.metrics.IncTraceIngest("harness", traceIngestStatusDeduplicated)
		}
	}
	return accepted, deduplicated, capExceeded
}

func (s *traceIngestState) recordEventIDLocked(id string) {
	if s.seen == nil {
		s.seen = make(map[string]struct{}, 64)
		s.ring = make([]string, maxTraceDedupEntries)
	}
	if old := s.ring[s.ringPos]; old != "" {
		delete(s.seen, old)
	}
	s.ring[s.ringPos] = id
	s.ringPos = (s.ringPos + 1) % maxTraceDedupEntries
	s.seen[id] = struct{}{}
}

func decodeTraceEventBatch(raw []byte) ([]json.RawMessage, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || !strings.HasPrefix(trimmed, "{") {
		return nil, fmt.Errorf("request body must be a JSON object")
	}
	var envelope struct {
		Events []json.RawMessage `json:"events"`
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &probe); err != nil {
		return nil, fmt.Errorf("invalid JSON: %w", err)
	}
	if _, hasEvents := probe["events"]; hasEvents {
		if err := json.Unmarshal([]byte(trimmed), &envelope); err != nil {
			return nil, fmt.Errorf("invalid events array: %w", err)
		}
		return envelope.Events, nil
	}
	return []json.RawMessage{json.RawMessage(trimmed)}, nil
}

func sanitizeIngestedEvent(raw json.RawMessage, thinkingMode string) (preparedTraceEvent, bool, error) {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		return preparedTraceEvent{}, false, fmt.Errorf("event must be a JSON object")
	}
	evType, _ := m["type"].(string)
	if !allowedIngestTypes[evType] {
		return preparedTraceEvent{}, false, fmt.Errorf("unsupported event type %q", evType)
	}
	eventID, _ := m["eventId"].(string)

	switch evType {
	case "harness":
		kind, _ := m["kind"].(string)
		if !allowedHarnessKinds[kind] {
			return preparedTraceEvent{}, false, fmt.Errorf("unsupported harness event kind %q", kind)
		}
		if kind == harnessKindThinking {
			switch thinkingMode {
			case thinkingModeOff:
				return preparedTraceEvent{eventType: evType, eventID: eventID}, false, nil
			case thinkingModeSummary:
				capStringField(m, "text", maxTraceThinkingBytes)
			default:
				delete(m, "text")
				m["thinkingRedacted"] = true
			}
		} else {
			capStringField(m, "text", maxTraceFieldBytes)
		}
		capStringField(m, "input", maxTraceFieldBytes)
	case "thought":
		switch thinkingMode {
		case thinkingModeOff:
			return preparedTraceEvent{eventType: evType, eventID: eventID}, false, nil
		case thinkingModeSummary:
			capStringField(m, "content", maxTraceThinkingBytes)
		default:
			// Never persist raw reasoning text under tokens_only: normalize to
			// a redacted harness thinking row.
			m = map[string]any{
				"type":             "harness",
				"kind":             harnessKindThinking,
				"thinkingRedacted": true,
			}
			if eventID != "" {
				m["eventId"] = eventID
			}
			evType = "harness"
		}
	case "hindsight":
		capStringField(m, "reason", maxTraceFieldBytes)
		capStringField(m, "querySummary", maxTraceFieldBytes)
	case "ragResult":
		capStringField(m, "query", maxTraceFieldBytes)
	}

	b, err := json.Marshal(m)
	if err != nil {
		return preparedTraceEvent{}, false, fmt.Errorf("marshaling event: %w", err)
	}
	return preparedTraceEvent{eventType: evType, eventID: eventID, payload: string(b)}, true, nil
}

func capStringField(m map[string]any, key string, limit int) {
	s, ok := m[key].(string)
	if !ok || len(s) <= limit {
		return
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	m[key] = s[:cut] + "…"
}

// authorizeTraceCaller enforces a run-scoped caller check for POST /v1/trace-events:
// the caller's bearer token must authenticate via the operator's
// GET /agentrun/{namespace}/{name}/verify-caller endpoint as this run's own
// ServiceAccount. Unlike authorizeBoardRequest, this fails closed when the
// operator API is absent and works for all agents (including board-isolated ones).
func (r *Router) authorizeTraceCaller(w http.ResponseWriter, req *http.Request) bool {
	if r.cfg == nil || r.cfg.AgentSAName == "" {
		return true // local dev: no agent identity configured
	}
	token := ExtractBearerToken(req)
	if token == "" {
		unauthorizedBoardRequest(w)
		return false
	}

	r.mu.Lock()
	runName := r.cfg.RunName
	runNS := r.cfg.RunNamespace
	opURL := strings.TrimRight(r.cfg.OperatorAPIURL, "/")
	r.mu.Unlock()

	if opURL == "" || runNS == "" || runName == "" {
		writeTraceIngestError(w, http.StatusServiceUnavailable, "run caller verification unavailable")
		return false
	}

	cacheKey := sha256.Sum256([]byte(runNS + "\x00" + runName + "\x00" + token))
	now := r.traceIngest.nowTime()
	r.traceIngest.mu.Lock()
	exp, ok := r.traceIngest.callerCache[cacheKey]
	r.traceIngest.mu.Unlock()
	if ok && now.Before(exp) {
		return true
	}

	verifyURL := fmt.Sprintf("%s/agentrun/%s/%s/verify-caller", opURL, url.PathEscape(runNS), url.PathEscape(runName))
	verifyReq, err := http.NewRequestWithContext(req.Context(), http.MethodGet, verifyURL, nil)
	if err != nil {
		writeTraceIngestError(w, http.StatusServiceUnavailable, "run caller verification unavailable")
		return false
	}
	verifyReq.Header.Set("Authorization", "Bearer "+token)

	resp, err := r.traceIngest.client().Do(verifyReq)
	if err != nil {
		slog.Warn("failed verifying trace-events caller with operator", "run", runName, "err", err)
		writeTraceIngestError(w, http.StatusServiceUnavailable, "run caller verification unavailable")
		return false
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusNoContent, http.StatusOK:
		r.traceIngest.mu.Lock()
		if r.traceIngest.callerCache == nil {
			r.traceIngest.callerCache = make(map[[sha256.Size]byte]time.Time)
		}
		for k, v := range r.traceIngest.callerCache {
			if !now.Before(v) {
				delete(r.traceIngest.callerCache, k)
			}
		}
		r.traceIngest.callerCache[cacheKey] = now.Add(traceCallerCacheTTL)
		r.traceIngest.mu.Unlock()
		return true
	case http.StatusUnauthorized:
		unauthorizedBoardRequest(w)
		return false
	case http.StatusForbidden, http.StatusNotFound:
		writeTraceIngestError(w, http.StatusForbidden, "caller is not authorized for this run")
		return false
	default:
		slog.Warn("unexpected status verifying trace-events caller", "run", runName, "status", resp.StatusCode)
		writeTraceIngestError(w, http.StatusServiceUnavailable, "run caller verification unavailable")
		return false
	}
}

func writeTraceIngestError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
