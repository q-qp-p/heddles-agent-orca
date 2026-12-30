# Changelog

All notable changes to agent-orca are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Fixed
- The execution trace shows when each event happened. Before, many rows showed the time the page was opened.
- An Agent that was deleted after something it refers to (such as its SandboxClass) was removed stayed in Terminating: the admission webhook refused the finalizer removal. It now allows updates of a deleted Agent that leave the spec unchanged.
- The Runs screen fetches only the page it shows. Before, every refresh listed every AgentRun in the cluster and read as many archived runs again. New `GET /api/runs/page` merges, filters and pages live and archived runs on the server.

### Changed
- A federated tenant now also admits a user who is in a group listed in its `spec.roles`, at browser login and with bearer tokens, so one user can belong to several tenants of the same identity provider. `spec.roles.defaultRole` alone does not admit anyone. A bearer request names the tenant to act in with the `X-Orca-Tenant` header. The tenant switcher only offers, besides the current tenant, tenants of the same issuer. Check that each tenant's role lists name only groups whose members belong in it.
- A finished AgentRun's NetworkPolicies are now deleted once none of their pods is running, instead of staying until the AgentRun is deleted. On upgrade the operator clears the ones left by earlier runs.
- **Runs screen pagination:** shows the 10 newest runs by default, with 10, 20, 50 or 100 per page. Live and past runs are now paged together; before, every live run was listed on every page.
- `TenantConfig.spec.boards.maxWakesPerBoard` now defaults to 1,000,000 (was 20) and accepts up to 2,147,483,646 (was 200). Needs the new TenantConfig CRD and operator image. A TenantConfig that already stores a value, and boards that already exist, keep their limit.

### Security
- **MCP tools keep their side-effect class:** the model-router dropped `Tool.spec.sideEffect` when it replaced a Tool with the tools discovered from its MCP server, so an MCP Tool marked `actuate` ran without the approval that class needs. The class now carries over, and `MCPServer.spec.toolSideEffects` classifies a server's tools by name. Needs the new MCPServer CRD and both the operator and model-router images.
- **Egress hardening, SA token isolation, and `TenantConfig.spec.requireSandbox` enforcement (Phase 3):** Added `TenantConfig.spec.{egress.allowedHosts,defaultSandboxClass,requireSandbox}` and `SandboxClass.spec.allowedHosts`; disabled default Kubernetes ServiceAccount token automounting (`automountServiceAccountToken: false`) in `EnforcePodSecurity` and restricted projected `TokenReview` SA tokens to non-agent sidecars (`model-router`); added `EGRESS_POLICY_MODE` (`audit | enforce`) with `agentorca_egress_policy_violations_total` blocking direct port-443/6443 and `169.254.169.254/32` egress in `enforce` mode; updated `AgentValidator` to reject unsandboxed Agents when their `TenantConfig` sets `requireSandbox: true`.

