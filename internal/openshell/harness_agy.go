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
	"fmt"
	"strings"
)

// HarnessAgy names the Antigravity CLI (`agy`) harness.
const HarnessAgy = "agy"

// agyEventResult is the stream-json event that carries the final result.
const agyEventResult = "result"

// agyLine is one line of `agy -p --output-format stream-json`, or the single
// envelope `--output-format json` prints. The envelope has no "event" key and
// carries the result's fields at the top level, which the embedded agyResult
// picks up.
type agyLine struct {
	agyResult
	Event      string     `json:"event"`
	Init       *agyInit   `json:"init"`
	StepUpdate *agyStep   `json:"step_update"`
	Result     *agyResult `json:"result"`
}

type agyInit struct {
	CWD            string `json:"cwd"`
	PermissionMode string `json:"permission_mode"`
}

type agyStep struct {
	StepIndex       int       `json:"step_index"`
	State           string    `json:"state"`
	StepType        string    `json:"step_type"`
	ToolName        string    `json:"tool_name"`
	DurationSeconds float64   `json:"duration_seconds"`
	Usage           *agyUsage `json:"usage"`
	ToolInfo        *struct {
		Name       string          `json:"name"`
		Parameters json.RawMessage `json:"parameters"`
		Output     string          `json:"output"`
	} `json:"tool_info"`
	TextDelta string `json:"text_delta"`
}

type agyResult struct {
	ConversationID  string    `json:"conversation_id"`
	Status          string    `json:"status"`
	Response        string    `json:"response"`
	Error           string    `json:"error"`
	DurationSeconds float64   `json:"duration_seconds"`
	NumTurns        int       `json:"num_turns"`
	Usage           *agyUsage `json:"usage"`
}

type agyUsage struct {
	InputTokens     int64 `json:"input_tokens"`
	OutputTokens    int64 `json:"output_tokens"`
	ThinkingTokens  int64 `json:"thinking_tokens"`
	CacheReadTokens int64 `json:"cache_read_tokens"`
}

// ParseAgyStream reads the harness events in logs after the first skip lines,
// like ParseClaudeStream, for the Antigravity CLI using default options
// (ThinkingTokensOnly).
func ParseAgyStream(logs string, skip int) (events []HarnessEvent, consumed int) {
	return ParseAgyStreamWithOptions(logs, skip, HarnessParseOptions{}, nil)
}

// ParseAgyStreamWithOptions reads the harness events in logs after the first
// skip lines for the Antigravity CLI, honoring thinking capture options and
// optional cross-chunk state.
func ParseAgyStreamWithOptions(logs string, skip int, opts HarnessParseOptions, state *HarnessStreamState) (events []HarnessEvent, consumed int) {
	thinkingMode := NormalizeThinkingMode(opts.ThinkingMode)
	lines := strings.Split(logs, "\n")
	text := map[int]*strings.Builder{} // an agent_response's text so far, by step
	called := map[int]bool{}           // tool steps whose tool_use was emitted
	if state != nil {
		for idx, partial := range state.AgyPendingText {
			b := &strings.Builder{}
			b.WriteString(partial)
			text[idx] = b
		}
		if state.AgyCalledTools == nil {
			state.AgyCalledTools = map[int]bool{}
		}
		called = state.AgyCalledTools
	}
	for i, raw := range lines {
		last := i == len(lines)-1
		raw = strings.TrimSpace(raw)
		if last && raw == "" {
			break // the logs ended with a newline
		}
		var l agyLine
		err := json.Unmarshal([]byte(raw), &l)
		if err != nil && last {
			break // possibly incomplete
		}
		consumed = i + 1
		if err != nil {
			continue
		}
		evs := agyEvents(&l, thinkingMode, text, called)
		if i >= skip {
			events = append(events, evs...)
		}
	}
	if state != nil {
		pending := map[int]string{}
		for idx, b := range text {
			if b.Len() > 0 {
				pending[idx] = b.String()
			}
		}
		state.AgyPendingText = pending
	}
	if consumed < skip {
		consumed = skip
	}
	fillNeighbourTimes(events)
	return events, consumed
}

func agyEvents(l *agyLine, thinkingMode string, text map[int]*strings.Builder, called map[int]bool) []HarnessEvent {
	switch {
	case l.Event == HarnessInit && l.Init != nil:
		t := "cwd " + l.Init.CWD
		if l.Init.PermissionMode != "" {
			t += ", permission mode " + l.Init.PermissionMode
		}
		return []HarnessEvent{{Harness: HarnessAgy, Kind: HarnessInit, Text: truncateText(t)}}
	case l.Event == "step_update" && l.StepUpdate != nil:
		return agyStepEvents(l.StepUpdate, thinkingMode, text, called)
	case l.Event == agyEventResult && l.Result != nil:
		return []HarnessEvent{agyResultEvent(l.Result)}
	case l.Event == "" && l.Status != "":
		// The --output-format json envelope.
		return []HarnessEvent{agyResultEvent(&l.agyResult)}
	}
	return nil
}

