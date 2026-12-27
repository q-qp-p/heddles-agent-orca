# Connecting to the agent-orca MCP Server

`aoctl mcp serve` exposes agent-orca as a Model Context Protocol (MCP) server over **stdio** (local workstation) or **Streamable HTTP** (hosted behind an authenticating proxy).

## 1. Install `aoctl`

```bash
go install github.com/heddles/agent-orca/cmd/aoctl@latest
# or from a checked-out agent-orca repo:
go install ./cmd/aoctl
```

## 2. Authenticate (stdio mode)

The MCP server calls:
- **External Task API** (`--endpoint` / `AOCTL_ENDPOINT`, default `http://localhost:8084`)
- **ACP API** (`--acp-endpoint` / `AOCTL_ACP_ENDPOINT`, default `http://localhost:8000`)
- **UI API** (optional: `--ui-endpoint` / `AOCTL_UI_ENDPOINT`, e.g. `http://localhost:8083`) — enables the 35 additional tools for approvals, workflow discovery/retry, schedules, KnowledgeBase docs, costs, fleet/health/alerts, evals, routing insights, and CRD management.

### OIDC (recommended — auto-refreshes while the server runs)

```bash
aoctl login \
  --endpoint https://tasks.example.com \
  --acp-endpoint https://acp.example.com \
  --auth-method oidc
```

### OAuth2 client credentials

```bash
aoctl login \
  --endpoint https://tasks.example.com \
  --acp-endpoint https://acp.example.com \
  --client-id <client-id> \
  --client-secret <client-secret>
```

> **Token lifetime**: OIDC logins with a refresh token renew automatically while `aoctl mcp serve` is running. Static tokens (`--token`, `AOCTL_TOKEN`) and client-credentials tokens do not auto-refresh — when they expire (`401`), run `aoctl login` again and restart the MCP server.

## 3. Configure an MCP client (stdio)

### Generic `mcp_config.json` (Antigravity, Claude Desktop, Cursor, etc.)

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

### Claude Code

```bash
claude mcp add agent-orca -- aoctl mcp serve --ui-endpoint https://ui.example.com
```

Omit `--ui-endpoint` (and leave `AOCTL_UI_ENDPOINT` unset) if you only want to expose the 21 core ACP/Task/Board tools.

## 4. Hosted Streamable HTTP mode (`--listen`)

For remote MCP clients that connect to a URL, run `aoctl mcp serve --listen` behind an authenticating proxy that injects each user's token:

```bash
aoctl mcp serve \
  --listen :8080 \
  --token-header X-Orca-Token \
  --endpoint http://tasks.internal:8084 \
  --acp-endpoint http://acp.internal:8000 \
  --ui-endpoint http://ui.internal:8083
```

- Stateless: holds no credentials and ignores saved `~/.aoctl/config.json`. Every request without a valid token receives `401`.
- Default `--token-header` is `Authorization` (expects `Bearer <token>`); custom headers take the bare token.
- Serves plain HTTP (`POST /` for JSON-RPC, `GET /healthz` for probes) — keep it reachable only behind your authenticating proxy.
