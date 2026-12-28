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

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// fakeOrca records what each tool sends. Paths under /api are the task API.
func fakeOrca(t *testing.T) (*Client, func() []string) {
	t.Helper()
	var (
		mu   sync.Mutex
		seen []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		seen = append(seen, strings.TrimSpace(r.Method+" "+r.URL.RequestURI()+" "+string(body)))
		mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch strings.TrimPrefix(r.URL.Path, "/") {
		case "runs/live":
			w.Header().Set("Content-Type", "text/event-stream")
		case "runs/asking":
			_, _ = io.WriteString(w, `{"status":"awaiting","output":[{"role":"assistant","parts":[{"content":"Which one?"}]}]}`)
		case "agents":
			_, _ = io.WriteString(w, `{"agents":[{"name":"a","description":"`+strings.Repeat("x", 400)+`"}]}`)
		default:
			_, _ = io.WriteString(w, `{}`)
		}
	}))
	t.Cleanup(srv.Close)
	return newClient(srv.URL+"/api", srv.URL, testToken, defaultTimeout, false), func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := seen
		seen = nil
		return out
	}
}

func TestMCPToolsCallTheirRoutes(t *testing.T) {
	client, seen := fakeOrca(t)
	board := mcpArgs{Namespace: "ns", BoardID: "b1"}
	with := func(f func(*mcpArgs)) mcpArgs {
		a := board
		f(&a)
		return a
	}
	three, wake := 3, false
	cases := []struct {
		tool string
		args mcpArgs
		want string
	}{
		{"list_agents", mcpArgs{}, "GET /agents?limit=1000"},
		{"get_agent", mcpArgs{Agent: "a"}, "GET /agents/a"},
		{"get_routing", mcpArgs{}, "GET /routing"},
		{"start_run", mcpArgs{Agent: "a", Task: "t", SessionID: "s1", ContentType: "application/json"},
			`POST /agents/a/run {"input":[{"role":"user","parts":[` +
				`{"content_type":"application/json","content":"t"}]}],"session_id":"s1"}`},
		{"get_run", mcpArgs{RunID: "r1"}, "GET /runs/r1"},
		{"get_run_events", mcpArgs{RunID: "r1"}, "GET /runs/r1/events"},
		{"reply_run", mcpArgs{RunID: "r1", Answer: "yes"}, `POST /runs/r1 {"await_resume":{"answer":"yes"}}`},
		{"cancel_run", mcpArgs{RunID: "r1"}, "POST /runs/r1/cancel"},
		{"get_session", mcpArgs{SessionID: "s1"}, "GET /session/s1"},
		{"list_tasks", mcpArgs{Status: "Running"}, "GET /api/v1/tasks?status=Running"},
		{"get_task", mcpArgs{RunID: "r1"}, "GET /api/v1/tasks/r1"},
		{"rate_run", mcpArgs{RunID: "r1", Rating: -1}, `POST /api/v1/tasks/r1/feedback {"comment":"","rating":-1}`},
		{"start_workflow", mcpArgs{Template: "w", Parameters: map[string]string{"k": "v"}},
			`POST /api/v1/workflows/w/runs {"parameters":{"k":"v"}}`},
		{"get_workflow_run", mcpArgs{Template: "w", RunID: "r1"}, "GET /api/v1/workflows/w/runs/r1"},
		{"list_boards", mcpArgs{Status: "open"}, "GET /api/v1/boards?status=open"},
		{"get_board", with(func(a *mcpArgs) { a.Since = &three }), "GET /api/v1/boards/ns/b1?limit=50&since=3"},
		{"get_board_artifact", with(func(a *mcpArgs) { a.Name = "plan.md" }), "GET /api/v1/boards/ns/b1/artifacts/plan.md"},
		{"post_board_message", with(func(a *mcpArgs) { a.Body, a.Wake = "hi", &wake }),
			`POST /api/v1/boards/ns/b1/messages {"body":"hi","to":null,"wake":false}`},
		{"pause_board", board, "POST /api/v1/boards/ns/b1/pause"},
		{"resume_board", board, "POST /api/v1/boards/ns/b1/resume"},
		{"close_board", board, "POST /api/v1/boards/ns/b1/close"},
	}
	if len(cases) != len(mcpTools()) {
		t.Fatalf("%d cases for %d tools", len(cases), len(mcpTools()))
	}
	for i, tc := range cases {
		if got := mcpTools()[i].Name; got != tc.tool {
			t.Errorf("tool %d is %q, want %q", i, got, tc.tool)
		}
		if _, err := client.callMCPTool(context.Background(), tc.tool, tc.args); err != nil {
			t.Errorf("%s: %v", tc.tool, err)
		}
		if got := seen(); len(got) != 1 || got[0] != tc.want {
			t.Errorf("%s sent %q, want %q", tc.tool, got, tc.want)
		}
	}
}

