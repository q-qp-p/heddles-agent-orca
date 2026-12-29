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
	"time"
)

// TranscriptEvent is a HarnessEvent enriched with a deterministic eventId and
// source tag suitable for POST /v1/trace-events deduplication.
type TranscriptEvent struct {
	Type    string `json:"type"`
	EventID string `json:"eventId,omitempty"`
	Source  string `json:"source,omitempty"`
	HarnessEvent
}

type agyTranscriptEntry struct {
	StepIndex       int             `json:"step_index"`
	Type            string          `json:"type"`
	CreatedAt       string          `json:"created_at"`
	Model           string          `json:"model"`
	Thinking        string          `json:"thinking"`
	Text            string          `json:"text"`
	InputTokens     int64           `json:"input_tokens"`
	OutputTokens    int64           `json:"output_tokens"`
	ThinkingTokens  int64           `json:"thinking_tokens"`
	CacheReadTokens int64           `json:"cache_read_tokens"`
	ToolCalls       []agyTranscript `json:"tool_calls"`
}

type agyTranscript struct {
	ID   string          `json:"id"`
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

// ParseAgyTranscript reads lines from an agy `transcript.jsonl` file and emits
// structured TranscriptEvents (thinking, resolved model, step timestamps, and
// tool/MCP calls) honoring opts.ThinkingMode (defaulting to ThinkingTokensOnly).
func ParseAgyTranscript(conversationID, data string, opts HarnessParseOptions) []TranscriptEvent {
	thinkingMode := NormalizeThinkingMode(opts.ThinkingMode)
	var out []TranscriptEvent
	for i, raw := range strings.Split(data, "\n") {
		raw = strings.TrimSpace(raw)
		if raw == "" || !strings.HasPrefix(raw, "{") {
			continue
		}
		var e agyTranscriptEntry
		if json.Unmarshal([]byte(raw), &e) != nil {
			continue
		}
		if e.Type != "PLANNER_RESPONSE" {
			continue
		}
		var ts *time.Time
		if e.CreatedAt != "" {
			if parsed, err := time.Parse(time.RFC3339Nano, e.CreatedAt); err == nil {
				ts = &parsed
			}
		}
		stepID := e.StepIndex
		if stepID == 0 {
			stepID = i + 1
		}
		prefix := fmt.Sprintf("agy:%s:step-%d", conversationID, stepID)

		if thinkingMode != ThinkingOff && (strings.TrimSpace(e.Thinking) != "" || e.ThinkingTokens > 0) {
			ev := HarnessEvent{
				Time:           ts,
				Harness:        HarnessAgy,
				Kind:           HarnessThinking,
				Model:          e.Model,
				ThinkingTokens: e.ThinkingTokens,
			}
			if thinkingMode == ThinkingSummary {
				ev.Text = truncateText(e.Thinking)
			} else {
				ev.ThinkingRedacted = true
			}
			out = append(out, TranscriptEvent{
				Type:         "harness",
				EventID:      prefix + ":thinking",
				Source:       "transcript",
				HarnessEvent: ev,
			})
		}

		for j, tc := range e.ToolCalls {
			mcp := parseAgyMCPTool(tc.Name, tc.Args)
			cat := classifyToolCategory(tc.Name, mcp)
			callID := tc.ID
			if callID == "" {
				callID = fmt.Sprintf("step-%d-call-%d", stepID, j)
			}
			ev := HarnessEvent{
				Time:      ts,
				Harness:   HarnessAgy,
				Kind:      HarnessToolUse,
				Category:  cat,
				MCP:       mcp,
				Model:     e.Model,
				Tool:      tc.Name,
				ToolUseID: callID,
				Input:     truncateText(compactJSON(tc.Args)),
			}
			out = append(out, TranscriptEvent{
				Type:         "harness",
				EventID:      fmt.Sprintf("%s:tool_use:%s", prefix, callID),
				Source:       "transcript",
				HarnessEvent: ev,
			})
		}
	}
	return out
}
