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
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

const mcpMaxKBDocBytes = 512 << 10

var mcpResourceKinds = []string{
	"agents",
	"tools",
	"mcpservers",
	"modelproviders",
	"knowledgebases",
	"modelselectors",
	"agentdeployments",
	"agentworkflows",
	"agentschedules",
}

func mcpUITools() []mcpTool {
	str := map[string]any{"type": "string"}
	integer := map[string]any{"type": "integer", "minimum": 0}
	number := map[string]any{"type": "number", "minimum": 0}
	boolean := map[string]any{"type": "boolean"}
	obj := map[string]any{"type": "object"}
	enum := func(values ...string) map[string]any { return map[string]any{"type": "string", "enum": values} }
	nsName := mcpProps{"namespace": str, "name": str}
	kindProp := enum(mcpResourceKinds...)

	return []mcpTool{
		// Approvals
		newMCPTool("list_approvals",
			"List human approval requests (tool-call or workflow approvals). Filterable by status, run, or namespace.",
			mcpRead, nil, mcpProps{
				"status":    enum("pending", "approved", "rejected", "expired"),
				"run_id":    str,
				"namespace": str,
			}),
		newMCPTool("decide_approval",
			"Approve or reject a pending human approval request. Requires admin role and approver group membership.",
			mcpWrite, mcpProps{"approval_id": str, "decision": enum("approve", "reject")}, mcpProps{"reason": str}),

		// Workflows (UI API)
		newMCPTool("list_workflows",
			`List AgentWorkflows and workflow templates. Pass mode="template" to discover templates for start_workflow.`,
			mcpRead, nil, mcpProps{"namespace": str, "mode": enum("workflow", "template")}),
		newMCPTool("get_workflow",
			"Inspect an AgentWorkflow's step-by-step DAG status, outputs, and spend.",
			mcpRead, nsName, nil),
		newMCPTool("retry_workflow_step",
			"Retry a failed step in an AgentWorkflow (revives completed/failed workflows too).",
			mcpWrite, mcpProps{"namespace": str, "name": str, "step": str}, nil),

		// Schedules
		newMCPTool("list_schedules",
			"List AgentSchedules with cron expression, state, next run, and last result.",
			mcpRead, nil, mcpProps{"namespace": str}),
		newMCPTool("get_schedule_runs", "List recent runs triggered by an AgentSchedule.", mcpRead, nsName, nil),
		newMCPTool("suspend_schedule", "Suspend an AgentSchedule to stop future scheduled runs.", mcpWrite, nsName, nil),
		newMCPTool("resume_schedule",
			"Resume a suspended AgentSchedule or clear its failure breaker.",
			mcpWrite, nsName, nil),
		newMCPTool("trigger_schedule", "Trigger an immediate run of an AgentSchedule.", mcpWrite, nsName, nil),

		// Knowledge Bases / RAG
		newMCPTool("list_knowledge_bases", "List KnowledgeBases available to the tenant.", mcpRead, nil,
			mcpProps{"namespace": str}),
		newMCPTool("list_kb_documents",
			"List documents stored in a UI-managed KnowledgeBase and whether it is editable.",
			mcpRead, nsName, nil),
		newMCPTool("put_kb_document",
			"Create or update a UTF-8 text document in a UI-managed KnowledgeBase (e.g. .md, .txt).",
			mcpWrite, mcpProps{"namespace": str, "name": str, "doc": str, "content": str}, nil),
		newMCPTool("delete_kb_document", "Delete a document from a UI-managed KnowledgeBase.", mcpDestructive,
			mcpProps{"namespace": str, "name": str, "doc": str}, nil),

		// Costs, Fleet, System Health, History & Audit
		newMCPTool("get_costs", "Get spend and budget breakdown for the tenant or a namespace.", mcpRead, nil,
			mcpProps{"namespace": str}),
		newMCPTool("get_fleet", "Overview of running agents, warm deployments, and active workloads.",
			mcpRead, nil, nil),
		newMCPTool("get_system_status", "Cluster and platform component health status.", mcpRead, nil, nil),
		newMCPTool("list_alerts", "List active system and budget/quota alerts.", mcpRead, nil, nil),
		newMCPTool("list_run_history", "Search archived run history (requires PostgreSQL run archival).",
			mcpRead, nil, mcpProps{"agent": str, "phase": str, "search": str, "limit": integer, "offset": integer}),
		newMCPTool("list_audit_events", "Query the tenant audit log (requires admin role and PostgreSQL).",
			mcpRead, nil, mcpProps{"kind": str, "namespace": str, "name": str, "limit": integer}),

		// Evaluations
		newMCPTool("list_eval_datasets", "List evaluation datasets.", mcpRead, nil,
			mcpProps{"namespace": str, "agent": str}),
		newMCPTool("list_eval_experiments", "List evaluation experiments.", mcpRead, nil,
			mcpProps{"namespace": str, "dataset_id": integer}),
		newMCPTool("get_eval_experiment",
			"Get an evaluation experiment's details, results, summary, or review queue.",
			mcpRead, mcpProps{"experiment_id": str},
			mcpProps{"view": enum("detail", "results", "summary", "review")}),
		newMCPTool("start_eval_experiment", "Start a new evaluation experiment against a dataset.", mcpWrite,
			mcpProps{"dataset_id": integer, "name": str, "arms": map[string]any{"type": "array", "items": obj}},
			mcpProps{
				"repeats": integer, "budget_usd": number, "run_budget_usd": number,
				"timeout_seconds": integer, "concurrency": integer,
			}),
		newMCPTool("cancel_eval_experiment", "Cancel a running evaluation experiment.", mcpDestructive,
			mcpProps{"experiment_id": str}, nil),

		// Routing insights
		newMCPTool("list_routing_events", "List model and agent routing decisions (requires PostgreSQL).",
			mcpRead, nil, mcpProps{"namespace": str, "limit": integer}),
		newMCPTool("list_routing_recommendations",
			"List RoutingRecommendations generated from benchmarks and passive evidence.",
			mcpRead, nil, mcpProps{"namespace": str}),
		newMCPTool("act_routing_recommendation", "Request apply or rollback on a RoutingRecommendation.", mcpWrite,
			mcpProps{"namespace": str, "name": str, "action": enum("requestApply", "rollback")}, nil),

		// Resources, Catalog & Builder
		newMCPTool("list_resources",
			"List agent-orca CRDs of a given kind (agents, tools, mcpservers, modelproviders, "+
				"knowledgebases, modelselectors, agentdeployments, agentworkflows, agentschedules).",
			mcpRead, mcpProps{"kind": kindProp}, mcpProps{"namespace": str}),
		newMCPTool("get_resource",
			"Get a single agent-orca CRD manifest (including metadata.resourceVersion for updates).",
			mcpRead, mcpProps{"kind": kindProp, "namespace": str, "name": str}, nil),
		newMCPTool("create_resource", "Create a new UI-owned agent-orca CRD from a JSON manifest.", mcpWrite,
			mcpProps{"kind": kindProp, "manifest": obj}, nil),
		newMCPTool("update_resource",
			"Update a UI-owned agent-orca CRD (manifest must include metadata.resourceVersion from get_resource).",
			mcpWrite, mcpProps{"kind": kindProp, "namespace": str, "name": str, "manifest": obj}, nil),
		newMCPTool("delete_resource", "Delete a UI-owned agent-orca CRD.", mcpDestructive,
			mcpProps{"kind": kindProp, "namespace": str, "name": str}, nil),
		newMCPTool("get_builder_options",
			"List available models, tools, MCP servers, knowledge bases, and guardrails for building agents.",
			mcpRead, nil, mcpProps{"namespace": str}),
		newMCPTool("list_secrets",
			"List UI-managed tenant secret names, keys, and references (metadata only, never values).",
			mcpRead, nil, mcpProps{"namespace": str}),
		newMCPTool("publish_agent", "Publish an agent (or unpublish when unpublish=true).", mcpWrite,
			nsName, mcpProps{"unpublish": boolean}),
	}
}