func TestMCPUIToolsCallTheirRoutes(t *testing.T) {
	client, seen := fakeOrca(t)
	client.UI = client.ACP + "/ui"
	ten := 10
	nsName := mcpArgs{Namespace: "eng", Name: "nightly"}
	cases := []struct {
		tool string
		args mcpArgs
		want string
	}{
		{"list_approvals", mcpArgs{Status: "pending", RunID: "r1", Namespace: "eng"},
			"GET /ui/api/approvals?namespace=eng&run=r1&status=pending"},
		{"decide_approval", mcpArgs{ApprovalID: "ap1", Decision: "approve", Reason: "ok"},
			`POST /ui/api/approvals/ap1/approve {"reason":"ok"}`},
		{"list_workflows", mcpArgs{Namespace: "eng", Mode: "template"},
			"GET /ui/api/workflows?mode=template&namespace=eng"},
		{"get_workflow", nsName, "GET /ui/api/workflows/eng/nightly"},
		{"retry_workflow_step", mcpArgs{Namespace: "eng", Name: "nightly", Step: "build"},
			"POST /ui/api/workflows/eng/nightly/steps/build/retry"},
		{"list_schedules", mcpArgs{Namespace: "eng"}, "GET /ui/api/schedules?namespace=eng"},
		{"get_schedule_runs", nsName, "GET /ui/api/schedules/eng/nightly/runs"},
		{"suspend_schedule", nsName, "POST /ui/api/schedules/eng/nightly/suspend"},
		{"resume_schedule", nsName, "POST /ui/api/schedules/eng/nightly/resume"},
		{"trigger_schedule", nsName, "POST /ui/api/schedules/eng/nightly/run"},
		{"list_knowledge_bases", mcpArgs{Namespace: "eng"}, "GET /ui/api/knowledgebases?namespace=eng"},
		{"list_kb_documents", nsName, "GET /ui/api/knowledge/eng/nightly/documents"},
		{"put_kb_document", mcpArgs{Namespace: "eng", Name: "docs", Doc: "guide.md", Content: "# Hello"},
			"PUT /ui/api/knowledge/eng/docs/documents/guide.md # Hello"},
		{"delete_kb_document", mcpArgs{Namespace: "eng", Name: "docs", Doc: "guide.md"},
			"DELETE /ui/api/knowledge/eng/docs/documents/guide.md"},
		{"get_costs", mcpArgs{Namespace: "eng"}, "GET /ui/api/costs?namespace=eng"},
		{"get_fleet", mcpArgs{}, "GET /ui/api/fleet"},
		{"get_system_status", mcpArgs{}, "GET /ui/api/system/status"},
		{"list_alerts", mcpArgs{}, "GET /ui/api/system/alerts"},
		{"list_run_history", mcpArgs{Agent: "coder", Phase: "Succeeded", Limit: &ten},
			"GET /ui/api/runs/history?agentRef=coder&limit=10&phase=Succeeded"},
		{"list_audit_events", mcpArgs{Kind: "Agent", Namespace: "eng", Limit: &ten},
			"GET /ui/api/audit?kind=Agent&limit=10&namespace=eng"},
		{"list_eval_datasets", mcpArgs{Namespace: "eng", Agent: "coder"},
			"GET /ui/api/evals/datasets?agent=coder&namespace=eng"},
		{"list_eval_experiments", mcpArgs{Namespace: "eng", DatasetID: 7},
			"GET /ui/api/evals/experiments?datasetId=7&namespace=eng"},
		{"get_eval_experiment", mcpArgs{ExperimentID: "42", View: "summary"},
			"GET /ui/api/evals/experiments/42/summary"},
		{"start_eval_experiment", mcpArgs{DatasetID: 7, Name: "exp1", Arms: []map[string]any{{"label": "a"}}},
			`POST /ui/api/evals/experiments {"arms":[{"label":"a"}],"datasetId":7,"name":"exp1"}`},
		{"cancel_eval_experiment", mcpArgs{ExperimentID: "42"},
			"POST /ui/api/evals/experiments/42/cancel"},
		{"list_routing_events", mcpArgs{Namespace: "eng", Limit: &ten},
			"GET /ui/api/routing-events?limit=10&namespace=eng"},
		{"list_routing_recommendations", mcpArgs{Namespace: "eng"},
			"GET /ui/api/routing/recommendations?namespace=eng"},
		{"act_routing_recommendation", mcpArgs{Namespace: "eng", Name: "rec1", Action: "requestApply"},
			`POST /ui/api/routing/recommendations/eng/rec1/action {"action":"requestApply"}`},
		{"list_resources", mcpArgs{Kind: "agents", Namespace: "eng"},
			"GET /ui/api/resources/agents?namespace=eng"},
		{"get_resource", mcpArgs{Kind: "agents", Namespace: "eng", Name: "coder"},
			"GET /ui/api/resources/agents/eng/coder"},
		{"create_resource", mcpArgs{Kind: "agents", Manifest: map[string]any{"kind": "Agent"}},
			`POST /ui/api/resources/agents {"kind":"Agent"}`},
		{"update_resource", mcpArgs{
			Kind: "agents", Namespace: "eng", Name: "coder", Manifest: map[string]any{"kind": "Agent"},
		}, `PUT /ui/api/resources/agents/eng/coder {"kind":"Agent"}`},
		{"delete_resource", mcpArgs{Kind: "agents", Namespace: "eng", Name: "coder"},
			"DELETE /ui/api/resources/agents/eng/coder"},
		{"get_builder_options", mcpArgs{Namespace: "eng"}, "GET /ui/api/builder/options?namespace=eng"},
		{"list_secrets", mcpArgs{Namespace: "eng"}, "GET /ui/api/secrets?namespace=eng"},
		{"publish_agent", mcpArgs{Namespace: "eng", Name: "coder"}, "POST /ui/api/agents/eng/coder/publish"},
	}
	if len(cases) != len(mcpUITools()) {
		t.Fatalf("%d cases for %d UI tools", len(cases), len(mcpUITools()))
	}
	for i, tc := range cases {
		if got := mcpUITools()[i].Name; got != tc.tool {
			t.Errorf("UI tool %d is %q, want %q", i, got, tc.tool)
		}
		if _, err := client.callMCPTool(context.Background(), tc.tool, tc.args); err != nil {
			t.Errorf("%s: %v", tc.tool, err)
		}
		if got := seen(); len(got) != 1 || got[0] != tc.want {
			t.Errorf("%s sent %q, want %q", tc.tool, got, tc.want)
		}
	}
	// Also test unpublish_agent (DELETE)
	unpub := mcpArgs{Namespace: "eng", Name: "coder", Unpublish: true}
	if _, err := client.callMCPTool(context.Background(), "publish_agent", unpub); err != nil {
		t.Errorf("publish_agent unpublish: %v", err)
	}
	if got := seen(); len(got) != 1 || got[0] != "DELETE /ui/api/agents/eng/coder/publish" {
		t.Errorf("publish_agent unpublish sent %q", got)
	}
}

