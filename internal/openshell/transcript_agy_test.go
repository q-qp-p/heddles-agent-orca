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
	"strings"
	"testing"
)

func TestParseAgyTranscript(t *testing.T) {
	const srv, toolName = "scm", "list_prs"
	transcript := strings.Join([]string{
		`{"step_index":1,"type":"USER_INPUT","created_at":"2026-12-17T20:00:00Z","text":"check PRs"}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","created_at":"2026-12-17T20:00:01.250Z","model":"gemini-pro","thinking":"inspect open PRs first","thinking_tokens":77,"tool_calls":[{"id":"c1","name":"call_mcp_tool","args":{"ServerName":"` + srv + `","ToolName":"` + toolName + `","Arguments":{"repo":"acme/repo"}}}]}`,
	}, "\n") + "\n"

	// Default tokens_only omits thinking text while keeping model, timestamp, and token count.
	evs := ParseAgyTranscript("conv-1", transcript, HarnessParseOptions{})
	if len(evs) != 2 {
		t.Fatalf("events = %d, want 2: %+v", len(evs), evs)
	}
	if evs[0].Kind != HarnessThinking || evs[0].Model != "gemini-pro" || evs[0].ThinkingTokens != 77 || !evs[0].ThinkingRedacted || evs[0].Text != "" || evs[0].Time == nil {
		t.Errorf("thinking = %+v", evs[0])
	}
	if evs[0].EventID != "agy:conv-1:step-2:thinking" || evs[0].Source != "transcript" {
		t.Errorf("thinking metadata = %+v", evs[0])
	}
	if evs[1].Kind != HarnessToolUse || evs[1].Category != HarnessCategoryMCP || evs[1].MCP == nil || evs[1].MCP.Server != srv || evs[1].MCP.Tool != toolName {
		t.Errorf("mcp tool_use = %+v", evs[1])
	}

	// Summary mode preserves truncated thinking text.
	summary := ParseAgyTranscript("conv-1", transcript, HarnessParseOptions{ThinkingMode: ThinkingSummary})
	if len(summary) != 2 || summary[0].Text != "inspect open PRs first" || summary[0].ThinkingRedacted {
		t.Errorf("summary = %+v", summary)
	}

	// Off mode omits thinking events.
	off := ParseAgyTranscript("conv-1", transcript, HarnessParseOptions{ThinkingMode: ThinkingOff})
	if len(off) != 1 || off[0].Kind != HarnessToolUse {
		t.Errorf("off = %+v", off)
	}
}
