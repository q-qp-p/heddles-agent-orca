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

package openshell

import (
	"encoding/json"
	"regexp"
	"strings"
)

// HarnessAuto sniffs the CLI stream format (claude-code, agy, or codex) at
// runtime from its JSON output lines.
const HarnessAuto = "auto"

// Thinking capture modes for harness traces.
const (
	ThinkingOff        = "off"
	ThinkingTokensOnly = "tokens_only"
	ThinkingSummary    = "summary"
)

// HarnessParseOptions configures optional harness stream parsing behavior.
type HarnessParseOptions struct {
	// ThinkingMode controls thinking block capture: "off", "tokens_only"
	// (default when empty), or "summary".
	ThinkingMode string
}

// NormalizeThinkingMode returns a valid thinking capture mode, defaulting empty
// or unrecognized values to ThinkingTokensOnly so reasoning text is never
// persisted unexpectedly.
func NormalizeThinkingMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case ThinkingOff:
		return ThinkingOff
	case ThinkingSummary:
		return ThinkingSummary
	default:
		return ThinkingTokensOnly
	}
}

// HarnessToolMeta remembers the classification of a tool_use call so its
// corresponding tool_result (even in a later incremental chunk) carries the same
// tool name, category, and MCP server/tool attribution.
type HarnessToolMeta struct {
	Tool     string
	Category string
	MCP      *HarnessMCP
}

// HarnessStreamState carries lightweight cross-chunk parser state for
// incremental byte-offset reads of detached job logs.
type HarnessStreamState struct {
	// DetectedHarness caches the harness sniffed for HarnessAuto once recognized.
	DetectedHarness string
	// AgyPendingText buffers in-flight agent_response text_delta chunks by step index.
	AgyPendingText map[int]string
	// AgyCalledTools tracks agy tool step indices whose tool_use event was already emitted.
	AgyCalledTools map[int]bool
	// ToolMeta maps tool_use_id to tool/category/MCP metadata for tool_result attribution.
	ToolMeta map[string]HarnessToolMeta
}

// DetectHarness inspects JSON lines in logs and returns the matching harness
// name (HarnessClaudeCode, HarnessAgy, or HarnessCodex), or "" if no known
// harness event has appeared yet.
func DetectHarness(logs string) string {
	for raw := range strings.SplitSeq(logs, "\n") {
		raw = strings.TrimSpace(raw)
		if !strings.HasPrefix(raw, "{") {
			continue
		}
		var probe struct {
			Type           string `json:"type"`
			Event          string `json:"event"`
			ConversationID string `json:"conversation_id"`
			Status         string `json:"status"`
		}
		if json.Unmarshal([]byte(raw), &probe) != nil {
			continue
		}
		switch {
		case probe.Event == HarnessInit || probe.Event == "step_update" || probe.Event == agyEventResult:
			return HarnessAgy
		case probe.Event == "" && probe.ConversationID != "" && probe.Status != "":
			return HarnessAgy
		case probe.Type == "system" || probe.Type == "assistant" || probe.Type == "user" || probe.Type == "rate_limit_event" || probe.Type == agyEventResult:
			return HarnessClaudeCode
		case probe.Type == "thread.started" || probe.Type == codexEventItemCompleted || probe.Type == "turn.completed":
			return HarnessCodex
		}
	}
	return ""
}

// ResolveHarness resolves configured against logs when configured is HarnessAuto.
func ResolveHarness(configured, logs string) string {
	if configured == HarnessAuto {
		return DetectHarness(logs)
	}
	return configured
}

// ParseHarnessStream reads the events a coding-agent CLI harness printed, by
// harness name, with default options (ThinkingTokensOnly). For a name it does
// not know (or HarnessAuto before a harness line is seen) it returns no events
// and leaves skip unchanged.
func ParseHarnessStream(harness, logs string, skip int) (events []HarnessEvent, consumed int) {
	return ParseHarnessStreamWithOptions(harness, logs, skip, HarnessParseOptions{})
}

// ParseHarnessStreamWithOptions reads the events a coding-agent CLI harness
// printed with explicit capture options.
func ParseHarnessStreamWithOptions(harness, logs string, skip int, opts HarnessParseOptions) (events []HarnessEvent, consumed int) {
	resolved := ResolveHarness(harness, logs)
	switch resolved {
	case HarnessClaudeCode:
		return ParseClaudeStreamWithOptions(logs, skip, opts, nil)
	case HarnessAgy:
		return ParseAgyStreamWithOptions(logs, skip, opts, nil)
	case HarnessCodex:
		return ParseCodexStream(logs, skip)
	}
	return nil, skip
}

// ParseHarnessChunk parses a new incremental chunk of complete lines from a
// detached job log, preserving cross-chunk state in state. When harness is
// HarnessAuto, the detected harness is cached in state.DetectedHarness once seen.
func ParseHarnessChunk(harness, chunk string, state *HarnessStreamState, opts HarnessParseOptions) (resolved string, events []HarnessEvent) {
	if state == nil {
		state = &HarnessStreamState{}
	}
	resolved = harness
	if harness == HarnessAuto {
		if state.DetectedHarness != "" {
			resolved = state.DetectedHarness
		} else if detected := DetectHarness(chunk); detected != "" {
			state.DetectedHarness = detected
			resolved = detected
		} else {
			return "", nil
		}
	}
	switch resolved {
	case HarnessClaudeCode:
		events, _ = ParseClaudeStreamWithOptions(chunk, 0, opts, state)
	case HarnessAgy:
		events, _ = ParseAgyStreamWithOptions(chunk, 0, opts, state)
	case HarnessCodex:
		events, _ = ParseCodexStream(chunk, 0)
	default:
		return "", nil
	}
	return resolved, events
}

// HarnessAnswer returns what a harness CLI's final result says: the answer, or
// the error when isError is set. ok is false for an unknown harness or while
// the output has no result yet.
func HarnessAnswer(harness, logs string) (text string, isError, ok bool) {
	switch ResolveHarness(harness, logs) {
	case HarnessClaudeCode:
		return ClaudeResult(logs)
	case HarnessAgy:
		return AgyResult(logs)
	case HarnessCodex:
		return CodexResult(logs)
	}
	return "", false, false
}

// supervisorLogLine matches a line the OpenShell sandbox supervisor wrote to the
// workload's log, for example
//
//	2026-12-01T21:37:47.765Z WARN openshell_sandbox::process: runtime cgroup pids.max is unlimited
//
// The supervisor shares the main process's log stream, so these lines arrive
// mixed in with what the agent printed.
var supervisorLogLine = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?Z\s+(TRACE|DEBUG|INFO|WARN|ERROR)\s+openshell_sandbox(::[A-Za-z0-9_:]+)?:`)

// StripSupervisorLog removes the sandbox supervisor's own log lines from a
// run's output, leaving what the agent printed. A run's output is what
// automations read, so it must not carry the supervisor's warnings. Lines that
// are not supervisor lines are kept exactly, including a final newline.
func StripSupervisorLog(out string) string {
	if !strings.Contains(out, "openshell_sandbox") {
		return out
	}
	lines := strings.SplitAfter(out, "\n")
	var b strings.Builder
	b.Grow(len(out))
	for _, l := range lines {
		if supervisorLogLine.MatchString(strings.TrimRight(l, "\r\n")) {
			continue
		}
		b.WriteString(l)
	}
	return b.String()
}