func agyStepEvents(s *agyStep, thinkingMode string, text map[int]*strings.Builder, called map[int]bool) []HarnessEvent {
	active := strings.EqualFold(s.State, "ACTIVE")
	switch s.StepType {
	case "tool":
		name, input, output := s.ToolName, "", ""
		var rawParams json.RawMessage
		if s.ToolInfo != nil {
			if name == "" {
				name = s.ToolInfo.Name
			}
			if len(s.ToolInfo.Parameters) > 0 {
				rawParams = s.ToolInfo.Parameters
				input = truncateText(compactJSON(s.ToolInfo.Parameters))
			}
			output = s.ToolInfo.Output
		}
		mcp := parseAgyMCPTool(name, rawParams)
		cat := classifyToolCategory(name, mcp)
		id := fmt.Sprintf("step-%d", s.StepIndex)
		var out []HarnessEvent
		if !called[s.StepIndex] {
			called[s.StepIndex] = true
			var mcpCopy *HarnessMCP
			if mcp != nil {
				cp := *mcp
				mcpCopy = &cp
			}
			out = append(out, HarnessEvent{
				Harness: HarnessAgy, Kind: HarnessToolUse, Category: cat, MCP: mcpCopy,
				Tool: name, ToolUseID: id, Input: input,
			})
		}
		if !active {
			var mcpCopy *HarnessMCP
			if mcp != nil {
				cp := *mcp
				mcpCopy = &cp
			}
			out = append(out, HarnessEvent{
				Harness: HarnessAgy, Kind: HarnessToolRes, Category: cat, MCP: mcpCopy,
				Tool: name, ToolUseID: id, DurationMS: int64(s.DurationSeconds * 1000),
				Text: truncateText(output), IsError: agyStepFailed(s.State),
			})
		}
		return out
	case "agent_response":
		b := text[s.StepIndex]
		if b == nil {
			b = &strings.Builder{}
			text[s.StepIndex] = b
		}
		b.WriteString(s.TextDelta)
		if active {
			return nil
		}
		msg := strings.TrimSpace(b.String())
		delete(text, s.StepIndex)
		var out []HarnessEvent
		if thinkingMode != ThinkingOff && s.Usage != nil && s.Usage.ThinkingTokens > 0 {
			out = append(out, HarnessEvent{
				Harness:          HarnessAgy,
				Kind:             HarnessThinking,
				ThinkingTokens:   s.Usage.ThinkingTokens,
				ThinkingRedacted: true,
				DurationMS:       int64(s.DurationSeconds * 1000),
			})
		}
		if msg != "" {
			out = append(out, HarnessEvent{Harness: HarnessAgy, Kind: HarnessMessage, Text: truncateText(msg)})
		}
		return out
	}
	return nil // user_input and step types we do not know
}

// parseAgyMCPTool extracts MCP server/tool attribution from agy's lazy MCP
// dispatch tools (call_mcp_tool, list_resources, read_resource).
func parseAgyMCPTool(toolName string, params json.RawMessage) *HarnessMCP {
	if len(params) == 0 {
		return nil
	}
	switch toolName {
	case "call_mcp_tool", "list_resources", "read_resource":
	default:
		return nil
	}
	var p map[string]any
	if json.Unmarshal(params, &p) != nil {
		return nil
	}
	server := firstStringKey(p, "ServerName", "serverName", "server_name", "server")
	if server == "" {
		return nil
	}
	tool := toolName
	if toolName == "call_mcp_tool" {
		if t := firstStringKey(p, "ToolName", "toolName", "tool_name", "tool"); t != "" {
			tool = t
		}
	}
	return &HarnessMCP{Server: server, Tool: tool}
}

func firstStringKey(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// agyStepFailed reports whether a finished step's state says it did not work.
// agy documents DONE as success; the other end states are not documented, so
// match on what they say.
func agyStepFailed(state string) bool {
	s := strings.ToUpper(state)
	return strings.Contains(s, "ERR") || strings.Contains(s, "FAIL") ||
		strings.Contains(s, "DENIED") || strings.Contains(s, "CANCEL")
}

func agyResultEvent(r *agyResult) HarnessEvent {
	t := strings.TrimRight(r.Response, " \t\r\n")
	if t == "" {
		t = r.Error
	}
	ev := HarnessEvent{
		Harness: HarnessAgy, Kind: HarnessResult, Text: truncateText(t), IsError: r.Status != "SUCCESS",
		Turns: r.NumTurns, DurationMS: int64(r.DurationSeconds * 1000),
	}
	if u := r.Usage; u != nil {
		ev.Usage = &HarnessUsage{
			InputTokens:     u.InputTokens,
			OutputTokens:    u.OutputTokens,
			ThinkingTokens:  u.ThinkingTokens,
			CacheReadTokens: u.CacheReadTokens,
		}
	}
	return ev
}

// AgyResult returns what the CLI's final result says: the answer, or the error
// when isError is set. ok is false while the output has no result. Unlike the
// trace text, the answer is not truncated.
func AgyResult(logs string) (text string, isError, ok bool) {
	lines := strings.Split(logs, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		raw := strings.TrimSpace(lines[i])
		if raw == "" {
			continue
		}
		var l agyLine
		if json.Unmarshal([]byte(raw), &l) != nil {
			continue
		}
		var r *agyResult
		switch {
		case l.Event == agyEventResult && l.Result != nil:
			r = l.Result
		case l.Event == "" && l.Status != "":
			r = &l.agyResult
		default:
			continue
		}
		t := strings.TrimRight(r.Response, " \t\r\n")
		if t == "" {
			t = r.Error
		}
		return t, r.Status != "SUCCESS", true
	}
	return "", false, false
}