type mcpUIHelper struct {
	client *Client
	base   string
	query  url.Values
}

func (h *mcpUIHelper) ui(route string) *mcpURL { return newMCPURL(h.base, route) }

func (h *mcpUIHelper) pass(ctx context.Context, method string, u *mcpURL, body any) (string, bool, error) {
	data, err := h.client.mcpSend(ctx, method, u, body)
	return string(data), true, err
}

func (h *mcpUIHelper) set(key, v string) {
	if v != "" {
		h.query.Set(key, v)
	}
}

func (h *mcpUIHelper) setInt(key string, v *int) {
	if v != nil {
		h.query.Set(key, strconv.Itoa(*v))
	}
}

func (c *Client) callMCPUITool(ctx context.Context, name string, a mcpArgs) (string, bool, error) {
	if !isMCPUITool(name) {
		return "", false, nil
	}
	base := strings.TrimRight(strings.TrimSpace(c.UI), "/")
	if base == "" {
		return "", true, errors.New("UI API tool requires --ui-endpoint or AOCTL_UI_ENDPOINT")
	}
	h := &mcpUIHelper{client: c, base: base, query: url.Values{}}
	if out, ok, err := h.callOps(ctx, name, a); ok {
		return out, true, err
	}
	if out, ok, err := h.callObservability(ctx, name, a); ok {
		return out, true, err
	}
	return h.callResources(ctx, name, a)
}

