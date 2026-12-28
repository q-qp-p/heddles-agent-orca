# agent-orca MCP Tool Reference

All 56 tools served by `aoctl mcp serve` ([mcp_tools.go](../../../cmd/aoctl/mcp_tools.go) and [mcp_tools_ui.go](../../../cmd/aoctl/mcp_tools_ui.go)).

## Global validation rules

- **Name / ID parameters** (`agent`, `run_id`, `session_id`, `template`, `namespace`, `board_id`, `name`, `approval_id`, `step`, `doc`, `experiment_id`): must match `^[A-Za-z0-9][A-Za-z0-9._-]{0,120}$`.
- **Text parameters** (`task`, `answer`, `body`): 1 to 8,000 characters, non-empty after trimming whitespace. `put_kb_document.content`: 1 to 524,288 bytes (512 KiB) UTF-8 text.
- **Annotations**:
  - `readOnly`: `readOnlyHint: true`
  - `write`: `readOnlyHint: false, destructiveHint: false`
  - `destructive`: `readOnlyHint: false, destructiveHint: true`

---

## Core tools — ACP API (9 tools, always enabled)

| Tool | Kind | Required args | Optional args | Notes & behavior |
|---|---|---|---|---|
| `list_agents` | `readOnly` | — | — | Fetches up to 1,000 agents for the tenant. Returns `[{name, description}]` with `description` truncated to 300 chars. |
| `get_agent` | `readOnly` | `agent` | — | Full agent manifest: `description`, `input_content_types`, `output_content_types`, `input_schema`, `output_schema`, `allowed_tools`, `knowledge_bases`, `guardrail_policy`, `clarify_available`. |
| `get_routing` | `readOnly` | — | — | Returns `{auto, reason?, agents}` showing whether `agent: "auto"` is enabled and which agents can be picked. |
| `start_run` | `write` | `agent`, `task` | `session_id`, `content_type` | Launches an async run. `content_type` defaults to `"text/plain"` (use `"application/json"` for JSON-input agents). `agent: "auto"` invokes automatic routing. |
| `get_run` | `readOnly` | `run_id` | — | Returns `{run_id, status, answer, error?, note?}`. While running, returns `{"status":"in-progress"}` (or HTTP `503` if streaming is disabled — fall back to `get_task`). When `status == "awaiting"`, `answer` is the agent's question. |
| `get_run_events` | `readOnly` | `run_id` | — | Trace and lifecycle events of a run (tool calls, guardrails, model routing, errors). |
| `reply_run` | `write` | `run_id`, `answer` | — | Resumes an `awaiting` run. Returns the continuation run object (including the **new `run_id`** to poll). |
| `cancel_run` | `destructive` | `run_id` | — | Cancels a running run. Returns `{"ok":true}`. |
| `get_session` | `readOnly` | `session_id` | — | Returns `{id, history}` where `history` entries are URI paths (`"/runs/<run_id>"`). Strip `"/runs/"` before calling `get_run`, `get_run_events`, or `get_task`. |

---

## Core tools — External Task API & Workflows (5 tools, always enabled)

| Tool | Kind | Required args | Optional args | Notes & behavior |
|---|---|---|---|---|
| `list_tasks` | `readOnly` | — | `agent`, `status` | Up to 50 newest tasks submitted via the External Task API or workflows (**excludes `start_run` runs**). `status` enum: `Pending`, `Running`, `WaitingForInput`, `Succeeded`, `Failed`. Output truncated to 200 chars. |
| `get_task` | `readOnly` | `run_id` | — | Full task/run details including `status`, full `output`, and `spendUSD`. **Works with any `run_id`**, including `start_run`. |
| `rate_run` | `write` | `run_id`, `rating` | `comment` | Rates model routing choice: `1` (thumbs up) or `-1` (thumbs down). Returns `{"ok":true}`. |
| `start_workflow` | `write` | `template` | `parameters` | Starts an instance of a workflow template. `parameters` is `map[string]string` (all values as strings). |
| `get_workflow_run` | `readOnly` | `template`, `run_id` | — | Returns `{id, workflow, status, output?, spendUSD?, createdAt?, completedAt?, metadata?}`. |

