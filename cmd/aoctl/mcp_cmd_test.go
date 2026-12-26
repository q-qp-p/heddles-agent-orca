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
		{"start_run", mcpArgs{Agent: "a", Task: "t", SessionID: "s1"},
			`POST /agents/a/run {"input":[{"role":"user","parts":[` +
				`{"content_type":"text/plain","content":"t"}]}],"session_id":"s1"}`},
		{"get_run", mcpArgs{RunID: "r1"}, "GET /runs/r1"},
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

func TestMCPBadArgumentsNeverReachTheServer(t *testing.T) {
	client, seen := fakeOrca(t)
	for tool, args := range map[string]mcpArgs{
		"get_agent":          {Agent: "../runs"},
		"start_run":          {Agent: "a", Task: " "},
		"get_board":          {Namespace: "..", BoardID: "b"},
		"get_board_artifact": {Namespace: "n", BoardID: "b", Name: "../x"},
		"start_workflow":     {Template: "a/b"},
		"rate_run":           {RunID: "r", Rating: 5},
		"nope":               {},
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