func (h *mcpUIHelper) callOps(ctx context.Context, name string, a mcpArgs) (string, bool, error) {
	switch name {
	case "list_approvals":
		h.set("status", a.Status)
		h.set("run", a.RunID)
		h.set("namespace", a.Namespace)
		return h.pass(ctx, http.MethodGet, h.ui("/api/approvals").query(h.query), nil)
	case "decide_approval":
		if a.Decision != "approve" && a.Decision != "reject" {
			return "", true, errors.New("decision must be approve or reject")
		}
		var body any
		if strings.TrimSpace(a.Reason) != "" {
			body = map[string]string{"reason": a.Reason}
		}
		u := h.ui("/api/approvals").name("approval_id", a.ApprovalID).add("/" + a.Decision)
		return h.pass(ctx, http.MethodPost, u, body)
	case "list_workflows":
		h.set("namespace", a.Namespace)
		h.set("mode", a.Mode)
		return h.pass(ctx, http.MethodGet, h.ui("/api/workflows").query(h.query), nil)
	case "get_workflow":
		u := h.ui("/api/workflows").name("namespace", a.Namespace).name("name", a.Name)
		return h.pass(ctx, http.MethodGet, u, nil)
	case "retry_workflow_step":
		u := h.ui("/api/workflows").name("namespace", a.Namespace).name("name", a.Name).
			add("/steps").name("step", a.Step).add("/retry")
		return h.pass(ctx, http.MethodPost, u, nil)
	case "list_schedules":
		h.set("namespace", a.Namespace)
		return h.pass(ctx, http.MethodGet, h.ui("/api/schedules").query(h.query), nil)
	case "get_schedule_runs":
		u := h.ui("/api/schedules").name("namespace", a.Namespace).name("name", a.Name).add("/runs")
		return h.pass(ctx, http.MethodGet, u, nil)
	case "suspend_schedule":
		u := h.ui("/api/schedules").name("namespace", a.Namespace).name("name", a.Name).add("/suspend")
		return h.pass(ctx, http.MethodPost, u, nil)
	case "resume_schedule":
		u := h.ui("/api/schedules").name("namespace", a.Namespace).name("name", a.Name).add("/resume")
		return h.pass(ctx, http.MethodPost, u, nil)
	case "trigger_schedule":
		u := h.ui("/api/schedules").name("namespace", a.Namespace).name("name", a.Name).add("/run")
		return h.pass(ctx, http.MethodPost, u, nil)
	case "list_knowledge_bases":
		h.set("namespace", a.Namespace)
		return h.pass(ctx, http.MethodGet, h.ui("/api/knowledgebases").query(h.query), nil)
	case "list_kb_documents":
		u := h.ui("/api/knowledge").name("namespace", a.Namespace).name("name", a.Name).add("/documents")
		return h.pass(ctx, http.MethodGet, u, nil)
	case "put_kb_document":
		if len(a.Content) == 0 || len(a.Content) > mcpMaxKBDocBytes {
			return "", true, fmt.Errorf("content must be 1 to %d bytes", mcpMaxKBDocBytes)
		}
		u := h.ui("/api/knowledge").name("namespace", a.Namespace).name("name", a.Name).
			add("/documents").name("doc", a.Doc)
		if u.err != nil {
			return "", true, u.err
		}
		data, err := h.client.mcpDoText(ctx, http.MethodPut, u.url, a.Content)
		return string(data), true, err
	case "delete_kb_document":
		u := h.ui("/api/knowledge").name("namespace", a.Namespace).name("name", a.Name).
			add("/documents").name("doc", a.Doc)
		return h.pass(ctx, http.MethodDelete, u, nil)
	}
	return "", false, nil
}

