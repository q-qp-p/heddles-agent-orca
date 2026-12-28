# agent-orca CRD Manifest Cheat Sheet

Copy-paste-ready JSON manifests for `create_resource(kind, manifest)` and `update_resource(kind, namespace, name, manifest)`.

All agent-orca CRDs use:
- **`apiVersion`**: `"agentorca.agentorca.io/v1alpha1"`
- **`metadata.namespace`**: Your tenant namespace (discover it from `list_secrets`, `list_resources`, or `get_builder_options`).
- **Ownership**: Resources created via `create_resource` are automatically tagged `agentorca.io/owner: ui` and can later be updated or deleted via MCP. When updating, always call `get_resource(kind, namespace, name)` first and preserve `metadata.resourceVersion`.

---

## End-to-End Setup Order (New Tenant)

1. **Secrets (human step)**: Ask the user to add their API keys in the Web UI (**Settings -> Secrets**) or via `aoctl secrets set`. Never ask the user to paste secret values into chat.
2. **Discover secret names**: Call `list_secrets()` to see available `{name, namespace, keys}`.
3. **Create a `ModelProvider`** (`kind: "modelproviders"`) referencing the secret via `spec.credentialsRef`.
4. **Create a `ModelSelector`** (`kind: "modelselectors"`) pointing to one or more `ModelProvider`s.
5. *(Optional)* **Create `MCPServer`s** (`kind: "mcpservers"`) and/or **`KnowledgeBase`s** (`kind: "knowledgebases"`).
6. **Create an `Agent`** (`kind: "agents"`) pointing to the `ModelSelector`, tools, and knowledge bases.
7. **Smoke-test**: Call `start_run(agent, task)` -> `get_run(run_id)` -> `get_run_events(run_id)`.

---

## 1. ModelProvider (`kind: "modelproviders"`)

Connects an LLM endpoint. Common `spec.litellmModel` prefixes:
- Anthropic: `"anthropic/claude-sonnet-4-6"`
- OpenAI: `"openai/gpt-4o"`
- Google Gemini: `"gemini/gemini-2.5-flash"`
- Ollama / self-hosted: `"ollama/llama3.2"` or `"openai/<model>"` with `spec.baseURL`

```json
{
  "apiVersion": "agentorca.agentorca.io/v1alpha1",
  "kind": "ModelProvider",
  "metadata": {
    "name": "claude-sonnet",
    "namespace": "<tenant-namespace>"
  },
  "spec": {
    "litellmModel": "anthropic/claude-sonnet-4-6",
    "credentialsRef": {
      "name": "anthropic-api-key",
      "key": "api-key"
    },
    "capabilities": ["reasoning", "code"],
    "latencyProfile": "medium"
  }
}
```

For a self-hosted or custom OpenAI-compatible endpoint, add `"baseURL": "https://..."` under `spec`. For Anthropic keys not scoped to a single workspace, add `"workspaceID": "<id>"`.

---

## 2. ModelSelector (`kind: "modelselectors"`)

Routes LLM calls across one or more `ModelProvider`s in the same namespace. Every `Agent` references a `ModelSelector`.

**Single provider (minimal):**

```json
{
  "apiVersion": "agentorca.agentorca.io/v1alpha1",
  "kind": "ModelSelector",
  "metadata": {
    "name": "default",
    "namespace": "<tenant-namespace>"
  },
  "spec": {
    "strategy": "rule-based",
    "providers": [
      {
        "name": "claude-sonnet",
        "weight": 100
      }
    ]
  }
}
```

**Multi-provider with fallback and budget cap:**

```json
{
  "apiVersion": "agentorca.agentorca.io/v1alpha1",
  "kind": "ModelSelector",
  "metadata": {
    "name": "smart-router",
    "namespace": "<tenant-namespace>"
  },
  "spec": {
    "strategy": "rule-based",
    "providers": [
      { "name": "claude-sonnet", "weight": 80 },
      { "name": "gemini-flash", "weight": 20 }
    ],
    "fallbackChain": ["claude-sonnet", "gemini-flash"],
    "capabilityRouting": {
      "code": "claude-sonnet",
      "fast": "gemini-flash"
    },
    "budgetCap": {
      "perRun": "0.50",
      "perDay": "10.00"
    }
  }
}
```