func TestMCPUIToolsGating(t *testing.T) {
	client, _ := fakeOrca(t)
	if got, want := len(client.mcpTools()), len(mcpTools()); got != want {
		t.Fatalf("without UI endpoint: %d tools, want %d", got, want)
	}
	_, err := client.callMCPTool(context.Background(), "list_approvals", mcpArgs{})
	if err == nil || !strings.Contains(err.Error(), "ui-endpoint") {
		t.Fatalf("expected ui-endpoint error, got %v", err)
	}
	client.UI = client.ACP
	if got, want := len(client.mcpTools()), len(mcpTools())+len(mcpUITools()); got != want {
		t.Fatalf("with UI endpoint: %d tools, want %d", got, want)
	}
}

func TestMCPBadArgumentsNeverReachTheServer(t *testing.T) {
	client, seen := fakeOrca(t)
	client.UI = client.ACP + "/ui"
	for tool, args := range map[string]mcpArgs{
		"get_agent":                  {Agent: "../runs"},
		"start_run":                  {Agent: "a", Task: " "},
		"get_board":                  {Namespace: "..", BoardID: "b"},
		"get_board_artifact":         {Namespace: "n", BoardID: "b", Name: "../x"},
		"start_workflow":             {Template: "a/b"},
		"rate_run":                   {RunID: "r", Rating: 5},
		"decide_approval":            {ApprovalID: "a1", Decision: "maybe"},
		"put_kb_document":            {Namespace: "n", Name: "kb", Doc: "../x", Content: "hi"},
		"get_eval_experiment":        {ExperimentID: "1", View: "bogus"},
		"start_eval_experiment":      {DatasetID: 0, Name: "e"},
		"act_routing_recommendation": {Namespace: "n", Name: "r", Action: "delete"},
		"list_resources":             {Kind: "secrets"},
		"create_resource":            {Kind: "agents"},
		"nope":                       {},
	} {
		if _, err := client.callMCPTool(context.Background(), tool, args); err == nil {
			t.Errorf("%s accepted %+v", tool, args)
		}
	}
	if got := seen(); len(got) != 0 {
		t.Errorf("sent %q", got)
	}
}