### Added
- **`aoctl mcp serve`** is an MCP server on stdio (or over HTTP with `--listen`) with 19 tools for agents, runs, conversations, tasks, workflows and boards, so any MCP client can use agent-orca with the caller's own token. See [docs/mcp-server.md](docs/mcp-server.md).
- **UI mobile Builder, Evaluate and final sweep (PR 4 of 4):** `AgentBuilder` stacks its edit and check/test columns on phones, with 44px scrollable Edit/History/Quality tabs, 44px Form/YAML toggle and option cards, and a shorter YAML editor. `BuilderCheckPanel`, `RevisionHistory`, `AgentChannels`/`AgentTriggers`/`AgentWidget`/`AgentChatApps`/`WhoAnswers`, and all Evaluate views (`EvalDatasets`, `EvalDatasetDetail`, `EvalCases`, `EvalGraders`, `DatasetReplay`, `EvalExperiments`, `EvalExperimentDetail`, `EvalReview`) use `<ScrollTable>`, `<DefinitionList>`, wrapping headers and 44px controls. A final sweep fixes remaining fixed-width grids (`minmax(min(100%, …), 1fr)`), unbreakable names and long values across `BuildHome`, `TemplatesGallery`, `ResourceList`, `ConfigList`, `ConfigDetailView`, `ConnectionsView`, `EventSources`, `McpOAuthAdmin`, `KnowledgeDocuments`, `SystemDashboard`, `DeploymentDetail`, `WorkflowView` and `WorkflowRunForm`. Desktop layout is unchanged. Adds `ui/e2e/mobile-builder-evaluate.spec.ts`: Build and Evaluate flows with mocks that match the real `/api` paths and shapes, and a 390px horizontal-overflow sweep over every route in dark and light mode.
- **UI mobile monitoring and data views (PR 3 of 4):** Updated `RunsView` for phone viewports (`<768px`) with collapsible `[Search] [Filters (N)]` progressive disclosure, tappable mobile run cards with sub-run expansion, wrapping summary/pagination with 44px controls, and a `minWidth: 220` fix for `requestCell` inside `<ScrollTable>` on wider screens. Updated `RunView`, `RunHistoryDetailView`, `OutputCard`, `TraceAccordion`, and `RouterAccordion` with compact phone headers, collapsible Boards/metadata toggles, horizontally scrollable tab bars and trace filter pills, `<DefinitionList>` key/value lists, `.ao-md-table-wrap` scrollable markdown tables in traces/output without mid-word breaks, and stacked phone routing decision rows replacing the 3-column grid. Updated `FleetView` with collapsible filters, mobile agent cards (health badge, 2×2 metric strip, full-width spend meter, pending approvals pill), and `<ScrollTable>` on desktop. Updated Operate data views: `SystemStatusPage` (horizontally scrollable 24-column latency heatmap with sticky percentile labels, wrapping headers, 44px time-range buttons, `<ScrollTable>` provider table), `CostDashboard` (wrapping header, 2-column phone KPIs, horizontally scrollable daily stacked bars), `RoutingInsightsView` and `FrontierChart` (`<DefinitionList>`, `<ScrollTable>` verdicts and threshold tables, tap-activated clamped chart tooltips), and `SchedulesView` (`<DefinitionList>` schedule facts and `<ScrollTable>` run history), plus phone unit tests (`mobile-monitoring.test.tsx`) and Playwright mobile E2E coverage (`ui/e2e/mobile-monitoring.spec.ts`).
- **UI mobile core phone workflows (PR 2 of 4):** Updated `BoardsView` for phone viewports (`<768px`) with single-pane `/boards` list ↔ `/boards/:ns/:id` thread drill-down, sticky `← Boards` header with `Artifacts (N)` and `⋯` overflow menu (Pause/Resume/Close), 1-line scrollable members bar, full-screen artifacts dialog sheet, scrollable markdown tables, and a sticky 16px steering composer with collapsible `To:` recipient chips and 44px Send target. Updated `ApprovalsView` with stacked phone headers, `<DefinitionList>`, full-width reason input, and 50/50 44px Reject/Approve buttons. Updated `HomeBoard`, `HomeWidgets`, `MyWork`, and `AutoAsk` for single-column stacking, full-width agent select, 16px clarify textarea, and phone Customize controls (hiding Half/Full width toggles). Updated `AgentCatalog` (collapsible Filters drawer, `minmax(min(100%, 280px), 1fr)` grid), `AgentPage`/`SchemaForm` (16px inputs, full-width 44px Run agent button), and `DeploymentView` (scrollable `tabBar`, clamped `errorChip`, full-bleed chat bubbles, sticky 16px composer + 44px Send), plus phone unit tests and `ui/e2e/mobile-workflows.spec.ts`.
- **UI mobile foundation and shell (PR 1 of 4):** Added a responsive `useViewport()` hook (`<768px` phone, `768–1023px` tablet, `>=1024px` desktop unchanged), mobile `AppShell` with a compact safe-area top bar, focus-trapped slide-out navigation drawer (all three nav groups plus workspace switcher), and 5-tab bottom bar (Home, Agents, Runs, Boards, Approvals; role-filtered and auto-hiding on full-screen composer routes). Updated `PageHeader`, `SubNav`, `DSTabBar`, `MasterDetail` (single-pane list/detail drill-down with sticky Back bar), `Dialog` (phone bottom sheet), and `.ao-md` markdown tables for phone viewports, added `<ScrollTable>` and `<DefinitionList>` primitives, added `16px` coarse-pointer/phone input sizing and `>=44px` touch targets, and added a `mobile-chromium` (`390×844`, touch) Playwright suite with screenshot artifact upload in CI.
- **`runtime.harness: agy`** runs Google's Antigravity CLI the way `claude-code` runs Claude Code: the run's output is the CLI's answer, and its steps (tool calls, messages, token usage) are in the run's trace. It reads `agy -p --output-format stream-json`, or the single envelope `--output-format json` prints. Additive: the Agent CRD's `harness` enum gains `agy`, so apply the new CRD before an Agent uses it. See [Antigravity CLI](docs/agy-cli.md).
- **Pluggable `ComputeBackend`, mTLS sidecar binding, and idle compute reclamation (Phase 4):** Added `internal/compute` (`ComputeBackend`, `DeploymentBackend`, `JobPodBackend`, `SandboxPoolBackend` with two-phase `Allocate`/`Bind` and strict pod-destruction on `Release`, plus `IdleReclaimer`) and a dedicated mTLS `ControlPlaneServer` (`/v1/bind`, `/v1/binding/status`) in `internal/router`.
- **Durable PostgreSQL checkpoints & spend ledgers + external Redis Helm support (Phase 2 scale hardening):** Added migration `0034_execution_checkpoints_spend.sql` (`run_checkpoints`, `run_spend`, `run_spend_events` with `FORCE` RLS), implemented `SaveCheckpoint`/`LoadLatestCheckpoint`/`LoadCheckpointByID`/`RecordSpend`/`GetSpend` on `ExecutionStore`, exposed `TokenReview`-authenticated `/agentrun/<ns>/<name>/{checkpoint,spend}` endpoints on the Internal API (`:8082`), added `state.OperatorDurableStore` so `model-router` persists checkpoints and spend to PostgreSQL while restricting Redis to ephemeral streaming/cancel, and added `redis.bundled`, `redis.url`, and `redis.existingSecret` to `charts/agent-orca`.
- **PostgreSQL-backed execution store (Phase 1 scale hardening):** Added migration `0033_execution_runs_sessions.sql` (`sessions` and `runs` tables with `FORCE` Row-Level Security) and `internal/execution.ExecutionStore`. When PostgreSQL is configured, `POST /api/deployments/<ns>/<name>/execute` records chat runs in PostgreSQL and dispatches to idle warm pods without creating `AgentRun` CRDs in `etcd`, `GET /api/deployments/<ns>/<name>/stream` streams live tokens and terminal state without polling CRDs, the Internal API (`:8082`) transparently handles `/done`, `/fail`, `/clarify`, and `GET /agentrun/...` for Postgres-backed runs, and `AgentRunReconciler` mirrors declarative `AgentRun` CRDs into `runs` via `UpsertCRDRun`.
- Scheduled reports can be posted to a Slack channel through a connected chat app: `spec.result.notify.slack` (app and channel ID), with a channel picker in the UI, so no webhook is needed for each channel. See [Result notifications](docs/schedules.md#result-notifications). Needs the new AgentSchedule CRD.
- **Change channel** on a schedule managed in Git: an admin can send its reports to another Slack channel from the UI. Only the destination is replaced; it is stored in the database, survives Git syncs, shows next to what Git says, and can be reset. Needs database migration 0028. See [Changing the channel of a schedule managed in Git](docs/schedules.md#changing-the-channel-of-a-schedule-managed-in-git).
- The Schedules page shows where each schedule sends its messages, why when they cannot be sent, and whether the destination comes from Git or was changed in the UI.

### Fixed
- **Cost views counted a chain's earlier turns again:** `status.spendUSD` of a run that continues another (board wakes, chat turns, resumed runs) is cumulative, and the cost view, fleet view, tenant daily budget and widget usage summed it as if it were the run's own. They now count each run's share, as do an agent's typical cost and the evaluation runner's daily budget check. Runs record what they inherited in `status.priorSpendUSD`; past runs are corrected too wherever the prior run is still on record. Needs the new AgentRun CRD and database migration 0038.
- **Cost uses what the provider charged:** the model-router now takes `usage.cost` (OpenRouter, LiteLLM), `usage.estimated_cost` (DeepInfra) `usage.cost_in_usd_ticks` (xAI) or LiteLLM's `x-litellm-response-cost` header when present, and prices tokens on the ModelProvider's list prices only otherwise. This includes prompt-cache discounts. Applies to new calls; needs the new model-router, operator and API server images.
- **UI dark-mode global styles and logo:** Closed the unclosed `:root.light {` block in `ui/src/lib/designSystem.ts` so global resets (`body { margin: 0 }`, `:focus-visible`, `prefers-reduced-motion`, `tabular-nums`, and keyframes) apply in dark mode without an 8px white frame, and replaced the opaque white-box logo with transparent light and dark logo PNGs (`assets/logo.png`, `assets/logo-dark.png`).
- **Split-pod runs wait for their router.** An ordinary sandboxed run could start its agent before the model-router was Ready, so a harness failed to connect to the `agentorca` MCP server (`ECONNRESET`) and ran without board tools. Every split-pod topology (sandbox, workflow sandbox, board sandbox, agent pod) now waits at one gate, and a run whose router has exited fails with that reason.
- The output of a **sandboxed run** no longer includes the sandbox supervisor's own log lines (`... WARN openshell_sandbox::...`). They shared the workload log with the agent, so automations that read a run's output got them mixed in with the agent's answer. They are removed from the output of every sandboxed run, with or without a harness.

### Changed

- An agent no longer needs an AgentDeployment to be **published**. An agent that is
  not built in the UI (applied from Git, for example) is published when the model
  selector, tools and knowledge bases it names exist, so it can have webhook
  triggers, channels and chat app routes. Agents built in the UI stay drafts until
  published. Chat and the chat widget still need a deployment. **After upgrading,
  such agents accept triggers and channels that were refused before, and deleting
  their deployment no longer stops messages from starting them.** See
  [Published agents](docs/inbound-channels.md#published-agents).
- A scheduled report through a **Slack chat app** now carries all of the run's
  output, formatted for Slack and split into several messages, instead of the
  first 2000 characters in a code block. Reports to a tenant channel keep the
  limit and now say when they were shortened. Tables in Slack, chat replies
  included, are shown as aligned code blocks.
- **Run now** on an agent schedule now sends the schedule's report, to the same
  destination and on the same outcomes as a timed run; the button and the
  message after it say where it goes. It still does not count toward the failure
  streak, spend caps or history limits.
- **Only an admin can change where a schedule sends messages** (`result.notify`, including the events and `includeOutput`) in the UI and its API; builders could before. A builder can still edit the rest of a schedule, and a copy a builder makes has no destination. Schedules written from Git or straight to Kubernetes are unaffected.

### Security
- The routes agent pods use to reach the user's editor (file access, and now commands) accepted any agent pod's token that knew a run's name, so another agent could send requests for that run and read the answers. They now accept only the ServiceAccount of the run's own agent.

### Changed
- **Tenant `allowedAgents`: an empty list now allows every agent on every API.** With no agents listed (omitted or `[]`), a tenant may use every agent in its allowed namespaces; with agents listed, only those. Before, the External Task API refused every agent for `[]` while the ACP API and scheduled runs allowed them all, and the field's description said `[]` allowed none. If you relied on `[]` to refuse all agents on the External Task API, it no longer does; it never did on the ACP API or schedules.

### Added
- [Class volumes](docs/openshell-sandbox.md#class-volumes): a SandboxClass can mount PersistentVolumeClaims (`spec.volumes`) into its sandboxes, so files outlive a run; the mount paths are opened in the sandbox's filesystem policy. The claims need the gateway's resource-admission labels and `allowDriverConfig`. Needs the new CRDs.
- Runs that continue a conversation get the previous run's name in `AGENTORC_PRIOR_RUN_ID`, so an agent that keeps its own history, such as Claude Code in a sandbox, can [resume it](docs/claude-code-subscription.md#resume-the-conversation).
- [Local terminal](docs/local-terminal.md): an Agent with `spec.terminal` gets a `local_exec` tool that runs commands on the user's computer, in their editor's terminal, through `aoctl acp serve`. The user approves every command. Runs not started from an editor with a terminal are refused at once. `--no-terminal` turns it off on a computer. Needs the new `aoctl` as well as the new operator, model-router and CRDs.
- A public documentation site at https://docs.agentorca.org, built from `docs/` and published with each release. See [Documentation site](docs/development.md#documentation-site).

### Changed
- Channel setup: the platform's steps are shown before the form; a channel can be saved without a Secret so its address exists while the app is being set up; the Slack workspace id is looked up from the bot token; and each channel says why messages were refused in the last 24 hours.

### Added
- Progress reactions on chat messages (Slack and Mattermost), now on by default: eyes while working, a raised hand while an approval is pending (delegated runs included), a question mark when the agent asks something, then a check mark or a cross. Fixes eyes that stayed after a question, an empty answer or a timeout. Migration 0027.
- Shared chat apps (Slack): connect a bot once under Settings, then add several agents to it. Each agent has its own places, people and approvers; agents may share channels; a message picks an agent by name, thread or the place's default, which only an administrator can move. Migration 0026.
- Guided setup for chat channels: administrators can enter a channel's credentials in the UI (stored encrypted under the connection keyring, never returned, covered by key rotation); a one-time pairing code sent from the chat adds a person; the setup says whether requests are arriving or being refused; and Slack apps can be created from a link with the settings filled in. A chat channel may now be saved with empty allow-lists, which admit nobody. Migration 0025.
- `operator.inbound.publicURL` (`INBOUND_PUBLIC_URL`): the https address chat services reach this installation at, used for the webhook addresses shown in the UI.

### Changed
- UI: Home is now a board of widgets each person can arrange (add, remove, reorder, full or half width): waiting for you, latest scheduled reports, problems, ask an agent, recent runs, coming up and agent health. The layout is saved in the browser.
- UI: runs are titled with what was asked instead of their generated name, channel wrappers are folded away, and sub-runs are grouped under their parent. `GET /api/runs` and `GET /api/runs/history` now return the first 600 characters of each run's input and its parent run, history search matches the input, and `GET /api/my/runs` leaves out sub-runs that are not waiting for an answer.
- A finished run's answer is no longer written to the AgentRun status (etcd). It is kept in Redis (30 days) and in the archived run in PostgreSQL, and the 10 KB limit is now 1 MiB. Older runs still show their answers.
- Run archival is one retried step. The reconcile of a finished run archives it, retries with backoff while PostgreSQL is down, and records an `Archived` condition. A finished run is not deleted before it is archived, up to `database.archiveDeleteGrace` (default 24h). See [Run archival](docs/run-archival.md). After an upgrade every finished run without the condition is archived once.
- The bundled Redis now has `maxmemory` (384mb) and `volatile-ttl` eviction (`redis.maxmemory`, `redis.maxmemoryPolicy`).

### Fixed
- Archiving a run again after its Redis trace stream had gone replaced the archived execution trace with one holding only model routing decisions. This happens to any run archived a second time, including the one-time archive of every unmarked finished run after upgrading to a version with run archival conditions. Traces already replaced are not restored.
- UI: the live view of a finished run shows the archived execution trace when the live stream no longer has one, and says so when neither does.
- A finished run whose answer was no longer in Redis showed no answer while it was still in the cluster. The UI API now falls back to the archived run, for the run page, Home, the chat widget and channel replies. The ACP and external task APIs do not yet.
- UI: the Runs table sorted oldest first while showing newest first; several pages had lost their padding; inactive tabs could keep a dark underline; a run with no spend showed a bare `$`; run output now renders as markdown by default; an empty chat suggests the agent's own example inputs.
- A question from the agent (`_clarify`) now reaches the person on every inbound channel, instead of "The agent could not complete this request." The next message in the thread is the answer and resumes the run. See [Inbound channels](docs/inbound-channels.md).

### Added
- Tool-call approvals in the chat thread. When a run started by an inbound channel waits for an approver, the thread is told, and a sender listed in the connection's new `approvers` setting can reply `approve` or `deny`. Requests limited to approver groups stay console-only. See [Inbound channels](docs/inbound-channels.md).
- Metrics `agentorca_run_archive_*` and an optional PrometheusRule (`metrics.prometheusRule.enabled`).

## [Unreleased]

## [0.13.0] - 2026-11-23

The UI-adoption release: a business-user UI on top of the same CRDs, with tenant IDs and isolation, GitOps-safe ownership,
evaluations, triggers, schedules, per-user MCP OAuth and inbound channels. **Read [docs/upgrading-v0.13.md](docs/upgrading-v0.13.md)
before upgrading** (seventeen database migrations, CRDs applied by hand, a network-policy label requirement). Email, Teams, Google
Chat, Webex and Mattermost are experimental; see the "Known gaps in v0.13.0" section of [docs/KNOWN_ISSUES.md](docs/KNOWN_ISSUES.md).

### Added

- Slack: with `workingReaction` on, the :eyes: reaction is swapped for :white_check_mark: when the answer is posted and for :x: when the run failed.

- **Chat channels: Microsoft Teams, Google Chat and Webex** — three more adapters on the chat contract, each in its own package with
  a descriptor, a connection test and setup steps in the Channels tab. Teams: Bot Framework activities verified as an RS256 JWT from
  the Bot Framework key set (endorsed for Teams, issuer, audience, `serviceUrl` claim), replies through the activity's service URL with
  a cached client-credentials token (single- or multi-tenant). Google Chat: HTTP endpoint app, bearer token verified for either
  audience type (project number or endpoint URL), replies through the Chat REST API with a cached service-account access token, in the
  message's thread. Webex: `X-Spark-Signature` HMAC-SHA1 webhooks, the message and the bot's own account fetched after the
  acknowledgement, replies with `parentId`. Shared additions: `verify.VerifyHMACSHA1` (for the one platform that mandates it),
  `JWTVerifier.VerifyEndorsed`, `chat.TokenCache`, `chat.RenderBytes`, the `mrkdwn-raw` dialect, and a comparison of the five adapters
  in `docs/chat-channels.md`. Not tried against a real Teams tenant, Google Chat space or Webex organisation; the vendor-specific
  guesses are listed in the docs. Not built: the Google Workspace add-on event format, Teams emulator and managed-identity auth, Webex for
  Government, attachments.

- **Chat channels: Slack and Mattermost, on a vendor-neutral chat layer** — the inbound core gains what chat needs: sender identity
  (workspace, user, name), a conversation scope (space, thread), allow-lists by user, workspace and channel id (default deny, exact),
  trigger modes (direct, mention, command, channel; the last needs listed channels), loop prevention against bots and the bot's own
  messages, ack-first receive (the endpoint answers within two seconds and finishes in the background), an optional working
  indicator, adapter descriptors (`GET /api/inbound-kinds`: settings schema, Secret keys, setup steps) from which the Channels tab
  draws its form and per-connection setup instructions, a shared formatter (`internal/inbound/chat`: Markdown to mrkdwn, Markdown or
  a small HTML subset; every mention neutralised so an agent cannot mass-ping; long answers split into several messages) and a
  guarded HTTP client with bounded retries that honour `Retry-After`. `internal/inbound/verify` is a toolkit for signed webhooks:
  HMAC-SHA256 over a vendor base string with a timestamp window, constant-time token comparison, and a JWKS-backed JWT verifier
  (cached keys, rotation, strict alg/iss/aud/exp, no `none`, SSRF-guarded fetch). Chat users are not agent-orca users: runs stay
  trigger-actor runs with no invoker. Slack: Events API (signing secret, URL verification, retries, `app_mention`, `message.im`,
  optional `message.channels`, slash commands), threaded mrkdwn replies. Mattermost: outgoing webhooks and slash commands (token
  compare), replies by REST with `root_id`; the server address and bot token live in the Secret. See `docs/chat-channels.md`. Not
  built: Socket Mode, the Mattermost websocket, `requireLinkedUser`. Not tried against a real Slack or Mattermost.

- **Inbound channels and the email trigger** — a business user (or a system) writes to a mailbox, an agent runs on the message,
  and the answer is mailed back in the same conversation. Email is the first adapter of a vendor-neutral core
  (`internal/inbound`, `docs/inbound-channels.md`) that chat platforms will plug into: a normalised `Message`, an `Adapter`
  interface (`Receiver`, `Poller`, `Tester`) and registry, and shared logic for de-duplication by (connection, message id), a
  default-deny sender allow-list, per-connection and per-sender rate limits, tenant quotas, threading by `priorRunRef`, delivery
  of the answer with redaction and truncation by capability, and failure handling. A run is a trigger actor's run
  (`created-by: trigger:<connection id>`), never a person's, so invoker-mode MCP servers still fail closed. Migration `0024` adds
  `inbound_connections` and `inbound_messages` with tenant row-level security; the ledger holds digests and sizes, no message
  text. Credentials live in an administrator-labelled Secret (`agentorca.io/inbound-secret`), never in the database or the API.
  API: `POST/GET/PATCH/DELETE /api/inbound-connections`, `POST .../{id}/test`, and the signed `POST /inbound/{kind}/{id}`; a
  **Channels** tab next to Triggers on the agent page. Email: IMAP polling (IMAPS or STARTTLS, password or XOAUTH2 bearer,
  messages marked only after they were recorded) or a signed provider webhook (raw message, JSON or multipart, behind a relay),
  replies over SMTP through `internal/notify` with `Re:` and `In-Reply-To`/`References`, required `Authentication-Results`
  evidence from your own mail server, loop and auto-reply prevention, 1 MiB message cap, safe HTML to text, quoted-reply
  stripping, attachment descriptors only (small text files on request). Metric `agentorca_inbound_messages_total{kind,outcome}`;
  `operator.inbound.enabled` turns the feature off. Adds `emersion/go-imap/v2` and `go-message` (MIT). Not built: chat adapters,
  IMAP IDLE, OAuth token refresh, user mapping. Not tried against a real mail server.

- **Builder: add documents to knowledge** — `GET`/`PUT`/`DELETE /api/knowledge/{ns}/{name}/documents[/{file}]` let a builder add text,
  markdown and csv documents to a UI-owned KnowledgeBase from the agent builder, with no new infrastructure: the documents are
  keys of one UI-owned, tenant-stamped ConfigMap per knowledge base (`<kb>-docs`), added to the KnowledgeBase's
  `ingestion.configMapRefs`, which the existing ingester reads and the controller watches. Git-owned (409), platform-shared (403),
  other tenants' (404) and handoff-pending knowledge bases are refused; the size of a document, the number of documents and the
  total are capped (`operator.builder.knowledge*`, total always below a ConfigMap's 1 MiB); binary and non-UTF-8 content is a 415
  (PDF and Office files need an S3 or URL source an administrator adds). Content is stored opaque and is never returned, logged
  or audited (the audit row has the file name and size). Removing a document does not delete text already embedded; the answer and
  the UI say so. See `docs/agent-builder.md` for what real file upload would need.

- **Builder: Describe what you want** — `POST /api/builder/draft` (builder role) turns a plain-English description (at most
  2000 characters) into a draft of the builder form: a name, description, instructions, example inputs, and tools, MCP
  servers, knowledge bases and a guardrail policy chosen by name from what the workspace has. It calls the ModelProvider named
  by `operator.builder.draftProvider` through the evaluation judge's resolver and provider (no new provider code); without one
  the answer is `409 draft_unavailable` and `GET /api/builder/options` reports `draft.available: false`, so the UI disables the
  box with a hint. The draft is returned for review and nothing is written. The model's reply is untrusted: one strict JSON
  object, unknown fields dropped, fields type-checked and capped, references kept only when the caller may read an object of
  that name in the workspace, secret-like text redacted (the description too, before it is sent), and the assembled agent
  checked by the dry-run write. Per-user hourly count, per-call cost cap and daily spend cap. The description is never logged or
  audited. UI: a "Describe what you want" box on a new agent that fills the form and marks the fields as "AI suggested" until
  they are edited.

- **Builder: Check with my cases** — `POST /api/builder/check` runs the agent draft on screen (saved or not) against an
  evaluation dataset and shows pass or fail, score, cost and time for each case, with a summary against the published
  version when there is one. It reuses the experiment runner: the draft is the inline `spec` of one arm of an experiment of
  the new purpose `check` (migration `0023`, which also adds `max_cases`), validated first by the dry-run write, never saved
  or published, hidden from the experiment list and never gate evidence. Capped by budget, cases, concurrency and checks per
  user per hour (`operator.builder.check*`), tenant-scoped, builder role, audited. UI: a "Check with my cases" card next to
  "Try it". See `docs/agent-builder.md`.

- **Archived run retention** — `ARCHIVED_RUNS_RETENTION_DAYS` (Helm `database.archivedRunsRetentionDays`, default `0` keeps
  everything) makes the leader operator empty the output, raw output and execution trace of archived runs older than that many
  days, every 6 hours, in batches. The summary row stays (status, spend, tokens, times, routing decisions, input), so cost
  totals, the fleet view and the history list are unchanged; the run page says the output and trace were removed
  (`payloadPrunedAt`). Evaluation dataset cases copy their data when created and are not affected. Counted by
  `agentorca_archived_runs_swept_total`. Cluster-wide, no per-tenant override. Migration `0022`. See
  `docs/observability.md`.

- **Audit of chat, answers and feedback, and a routing events list** — the audit trail (`GET /api/audit`, admin) now records a
  signed-in user's chat turn on a deployment (`chat`), an answer to a clarification question (`answer`) and a run rating
  (`feedback`), next to the existing approval decisions. Rows hold the actor, tenant, namespace, target and ids and byte
  counts, never the message text. New `GET /api/routing-events` lists routing decisions across runs by `namespace`, `agent`,
  `selector`, `outcome`, `since`, `until` and `shadow`, limited to the caller's tenant (`tenant_id` filter and row-level
  security, as the per-run endpoint already was); the cross-tenant, filter and retention-under-RLS cases are tested against
  PostgreSQL. No migration: `routing_events` already carried `tenant_id` and its policy (0009, 0010).

- **Result notifications for scheduled runs** — `AgentSchedule.spec.result.notify` (`channel`, `on` of `Succeeded`, `Failed`,
  `Skipped`, `BreakerOpen`, default `Failed`, and `includeOutput`) sends a short message to a channel an administrator set up on
  `TenantConfig.spec.notifications.channels` (`webhook` signed with HMAC-SHA256 like the trigger webhooks, Slack incoming
  webhook, or SMTP with STARTTLS). The destination lives in a Secret, never in the spec. Sent once per run by the schedule
  controller, best effort with bounded retries, never failing a run; an unknown channel sets the `NotifyReady` condition.
  Messages carry the schedule, agent, outcome, run, duration, cost and a link built from `approvals.uiURL`; output only when
  asked for, redacted and cut to 2000 characters. Webhook and Slack URLs and SMTP hosts are refused when they resolve to
  loopback, link-local, metadata or private addresses unless the channel sets `allowPrivateAddresses`, and need https or
  STARTTLS unless it sets `insecure`. New read-only `GET /api/notification-channels` (builder) feeds the schedule builder's
  "Send the result to" field. See `docs/schedules.md`.
- **Per-user MCP connection lifecycle** — a connection unused for 90 days (`operator.connections.idleExpiryDays`, 0 turns it
  off) is revoked at the provider (RFC 7009, best effort) and expires: tokens wiped, row kept as `expired`, and its owner is
  told to reconnect; `last_used_at` is now written at most hourly. A leader-elected job re-wraps connection tokens and OAuth
  app secrets under the active key (batched, resumable, safe against concurrent refresh, no key material logged), so an old
  key can be removed. `DELETE /api/connections?user=<id>` (admin) revokes all of one user's connections for offboarding.
  `GET /api/me/connections/required` reports `ownerNeedsReconnect` and the agent page shows "Connection owner needs to
  reconnect". New metrics `agentorca_mcp_connections{status}`, `agentorca_mcp_token_refresh_failures_total{reason}`,
  `agentorca_mcp_connections_expired_total`, `agentorca_mcp_key_rotation_rows_total` and
  `agentorca_mcp_key_rotation_pending_rows`. Migration `0021`. See `docs/mcp-oauth.md`.
- **Per-user OAuth for MCP servers (invoker mode)** — `connectionMode: invoker` runs an agent as the user who started the run (the
  run's `created-by`). Scheduled, trigger, widget, machine, workflow, evaluation and unpropagated child runs fail closed with
  `connection_required`; agent-as-tool children keep the original invoker, set by the operator. A refused call pauses the run
  with a "connect your account" card. Tools of an invoker server need approval by default; warm pods connect per-user servers
  at claim time. See `docs/mcp-oauth.md`.
- **Per-user OAuth for MCP servers (maintainer mode)** — `MCPServer.spec.auth.oauth.connectionMode: maintainer` lets the
  user who publishes an agent connect their own account; tokens are stored envelope-encrypted in PostgreSQL (migration
  `0020`, key from a Kubernetes Secret, key id per row), never in a pod, the model, a trace or a log. The router asks the
  operator for a short-lived access token per run (`POST /agentrun/{ns}/{run}/mcp-token`). New Connections page, admin OAuth
  app registration, audit rows and Helm values `database.connectionKeySecret` and `operator.connections.*`. Existing servers
  stay `shared`. See `docs/mcp-oauth.md`.
- **Scheduled runs** — a new `AgentSchedule` kind starts an agent on a cron schedule in an IANA time zone. Each tick
  creates an ordinary `AgentRun` (or, for a workflow template, an `AgentWorkflow`) owned by the schedule, with a
  deterministic name derived from the tick so it cannot start twice. Concurrency policy, missed-tick deadline, history
  limits, suspend, per-run budget, schedule spend caps, a failure breaker, tenant quotas checked on every tick,
  `/api/schedules` endpoints, `aoctl schedule` and a Schedules page in the UI. See `docs/schedules.md`.
- **Coding-agent harness trace** — an Agent with `spec.runtime.harness: claude-code` (sandbox required) runs the
  Claude Code CLI with `--output-format stream-json --verbose`, and the operator copies what it did into the run's
  trace as `harness` events: tool calls and their results, the final result with token usage, and the
  subscription's five-hour and seven-day utilization. New metrics:
  `agentorca_harness_tool_calls_total`, `agentorca_harness_tokens_total` and
  `agentorca_harness_subscription_utilization`. A harness run's output is the CLI's answer and its model is the one
  the CLI reports. See `docs/claude-code-subscription.md`.
- **Sandbox credentials** — a `SandboxClass` can now hold `credentials`: secrets its sandboxes use but never
  read. The sandbox gets a placeholder in `AGENTORCA_CRED_<NAME>`, and the supervisor swaps in the real value
  only on the credential's bound `host:port` (optionally limited to binaries and URL paths), with the access
  the class's egress allows. Sources are `secretRef` (read from the workload's namespace, or another namespace
  of its tenant) and `githubApp` (a one-hour, repository-narrowed installation token for git, renewed while
  the sandbox runs). Works in the `sandbox_exec` shell, `runtime.sandbox` and, for `githubApp`, workflow
  sandboxes. `runtime.sandbox.github` and the workflow `push` field keep working and are unioned with the
  class. New admission webhook for SandboxClass; see `docs/openshell-sandbox.md#class-credentials`.
- **A Routing tab in the UI** — lists the operator's routing recommendations with the evidence behind
  each, the patch and how to undo it, and lets you copy a change as a `kubectl patch` command or as YAML.
  Where a benchmark allows applying, it asks for an approval to apply a change or to undo one (nothing
  changes until an approver agrees). A threshold recommendation draws the cost against quality of each
  threshold the benchmark tried, with a table view. A second tab shows each RoutingBenchmark: its Agents,
  spend against its daily budget, and who won per Agent and kind of work. The approvals inbox now shows
  what a routing approval changes. New UI API endpoints: `GET /api/routing/recommendations`,
  `GET /api/routing/benchmarks` and `POST /api/routing/recommendations/{ns}/{name}/action`.
- **Applying a routing recommendation, with approval** — a `RoutingBenchmark` with `mode: proposeApply`
  and `approverGroups` now lets its Agents' selectors be changed by a recommendation once an approver
  agrees. The operator raises an approval for each recommendation that has a patch (or you ask with
  `spec.action: requestApply`), and applies the patch to the ModelSelector only after approval, only if
  the selector has not changed since the finding (otherwise the recommendation is `Stale`), and only to
  `spec`. It records the patch that undoes the change; `spec.action: rollback` asks for it, with its own
  approval. A window after a change that sent work to a cheaper model, the operator checks the answers
  afterwards and, if they got clearly worse, records `Regressed` and asks for a rollback. Nothing is ever
  rolled back without an approver. Needs PostgreSQL (migration `0007` adds an index for the evaluator).
- **Routing recommendations** — the operator now looks at how each ModelSelector has been routing and
  writes what it finds as `RoutingRecommendation` resources: a summary, the numbers behind it, a JSON
  merge patch against the selector and the patch that undoes it. It never changes a selector itself.
  Without any setup it reports providers that fail most calls. With a `RoutingBenchmark` covering the
  Agents, it also reports a model that is not worth its price for a kind of work, one that is too weak
  for it, a better `base_threshold` for a composite selector, and a rule-based selector that routes no
  better than chance. A change to a selector several Agents share is held back, with the reason, until
  every one of them has enough evidence. Read them with `kubectl get routingrecommendations`; turn them
  off for a selector with the annotation `agentorca.io/routing-recommendations: disabled`, or for the
  operator with `--routing-recommendations=false`. It needs PostgreSQL.
- **RoutingBenchmark** — a new resource that measures how well routing serves a set of Agents, chosen by
  `agentRefs` or an `agentSelector`. Evidence is kept per Agent, whether its work runs as an AgentRun, an
  AgentDeployment or a workflow step, so it builds up across runs. The operator validates the benchmark,
  stores shadow results and budget leases in Postgres (migration `0005`), and reports judged pairs, judge
  disagreement and shadow spend in its status. The internal API gains `shadow-lease` and
  `shadow-results`. The model-router replays a sample of calls on the other model and has a judge compare
  the answers, in the background and without running tools or touching the user's stream. Each Agent is
  held to `shadow.maxPerHour` samples, and a deployment is held to `budget.perRunUSD` per day.
- **Rating how models were chosen** — thumbs up or down on a run or on one routing decision, with an
  optional comment. In the run view the thumbs sit on each "routed" row and under the output; through
  the task API it is `POST /v1/tasks/{id}/feedback`, and through the UI API
  `POST /api/runs/{ns}/{name}/feedback` (`GET` returns the caller's own ratings). Rating the same
  target again replaces the earlier rating. Ratings are stored in `routing_feedback` (migration
  `0004`), which needs PostgreSQL: without it the endpoints answer 503 rather than drop the rating.
  Each rating is filed under the Agent whose work it rates, and the deployment or workflow step the
  run was part of (migration `0006`), so ratings count towards the Agent even after the run is gone.
- **A plain reason for every routing decision** — the reason on a decision is now one sentence that
  says what was chosen and why, for example "Escalated to sonnet-5-5: tool calls have been failing
  repeatedly (stage tool-exec; stage_router override)". It covers every Switchyard label, every rule,
  the meta-router, Switchyard fail-open and fallback (which names the provider that failed). The
  `routing request` log line gains `algorithm`, `label` and `stage`, the routing trace event gains
  `algorithm`, `label` and `candidates`, and `AgentRun.status.routingDecisions` gains optional
  `algorithm` and `label`. In the run view, the "routed" row shows the sentence and a "why this model"
  disclosure with the label, stage, path, candidates and decision ID. The `modelSelected` event no
  longer prefixes the reason with `[strategy] provider —`; both are separate fields.

- **`switchyard` ModelSelector strategy and a ModelSelector controller** — a ModelSelector can now
  set `strategy: switchyard` with a Switchyard algorithm in `spec.switchyard` (required for the
  strategy and rejected for the others; `capabilityRouting` keys `capable`, `efficient`, `judge` and
  `subagent.<group>` are roles). The ModelSelector controller, which was an empty scaffold, now
  reports `ProvidersResolved`, `SwitchyardValid` (Switchyard itself validates the algorithm, once per
  spec change) and `Ready` conditions, `observedGeneration`, and `activeProviders`; it never blocks a
  run. The model-router of a `switchyard` selector gets a 512Mi memory limit instead of 256Mi. Runs and
  deployments resolve their selector through one shared function. Samples:
  `config/samples/switchyard-*.yaml`. See `docs/switchyard-routing.md`.
- **Switchyard selector in the model-router** — with `strategy: switchyard` in its config, the
  sidecar routes each call with a Switchyard algorithm (`stage_router`, `llm_classifier`,
  `composite`, `plan_execute`, `auto`, `random`, `passthrough`, `subagents`): which provider is eligible
  comes from the selector's `capabilityRouting` roles (`capable`, `efficient`, `judge`), tool
  side-effect classes seed the stage router's tool semantics, and an LLM judge runs as an ordinary
  model call charged to the run. The next provider Switchyard ranks becomes the first fallback.
  It never fails a request: whenever the algorithm cannot decide, the rule router does and the
  decision is recorded as `switchyard-failopen` with the cause. `MODEL_ROUTER_DISABLE_SWITCHYARD=true`
  switches it off. A warm pod claimed for another conversation starts with a clean engine (the claim
  now carries the run's session, parent and workflow step). Not reachable from a ModelSelector until
  the CRD gains the strategy. See `docs/development.md`.
- **Switchyard routing binding, vendored** — NVIDIA NeMo Switchyard's Go binding is vendored in
  `third_party/switchyard`, pinned to one upstream commit, with its WebAssembly guest built by
  upstream's script in a digest-pinned Rust image and stored in **Git LFS** (install git-lfs to
  clone; CI caches the object). It runs in-process through wazero, so images stay cgo-free and
  need no Rust. Nothing routes with it yet. `make switchyard-update` / `make switchyard-verify`
  (also a weekly and path-triggered workflow) vendor and check it. A local `go.mod` replace now
  also gets its `go.mod` into every image before `go mod download`
  (`go-mod-replaces` block, generated like the dependency one). See `docs/development.md`.
- **Routing decision identity and a `Selector` seam** — every routing decision now carries a
  decision ID (UUIDv7), the rule or meta-router path that made it, and the task stage
  (`tool-exec`, `code`, `summarize`, `chat`). They appear in the `routing` trace event and in
  `status.routingDecisions` (`decisionID`, `path`, `category`, `parentDecisionID`). A fallback
  after a provider failure is recorded as its own decision pointing at the one it replaced.
  Provider selection moved behind a `Selector` interface in `internal/router`; the existing
  rule and meta-router logic is its first implementation. `internal/router/testdata/routing`
  holds golden routing fixtures (`go test ./internal/router -run TestRoutingGolden -update`).
- **Routing telemetry** — with PostgreSQL configured, every LLM call becomes a
  `routing_events` row (provider, deciding path, task stage, tokens, cost, latency, time to
  first token, fallback/error, tool-call outcomes; metadata only), and a run's outcome is
  recorded in `run_outcomes` when it is archived. Rows are kept for
  `--routing-events-retention` (default 720h). The run page can load the full decision
  history (`GET /api/runs/{ns}/{name}/routing-events`) when `status.routingDecisions`, now
  capped at the latest 100, is only a window. New router metrics: `llm_tokens_total`,
  `llm_latency_seconds`, `llm_ttft_seconds`, `llm_errors_total`, `routing_decisions_total`,
  `routing_fallbacks_total`, `telemetry_events_dropped_total`; `tool_calls_total` and
  `stream_duration_seconds`, defined but never recorded before, now are. See
  `docs/observability.md`.
- **Routing e2e harness** — `test/fakellm`, a deterministic OpenAI-compatible server for tests
  (scripted failures, latency, tool calls, judge verdicts), and a path-filtered
  `E2E Routing Tests` workflow that runs the routing telemetry specs (`ROUTING_E2E=true`,
  `E2E_LABEL` selects specs) against a Kind cluster with PostgreSQL.
- **Sandbox shell for agents** (`Agent.spec.shell`) — a built-in `sandbox_exec` tool runs
  shell commands in an OpenShell sandbox the operator creates for the run on the first call
  and deletes when the run ends. The agent stays in its normal pod; the SandboxClass it names
  is the only policy on the sandbox. The warm pods of an AgentDeployment get the tool too, so an
  Agent declared with `spec.shell` has it however it is served. See `docs/sandbox-shell.md`.
- **Hindsight API-key authentication** (`hindsight.apiKeySecret` chart value, fixes the
  application-level half of #58) — the model-router sends
  `Authorization: Bearer <key>` on hindsight bank/recall/retain calls so hindsight can
  run with its `ApiKeyTenantExtension` instead of relying on ingress auth. The operator
  mirrors the key into each run namespace and injects it into the model-router
  container only (never the agent container, never the router ConfigMap). Rollout and
  rotation runbook: `docs/hindsight-auth.md`.
- **In-flight spend in `/api/costs`** (#79) — the operator reads the model-router's
  `agentorca_modelrouter_spend_usd_total` for unfinished runs, so `inFlightUSD` and the
  totals include spend that is not yet stamped on `status.spendUSD`. Runs whose router
  cannot be read are counted in `inFlightUnscraped` rather than treated as $0. Per-run
  NetworkPolicies now admit the operator's pods on `:9091` (scoped by namespace and pod
  labels, port 9091 only); `hack/verify-router-metrics.sh` checks the path. See
  `docs/observability.md`.
- **Cost dashboard rewrite** (#78) — KPI row (total, in-flight, average per run, failed-run
  spend highlighted above 20% of total, untracked-runs chip), daily spend stacked by run
  outcome using the shared phase colors with an icon + color legend and a screen-reader
  description, a By Agent / By Model / By Outcome tab bar, and a banner for runs whose
  cost could not be captured (with "View runs" and per-run links). Built from the design
  system primitives; no raw hex, emoji or hand-rolled buttons. `getCosts` now coerces
  partial or null payloads so an older operator cannot crash the page.
- **Cost API: model, day, outcome and untracked breakdowns** (`GET /api/costs`, #77) —
  `byModel` and `byDay` are now populated (they were always empty), archived runs from
  PostgreSQL are included once their CRDs are garbage-collected (live copy wins, no
  double counting), and the response adds `byOutcome` (spend by run phase, also split per
  day), `untrackedCount` / `untrackedSample` (finished runs flagged `CostCapture=Incomplete`,
  reported instead of counted as $0), `inFlightUSD`, `avgRunUSD` and `failedRunUSD`. Optional
  `days=N` limits the window. `byModel` attributes a run's whole spend to its last routing
  decision. The archive gains a `cost_capture` column (added by the startup migration).
- **`CostCapture` condition on AgentRun** (#76) — `Status.SpendUSD: ""` used to mean both
  "this run cost nothing" and "its spend could not be read". The controller now sets
  `CostCapture=True` (reason `Complete`) when the spend was read from the state store and
  `CostCapture=False` (reason `Incomplete`, with the cause) when it could not be, e.g.
  the store was unreachable or none is configured (dev profile), so cost views can show
  such runs as untracked instead of $0.
- **Per-run spend metric with call outcomes** (`agentorca_modelrouter_spend_usd_total{namespace,run,provider,model,outcome}`,
  #75) — the model-router now exports the USD it spends split by `success`,
  `provider_error`, `cancelled` and `stream_interrupted` (all four series from the first
  scrape), so cost that never reaches a success path is visible on `:9091/metrics`.
- **Native local filesystem access via the ACP bridge (`fs/*` relay)** — "pod drives
  the workstation": agent pods read and edit the user's real local workspace through
  the same ACP v1 channel editors like Zed already use, with no workspace copies,
  sync, or volume mounts (`internal/acpfs` relay, model-router built-ins
  `fs_read_text_file` / `fs_write_text_file` / `fs_list_dir`, bridge relay in
  `cmd/aoctl`; fixes #34). Security model: `Agent.spec.filesystem` tool-injection
  policy (`readOnly` | `readWrite` + `writeApproval`), workspace-root confinement
  with lexical `..` escape rejection at the bridge, and per-write ACP elicitation
  approval. Docs: `docs/filesystem-access.md`, `docs/acp-api.md`,
  `docs/aoctl-reference.md`; e2e suite gated by `FS_E2E=true`.
- **Stream model-router trace events to ACP editors mid-turn** — `toolCall`,
  `toolResult`, `guardrail`, `providerFallback` and `mcpDiscovery` events are
  forwarded as SSE `event: trace` frames by the ACP API and rendered by the bridge
  as tool-call updates and thought notes; tool-call pairs use session-scoped
  sequenced ids with pending-result pairing, and content blocks are wrapped in the
  ACP v1 `{"type":"content",…}` discriminated shape so strict clients render them.
- **Routing decisions and hindsight memory operations as trace events** — the
  model-router now emits which model a request routed to (including provider
  fallbacks) and hindsight bank/recall/retain operations (including failures) into
  the run's trace stream; the bridge renders them like the web UI's
  model-selected/notes rows, and the web UI gained the matching `TraceEvent` union
  members and archived-transcript rendering with live-view dedup against the
  CRD-backed `modelSelected`.
- **Extended-thinking streamed to the editor** — reasoning deltas now stream as
  `agent_thought_chunk` updates on the ACP run stream (previously only reached ACP
  clients as per-delta trace events the bridge dropped); replay dedup reuses the
  reasoning byte-swallow counters so thinking text is neither duplicated nor lost.
- **Write-approval ergonomics** — `aoctl acp serve --fs-remember-approval` stores
  the first approved write on the session record and skips subsequent write
  elicitations for that session (on by default — opt out with
  `--fs-remember-approval=false` or force per-write prompts with
  `--fs-require-approval`); the approval-mode matrix (approve-per-write / remember-session / unattended) is
  documented in `docs/filesystem-access.md` and `docs/aoctl-reference.md`.
- **fs writes render as before/after diffs in the editor** — the bridge snapshots
  the file being replaced (editor `fs/read_text_file` first so unsaved buffers
  win, disk as fallback) and attaches an ACP `{"type":"diff"}` ToolCallContent to
  the completed `fs_write_text_file` tool call with `kind: "edit"`; created files
  render as a full add. The wire write stays a full-file `fs/write_text_file`;
  payloads over 100 KiB, no-op writes, and editor-refused writes fall back to the
  plain tool result (#40).
- **`Agent.spec.filesystem.rememberApproval`** — agent policy for the
  approve-once vs approve-every write modes (default `true`; `false` makes every
  write prompt even when the workstation runs `--fs-remember-approval`). Agent
  policy and workstation flags narrow each other: prompts fire when either side
  asks, approvals are remembered only when both allow it, and unattended writes
  still need `--fs-require-approval=false` on the workstation. Projected into the
  ACP agent manifest (now documented in the ACP OpenAPI spec); CRDs regenerated
  (#41).
- **Pre-send context compaction is visible** — a `truncation` trace event
  (`before`/`after`/`budget`) is emitted whenever the router compacts a request
  before sending; the bridge renders it as a "context compaction" note and the
  web UI trace as a "context compacted" row (#42).
- Operator API surface for the fs relay: internal endpoints
  `POST /agentrun/{ns}/{run}/fs` and `GET /agentrun/{ns}/{run}/fs/{id}`
  (SA-token authenticated, method whitelist) and ACP-API endpoints
  `GET /runs/{id}/fs/pending` and `POST /runs/{id}/fs/pending/{id}/response`
  (tenant-ownership enforced; 501 when no relay is wired).
- `Agent.spec.filesystem` CRD field (deepcopy, `config/crd/bases`,
  `charts/agent-orca/crds`, embedded + generated OpenAPI, and the
  `agent-orca-resources` subchart rendering updated); sample manifest
  `testdata/agents/filesystem.yaml`; demo-programming-agent enables `readWrite`
  with write approval.
- ACP live-run streams are held open for a full 10-minute window (matched to the
  bridge's client timeout) instead of being sliced by the 30-second ACP request
  timeout; every other ACP route keeps the bounded timeout so auth/fs-poll/resume
  paths still fail fast under a stuck handler.
- Bridge `serve` logs its version at startup, and the version skew guard gives a
  clear "rebuild and redeploy the model-router image" error when the operator
  injects a built-in tool an older router build does not implement.
- Test hermeticity: `aoctl` test helpers scrub ambient `AOCTL_*` environment
  variables so endpoint-resolution tests pass in shells pointing
  `AOCTL_ENDPOINT` at a remote cluster.

### Changed

- **A `stage:<name>` route in `capabilityRouting` now takes effect.** The rule router sends calls of
  that stage (`tool-exec`, `code`, `summarize` or `chat`) to the named provider. It applies after the
  vision, context, budget and timeout rules, which still win, and before keyword hints. Until now such
  keys were reserved and ignored. A selector that has none behaves as before.

- **Go images copy only the packages their binary imports** — the `COPY cmd/ internal/ api/`
  lines of the Go Dockerfiles are now generated from `go list -deps` by
  `hack/gen-docker-copies` (`make docker-deps`; CI runs `make verify-docker-deps` in the Lint
  job). The model-router image needs 12 of the 21 `internal/` packages and `ui-proxy` none, so
  editing an unrelated package no longer invalidates their build cache or, under skaffold,
  rebuilds them. `Dockerfile.model-router` was a duplicate of `cmd/model-router/Dockerfile`
  and is gone; `make docker-build-model-router` (used by the e2e suite) now builds the same
  Dockerfile the release does. See `docs/development.md`.
- Terminal `done` trace event is now emitted by the model-router whenever the
  OpenAI turn loop ends without dispatching tools (previously only the `_done`
  built-in emitted it, so framework agents never produced a terminal marker);
  `done` counts as terminal everywhere (router `TailTokens`, apiserver
  classification) so live streams close immediately instead of retrying windows
  until the deadline. Auto-clarify (paused) turns are excluded by design.
- The ACP bridge polls the run CRD instead of re-streaming when a terminal event
  was signalled but the CRD has not caught up, and each stream-reconnect attempt
  swallows the already-emitted token/reasoning prefix, so replays no longer
  duplicate output.
- `elicitation/create` calls (fs write-approval and `_clarify`) are ACP v1
  spec-compliant: required `sessionId` session scope and an
  `ElicitationSchema`-shaped `requestedSchema` envelope — forms now surface on
  strict clients (previously rejected with `-32602 Invalid params`).

### Fixed

- **Archived-run retention was undone by an operator restart.** The operator archives every finished run again at startup, and that
  write put the output and trace of a run the sweep had emptied back and cleared `payload_pruned_at`; it also moved `updated_at` of
  every run, which postponed the sweep. A reduced run now stays reduced, and an archive that changes nothing keeps `updated_at`.
- **A schedule's result notification could be sent twice** (and the run counted twice) when the reconcile after the one that claimed
  it read the run from a cache that had not caught up. The run is now confirmed uncounted without the cache first.

- **Models served by mlx_lm.server (and other strict chat templates) reject agent-orca's requests** with
  `System message must be at the beginning.` The router sent the system prompt, built-in tool hints,
  memory, recall and compaction summaries as separate system messages. Every request to an
  OpenAI-compatible provider now carries a single system message at index 0, which holds those parts in
  their original order. `developer` messages and system messages that turn up later in the history are
  folded into it. The stored conversation is unchanged. Streaming requests now also get the memory-context
  trust-boundary instruction that only non-streaming requests had.
- **The other weighted providers are now fallbacks.** When a selector weights several providers and no
  `fallbackChain` is set, a failed provider now falls back to the others, heaviest first, instead of
  failing the request. A provider that rejects a request (a 4xx other than 408 or 429) is not retried
  and the next candidate is tried. 408, 429, 5xx and network errors count as retryable. The router logs
  "no fallback configured" when there is nothing to try. For a rejected request it also logs the
  message role sequence, never the content. Gemini-surface requests now fall back too.
- **A run whose providers all failed was marked Succeeded** with output like
  `data: [DONE]\n{"error":"upstream error"}`. The reference agent wrote `[DONE]` before the error, and
  neither the sidecar nor the operator checked the response. Upstream failures now return a 502, or an SSE
  error event without `[DONE]`. The run then ends `Failed` with the upstream error as its
  `failureReason`.
- **The programming-agent demo chart renders a valid placeholder Secret** — with `githubToken` unset, the
  `github-mcp-token` placeholder had its `annotations` outside `metadata`. Helm applied it anyway, but Argo
  CD's diff (and any server-side apply) rejected it with `.annotations: field not declared in schema`.
- **A deployment's routing events were never recorded.** The operator looked the sidecar up as an
  AgentRun, and a deployment's sidecar posts under the deployment's name, so every post was refused
  with a 404. The operator now accepts either. Its network policy also admitted only run pods on the
  internal API port (`:8082`), so a deployment's sidecar could not reach it at all; it now admits
  deployment pods too.

- **OpenAI gpt-6 models failed every tool call** — OpenAI answers HTTP 400 ("Function tools with
  reasoning_effort are not supported ... use /v1/responses") when a request with tools reaches these
  models on `/v1/chat/completions`, and `gpt-6.1-sol` cannot turn reasoning off. Every agent call
  carries tools, so a selector made only of OpenAI models could not answer at all. The router now
  switches a provider to the Responses API the first time OpenAI asks for it and remembers that for
  the life of the router; the Responses stream is translated to chat-completion chunks, so nothing
  downstream changes. Other 400s still fail over as before. No ModelProvider field is involved.
  Reasoning items are not carried between turns, so the model reasons afresh on each call.

- **Anthropic calls recorded zero prompt tokens** — the streaming translator read only the output
  count and dropped the input count Anthropic sends in `message_start`, so every Anthropic call
  showed `prompt_tokens = 0`. Cost, `routing_events` and the context-size accounting that depends on
  prompt tokens were all too low. Cache writes and cache reads now count toward the prompt as well,
  in the streaming and non-streaming paths. Cached tokens are priced at the full input rate, so cost
  for cache-heavy runs is slightly high rather than low.

- **Routing rules that never fired** — the router passed a zero token estimate and no
  timeout to the rule router, so the `maxRequestTokens` filter, the large-context rule and
  the near-timeout rule were dead. They now run. Runs with large conversations, a provider
  `maxRequestTokens`, or a `spec.timeout` can be routed to a different provider than before.
- **Weight-0 providers could win the budget, timeout and context rules** — providers reserved
  for the fallback chain and meta-router escalation are now skipped by those rules (and by
  vision routing, unless no weighted provider has the capability).
- **Capability keyword routing was order-dependent** — keys are matched in sorted order, and
  the role/stage keys `capable`, `efficient`, `judge`, `any`, `stage:*` and `subagent.*` are
  reserved and never matched against message text.
- **Meta-router prompts to Anthropic providers** — they were sent in OpenAI format to the
  Messages endpoint and always failed. The meta-router now uses the same provider
  forwarders as normal calls, with a 15s timeout.
- **Meta-router saw its own history twice** — the conversation was prepended a second time
  before routing, skewing keyword matching and the decision cache key. The run's budget,
  timeout and turn state now also reach the meta-router cache key as designed.
- **Duplicate and lost routing decisions** — each LLM call used to post a second, re-rolled
  decision (it could disagree with the real one) and concurrent posts overwrote each other.
  A call now posts one decision; posts use an optimistic lock, and `status.routingDecisions`
  keeps the most recent 100 (`status.routingDecisionsTotal` counts all of them).

- ACP sessions showed a truncated or empty final response when an agent ended its turn
  with `_done(output=...)` (#74): the answer rides only the terminal `done` trace
  event, which `streamACPRun` left out of `run.completed` and the `aoctl acp` bridge
  discarded. The bridge now emits it as a suffix-aware message chunk (no duplication on
  reconnect replay), `run.completed` carries it, and `Status.Output` truncation (10 KiB,
  kept for etcd) is now rune-safe and marked with `[output truncated]`.
- AgentRun spend was dropped on several terminal paths (#76): a restart reset the run to
  `Pending` without writing the partial spend (lost entirely without a state store), runs
  the router ended through `_fail`/`_done` never had their spend loaded, and any state
  store error silently became `""`. Spend is now stamped on every retry and on every
  terminal run (with a bounded retry while the store is unreachable); a failed read keeps
  the earlier value as a lower bound and flags `CostCapture=Incomplete`.
- Router spend lost on failure paths (#75): a run cancelled mid-call returned before its
  spend was recorded, a stream cut off before the provider's usage chunk recorded $0
  (now approximated from the request and the received output, or taken from usage the
  provider already sent), and non-streaming Gemini-format calls were never counted
  toward run spend or the budget cap at all. `_fail` now flushes spend before notifying
  the operator.
- `fs_list_dir` symlink escape: the bridge answers directory listings from
  disk itself, and lexical confinement let a workspace symlink (final or
  intermediate component) enumerate host directories outside the roots. Paths
  the bridge reads itself (listing, the write-diff disk fallback) are now
  symlink-resolved and re-checked against the real roots.

- Pre-send context truncation never fired: the router's token estimate was
  hardcoded to `0`, so over-window requests were forwarded verbatim, the provider
  answered `400 context length exceeded`, and the identical oversized request was
  replayed against every fallback provider. The estimate is now real and the
  budget reserves the provider's `maxOutputTokens` (capped at half the window)
  instead of a flat 1024-token reserve (#42).
- Fallback providers were sent the request fitted to the PRIMARY's window;
  each provider is now fitted to its own window from the original request, a
  request no provider can hold fails fast with 413 (502 when the primary fit
  but failed and only the fallbacks were too small), and one `truncation`
  note is emitted per turn for the request actually used (#42).
- A newest message larger than the whole context budget was dropped and
  replaced by a compaction summary, so the model never saw the user's input.
  It is now kept with its content truncated (marked `[... truncated …]`) and
  older history compacted; truncation no longer splits multi-byte UTF-8
  characters (#42).

- Write-approval diagnostics: a failed elicitation round-trip (editor without
  elicitation support, transport error, timeout) is reported as a distinct
  "write approval prompt failed" error instead of collapsing into "declined by
  the user in the editor"; a failed prompt never proceeds unapproved, and an
  accepted form approves regardless of the submitted form shape.
- `fs_write_text_file` results: Zed answers `{}` (no payload per the
  `WriteTextFileResponse` schema), which previously tripped the empty-result
  annotation into a spurious "returned no results" error even though the write
  landed — empty/null write results are now confirmed as `{"written": true}`.
- Tool-call updates rendered in strict ACP clients: content entries are wrapped in
  the discriminated `{"type":"content",…}` envelope (previously bare content
  blocks were silently dropped, e.g. by Zed), and per-session sequenced
  `toolCallId`s prevent two calls of the same tool in one run from collapsing
  onto a single cycling editor entry.
- Duplicate output on ACP stream replay: 30-second slice boundaries caused
  reconnect + full token-history replay per attempt (final output seen up to 30
  times); fixed via CRD polling + replay-prefix swallowing.
- Runs finalize immediately: the router's missing terminal `done` event kept
  editors and SSE consumers showing "running" long after the final response.
- Removed a debug leftover that echoed raw ACP-API SSE events as malformed
  session/update notifications (no `sessionId`, not a spec variant), which
  spammed client logs with deserialization warnings on every run.
- README zshrc-path typo (fixed by the ACP agent's first successful local write).