---

## 3. MCPServer (`kind: "mcpservers"`)

Connects a remote HTTP/SSE MCP server (or stdio OCI sidecar).

> **Important**: `spec.allowedAgents` is **deny-by-default**. If omitted or empty, no agent can call this MCP server. When `discoverability` is `"enabled"` (the default) and `spec.tools` is omitted, the controller creates a connector `Tool` with the same name as the `MCPServer` — add that name to `Agent.spec.tools`.

```json
{
  "apiVersion": "agentorca.agentorca.io/v1alpha1",
  "kind": "MCPServer",
  "metadata": {
    "name": "github-mcp",
    "namespace": "<tenant-namespace>"
  },
  "spec": {
    "transport": "http",
    "url": "https://example.com/mcp",
    "discoverability": "enabled",
    "auth": {
      "bearerToken": {
        "name": "github-mcp-token",
        "key": "token"
      }
    },
    "allowedAgents": ["my-assistant"]
  }
}
```

Auth options for HTTP/SSE: `auth.bearerToken` (`SecretKeyRef`), `auth.apiKey` (`{ headerName, secretKeyRef }`), or `auth.headers` (`[{ name, prefix?, secretKeyRef }]`). For `stdio` transport (`ociRef` + `args`), use `envFrom` (`[{ name, valueFrom: { secretKeyRef: { name, key } } }]`) instead of `auth`.

---

## 4. KnowledgeBase (`kind: "knowledgebases"`)

Provisions a Qdrant vector store for RAG. Requires a `ModelSelector` whose model supports `/v1/embeddings`.

```json
{
  "apiVersion": "agentorca.agentorca.io/v1alpha1",
  "kind": "KnowledgeBase",
  "metadata": {
    "name": "project-docs",
    "namespace": "<tenant-namespace>"
  },
  "spec": {
    "description": "Project runbooks and reference notes.",
    "embedding": {
      "modelSelectorRef": "embeddings",
      "chunkSize": 512,
      "chunkOverlap": 64
    },
    "vectorStore": {
      "provider": "qdrant",
      "storageSize": "5Gi"
    }
  }
}
```

After creation, upload Markdown or text documents with `put_kb_document(namespace, name, filename, content)` and attach `"project-docs"` to `Agent.spec.knowledgeBases`.

---

## 5. Agent (`kind: "agents"`)

Uses the built-in `ghcr.io/heddles/agent-orca/openai-reference:latest` runtime by default (works with any OpenAI-compatible `ModelSelector` routed through `model-router`).

```json
{
  "apiVersion": "agentorca.agentorca.io/v1alpha1",
  "kind": "Agent",
  "metadata": {
    "name": "my-assistant",
    "namespace": "<tenant-namespace>"
  },
  "spec": {
    "modelSelectorRef": "default",
    "systemPrompt": "You are a concise, helpful assistant.",
    "runtime": {
      "ociRef": "ghcr.io/heddles/agent-orca/openai-reference:latest",
      "framework": "openai-compatible"
    },
    "tools": ["github-mcp"],
    "knowledgeBases": ["project-docs"],
    "routing": {
      "description": "General assistant for project questions and GitHub tasks.",
      "useWhen": ["Summarize issues", "Answer questions from project docs"]
    }
  }
}
```

Omit `tools` or `knowledgeBases` if the agent doesn't need them yet.

---

## 6. AgentSchedule (`kind: "agentschedules"`)

Runs an `Agent` on a 5-field cron schedule (or `@hourly`, `@daily`, `@weekly`, `@monthly`).

```json
{
  "apiVersion": "agentorca.agentorca.io/v1alpha1",
  "kind": "AgentSchedule",
  "metadata": {
    "name": "daily-digest",
    "namespace": "<tenant-namespace>"
  },
  "spec": {
    "agentRef": "my-assistant",
    "schedule": "0 9 * * 1-5",
    "timeZone": "America/Los_Angeles",
    "input": "Summarize open issues and recent updates for {{schedule.date}}."
  }
}
```

Manage schedules at runtime with `list_schedules`, `suspend_schedule`, `resume_schedule`, `trigger_schedule`, and `get_schedule_runs`.
