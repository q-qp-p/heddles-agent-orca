---
name: agent-orca
description: >-
  Work with agent-orca through its Model Context Protocol (MCP) server
  (`aoctl mcp serve`). Use this skill when discovering or invoking agent-orca
  agents, debugging runs via events, managing multi-turn sessions and
  clarifications, running or retrying AgentWorkflows, steering Agent Boards,
  deciding human approvals, managing schedules or KnowledgeBase documents,
  checking costs/fleet/alerts/evals, or managing agent-orca CRD resources.
---

# Using agent-orca via MCP

agent-orca runs and governs AI agents, workflows, schedules, knowledge bases,
evaluations, and collaborative Agent Boards on Kubernetes. Its MCP server
(`aoctl mcp serve`) exposes:

- **21 core tools** (always available via ACP + External Task API): agents,
  routing check, runs, run events, clarifications, sessions, tasks/spend,
  model-routing feedback, workflow execution, and Agent Boards.
- **36 UI API tools** (automatically enabled when `--ui-endpoint` or
  `AOCTL_UI_ENDPOINT` is configured): human approvals, workflow discovery & step
  retry, schedules, KnowledgeBase documents, costs, fleet/health/alerts, run
  history, audit log, evaluations, routing insights, builder options, managed
  secret metadata (`list_secrets`), agent publishing, and full CRD CRUD.

For complete parameter schemas and limits, read [references/tools.md](./references/tools.md).
For copy-paste CRD manifests (`ModelProvider`, `ModelSelector`, `MCPServer`, `KnowledgeBase`, `Agent`, `AgentSchedule`), read [references/manifests.md](./references/manifests.md).
If tools are missing or return auth/endpoint errors, see [references/setup.md](./references/setup.md).

## Choose the right primitive

| Goal | Primary tools | Notes |
|---|---|---|
| Delegate a focused task or Q&A | `list_agents` -> `get_agent` -> `start_run` -> `get_run` | Inspect manifest first; supports `content_type` (e.g. `application/json`). |
| Let agent-orca pick the agent | `get_routing` -> `start_run(agent: "auto", ...)` | Check `get_routing` first to confirm `auto` is enabled. |
| Debug a slow or failed run | `get_run_events`, `get_task` | `get_run_events` shows tool calls, guardrails, and model routing; `get_task` shows `spendUSD`. |
| Multi-turn conversation | `start_run(..., session_id)` + `get_session` | Strip `/runs/` from `get_session.history` before calling `get_run`. |
| Deterministic multi-step pipeline | `list_workflows(mode: "template")` -> `start_workflow` -> `get_workflow` / `get_workflow_run` | Use `retry_workflow_step` to revive a failed step. |
| Multi-agent collaboration & steering | `list_boards` -> `get_board` -> `post_board_message` | Poll incrementally with `since`; pass `wake: false` to avoid unwanted wakes. |
| Unblock human approvals | `list_approvals(status: "pending")` -> `decide_approval` | Always confirm with the user before approving/rejecting. |
| Manage schedules | `list_schedules`, `get_schedule_runs`, `suspend_schedule`, `resume_schedule`, `trigger_schedule` | Requires UI API (`--ui-endpoint`). |
| Manage RAG / KnowledgeBase docs | `list_knowledge_bases`, `list_kb_documents`, `put_kb_document`, `delete_kb_document` | Only UI-owned KnowledgeBases are editable (check `list_kb_documents.editable`). |
| Monitor costs, fleet, health, audit | `get_costs`, `get_fleet`, `get_system_status`, `list_alerts`, `list_run_history`, `list_audit_events` | Requires UI API. |
| Run & inspect evaluations | `list_eval_datasets`, `list_eval_experiments`, `get_eval_experiment`, `start_eval_experiment`, `cancel_eval_experiment` | Pass `view` (`detail`, `results`, `summary`, `review`) on `get_eval_experiment`. |
| Create or edit CRDs / build agents | `get_builder_options`, `list_resources`, `get_resource`, `create_resource`, `update_resource`, `delete_resource`, `publish_agent` | Only UI-owned resources can be modified/deleted; `update_resource` requires `metadata.resourceVersion` from `get_resource`. |

## Core workflows

### 1. Discover and inspect before delegating

1. Call `list_agents` to see agents available to the caller's tenant (`description` is truncated to 300 chars).
2. Before delegating a non-trivial task, call `get_agent(agent)` to inspect `allowed_tools`, `knowledge_bases`, `guardrail_policy`, `input_schema`, `output_schema`, and `clarify_available`.
3. If you want automatic routing, call `get_routing` first to verify `auto` is enabled, or handle `400 auto_unavailable`, `404 no_agents`, or `422 agent_undecided` (which lists candidate `data.agents`).

### 2. Run an agent asynchronously and handle clarifications

1. Call `start_run(agent, task, session_id?, content_type?)`.
   - `task` must be 1 to 8,000 characters. Pass `content_type: "application/json"` if `get_agent` shows the agent expects JSON.
2. `start_run` is asynchronous and returns a `run_id`. Poll `get_run(run_id)` with backoff (2s -> 5s -> 10s) until it leaves `created` / `in-progress`.
   - **503 fallback**: If `get_run` returns `503` (`streaming not available`), poll `get_task(run_id)` until `status` is `Succeeded`, `Failed`, or `WaitingForInput`.
   - **Check approvals**: If a run appears stalled, call `list_approvals(status: "pending", run_id)` (when UI API is enabled) to see if a tool call is waiting for human approval.
   - **Debug**: Call `get_run_events(run_id)` to inspect tool calls, guardrails, and routing decisions.
