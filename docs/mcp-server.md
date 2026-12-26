# MCP server

`aoctl mcp serve` is a [Model Context Protocol](https://modelcontextprotocol.io)
server. Any MCP client that can launch a stdio server (Claude Code, Claude
Desktop and other agent harnesses) gets agent-orca's agents, runs, tasks,
workflows and boards as tools.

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
   {"mcpServers": {"agent-orca": {"command": "aoctl", "args": ["mcp", "serve"]}}}
   ```

   With Claude Code: `claude mcp add agent-orca -- aoctl mcp serve`.

Pass `--endpoint` and `--acp-endpoint` in `args` (or set `AOCTL_ENDPOINT` and
`AOCTL_ACP_ENDPOINT`) to override the saved login.

## Over HTTP

For clients that connect to a URL, run the same server with `--listen` behind a
proxy that signs users in and passes each user's agent-orca token on:

```bash
aoctl mcp serve --listen :8080 --token-header X-Orca-Token \
  --endpoint http://tasks.internal:8084 --acp-endpoint http://acp.internal:8000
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

| Tools | API |
|---|---|
| `list_agents`, `get_agent`, `start_run`, `get_run`, `reply_run`, `cancel_run`, `get_session` | ACP |
| `list_tasks`, `get_task`, `rate_run`, `start_workflow`, `get_workflow_run` | External Task |
| `list_boards`, `get_board`, `get_board_artifact`, `post_board_message`, `pause_board`, `resume_board`, `close_board` | External Task (`/v1/boards`) |

Read-only tools are annotated `readOnlyHint`; `cancel_run` and `close_board` are
annotated `destructiveHint`. Whether a client asks before calling a tool is the
client's setting.

`list_tasks` covers runs submitted through the task API or by workflows, not
runs made by `start_run`. Approvals, schedules, costs, evaluations, triggers,
knowledge and resource editing are UI API features and are not tools here.
