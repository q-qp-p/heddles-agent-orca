package openshell

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestParseClaudeStream_RealRun(t *testing.T) {
	raw, err := os.ReadFile("testdata/claude-stream.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	events, consumed := ParseClaudeStream(string(raw), 0)
	if consumed != 6 {
		t.Fatalf("consumed %d lines, want 6", consumed)
	}
	kinds := make([]string, 0, len(events))
	for _, e := range events {
		kinds = append(kinds, e.Kind)
	}
	want := "init tool_use rate_limit tool_result message result"
	if got := strings.Join(kinds, " "); got != want {
		t.Fatalf("kinds = %q, want %q", got, want)
	}
	use, res, last := events[1], events[3], events[5]
	if use.Tool != "Bash" || !strings.Contains(use.Input, `"command":"echo hello && ls /sandbox"`) {
		t.Errorf("tool_use = %+v", use)
	}
	if res.ToolUseID != use.ToolUseID || res.Text != "hello" || res.IsError {
		t.Errorf("tool_result = %+v, want it to answer %s", res, use.ToolUseID)
	}
	if rl := events[2]; rl.Status != "allowed" || rl.Utilization["five_hour"] != 0.11 || rl.Utilization["seven_day"] != 0.39 {
		t.Errorf("rate_limit = %+v", rl)
	}
	if last.Turns != 2 || last.Usage == nil || last.Usage.OutputTokens != 94 || last.Usage.CacheReadTokens != 29844 || last.Model != "claude-sonnet-5-5" {
		t.Errorf("result = %+v", last)
	}
}

func TestParseClaudeStream_Resumes(t *testing.T) {
	raw, _ := os.ReadFile("testdata/claude-stream.jsonl")
	lines := strings.SplitAfter(string(raw), "\n")
	first := strings.Join(lines[:3], "")
	ev1, n1 := ParseClaudeStream(first, 0)
	ev2, n2 := ParseClaudeStream(string(raw), n1)
	if n1 != 3 || n2 != 6 || len(ev1)+len(ev2) != 6 {
		t.Fatalf("n1=%d n2=%d events=%d+%d", n1, n2, len(ev1), len(ev2))
	}
}

func TestParseClaudeStream_PartialLastLine(t *testing.T) {
	raw, _ := os.ReadFile("testdata/claude-stream.jsonl")
	lines := strings.SplitAfter(string(raw), "\n")
	partial := lines[0] + lines[1][:40] // second line cut mid-write
	_, n := ParseClaudeStream(partial, 0)
	if n != 1 {
		t.Fatalf("consumed %d, want 1: the half-written line must wait", n)
	}
}

func TestParseClaudeStream_IgnoresNoise(t *testing.T) {
	events, n := ParseClaudeStream("warning: something\n{\"type\":\"result\",\"num_turns\":1}\n", 0)
	if n != 2 || len(events) != 1 || events[0].Kind != HarnessResult {
		t.Fatalf("n=%d events=%+v", n, events)
	}
}

func TestParseClaudeStream_BlockResult(t *testing.T) {
	line := `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","is_error":true,"content":[{"type":"text","text":"boom"}]}]}}` + "\n"
	events, _ := ParseClaudeStream(line, 0)
	if len(events) != 1 || events[0].Text != "boom" || !events[0].IsError {
		t.Fatalf("events = %+v", events)
	}
}

func TestClaudeResult(t *testing.T) {
	raw, _ := os.ReadFile("testdata/claude-stream.jsonl")
	text, isErr, ok := ClaudeResult(string(raw))
	if !ok || isErr || !strings.HasPrefix(text, "Done. The command printed") {
		t.Fatalf("ClaudeResult = %q, %v, %v", text, isErr, ok)
	}
	lines := strings.SplitAfter(string(raw), "\n")
	if _, _, ok := ClaudeResult(strings.Join(lines[:5], "")); ok {
		t.Fatal("a stream without its result line must report ok=false")
	}
	_, isErr, ok = ClaudeResult(`{"type":"result","is_error":true,"result":"boom"}` + "\n")
	if !ok || !isErr {
		t.Fatalf("an error result: isErr=%v ok=%v", isErr, ok)
	}
}

func TestParseClaudeStream_UntimedStepsTakeNeighbourTime(t *testing.T) {
	raw, _ := os.ReadFile("testdata/claude-stream.jsonl")
	events, _ := ParseClaudeStream(string(raw), 0)
	// init, tool_use, rate_limit, tool_result, message, result
	for i, e := range events {
		if e.Time == nil || e.Time.IsZero() {
			t.Fatalf("event %d (%s) has no time", i, e.Kind)
		}
	}
	if !events[0].Time.Equal(*events[1].Time) {
		t.Errorf("init time %v, want the next step's %v", events[0].Time, events[1].Time)
	}
	if !events[2].Time.Equal(*events[1].Time) {
		t.Errorf("rate_limit time %v, want the previous step's %v", events[2].Time, events[1].Time)
	}
	if !events[5].Time.Equal(*events[4].Time) {
		t.Errorf("result time %v, want the previous step's %v", events[5].Time, events[4].Time)
	}
	// A read with no timestamped step at all leaves times unset.
	only, _ := ParseClaudeStream(`{"type":"result","num_turns":1}`+"\n", 0)
	if only[0].Time != nil {
		t.Errorf("a lone result got a time: %v", only[0].Time)
	}
	b, _ := json.Marshal(only[0])
	if strings.Contains(string(b), `"time"`) {
		t.Errorf("unset time must be omitted: %s", b)
	}
}

func TestParseClaudeStream_ThinkingAndMCP(t *testing.T) {
	const srv, toolName = "scm", "list_prs"
	stream := strings.Join([]string{
		`{"type":"system","subtype":"init","model":"claude-sonnet-5-5","session_id":"s-1"}`,
		`{"type":"assistant","timestamp":"2026-11-05T18:39:19.000Z","parent_tool_use_id":"parent-1","message":{"content":[{"type":"thinking","thinking":"secret chain of thought"},{"type":"tool_use","id":"tu-1","name":"mcp__` + srv + `__` + toolName + `","input":{"repo":"acme/repo"}}],"usage":{"input_tokens":10,"output_tokens":20,"thinking_tokens":42}}}`,
		`{"type":"user","timestamp":"2026-11-05T18:39:20.000Z","parent_tool_use_id":"parent-1","message":{"content":[{"type":"tool_result","tool_use_id":"tu-1","content":"[]","is_error":false}]}}`,
		`{"type":"result","result":"done","num_turns":1,"usage":{"input_tokens":10,"output_tokens":20,"thinking_tokens":42}}`,
	}, "\n") + "\n"

	// Default mode is tokens_only: thinking text is withheld, token count kept.
	events, consumed := ParseClaudeStream(stream, 0)
	if consumed != 4 || len(events) != 5 {
		t.Fatalf("consumed=%d events=%+v", consumed, events)
	}
	think, use, res, done := events[1], events[2], events[3], events[4]
	if think.Kind != HarnessThinking || think.ThinkingTokens != 42 || !think.ThinkingRedacted || think.Text != "" {
		t.Errorf("tokens_only thinking = %+v", think)
	}
	if use.Kind != HarnessToolUse || use.Category != HarnessCategoryMCP || use.MCP == nil || use.MCP.Server != srv || use.MCP.Tool != toolName || use.ParentToolUseID != "parent-1" {
		t.Errorf("mcp tool_use = %+v", use)
	}
	if res.Kind != HarnessToolRes || res.Category != HarnessCategoryMCP || res.MCP == nil || res.MCP.Server != srv || res.MCP.Tool != toolName || res.Tool != "mcp__"+srv+"__"+toolName {
		t.Errorf("mcp tool_result = %+v", res)
	}
	if done.Usage == nil || done.Usage.ThinkingTokens != 42 {
		t.Errorf("result thinking tokens = %+v", done.Usage)
	}

	// Summary mode keeps truncated thinking text.
	summaryEvents, _ := ParseClaudeStreamWithOptions(stream, 0, HarnessParseOptions{ThinkingMode: ThinkingSummary}, nil)
	if len(summaryEvents) != 5 || summaryEvents[1].Text != "secret chain of thought" || summaryEvents[1].ThinkingRedacted {
		t.Errorf("summary thinking = %+v", summaryEvents)
	}

	// Off mode omits thinking events completely.
	offEvents, _ := ParseClaudeStreamWithOptions(stream, 0, HarnessParseOptions{ThinkingMode: ThinkingOff}, nil)
	if len(offEvents) != 4 {
		t.Fatalf("off mode events = %d, want 4: %+v", len(offEvents), offEvents)
	}
	for _, e := range offEvents {
		if e.Kind == HarnessThinking {
			t.Errorf("thinking emitted in off mode: %+v", e)
		}
	}
}

func TestParseClaudeMCPTool(t *testing.T) {
	cases := map[string]*HarnessMCP{
		"mcp__scm__list_prs":            {Server: "scm", Tool: "list_prs"},
		"mcp__home_assistant__get_item": {Server: "home_assistant", Tool: "get_item"},
		"mcp__a__b__c":                  {Server: "a", Tool: "b__c"},
		"Bash":                          nil,
		"mcp__broken":                   nil,
		"mcp____tool":                   nil,
	}
	for in, want := range cases {
		got := parseClaudeMCPTool(in)
		if (got == nil) != (want == nil) || (got != nil && *got != *want) {
			t.Errorf("parseClaudeMCPTool(%q) = %+v, want %+v", in, got, want)
		}
	}
}