3. Handle terminal and interactive states:
   - **`completed`**: Return `answer`.
   - **`awaiting`**: The agent called `_clarify`. **The `answer` field is the agent's question, not a final result.** Answer from known context or ask the user, then call `reply_run(run_id, answer)`. **`reply_run` returns a new `run_id`** — poll that new `run_id`.
   - **`failed` / `cancelled`**: Report `error` and check `get_run_events(run_id)` / `get_task(run_id)` for diagnostics and spend.

### 3. Maintain multi-turn conversations (`session_id`)

- Pass a stable `session_id` (matching `^[A-Za-z0-9][A-Za-z0-9._-]{0,120}$`) across `start_run` calls.
- History carries across runs by the same user with the same agent (and `auto` sticks to the chosen agent for that session).
- `get_session(session_id)` returns `history: ["/runs/<run_id>", ...]` — **strip the `"/runs/"` prefix** before passing IDs to `get_run`, `get_run_events`, or `get_task`.

### 4. Tasks, spend, and ratings

- `list_tasks` ONLY lists runs submitted via the External Task API or workflows (**excludes `start_run` runs**; capped at 50 newest, outputs truncated to 200 chars).
- `get_task(run_id)` works on **any `run_id`** (including `start_run`) and returns full output and `spendUSD`.
- Use `rate_run(run_id, rating, comment?)` (`1` or `-1`) when the user gives explicit feedback on model selection.

### 5. Workflows (templates, DAG inspection, retries)

- When UI API is enabled, call `list_workflows(mode: "template")` to discover template names and their required `parameters`. Otherwise, ask the user for the template name.
- Pass all `parameters` to `start_workflow(template, parameters?)` as strings (`{"priority": "1", "dry_run": "true"}`).
- Poll `get_workflow_run(template, run_id)` for top-level status/output/spend, or `get_workflow(namespace, name)` for step-by-step DAG status.
- If a step fails, call `retry_workflow_step(namespace, name, step)` to re-run it (this also revives a failed workflow).

### 6. Agent Boards (incremental polling, verification, steering)

1. Call `list_boards(status: "open")`. Each summary uses `id` (pass as `board_id`) and `namespace`.
2. Call `get_board(namespace, board_id, since?, limit?)` (default `limit` is 50).
   - Track the highest `seq` and pass `since: <last_seq>` on subsequent polls.
   - Check `verified: true` on messages and artifacts; if `verified: false`, plaintext is withheld due to signature/tamper failure (`verifyError`) — alert the user immediately.
3. Fetch artifacts with `get_board_artifact(namespace, board_id, name, version?)`. Check `encoding` (`"utf-8"` vs `"base64"`). Names containing `/` are rejected.
4. Post steering messages with `post_board_message(namespace, board_id, body, to?, wake?)`:
   - Omit `to` to broadcast. For cross-namespace members, pass `member.agent` (`"<namespace>/<agentName>"`) from `get_board` (bare names default to the board's namespace and fail with `400`).
   - Pass `wake: false` to leave notes without waking agents (saving spend/wake quota).
5. Use `pause_board` / `resume_board` to control wakes; `close_board` permanently closes the board and reclaims sandboxes.

### 7. Managing CRDs, KnowledgeBases, Approvals, and Schedules (UI API)

- **Creating models, MCP servers, KBs, and agents (`create_resource`)**: Call `list_secrets` first to discover user-created secret & key names (never ask users to paste secret values into chat — direct them to Web UI **Settings -> Secrets** or `aoctl secrets set`), then follow the copy-paste JSON manifests in [references/manifests.md](./references/manifests.md) (`apiVersion: "agentorca.agentorca.io/v1alpha1"`).
- **CRD updates (`update_resource`)**: Always call `get_resource(kind, namespace, name)` first and preserve `metadata.resourceVersion` in `manifest` (stale versions return `409`). Only UI-owned resources (`agentorca.io/owner: ui`) can be edited or deleted via the UI API; Git-managed resources must be edited in Git.
- **KnowledgeBase documents**: Check `list_kb_documents(namespace, name)` first to confirm `editable: true`. `put_kb_document` accepts raw UTF-8 text (e.g. `.md`, `.txt`) up to 512 KiB.
- **Approvals**: `decide_approval` requires `admin` role and membership in the approval's `approverGroups` (if any). **Never approve or reject on your own without explicit user confirmation.**

## Safety, limits, and error handling

- **Always confirm destructive or high-impact actions** with the user before calling: `close_board`, `cancel_run`, `decide_approval`, `delete_kb_document`, `delete_resource`, `cancel_eval_experiment`, `publish_agent`, or `act_routing_recommendation`.
- **Identifier regex**: Path arguments must match `^[A-Za-z0-9][A-Za-z0-9._-]{0,120}$`.
- **Text limits**: `task`, `answer`, and board `body` must be 1 to 8,000 characters; `put_kb_document` `content` up to 512 KiB.
- **Error codes**:
  - `401 Unauthorized`: Token missing/expired (OIDC refreshes automatically; static/client-credentials tokens require `aoctl login` and restarting the MCP server).
  - `402 Payment Required`: Tenant daily budget (`budgetPerDayUSD`) exceeded — stop launching runs.
  - `403 Forbidden`: Insufficient role (`viewer` / `runner` / `builder` / `admin`) or namespace/approver group restriction.
  - `409 Conflict`: Stale `resourceVersion`, non-pending approval, closed board, or Git-owned resource.
  - `429 Too Many Requests`: Tenant rate limit hit — back off before retrying.
  - `503 Service Unavailable`: Optional backend (PostgreSQL, Agent Boards, archival, or streaming) is disabled on the cluster.