---

## Core tools — Agent Boards (7 tools, always enabled)

All board-specific tools require `namespace` and `board_id` (from `list_boards`, where the ID field is `id`).

| Tool | Kind | Required args | Optional args | Notes & behavior |
|---|---|---|---|---|
| `list_boards` | `readOnly` | — | `status` | `status` enum: `open`, `paused`, `closed`. Returns `{boards: [{id, namespace, status, topic, nextSeq, ...}]}`. |
| `get_board` | `readOnly` | `namespace`, `board_id` | `since`, `limit` | Returns `{board, members, messages, artifacts, wakes}`. Default `limit` is 50. Pass `since` (integer `seq`) for incremental reads. Check `verified` on messages (`false` = tamper/signature error). |
| `get_board_artifact` | `readOnly` | `namespace`, `board_id`, `name` | `version` | Returns `{name, version, content, encoding, verified, verifyError?, ...}`. `encoding` is `"utf-8"` or `"base64"`. Names with `/` are rejected. |
| `post_board_message` | `write` | `namespace`, `board_id`, `body` | `to`, `wake` | Posts a human-signed message. `to` is `[]string` (use `"<ns>/<agentName>"` for cross-namespace members; omit to broadcast). `wake` defaults to waking addressed peers; set `false` to skip wakes. |
| `pause_board` | `write` | `namespace`, `board_id` | — | Pauses the board and suppresses automatic wakes. |
| `resume_board` | `write` | `namespace`, `board_id` | — | Resumes a paused board. |
| `close_board` | `destructive` | `namespace`, `board_id` | — | Permanently closes the board, cancels in-flight wakes, and reclaims sandboxes. |

---

## UI API tools (35 tools, enabled when `--ui-endpoint` or `AOCTL_UI_ENDPOINT` is set)

### Approvals (2)

| Tool | Kind | Required args | Optional args | Notes |
|---|---|---|---|---|
| `list_approvals` | `readOnly` | — | `status`, `run_id`, `namespace` | `status` enum: `pending`, `approved`, `rejected`, `expired`. |
| `decide_approval` | `write` | `approval_id`, `decision` | `reason` | `decision`: `"approve"` \| `"reject"`. Requires `admin` role + approver group membership. |

### Workflows (3)

| Tool | Kind | Required args | Optional args | Notes |
|---|---|---|---|---|
| `list_workflows` | `readOnly` | — | `namespace`, `mode` | `mode`: `"workflow"` \| `"template"`. Use `mode: "template"` to discover templates for `start_workflow`. |
| `get_workflow` | `readOnly` | `namespace`, `name` | — | Full step-by-step DAG status, outputs, and spend. |
| `retry_workflow_step` | `write` | `namespace`, `name`, `step` | — | Retries a failed step (revives completed/failed workflows too). |

### Schedules (5)

| Tool | Kind | Required args | Optional args | Notes |
|---|---|---|---|---|
| `list_schedules` | `readOnly` | — | `namespace` | Lists schedules with cron, timezone, state, next run, last result, and spend. |
| `get_schedule_runs` | `readOnly` | `namespace`, `name` | — | Lists recent runs triggered by the schedule. |
| `suspend_schedule` | `write` | `namespace`, `name` | — | Suspends future scheduled runs. |
| `resume_schedule` | `write` | `namespace`, `name` | — | Resumes schedule or clears failure breaker. |
| `trigger_schedule` | `write` | `namespace`, `name` | — | Triggers an immediate run now. |

### Knowledge Bases / RAG (4)

| Tool | Kind | Required args | Optional args | Notes |
|---|---|---|---|---|
| `list_knowledge_bases` | `readOnly` | — | `namespace` | Lists tenant KnowledgeBases. |
| `list_kb_documents` | `readOnly` | `namespace`, `name` | — | Lists documents plus `editable` flag and `reason` if read-only. |
| `put_kb_document` | `write` | `namespace`, `name`, `doc`, `content` | — | Uploads raw UTF-8 text (e.g. `.md`, `.txt`) to a UI-owned KnowledgeBase. Requires `builder` role. |
| `delete_kb_document` | `destructive` | `namespace`, `name`, `doc` | — | Deletes a document from a UI-owned KnowledgeBase. |

