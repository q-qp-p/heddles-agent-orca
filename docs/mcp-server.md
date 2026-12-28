# MCP server

`aoctl mcp serve` is a [Model Context Protocol](https://modelcontextprotocol.io)
server. Any MCP client that can launch a stdio server (Claude Code, Claude
Desktop, Antigravity, Cursor, and other agent harnesses) gets agent-orca's
agents, runs, tasks, workflows, boards — and, when `--ui-endpoint` is set,
approvals, schedules, knowledge bases, costs, evaluations, and resources — as
tools.

On stdio it runs on your own computer and calls the APIs with your token, so agent-orca's
roles and tenant rules decide what each tool may do. Nothing new is exposed by
the cluster.

## Set up

1. Build or install `aoctl`:

   ```bash
   go install ./cmd/aoctl
   ```

2. Log in. The server needs both the External Task API and the ACP API:

   ```bash
   aoctl login --endpoint https://tasks.example.com --acp-endpoint https://acp.example.com --auth-method oidc
   ```

3. Add the server to your MCP client. Most clients take this form:

   ```json
   {
     "mcpServers": {
       "agent-orca": {
         "command": "aoctl",
         "args": ["mcp", "serve", "--ui-endpoint", "https://ui.example.com"]
       }
     }
   }
   ```

   With Claude Code: `claude mcp add agent-orca -- aoctl mcp serve --ui-endpoint https://ui.example.com`.

Pass `--endpoint`, `--acp-endpoint`, and `--ui-endpoint` in `args` (or set
`AOCTL_ENDPOINT`, `AOCTL_ACP_ENDPOINT`, and `AOCTL_UI_ENDPOINT`) to override the
saved login. Omit `--ui-endpoint` to expose only the 21 core ACP, Task, and
Board tools.

## Over HTTP

For clients that connect to a URL, run the same server with `--listen` behind a
proxy that signs users in and passes each user's agent-orca token on:

```bash
aoctl mcp serve --listen :8080 --token-header X-Orca-Token \
  --endpoint http://tasks.internal:8084 \
  --acp-endpoint http://acp.internal:8000 \
  --ui-endpoint http://ui.internal:8083
```

The server is stateless and holds no credential: a request without a token gets
401, and no saved login is used. With the default `--token-header Authorization`
the header takes the `Bearer <token>` form. It serves plain HTTP and does not
sign anyone in, so keep it reachable only through the proxy. `GET /healthz` is
for probes.

## Sign-in lifetime

An OIDC login with a refresh token is renewed while the server runs. Any other
token (client credentials, `--token`, `AOCTL_TOKEN`) is used as it is: when it
expires, log in again and restart the MCP server.

## Tools

### Core tools (always enabled)

| Tools | API |
|---|---|
| `list_agents`, `get_agent`, `get_routing`, `start_run`, `get_run`, `get_run_events`, `reply_run`, `cancel_run`, `get_session` | ACP |
| `list_tasks`, `get_task`, `rate_run`, `start_workflow`, `get_workflow_run` | External Task |
| `list_boards`, `get_board`, `get_board_artifact`, `post_board_message`, `pause_board`, `resume_board`, `close_board` | External Task (`/v1/boards`) |

### UI API tools (enabled when `--ui-endpoint` or `AOCTL_UI_ENDPOINT` is set)

| Area | Tools |
|---|---|
| Approvals | `list_approvals`, `decide_approval` |
| Workflows | `list_workflows`, `get_workflow`, `retry_workflow_step` |
| Schedules | `list_schedules`, `get_schedule_runs`, `suspend_schedule`, `resume_schedule`, `trigger_schedule` |
| Knowledge Bases | `list_knowledge_bases`, `list_kb_documents`, `put_kb_document`, `delete_kb_document` |
| Costs, fleet & audit | `get_costs`, `get_fleet`, `get_system_status`, `list_alerts`, `list_run_history`, `list_audit_events` |
| Evaluations | `list_eval_datasets`, `list_eval_experiments`, `get_eval_experiment`, `start_eval_experiment`, `cancel_eval_experiment` |
| Routing insights | `list_routing_events`, `list_routing_recommendations`, `act_routing_recommendation` |
| Resources & builder | `list_resources`, `get_resource`, `create_resource`, `update_resource`, `delete_resource`, `get_builder_options`, `list_secrets`, `publish_agent` |

Read-only tools are annotated `readOnlyHint`; destructive tools (`cancel_run`,
`close_board`, `delete_kb_document`, `cancel_eval_experiment`, `delete_resource`)
are annotated `destructiveHint`. Whether a client asks before calling a tool is
the client's setting.

`list_tasks` covers runs submitted through the task API or by workflows, not
runs made by `start_run` (use `get_task` with any `run_id` to inspect spend and
full output).

## Agent Skill

A portable Agent Skill (`SKILL.md` + references) for external agents using this
MCP server is included in [`skills/agent-orca/`](https://github.com/heddles/agent-orca/tree/main/skills/agent-orca).
