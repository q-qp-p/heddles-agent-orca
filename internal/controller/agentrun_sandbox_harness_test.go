package controller

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	osv1 "github.com/NVIDIA/OpenShell/sdk/go/openshell/v1"

	agentorcav1alpha1 "github.com/heddles/agent-orca/api/v1alpha1"
	"github.com/heddles/agent-orca/internal/openshell"
	"github.com/heddles/agent-orca/internal/state"
)

func TestRecordHarnessEvents(t *testing.T) {
	raw, err := os.ReadFile("../openshell/testdata/claude-stream.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.SplitAfter(string(raw), "\n")

	gw := newStubGateway()
	run, token := gitRun()
	agent := gitAgent()
	agent.Spec.Runtime.Harness = openshell.HarnessClaudeCode
	r, cl := sandboxReconciler(t, gw, run, token, tenantFor(""))
	nop, _ := state.NewStoreFromConfig(state.Config{})
	store := &traceRecorder{Store: nop, events: map[string][]string{}}
	r.StateStore = store
	sb := &osv1.Sandbox{Name: "sb-1"}
	key := "tokens:default:run-1"

	// Half way through the run: the first three lines are out.
	gw.logs = strings.Join(lines[:3], "")
	r.recordHarnessEvents(context.Background(), run, agent, sb)
	if n := len(store.events[key]); n != 3 { // init, tool_use, rate_limit
		t.Fatalf("trace events = %d, want 3: %v", n, store.events[key])
	}
	got := fetchSandboxRun(t, cl, run)
	if got.Status.HarnessLinesSeen != 3 {
		t.Fatalf("watermark = %d, want 3", got.Status.HarnessLinesSeen)
	}

	// The run ends: only the new lines are recorded, none twice.
	gw.logs = string(raw)
	r.recordHarnessEvents(context.Background(), got, agent, sb)
	events := store.events[key]
	if len(events) != 6 {
		t.Fatalf("trace events = %d, want 6", len(events))
	}
	var use, last map[string]any
	_ = json.Unmarshal([]byte(events[1]), &use)
	_ = json.Unmarshal([]byte(events[5]), &last)
	if use["type"] != "harness" || use["kind"] != "tool_use" || use["tool"] != "Bash" {
		t.Errorf("tool_use event = %v", use)
	}
	if last["kind"] != "result" || last["turns"] != float64(2) {
		t.Errorf("result event = %v", last)
	}
	if got := fetchSandboxRun(t, cl, run); got.Status.HarnessLinesSeen != 6 {
		t.Errorf("watermark = %d, want 6", got.Status.HarnessLinesSeen)
	}
}

func TestRecordHarnessEvents_NoHarness(t *testing.T) {
	gw := newStubGateway()
	run, token := gitRun()
	r, _ := sandboxReconciler(t, gw, run, token)
	nop, _ := state.NewStoreFromConfig(state.Config{})
	store := &traceRecorder{Store: nop, events: map[string][]string{}}
	r.StateStore = store
	gw.logs = `{"type":"result","num_turns":1}` + "\n"

	r.recordHarnessEvents(context.Background(), run, gitAgent(), &osv1.Sandbox{Name: "sb-1"})
	if len(store.events) != 0 {
		t.Fatalf("an agent without a harness got trace events: %v", store.events)
	}
}

// Two reconciles can run back to back with the same cached run, before the status
// patch of the first is visible. The second must not record the first's lines again.
func TestRecordHarnessEvents_StaleWatermark(t *testing.T) {
	raw, err := os.ReadFile("../openshell/testdata/claude-stream.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	gw := newStubGateway()
	run, token := gitRun()
	agent := gitAgent()
	agent.Spec.Runtime.Harness = openshell.HarnessClaudeCode
	r, _ := sandboxReconciler(t, gw, run, token)
	nop, _ := state.NewStoreFromConfig(state.Config{})
	store := &traceRecorder{Store: nop, events: map[string][]string{}}
	r.StateStore = store
	gw.logs = strings.SplitAfter(string(raw), "\n")[0] // just the init line
	sb := &osv1.Sandbox{Name: "sb-1"}

	stale := run.DeepCopy() // what the cache still holds: HarnessLinesSeen == 0
	r.recordHarnessEvents(context.Background(), run, agent, sb)
	r.recordHarnessEvents(context.Background(), stale, agent, sb)

	if n := len(store.events["tokens:default:run-1"]); n != 1 {
		t.Fatalf("trace events = %d, want 1: the init line was recorded twice", n)
	}
}

func TestRecordHarnessEvents_ReportsModel(t *testing.T) {
	raw, _ := os.ReadFile("../openshell/testdata/claude-stream.jsonl")
	gw := newStubGateway()
	run, token := gitRun()
	agent := gitAgent()
	agent.Spec.Runtime.Harness = openshell.HarnessClaudeCode
	r, cl := sandboxReconciler(t, gw, run, token, tenantFor(""))
	nop, _ := state.NewStoreFromConfig(state.Config{})
	r.StateStore = &traceRecorder{Store: nop, events: map[string][]string{}}
	gw.logs = string(raw)

	r.recordHarnessEvents(context.Background(), run, agent, &osv1.Sandbox{Name: "sb-1"})

	got := fetchSandboxRun(t, cl, run)
	n := len(got.Status.RoutingDecisions)
	if n != 1 || got.Status.RoutingDecisions[0].Model != "claude-sonnet-5-5" || got.Status.RoutingDecisions[0].Provider != "claude-code" {
		t.Fatalf("routing decisions = %+v, want the CLI's model once", got.Status.RoutingDecisions)
	}
}

func TestCheckSandboxProgress_HarnessOutputIsTheResult(t *testing.T) {
	raw, _ := os.ReadFile("../openshell/testdata/claude-stream.jsonl")
	gw := newStubGateway()
	gw.logs = string(raw)
	run := sandboxedRun(t, gw)
	sb := gw.sandboxes[run.Status.SandboxName]
	sb.Status.Phase = osv1.SandboxCompleted
	exit := int32(0)
	sb.Status.ExitCode = &exit
	r, cl := sandboxReconciler(t, gw, run)
	agent := sandboxedAgent()
	agent.Spec.Runtime.Harness = openshell.HarnessClaudeCode

	if _, err := r.checkProgress(context.Background(), run, agent); err != nil {
		t.Fatalf("checkProgress: %v", err)
	}

	got := fetchSandboxRun(t, cl, run)
	if got.Status.Phase != agentorcav1alpha1.AgentRunPhaseSucceeded {
		t.Fatalf("phase = %s", got.Status.Phase)
	}
	if !strings.HasPrefix(got.Status.Output, "Done. The command printed") || strings.Contains(got.Status.Output, `"type"`) {
		t.Fatalf("output = %q, want the CLI's answer, not its stream", got.Status.Output)
	}
}

const supervisorNoise = "2026-12-01T21:37:47.765Z WARN openshell_sandbox::process: runtime cgroup pids.max is unlimited; configure the compute driver or container runtime to enforce a PID limit\n" +
	"2026-12-01T21:37:48.010Z WARN openshell_sandbox::network_broker: sandbox network notification denied (tid=91, syscall=49): Permission denied (os error 13)\n"

func TestRecordHarnessEvents_Agy(t *testing.T) {
	raw, err := os.ReadFile("../openshell/testdata/agy-stream.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	gw := newStubGateway()
	run, token := gitRun()
	agent := gitAgent()
	agent.Spec.Runtime.Harness = openshell.HarnessAgy
	r, cl := sandboxReconciler(t, gw, run, token, tenantFor(""))
	nop, _ := state.NewStoreFromConfig(state.Config{})
	store := &traceRecorder{Store: nop, events: map[string][]string{}}
	r.StateStore = store
	// The supervisor's lines come first, as in a real sandbox log.
	gw.logs = supervisorNoise + string(raw)

	r.recordHarnessEvents(context.Background(), run, agent, &osv1.Sandbox{Name: "sb-1"})

	events := store.events["tokens:default:run-1"]
	if len(events) != 7 { // init, thinking, tool_use, tool_result, thinking, message, result
		t.Fatalf("trace events = %d, want 7: %v", len(events), events)
	}
	if !strings.Contains(events[1], `"kind":"thinking"`) || !strings.Contains(events[1], `"thinkingTokens":55`) ||
		!strings.Contains(events[2], `"tool":"read_file"`) || !strings.Contains(events[6], `"kind":"result"`) {
		t.Errorf("events = %v", events)
	}
	got := fetchSandboxRun(t, cl, run)
	if got.Status.HarnessLinesSeen != 14 { // 2 supervisor lines + 12 agy lines
		t.Fatalf("watermark = %d, want 14", got.Status.HarnessLinesSeen)
	}
	// agy reports no model, so there is no routing decision to record.
	if n := len(got.Status.RoutingDecisions); n != 0 {
		t.Errorf("routing decisions = %+v, want none", got.Status.RoutingDecisions)
	}
}

func TestCheckSandboxProgress_AgyOutputIsOnlyTheAnswer(t *testing.T) {
	gw := newStubGateway()
	gw.logs = supervisorNoise +
		`{"conversation_id":"4659e1bf","status":"SUCCESS","response":"pong\n","duration_seconds":2.9,"num_turns":1,"usage":{"input_tokens":9365,"output_tokens":24,"cache_read_tokens":0}}` + "\n"
	run := sandboxedRun(t, gw)
	sb := gw.sandboxes[run.Status.SandboxName]
	sb.Status.Phase = osv1.SandboxCompleted
	exit := int32(0)
	sb.Status.ExitCode = &exit
	r, cl := sandboxReconciler(t, gw, run)
	agent := sandboxedAgent()
	agent.Spec.Runtime.Harness = openshell.HarnessAgy

	if _, err := r.checkProgress(context.Background(), run, agent); err != nil {
		t.Fatalf("checkProgress: %v", err)
	}

	got := fetchSandboxRun(t, cl, run)
	if got.Status.Phase != agentorcav1alpha1.AgentRunPhaseSucceeded {
		t.Fatalf("phase = %s", got.Status.Phase)
	}
	if got.Status.Output != "pong" {
		t.Fatalf("output = %q, want exactly the answer", got.Status.Output)
	}
}

func TestCheckSandboxProgress_NoHarnessDropsSupervisorLines(t *testing.T) {
	gw := newStubGateway()
	gw.logs = supervisorNoise + "the agent's own output\n"
	run := sandboxedRun(t, gw)
	sb := gw.sandboxes[run.Status.SandboxName]
	sb.Status.Phase = osv1.SandboxCompleted
	exit := int32(0)
	sb.Status.ExitCode = &exit
	r, cl := sandboxReconciler(t, gw, run)

	if _, err := r.checkProgress(context.Background(), run, sandboxedAgent()); err != nil {
		t.Fatalf("checkProgress: %v", err)
	}

	got := fetchSandboxRun(t, cl, run)
	if strings.Contains(got.Status.Output, "openshell_sandbox") || !strings.Contains(got.Status.Output, "the agent's own output") {
		t.Fatalf("output = %q, want the agent's output without the supervisor's lines", got.Status.Output)
	}
}

func TestRecordHarnessEvents_ScrubsSecretsAndDefaultsThinkingToTokensOnly(t *testing.T) {
	gw := newStubGateway()
	run, token := gitRun()
	agent := gitAgent()
	agent.Spec.Runtime.Harness = openshell.HarnessAuto
	r, _ := sandboxReconciler(t, gw, run, token)
	nop, _ := state.NewStoreFromConfig(state.Config{})
	store := &traceRecorder{Store: nop, events: map[string][]string{}}
	r.StateStore = store

	secret := "ghp_1234567890abcdefghij1234567890abcdef"
	gw.logs = strings.Join([]string{
		`{"type":"system","subtype":"init","model":"claude-sonnet-5-5","session_id":"s-scrub"}`,
		`{"type":"assistant","message":{"content":[{"type":"thinking","thinking":"private chain of thought"},{"type":"tool_use","id":"tu-1","name":"Bash","input":{"command":"curl -H 'Authorization: Bearer topsecretbearer99' https://api.github.com && echo ` + secret + `"}}],"usage":{"input_tokens":5,"output_tokens":10,"thinking_tokens":33}}}`,
		`{"type":"result","result":"ok","num_turns":1}`,
	}, "\n") + "\n"

	r.recordHarnessEvents(context.Background(), run, agent, &osv1.Sandbox{Name: "sb-1"})

	events := store.events["tokens:default:run-1"]
	if len(events) != 4 {
		t.Fatalf("events = %d, want 4: %v", len(events), events)
	}
	for _, ev := range events {
		if strings.Contains(ev, secret) || strings.Contains(ev, "topsecretbearer99") {
			t.Fatalf("secret leaked into trace event: %s", ev)
		}
		if strings.Contains(ev, "private chain of thought") {
			t.Fatalf("raw thinking text leaked under default tokens_only mode: %s", ev)
		}
		if !json.Valid([]byte(ev)) {
			t.Fatalf("scrubbed trace event is not valid JSON: %s", ev)
		}
	}
	if !strings.Contains(events[1], `"kind":"thinking"`) || !strings.Contains(events[1], `"thinkingTokens":33`) || !strings.Contains(events[1], `"thinkingRedacted":true`) {
		t.Errorf("thinking event = %s", events[1])
	}
}

func TestBoardSandboxProgress_RecordsHarnessEventsIncrementally(t *testing.T) {
	gw := newStubGateway()
	jobs := newWorkflowJobs()
	gw.execFn = jobs.exec

	sbName := openshell.BoardSandboxName("default", "brd-trace", "coder")
	sb, err := gw.Create(context.Background(), sbName, &osv1.SandboxSpec{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sb.Status.Phase = osv1.SandboxReady

	run, token := boardRun()
	run.Name = "wake-trace-1"
	run.Spec.Board = &agentorcav1alpha1.AgentRunBoardRef{BoardID: "brd-trace", TriggerMsgID: "m-1", SandboxName: sbName}
	run.Status.Phase = agentorcav1alpha1.AgentRunPhaseRunning
	run.Status.SandboxName = sbName

	r, cl := sandboxReconciler(t, gw, run, token, tenantFor(""))
	r.BoardMembers = fakeMembers{"brd-trace/default/coder": true}
	nop, _ := state.NewStoreFromConfig(state.Config{})
	store := &traceRecorder{Store: nop, events: map[string][]string{}}
	r.StateStore = store

	agent := sandboxedAgent()
	agent.Spec.Runtime.Harness = openshell.HarnessAuto
	jobID := openshell.WorkflowJobName(run.Namespace, run.Name)
	jobKey := workflowJobKey(sbName, jobID)

	part1 := `{"event":"init","conversation_id":"conv-board-1","init":{"cwd":"/work","permission_mode":"auto"}}` + "\n" +
		`{"event":"step_update","step_update":{"step_index":1,"state":"ACTIVE","step_type":"tool","tool_name":"call_mcp_tool","tool_info":{"name":"call_mcp_tool","parameters":{"ServerName":"github","ToolName":"github_list_prs","Arguments":{"repo":"heddles/agent-orca"}}}}}` + "\n"
	part2 := `{"event":"step_update","step_update":{"step_index":1,"state":"DONE","step_type":"tool","tool_name":"call_mcp_tool","duration_seconds":0.3,"tool_info":{"name":"call_mcp_tool","parameters":{"ServerName":"github","ToolName":"github_list_prs"},"output":"[]"}}}` + "\n" +
		`{"event":"result","result":{"conversation_id":"conv-board-1","status":"SUCCESS","response":"all clear\n","duration_seconds":1.2,"num_turns":1,"usage":{"input_tokens":100,"output_tokens":20,"thinking_tokens":15}}}` + "\n"

	// Poll 1: job running, first two lines written.
	jobs.jobs[jobKey] = &workflowJob{phase: openshell.JobRunning, output: part1}
	if _, err := r.checkBoardSandboxProgress(context.Background(), run, agent); err != nil {
		t.Fatalf("poll 1: %v", err)
	}
	got := fetchSandboxRun(t, cl, run)
	if got.Status.HarnessOutputOffset != int64(len(part1)) {
		t.Fatalf("offset after poll 1 = %d, want %d", got.Status.HarnessOutputOffset, len(part1))
	}
	if got.Status.HarnessSessionID != "conv-board-1" {
		t.Fatalf("session ID = %q, want conv-board-1", got.Status.HarnessSessionID)
	}
	traceKey := "tokens:default:wake-trace-1"
	if n := len(store.events[traceKey]); n != 2 { // init, mcp tool_use
		t.Fatalf("events after poll 1 = %d, want 2: %v", n, store.events[traceKey])
	}

	// Poll 2: job finishes with remaining lines; no duplicates, offset advances to full length.
	jobs.complete(sbName, jobID, 0, part1+part2)
	if _, err := r.checkBoardSandboxProgress(context.Background(), got, agent); err != nil {
		t.Fatalf("poll 2: %v", err)
	}
	events := store.events[traceKey]
	if len(events) != 4 { // init, tool_use, tool_result, result
		t.Fatalf("events after poll 2 = %d, want 4: %v", len(events), events)
	}
	if !strings.Contains(events[1], `"category":"mcp"`) || !strings.Contains(events[1], `"server":"github"`) || !strings.Contains(events[1], `"tool":"github_list_prs"`) {
		t.Errorf("mcp tool_use = %s", events[1])
	}
	if !strings.Contains(events[2], `"kind":"tool_result"`) || !strings.Contains(events[2], `"category":"mcp"`) {
		t.Errorf("mcp tool_result = %s", events[2])
	}
	if !strings.Contains(events[3], `"thinkingTokens":15`) {
		t.Errorf("result event = %s", events[3])
	}
}

func TestWorkflowSandboxProgress_RecordsHarnessEventsAndAnswer(t *testing.T) {
	gw := newStubGateway()
	jobs := newWorkflowJobs()
	gw.execFn = jobs.exec
	run, token, agent, wf := externalWorkflowAgentRun(t, gw, false)
	agent.Spec.Runtime.Harness = openshell.HarnessAuto
	r, cl := sandboxReconciler(t, gw, run, token, wf)
	nop, _ := state.NewStoreFromConfig(state.Config{})
	store := &traceRecorder{Store: nop, events: map[string][]string{}}
	r.StateStore = store

	if _, err := r.ensureWorkflowAgentJob(context.Background(), run, agent, "tok", "http://router:8080"); err != nil {
		t.Fatal(err)
	}
	id := openshell.WorkflowJobName(run.Namespace, run.Name)
	stream := `{"type":"system","subtype":"init","model":"claude-sonnet-5-5","session_id":"wf-sess"}` + "\n" +
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"mcp__docs__search","input":{"q":"trace"}}]}}` + "\n" +
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"found"}]}}` + "\n" +
		`{"type":"result","result":"workflow answer","num_turns":1}` + "\n"
	jobs.complete(run.Spec.WorkflowSandbox.Name, id, 0, stream)

	if _, err := r.checkWorkflowAgentProgress(context.Background(), run, agent); err != nil {
		t.Fatalf("checkWorkflowAgentProgress: %v", err)
	}
	events := store.events["tokens:default:run-1"]
	if len(events) != 4 {
		t.Fatalf("workflow trace events = %d, want 4: %v", len(events), events)
	}
	if !strings.Contains(events[1], `"server":"docs"`) || !strings.Contains(events[2], `"server":"docs"`) {
		t.Errorf("workflow MCP events = %v", events)
	}
	got := fetchSandboxRun(t, cl, run)
	if got.Status.Phase != agentorcav1alpha1.AgentRunPhaseSucceeded {
		t.Fatalf("phase = %s", got.Status.Phase)
	}
}