func (h *mcpUIHelper) callObservability(ctx context.Context, name string, a mcpArgs) (string, bool, error) {
	switch name {
	case "get_costs":
		h.set("namespace", a.Namespace)
		return h.pass(ctx, http.MethodGet, h.ui("/api/costs").query(h.query), nil)
	case "get_fleet":
		return h.pass(ctx, http.MethodGet, h.ui("/api/fleet"), nil)
	case "get_system_status":
		return h.pass(ctx, http.MethodGet, h.ui("/api/system/status"), nil)
	case "list_alerts":
		return h.pass(ctx, http.MethodGet, h.ui("/api/system/alerts"), nil)
	case "list_run_history":
		h.set("agentRef", a.Agent)
		h.set("phase", a.Phase)
		h.set("search", a.Search)
		h.setInt("limit", a.Limit)
		h.setInt("offset", a.Offset)
		return h.pass(ctx, http.MethodGet, h.ui("/api/runs/history").query(h.query), nil)
	case "list_audit_events":
		h.set("kind", a.Kind)
		h.set("namespace", a.Namespace)
		h.set("name", a.Name)
		h.setInt("limit", a.Limit)
		return h.pass(ctx, http.MethodGet, h.ui("/api/audit").query(h.query), nil)
	case "list_eval_datasets":
		h.set("namespace", a.Namespace)
		h.set("agent", a.Agent)
		return h.pass(ctx, http.MethodGet, h.ui("/api/evals/datasets").query(h.query), nil)
	case "list_eval_experiments":
		h.set("namespace", a.Namespace)
		if a.DatasetID > 0 {
			h.query.Set("datasetId", strconv.FormatInt(a.DatasetID, 10))
		}
		return h.pass(ctx, http.MethodGet, h.ui("/api/evals/experiments").query(h.query), nil)
	case "get_eval_experiment":
		u := h.ui("/api/evals/experiments").name("experiment_id", a.ExperimentID)
		switch a.View {
		case "", "detail":
		case "results", "summary", "review":
			u.add("/" + a.View)
		default:
			return "", true, errors.New("view must be detail, results, summary, or review")
		}
		return h.pass(ctx, http.MethodGet, u, nil)
	case "start_eval_experiment":
		return h.startEvalExperiment(ctx, a)
	case "cancel_eval_experiment":
		u := h.ui("/api/evals/experiments").name("experiment_id", a.ExperimentID).add("/cancel")
		return h.pass(ctx, http.MethodPost, u, nil)
	case "list_routing_events":
		h.set("namespace", a.Namespace)
		h.setInt("limit", a.Limit)
		return h.pass(ctx, http.MethodGet, h.ui("/api/routing-events").query(h.query), nil)
	case "list_routing_recommendations":
		h.set("namespace", a.Namespace)
		return h.pass(ctx, http.MethodGet, h.ui("/api/routing/recommendations").query(h.query), nil)
	case "act_routing_recommendation":
		if a.Action != "requestApply" && a.Action != "rollback" {
			return "", true, errors.New("action must be requestApply or rollback")
		}
		u := h.ui("/api/routing/recommendations").name("namespace", a.Namespace).name("name", a.Name).add("/action")
		return h.pass(ctx, http.MethodPost, u, map[string]string{"action": a.Action})
	}
	return "", false, nil
}

