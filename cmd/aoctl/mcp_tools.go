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
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	mcpMaxText        = 8000 // characters of a task, answer or board message
	mcpListedTasks    = 50
	mcpBoardMessages  = 50
	mcpTaskPreview    = 200
	mcpAgentSummary   = 300
	mcpRunStatusAwait = "awaiting"
)

// mcpName matches the names and ids that go into URL paths.
var mcpName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,120}$`)

// mcpArgs holds the arguments of every tool; each reads the ones in its schema.
type mcpArgs struct {
	Agent          string            `json:"agent"`
	Task           string            `json:"task"`
	ContentType    string            `json:"content_type"`
	SessionID      string            `json:"session_id"`
	RunID          string            `json:"run_id"`
	Answer         string            `json:"answer"`
	Status         string            `json:"status"`
	Rating         int               `json:"rating"`
	Comment        string            `json:"comment"`
	Template       string            `json:"template"`
	Parameters     map[string]string `json:"parameters"`
	Namespace      string            `json:"namespace"`
	BoardID        string            `json:"board_id"`
	Name           string            `json:"name"`
	Body           string            `json:"body"`
	To             []string          `json:"to"`
	Wake           *bool             `json:"wake"`
	Since          *int              `json:"since"`
	Limit          *int              `json:"limit"`
	Offset         *int              `json:"offset"`
	Version        *int              `json:"version"`
	ApprovalID     string            `json:"approval_id"`
	Decision       string            `json:"decision"`
	Reason         string            `json:"reason"`
	Mode           string            `json:"mode"`
	Step           string            `json:"step"`
	Doc            string            `json:"doc"`
	Content        string            `json:"content"`
	Phase          string            `json:"phase"`
	Search         string            `json:"search"`
	Kind           string            `json:"kind"`
	Manifest       map[string]any    `json:"manifest"`
	Unpublish      bool              `json:"unpublish"`
	Action         string            `json:"action"`
	DatasetID      int64             `json:"dataset_id"`
	ExperimentID   string            `json:"experiment_id"`
	View           string            `json:"view"`
	Arms           []map[string]any  `json:"arms"`
	Repeats        int               `json:"repeats"`
	BudgetUSD      float64           `json:"budget_usd"`
	RunBudgetUSD   float64           `json:"run_budget_usd"`
	TimeoutSeconds int               `json:"timeout_seconds"`
	Concurrency    int               `json:"concurrency"`
}

type mcpTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Annotations map[string]any `json:"annotations"`
}

type mcpProps = map[string]any

type mcpKind int

const (
	mcpRead mcpKind = iota
	mcpWrite
	mcpDestructive
)

func newMCPTool(name, description string, kind mcpKind, required, optional mcpProps) mcpTool {
	props := mcpProps{}
	names := make([]string, 0, len(required))
	for k, v := range required {
		props[k] = v
		names = append(names, k)
	}
	maps.Copy(props, optional)
	slices.Sort(names)
	annotations := map[string]any{"readOnlyHint": kind == mcpRead}
	if kind != mcpRead {
		annotations["destructiveHint"] = kind == mcpDestructive
	}
	return mcpTool{
		Name: name, Description: description, Annotations: annotations,
		InputSchema: map[string]any{"type": "object", "properties": props, "required": names},
	}
}

func (c *Client) mcpTools() []mcpTool {
	tools := mcpTools()
	if c != nil && strings.TrimSpace(c.UI) != "" {
		tools = append(tools, mcpUITools()...)
	}
	return tools
}

func mcpTools() []mcpTool {
	str := map[string]any{"type": "string"}
	integer := map[string]any{"type": "integer", "minimum": 0}
	strs := map[string]any{"type": "array", "items": str}
	enum := func(values ...string) map[string]any { return map[string]any{"type": "string", "enum": values} }
	board := func(more mcpProps) mcpProps {
		p := mcpProps{"namespace": str, "board_id": str}
		maps.Copy(p, more)
		return p
	}
	return []mcpTool{
		newMCPTool("list_agents", "List the agents you may use.", mcpRead, nil, nil),
		newMCPTool("get_agent", "One agent: full description, capabilities and tools.", mcpRead,
			mcpProps{"agent": str}, nil),
		newMCPTool("get_routing",
			`Check whether automatic agent routing (agent "auto") is enabled and which agents can be picked.`,
			mcpRead, nil, nil),
		newMCPTool("start_run", "Give an agent a task. Returns a run_id; poll get_run for the answer. "+
			`Agent "auto" lets agent-orca pick one, if the tenant allows it. `+
			"Pass the same session_id again to continue a conversation. "+
			`Optional content_type defaults to "text/plain" (use "application/json" for JSON-input agents).`, mcpWrite,
			mcpProps{"agent": str, "task": str}, mcpProps{"session_id": str, "content_type": str}),
		newMCPTool("get_run", "Status and, once finished, the answer of a run.", mcpRead, mcpProps{"run_id": str}, nil),
		newMCPTool("get_run_events",
			"Trace and lifecycle events of a run (tool calls, guardrails, model routing, errors).",
			mcpRead, mcpProps{"run_id": str}, nil),
		newMCPTool("reply_run", "Answer the question a run is waiting on. Returns the run_id that carries on.",
			mcpWrite, mcpProps{"run_id": str, "answer": str}, nil),
		newMCPTool("cancel_run", "Stop a running run.", mcpDestructive, mcpProps{"run_id": str}, nil),
		newMCPTool("get_session", "The runs of one conversation (session_id).", mcpRead,
			mcpProps{"session_id": str}, nil),
		newMCPTool("list_tasks", "List runs submitted through the task API or by workflows, newest first, "+
			"with status and spend. Runs made by start_run are not listed.", mcpRead, nil,
			mcpProps{"agent": str, "status": enum("Pending", "Running", "WaitingForInput", "Succeeded", "Failed")}),
		newMCPTool("get_task", "One run with its status, output and spend in USD. Takes any run_id.", mcpRead,
			mcpProps{"run_id": str}, nil),
		newMCPTool("rate_run", "Rate how a run's models were chosen: 1 is thumbs up, -1 is thumbs down.", mcpWrite,
			mcpProps{"run_id": str, "rating": map[string]any{"type": "integer", "enum": []int{1, -1}}},
			mcpProps{"comment": str}),
		newMCPTool("start_workflow",
			"Start a run of a workflow template. Pass the template name "+
				"(use list_workflows with mode=template when UI API is configured).",
			mcpWrite, mcpProps{"template": str},
			mcpProps{"parameters": map[string]any{"type": "object", "additionalProperties": str}}),
		newMCPTool("get_workflow_run", "Status, output and spend of a workflow run.", mcpRead,
			mcpProps{"template": str, "run_id": str}, nil),
		newMCPTool("list_boards", "List agent boards: the shared message threads agents work on.", mcpRead, nil,
			mcpProps{"status": enum("open", "paused", "closed")}),
		newMCPTool("get_board", "A board's members, messages, artifact list and agent wakes. "+
			"Pass since (a message seq) to get only newer messages.", mcpRead,
			board(nil), mcpProps{"since": integer, "limit": integer}),
		newMCPTool("get_board_artifact", "The content of a file shared on a board.", mcpRead,
			board(mcpProps{"name": str}), mcpProps{"version": integer}),
		newMCPTool("post_board_message", `Post to a board as yourself. It goes to every member unless "to" names `+
			"agents, and wakes them unless wake is false.", mcpWrite,
			board(mcpProps{"body": str}), mcpProps{"to": strs, "wake": map[string]any{"type": "boolean"}}),
		newMCPTool("pause_board", "Pause a board.", mcpWrite, board(nil), nil),
		newMCPTool("resume_board", "Resume a paused board.", mcpWrite, board(nil), nil),
		newMCPTool("close_board", "Close a board. No more messages can be posted to it.", mcpDestructive,
			board(nil), nil),
	}
}

// mcpURL joins base and path segments, refusing any segment that is not a plain
// name, so an argument can never change which route is called.
type mcpURL struct {
	url string
	err error
}

func newMCPURL(base, route string) *mcpURL { return &mcpURL{url: base + route} }

func (u *mcpURL) name(what, v string) *mcpURL {
	if u.err == nil && !mcpName.MatchString(v) {
		u.err = fmt.Errorf("invalid %s", what)
	}
	u.url += "/" + v
	return u
}

func (u *mcpURL) add(route string) *mcpURL {
	u.url += route
	return u
}

func (u *mcpURL) query(q url.Values) *mcpURL {
	if len(q) > 0 {
		u.url += "?" + q.Encode()
	}
	return u
}

func (c *Client) mcpSend(ctx context.Context, method string, u *mcpURL, body any) ([]byte, error) {
	if u.err != nil {
		return nil, u.err
	}
	return c.mcpDo(ctx, method, u.url, body)
}

func mcpCheckText(what, v string) error {
	if strings.TrimSpace(v) == "" || utf8.RuneCountInString(v) > mcpMaxText {
		return fmt.Errorf("%s must be 1 to %d characters", what, mcpMaxText)
	}
	return nil
}

func mcpJSON(v any) (string, error) {
	b, err := json.Marshal(v)
	return string(b), err
}

func mcpCut(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func (c *Client) callMCPTool(ctx context.Context, name string, a mcpArgs) (string, error) {
	acp := func(route string) *mcpURL { return newMCPURL(c.ACP, route) }
	api := func(route string) *mcpURL { return newMCPURL(c.Endpoint, route) }
	board := func() *mcpURL { return api("/v1/boards").name("namespace", a.Namespace).name("board_id", a.BoardID) }
	// pass returns the API's own JSON.
	pass := func(method string, u *mcpURL, body any) (string, error) {
		data, err := c.mcpSend(ctx, method, u, body)
		return string(data), err
	}
	// done is for calls whose reply carries nothing the caller needs.
	done := func(u *mcpURL, body any) (string, error) {
		if _, err := c.mcpSend(ctx, http.MethodPost, u, body); err != nil {
			return "", err
		}
		return `{"ok":true}`, nil
	}
	query := url.Values{}
	set := func(key, v string) {
		if v != "" {
			query.Set(key, v)
		}
	}
	setInt := func(key string, v *int) {
		if v != nil {
			query.Set(key, strconv.Itoa(*v))
		}
	}

	switch name {
	case "list_agents":
		return c.mcpListAgents(ctx)
	case "get_agent":
		return pass(http.MethodGet, acp("/agents").name("agent", a.Agent), nil)
	case "get_routing":
		return pass(http.MethodGet, acp("/routing"), nil)
	case "start_run":
		return c.mcpStartRun(ctx, a)
	case "get_run":
		return c.mcpGetRun(ctx, a.RunID)
	case "get_run_events":
		return pass(http.MethodGet, acp("/runs").name("run_id", a.RunID).add("/events"), nil)
	case "reply_run":
		if err := mcpCheckText("answer", a.Answer); err != nil {
			return "", err
		}
		return pass(http.MethodPost, acp("/runs").name("run_id", a.RunID),
			map[string]any{"await_resume": map[string]string{"answer": a.Answer}})
	case "cancel_run":
		return done(acp("/runs").name("run_id", a.RunID).add("/cancel"), nil)
	case "get_session":
		return pass(http.MethodGet, acp("/session").name("session_id", a.SessionID), nil)
	case "list_tasks":
		set("agent", a.Agent)
		set("status", a.Status)
		return c.mcpListTasks(ctx, api("/v1/tasks").query(query))
	case "get_task":
		return pass(http.MethodGet, api("/v1/tasks").name("run_id", a.RunID), nil)
	case "rate_run":
		if a.Rating != 1 && a.Rating != -1 {
			return "", errors.New("rating must be 1 or -1")
		}
		return done(api("/v1/tasks").name("run_id", a.RunID).add("/feedback"),
			map[string]any{"rating": a.Rating, "comment": a.Comment})
	case "start_workflow":
		return pass(http.MethodPost, api("/v1/workflows").name("template", a.Template).add("/runs"),
			map[string]any{"parameters": a.Parameters})
	case "get_workflow_run":
		return pass(http.MethodGet,
			api("/v1/workflows").name("template", a.Template).add("/runs").name("run_id", a.RunID), nil)
	case "list_boards":
		set("status", a.Status)
		return pass(http.MethodGet, api("/v1/boards").query(query), nil)
	case "get_board":
		limit := mcpBoardMessages
		setInt("since", a.Since)
		setInt("limit", cmp.Or(a.Limit, &limit))
		return pass(http.MethodGet, board().query(query), nil)
	case "get_board_artifact":
		setInt("version", a.Version)
		return pass(http.MethodGet, board().add("/artifacts").name("name", a.Name).query(query), nil)
	case "post_board_message":
		if err := mcpCheckText("body", a.Body); err != nil {
			return "", err
		}
		body := map[string]any{"body": a.Body, "to": a.To}
		if a.Wake != nil {
			body["wake"] = *a.Wake
		}
		return pass(http.MethodPost, board().add("/messages"), body)
	case "pause_board", "resume_board", "close_board":
		action, _, _ := strings.Cut(name, "_")
		return done(board().add("/"+action), nil)
	default:
		if out, handled, err := c.callMCPUITool(ctx, name, a); handled {
			return out, err
		}
		return "", errors.New("unknown tool")
	}
}

func (c *Client) mcpListAgents(ctx context.Context) (string, error) {
	// The server returns 10 by default.
	data, err := c.mcpDo(ctx, http.MethodGet, c.ACP+"/agents?limit=1000", nil)
	if err != nil {
		return "", err
	}
	var list struct {
		Agents []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
		} `json:"agents"`
	}
	if err := json.Unmarshal(data, &list); err != nil {
		return "", err
	}
	// The description is often the system prompt, so cut it.
	for i := range list.Agents {
		list.Agents[i].Description = mcpCut(list.Agents[i].Description, mcpAgentSummary)
	}
	return mcpJSON(list.Agents)
}

const mcpDefaultContentType = "text/plain"

func (c *Client) mcpStartRun(ctx context.Context, a mcpArgs) (string, error) {
	if err := mcpCheckText("task", a.Task); err != nil {
		return "", err
	}
	if a.SessionID != "" && !mcpName.MatchString(a.SessionID) {
		return "", errors.New("invalid session_id")
	}
	ct := strings.TrimSpace(a.ContentType)
	if ct == "" {
		ct = mcpDefaultContentType
	}
	data, err := c.mcpSend(ctx, http.MethodPost, newMCPURL(c.ACP, "/agents").name("agent", a.Agent).add("/run"),
		ACPRunRequest{
			Input:     []ACPMessage{{Role: "user", Parts: []ACPMessagePart{{ContentType: ct, Content: a.Task}}}},
			SessionID: a.SessionID,
		})
	return string(data), err
}

func (c *Client) mcpGetRun(ctx context.Context, id string) (string, error) {
	data, err := c.mcpSend(ctx, http.MethodGet, newMCPURL(c.ACP, "/runs").name("run_id", id), nil)
	if err != nil {
		return "", err
	}
	var run struct {
		Status string       `json:"status"`
		Output []ACPMessage `json:"output"`
		Error  *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(data, &run); err != nil {
		return "", err
	}
	var answer strings.Builder
	for _, m := range run.Output {
		if m.Role == "user" {
			continue
		}
		for _, p := range m.Parts {
			answer.WriteString(p.Content)
		}
	}
	out := map[string]string{"run_id": id, "status": run.Status, "answer": answer.String()}
	if run.Error != nil {
		out["error"] = run.Error.Message
	}
	if run.Status == mcpRunStatusAwait {
		out["note"] = "The answer field is the agent's question. Reply with reply_run."
	}
	return mcpJSON(out)
}

func (c *Client) mcpListTasks(ctx context.Context, u *mcpURL) (string, error) {
	data, err := c.mcpSend(ctx, http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	var list struct {
		Tasks []TaskResponse `json:"tasks"`
	}
	if err := json.Unmarshal(data, &list); err != nil {
		return "", err
	}
	total := len(list.Tasks)
	slices.SortFunc(list.Tasks, func(a, b TaskResponse) int { return strings.Compare(b.CreatedAt, a.CreatedAt) })
	tasks := list.Tasks[:min(total, mcpListedTasks)]
	for i := range tasks {
		tasks[i].Output = mcpCut(tasks[i].Output, mcpTaskPreview)
		tasks[i].Links = nil
	}
	return mcpJSON(map[string]any{"total": total, "tasks": tasks})
}