func TestMCPRunAnswers(t *testing.T) {
	client, _ := fakeOrca(t)
	for id, want := range map[string]string{"live": `"status":"in-progress"`, "asking": "reply_run"} {
		got, err := client.callMCPTool(context.Background(), "get_run", mcpArgs{RunID: id})
		if err != nil || !strings.Contains(got, want) {
			t.Errorf("get_run %s = %q, %v; want %q", id, got, err, want)
		}
	}
	got, err := client.callMCPTool(context.Background(), "list_agents", mcpArgs{})
	if err != nil || strings.Count(got, "x") != mcpAgentSummary {
		t.Errorf("list_agents did not cut the description: %d, %v", strings.Count(got, "x"), err)
	}
}

func TestServeMCP(t *testing.T) {
	client, _ := fakeOrca(t)
	in := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"get_agent","arguments":{"agent":"a"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"nope"}}`,
		`{"jsonrpc":"2.0","id":5,"method":"resources/list"}`,
		`not json`,
	}, "\n") + "\n"
	var out bytes.Buffer
	if err := serveMCP(context.Background(), client, strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	replies := map[string]string{}
	for line := range strings.Lines(out.String()) {
		var r struct {
			ID json.RawMessage `json:"id"`
		}
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("stdout line is not JSON: %q", line)
		}
		replies[string(r.ID)] = line
	}
	for id, want := range map[string]string{
		"1": `"protocolVersion":"2025-03-26"`, "2": `"close_board"`, "3": `"text":"{}"`,
		"4": `"isError":true`, "5": `-32601`, "null": `-32700`,
	} {
		if !strings.Contains(replies[id], want) {
			t.Errorf("reply %s = %q, want %q", id, replies[id], want)
		}
	}
	if len(replies) != 6 {
		t.Errorf("%d replies, want 6 (none to the notification)", len(replies))
	}
}

func TestMCPServeNeedsToken(t *testing.T) {
	t.Setenv("AOCTL_CONFIG_DIR", t.TempDir())
	t.Setenv("AOCTL_TOKEN", "")
	_, _, err := runCLI(t, nil, "mcp", "serve")
	if err == nil || !strings.Contains(err.Error(), "aoctl login") {
		t.Fatalf("err = %v, want a hint to log in", err)
	}
}