func (h *mcpUIHelper) startEvalExperiment(ctx context.Context, a mcpArgs) (string, bool, error) {
	if a.DatasetID <= 0 {
		return "", true, errors.New("dataset_id must be > 0")
	}
	if len(a.Arms) == 0 {
		return "", true, errors.New("arms must be non-empty")
	}
	body := map[string]any{"datasetId": a.DatasetID, "name": a.Name, "arms": a.Arms}
	if a.Repeats > 0 {
		body["repeats"] = a.Repeats
	}
	if a.BudgetUSD > 0 {
		body["budgetUsd"] = a.BudgetUSD
	}
	if a.RunBudgetUSD > 0 {
		body["runBudgetUsd"] = a.RunBudgetUSD
	}
	if a.TimeoutSeconds > 0 {
		body["timeoutSeconds"] = a.TimeoutSeconds
	}
	if a.Concurrency > 0 {
		body["concurrency"] = a.Concurrency
	}
	return h.pass(ctx, http.MethodPost, h.ui("/api/evals/experiments"), body)
}

func (h *mcpUIHelper) callResources(ctx context.Context, name string, a mcpArgs) (string, bool, error) {
	switch name {
	case "list_resources":
		if !slices.Contains(mcpResourceKinds, a.Kind) {
			return "", true, errors.New("invalid resource kind")
		}
		h.set("namespace", a.Namespace)
		return h.pass(ctx, http.MethodGet, h.ui("/api/resources").add("/"+a.Kind).query(h.query), nil)
	case "get_resource":
		if !slices.Contains(mcpResourceKinds, a.Kind) {
			return "", true, errors.New("invalid resource kind")
		}
		u := h.ui("/api/resources").add("/"+a.Kind).name("namespace", a.Namespace).name("name", a.Name)
		return h.pass(ctx, http.MethodGet, u, nil)
	case "create_resource":
		if !slices.Contains(mcpResourceKinds, a.Kind) {
			return "", true, errors.New("invalid resource kind")
		}
		if len(a.Manifest) == 0 {
			return "", true, errors.New("manifest is required")
		}
		return h.pass(ctx, http.MethodPost, h.ui("/api/resources").add("/"+a.Kind), a.Manifest)
	case "update_resource":
		if !slices.Contains(mcpResourceKinds, a.Kind) {
			return "", true, errors.New("invalid resource kind")
		}
		if len(a.Manifest) == 0 {
			return "", true, errors.New("manifest is required")
		}
		u := h.ui("/api/resources").add("/"+a.Kind).name("namespace", a.Namespace).name("name", a.Name)
		return h.pass(ctx, http.MethodPut, u, a.Manifest)
	case "delete_resource":
		if !slices.Contains(mcpResourceKinds, a.Kind) {
			return "", true, errors.New("invalid resource kind")
		}
		u := h.ui("/api/resources").add("/"+a.Kind).name("namespace", a.Namespace).name("name", a.Name)
		return h.pass(ctx, http.MethodDelete, u, nil)
	case "get_builder_options":
		h.set("namespace", a.Namespace)
		return h.pass(ctx, http.MethodGet, h.ui("/api/builder/options").query(h.query), nil)
	case "list_secrets":
		h.set("namespace", a.Namespace)
		return h.pass(ctx, http.MethodGet, h.ui("/api/secrets").query(h.query), nil)
	case "publish_agent":
		method := http.MethodPost
		if a.Unpublish {
			method = http.MethodDelete
		}
		u := h.ui("/api/agents").name("namespace", a.Namespace).name("name", a.Name).add("/publish")
		return h.pass(ctx, method, u, nil)
	}
	return "", false, nil
}

func isMCPUITool(name string) bool {
	for _, t := range mcpUITools() {
		if t.Name == name {
			return true
		}
	}
	return false
}