### Costs, Fleet, Health, History & Audit (6)

| Tool | Kind | Required args | Optional args | Notes |
|---|---|---|---|---|
| `get_costs` | `readOnly` | — | `namespace` | Spend and budget breakdown. |
| `get_fleet` | `readOnly` | — | — | Running agents, warm deployments, and active workloads. |
| `get_system_status` | `readOnly` | — | — | Platform and cluster component health. |
| `list_alerts` | `readOnly` | — | — | Active system, quota, and budget alerts. |
| `list_run_history` | `readOnly` | — | `agent`, `phase`, `search`, `limit`, `offset` | Searches archived runs (requires PostgreSQL archival). |
| `list_audit_events` | `readOnly` | — | `kind`, `namespace`, `name`, `limit` | Queries audit trail (requires `admin` role + PostgreSQL). |

### Evaluations (5)

| Tool | Kind | Required args | Optional args | Notes |
|---|---|---|---|---|
| `list_eval_datasets` | `readOnly` | — | `namespace`, `agent` | Lists evaluation datasets. |
| `list_eval_experiments` | `readOnly` | — | `namespace`, `dataset_id` | Lists evaluation experiments. |
| `get_eval_experiment` | `readOnly` | `experiment_id` | `view` | `view`: `"detail"` (default), `"results"`, `"summary"`, `"review"`. |
| `start_eval_experiment` | `write` | `dataset_id`, `name`, `arms` | `repeats`, `budget_usd`, `run_budget_usd`, `timeout_seconds`, `concurrency` | Starts a new eval experiment. Requires `builder` role. |
| `cancel_eval_experiment` | `destructive` | `experiment_id` | — | Cancels a running eval experiment. |

### Routing Insights (3)

| Tool | Kind | Required args | Optional args | Notes |
|---|---|---|---|---|
| `list_routing_events` | `readOnly` | — | `namespace`, `limit` | Lists model/agent routing decisions (requires PostgreSQL). |
| `list_routing_recommendations` | `readOnly` | — | `namespace` | Lists `RoutingRecommendation` resources. |
| `act_routing_recommendation` | `write` | `namespace`, `name`, `action` | — | `action`: `"requestApply"` \| `"rollback"`. Requires `builder` role and signed-in user. |

### Resources, Catalog & Builder (7)

Valid `kind` enum: `agents`, `tools`, `mcpservers`, `modelproviders`, `knowledgebases`, `modelselectors`, `agentdeployments`, `agentworkflows`, `agentschedules`.

| Tool | Kind | Required args | Optional args | Notes |
|---|---|---|---|---|
| `list_resources` | `readOnly` | `kind` | `namespace` | Lists CRDs of `kind` with ownership metadata. |
| `get_resource` | `readOnly` | `kind`, `namespace`, `name` | — | Fetches full CRD JSON (including `metadata.resourceVersion`). |
| `create_resource` | `write` | `kind`, `manifest` | — | Creates a UI-owned CRD (`agentorca.io/owner: ui`). |
| `update_resource` | `write` | `kind`, `namespace`, `name`, `manifest` | — | Server-side applies a UI-owned CRD (`manifest` must include `metadata.resourceVersion`). |
| `delete_resource` | `destructive` | `kind`, `namespace`, `name` | — | Deletes a UI-owned CRD. |
| `get_builder_options` | `readOnly` | — | `namespace` | Lists available models, tools, MCP servers, KBs, guardrails, and managed secret names/keys for building agents. |
| `list_secrets` | `readOnly` | — | `namespace` | Lists UI-managed tenant secret names, keys, and `referencedBy` metadata (never returns values; users set keys in Web UI **Settings → Secrets** or `aoctl secrets set`). |
| `publish_agent` | `write` | `namespace`, `name` | `unpublish` | Publishes an agent (`POST`), or unpublishes when `unpublish: true` (`DELETE`). |
