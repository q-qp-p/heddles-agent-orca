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

// The Claude Code CLI run with --output-format stream-json --verbose prints one
// JSON object per line: a system init, assistant messages (thinking, text and
// tool_use blocks), user messages (tool_result blocks), rate_limit_event lines
// and a final result. The sandbox supervisor sees only network connections, so
// this stream is where a harness run shows what the agent did: its reasoning,
// its tool and MCP calls, their results, its token usage and how much of the
// subscription it has used.

import (
	"encoding/json"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// HarnessClaudeCode names the Claude Code CLI harness.
const HarnessClaudeCode = "claude-code"

// Harness event kinds.
const (
	HarnessInit      = "init"
	HarnessMessage   = "message"
	HarnessThinking  = "thinking"
	HarnessToolUse   = "tool_use"
	HarnessToolRes   = "tool_result"
	HarnessResult    = "result"
	HarnessRateLimit = "rate_limit"
)

// Harness tool categories.
const (
	HarnessCategoryBuiltin  = "builtin"
	HarnessCategoryMCP      = "mcp"
	HarnessCategorySubagent = "subagent"
)

// maxHarnessText bounds the text, tool input and tool result kept per event.
const maxHarnessText = 2000

// HarnessMCP identifies the MCP server and tool invoked by a harness tool step.
type HarnessMCP struct {
	Server string `json:"server"`
	Tool   string `json:"tool"`
}

// HarnessUsage is a run's token usage as the CLI reports it.
type HarnessUsage struct {
	InputTokens         int64 `json:"inputTokens"`
	OutputTokens        int64 `json:"outputTokens"`
	ThinkingTokens      int64 `json:"thinkingTokens,omitempty"`
	CacheReadTokens     int64 `json:"cacheReadTokens,omitempty"`
	CacheCreationTokens int64 `json:"cacheCreationTokens,omitempty"`
}

// HarnessEvent is one thing the harness did, read from its output stream.
type HarnessEvent struct {
	// Time is when the CLI reported the step. A step the CLI does not timestamp takes
	// its neighbour's time; Time is nil only when no step in the read has one.
	Time *time.Time `json:"time,omitempty"`
	// Harness is the resolved CLI harness that emitted this event (claude-code, agy, codex).
	Harness string `json:"harness,omitempty"`
	Kind    string `json:"kind"`
	// Category classifies tool_use / tool_result events: "mcp", "builtin", or "subagent".
	Category string `json:"category,omitempty"`
	// MCP identifies the server and tool when Category is "mcp".
	MCP *HarnessMCP `json:"mcp,omitempty"`
	// Model is the model that answered (init, result).
	Model string `json:"model,omitempty"`
	// Tool and ToolUseID identify a tool call; a tool_result carries the ID of
	// the call it answers.
	Tool            string `json:"tool,omitempty"`
	ToolUseID       string `json:"toolUseId,omitempty"`
	ParentToolUseID string `json:"parentToolUseId,omitempty"`
	// Input is the tool call's input as compact JSON, truncated.
	Input string `json:"input,omitempty"`
	// Text is a message, thinking summary (when enabled), tool result, or final result, truncated.
	Text    string `json:"text,omitempty"`
	IsError bool   `json:"isError,omitempty"`
	// ThinkingTokens and ThinkingRedacted describe thinking steps.
	ThinkingTokens   int64 `json:"thinkingTokens,omitempty"`
	ThinkingRedacted bool  `json:"thinkingRedacted,omitempty"`
	// Result (and timed tool/thinking) events.
	Turns      int           `json:"turns,omitempty"`
	DurationMS int64         `json:"durationMs,omitempty"`
	CostUSD    float64       `json:"costUsd,omitempty"` // list-price equivalent, not what a subscription bills
	Usage      *HarnessUsage `json:"usage,omitempty"`
	// RateLimit events only: the status of the limit that applies and the share
	// of each subscription window used (0 to 1), keyed by window, e.g. five_hour.
	Status      string             `json:"status,omitempty"`
	Utilization map[string]float64 `json:"utilization,omitempty"`
}

type streamLine struct {
	Type            string    `json:"type"`
	Subtype         string    `json:"subtype"`
	Model           string    `json:"model"`
	ParentToolUseID string    `json:"parent_tool_use_id"`
	Timestamp       time.Time `json:"timestamp"`
	Message         struct {
		Content json.RawMessage `json:"content"`
		Usage   *streamUsage    `json:"usage"`
	} `json:"message"`
	// result
	IsError      bool                       `json:"is_error"`
	Result       string                     `json:"result"`
	NumTurns     int                        `json:"num_turns"`
	DurationMS   int64                      `json:"duration_ms"`
	TotalCostUSD float64                    `json:"total_cost_usd"`
	Usage        *streamUsage               `json:"usage"`
	ModelUsage   map[string]json.RawMessage `json:"modelUsage"`
	// rate_limit_event
	RateLimit *struct {
		Status  string `json:"status"`
		Type    string `json:"rateLimitType"`
		Windows map[string]struct {
			Utilization float64 `json:"utilization"`
		} `json:"unifiedWindows"`
	} `json:"rate_limit_info"`
}

type streamUsage struct {
	InputTokens         int64 `json:"input_tokens"`
	OutputTokens        int64 `json:"output_tokens"`
	ThinkingTokens      int64 `json:"thinking_tokens"`
	CacheReadTokens     int64 `json:"cache_read_input_tokens"`
	CacheCreationTokens int64 `json:"cache_creation_input_tokens"`
}

type contentBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	Name      string          `json:"name"`
	ID        string          `json:"id"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

// ParseClaudeStream reads the harness events in logs after the first skip
// lines using default options (ThinkingTokensOnly).
func ParseClaudeStream(logs string, skip int) (events []HarnessEvent, consumed int) {
	return ParseClaudeStreamWithOptions(logs, skip, HarnessParseOptions{}, nil)
}

// ParseClaudeStreamWithOptions reads the harness events in logs after the first
// skip lines. Tool metadata from earlier lines is still tracked so tool_result
// blocks after skip inherit tool name and MCP attribution.
func ParseClaudeStreamWithOptions(logs string, skip int, opts HarnessParseOptions, state *HarnessStreamState) (events []HarnessEvent, consumed int) {
	thinkingMode := NormalizeThinkingMode(opts.ThinkingMode)
	toolMeta := map[string]HarnessToolMeta{}
	if state != nil {
		if state.ToolMeta == nil {
			state.ToolMeta = map[string]HarnessToolMeta{}
		}
		toolMeta = state.ToolMeta
	}

	lines := strings.Split(logs, "\n")
	for i, raw := range lines {
		last := i == len(lines)-1
		raw = strings.TrimSpace(raw)
		if last && raw == "" {
			break // the logs ended with a newline
		}
		var l streamLine
		err := json.Unmarshal([]byte(raw), &l)
		if err != nil && last {
			break // possibly incomplete
		}
		consumed = i + 1
		if err != nil {
			continue
		}
		evs := eventsOf(&l, thinkingMode, toolMeta)
		if i >= skip {
			events = append(events, evs...)
		}
	}
	if consumed < skip {
		consumed = skip
	}
	fillNeighbourTimes(events)
	return events, consumed
}

// fillNeighbourTimes gives the steps the CLI does not timestamp (init, rate_limit,
// result) the time of the step before them, or of the one after for those at the
// start. Left blank they would show when the operator read them, which can be ten
// seconds after the step and sorts them out of order against their neighbours.
func fillNeighbourTimes(events []HarnessEvent) {
	var prev *time.Time
	for i := range events {
		if events[i].Time != nil {
			prev = events[i].Time
		} else if prev != nil {
			t := *prev
			events[i].Time = &t
		}
	}
	var next *time.Time
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Time != nil {
			next = events[i].Time
		} else if next != nil {
			t := *next
			events[i].Time = &t
		}
	}
}

func eventsOf(l *streamLine, thinkingMode string, toolMeta map[string]HarnessToolMeta) []HarnessEvent {
	switch l.Type {
	case "system":
		if l.Subtype == "init" {
			return []HarnessEvent{{Harness: HarnessClaudeCode, Kind: HarnessInit, Model: l.Model}}
		}
	case "assistant", "user":
		return blockEvents(l, thinkingMode, toolMeta)
	case "result":
		ev := HarnessEvent{
			Harness: HarnessClaudeCode, Kind: HarnessResult, Text: truncateText(l.Result), IsError: l.IsError,
			Turns: l.NumTurns, DurationMS: l.DurationMS, CostUSD: l.TotalCostUSD,
		}
		if u := l.Usage; u != nil {
			ev.Usage = &HarnessUsage{
				InputTokens:         u.InputTokens,
				OutputTokens:        u.OutputTokens,
				ThinkingTokens:      u.ThinkingTokens,
				CacheReadTokens:     u.CacheReadTokens,
				CacheCreationTokens: u.CacheCreationTokens,
			}
		}
		models := make([]string, 0, len(l.ModelUsage))
		for m := range l.ModelUsage {
			models = append(models, m)
		}
		sort.Strings(models)
		if len(models) > 0 {
			ev.Model = models[0]
		}
		return []HarnessEvent{ev}
	case "rate_limit_event":
		if rl := l.RateLimit; rl != nil {
			ev := HarnessEvent{Harness: HarnessClaudeCode, Kind: HarnessRateLimit, Status: rl.Status, Utilization: map[string]float64{}}
			for w, v := range rl.Windows {
				ev.Utilization[w] = v.Utilization
			}
			return []HarnessEvent{ev}
		}
	}
	return nil
}

func blockEvents(l *streamLine, thinkingMode string, toolMeta map[string]HarnessToolMeta) []HarnessEvent {
	var blocks []contentBlock
	if json.Unmarshal(l.Message.Content, &blocks) != nil {
		return nil // a plain-string user prompt
	}
	var msgThinkingTokens int64
	if l.Message.Usage != nil {
		msgThinkingTokens = l.Message.Usage.ThinkingTokens
	}
	var out []HarnessEvent
	for _, b := range blocks {
		ev := HarnessEvent{Harness: HarnessClaudeCode, ParentToolUseID: l.ParentToolUseID}
		if !l.Timestamp.IsZero() {
			t := l.Timestamp
			ev.Time = &t
		}
		switch b.Type {
		case "thinking":
			if thinkingMode == ThinkingOff {
				continue
			}
			rawThinking := b.Thinking
			if rawThinking == "" {
				rawThinking = b.Text
			}
			if strings.TrimSpace(rawThinking) == "" && msgThinkingTokens == 0 {
				continue
			}
			ev.Kind = HarnessThinking
			ev.ThinkingTokens = msgThinkingTokens
			if thinkingMode == ThinkingSummary {
				ev.Text = truncateText(rawThinking)
			} else {
				ev.ThinkingRedacted = true
			}
		case "text":
			if strings.TrimSpace(b.Text) == "" {
				continue
			}
			ev.Kind, ev.Text = HarnessMessage, truncateText(b.Text)
		case "tool_use":
			mcp := parseClaudeMCPTool(b.Name)
			cat := classifyToolCategory(b.Name, mcp)
			ev.Kind, ev.Tool, ev.ToolUseID = HarnessToolUse, b.Name, b.ID
			ev.Category, ev.MCP = cat, mcp
			ev.Input = truncateText(compactJSON(b.Input))
			if b.ID != "" {
				toolMeta[b.ID] = HarnessToolMeta{Tool: b.Name, Category: cat, MCP: mcp}
			}
		case "tool_result":
			ev.Kind, ev.ToolUseID, ev.IsError = HarnessToolRes, b.ToolUseID, b.IsError
			ev.Text = truncateText(resultText(b.Content))
			if meta, ok := toolMeta[b.ToolUseID]; ok {
				ev.Tool = meta.Tool
				ev.Category = meta.Category
				if meta.MCP != nil {
					cp := *meta.MCP
					ev.MCP = &cp
				}
			}
		default:
			continue
		}
		out = append(out, ev)
	}
	return out
}

// parseClaudeMCPTool splits Claude Code's `mcp__<server>__<tool>` convention.
func parseClaudeMCPTool(name string) *HarnessMCP {
	rest, ok := strings.CutPrefix(name, "mcp__")
	if !ok {
		return nil
	}
	server, tool, ok := strings.Cut(rest, "__")
	if !ok || server == "" || tool == "" {
		return nil
	}
	return &HarnessMCP{Server: server, Tool: tool}
}

func classifyToolCategory(name string, mcp *HarnessMCP) string {
	if mcp != nil {
		return HarnessCategoryMCP
	}
	switch name {
	case "Task", "Agent", "invoke_subagent", "Subagent":
		return HarnessCategorySubagent
	default:
		return HarnessCategoryBuiltin
	}
}

// resultText flattens a tool result, which is a string or a list of blocks.
func resultText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []contentBlock
	if json.Unmarshal(raw, &blocks) != nil {
		return string(raw)
	}
	var parts []string
	for _, b := range blocks {
		if b.Type == "text" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func compactJSON(raw json.RawMessage) string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return string(raw)
	}
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false) // keep && and < readable in a shell command
	_ = enc.Encode(v)
	return strings.TrimSpace(b.String())
}

func truncateText(s string) string {
	if len(s) <= maxHarnessText {
		return s
	}
	cut := maxHarnessText
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

// ClaudeResult returns what the CLI's final result line says: the answer, or
// the error when isError is set. ok is false while the stream has no result
// line, as when the CLI was killed.
func ClaudeResult(logs string) (text string, isError, ok bool) {
	events, _ := ParseClaudeStream(logs, 0)
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Kind == HarnessResult {
			return events[i].Text, events[i].IsError, true
		}
	}
	return "", false, false
}
