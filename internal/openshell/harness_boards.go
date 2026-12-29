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

package openshell

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"strings"
)

// HarnessCodex names the Codex CLI harness (`codex exec --json`).
const (
	HarnessCodex            = "codex"
	codexEventItemCompleted = "item.completed"
)

// Environment the operator sets for board-capable sandboxes. The credential is
// never among them: AGENTORCA_ROUTER_TOKEN is an OpenShell placeholder that the
// supervisor resolves only on requests to the run's own router.
const (
	EnvMCPURL         = "AGENTORCA_MCP_URL"
	EnvBoardURL       = "AGENTORCA_BOARD_URL"
	EnvTraceURL       = "AGENTORCA_TRACE_URL"
	EnvBoardID        = "AGENTORC_BOARD_ID"
	EnvBoardTriggerID = "AGENTORC_BOARD_TRIGGER_MSG_ID"
	EnvResumeSession  = "AGENTORC_RESUME_SESSION"
)

// claudeMCPConfigPath is where the claude-code prologue writes its MCP config.
const claudeMCPConfigPath = "/tmp/.agentorca-mcp.json"

// Labels attached to persistent per-(board, agent) OpenShell sandboxes and
// their gateway credential providers.
const (
	LabelBoardID        = "agentorca.io/board"
	LabelBoardNamespace = "agentorca.io/board-namespace"
	LabelBoardAgent     = "agentorca.io/board-agent"
)

// BoardSandboxLabels returns the gateway labels identifying a persistent
// per-(board, agent) sandbox and its credential providers.
func BoardSandboxLabels(boardID, namespace, agentName string) map[string]string {
	return map[string]string{
		LabelBoardID:        boardID,
		LabelBoardNamespace: namespace,
		LabelBoardAgent:     agentName,
	}
}

// BoardRouterServiceName returns the stable Kubernetes Service name fronting
// the active wake run's model-router pod for a persistent board sandbox.
func BoardRouterServiceName(sandboxName string) string {
	return "agentorca-router-" + sandboxName
}

// BoardSandboxName returns the gateway name of the persistent sandbox of one
// (board, agent) pair. It is derived, never chosen: authorizeBoardSandbox
// recomputes it, so a run cannot claim another board's or agent's sandbox.
func BoardSandboxName(namespace, boardID, agentName string) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "board/%s/%s/%s", namespace, boardID, agentName))
	return "ao-" + hex.EncodeToString(sum[:])[:16]
}

// TraceEnv returns the non-secret trace-ingest endpoint for a sandbox whose
// per-run model-router is routerHost.
func TraceEnv(routerHost string) map[string]string {
	return map[string]string{
		EnvTraceURL: "http://" + routerHost + ":8080/v1/trace-events",
	}
}

// BoardEnv returns the non-secret board and trace endpoints for a sandbox whose
// router is routerHost.
func BoardEnv(routerHost string) map[string]string {
	return map[string]string{
		EnvMCPURL:   "http://" + routerHost + ":8080/mcp",
		EnvBoardURL: "http://" + routerHost + ":8080/v1/boards",
		EnvTraceURL: "http://" + routerHost + ":8080/v1/trace-events",
	}
}

// MCPEnv returns the model-router Streamable HTTP MCP endpoint for a sandbox
// that uses router-hosted RAG or Hindsight memory tools without Agent Boards.
func MCPEnv(routerHost string) map[string]string {
	return map[string]string{
		EnvMCPURL: "http://" + routerHost + ":8080/mcp",
	}
}

// harnessBinary is the executable each harness runs as.
var harnessBinary = map[string]string{HarnessClaudeCode: "claude", HarnessAgy: "agy", HarnessCodex: "codex"}

// WireHarnessCommand wraps a harness CLI command so it can use Agent Boards:
// a short sh prologue writes the harness's MCP config from the sandbox env
// (the bearer there is the OpenShell placeholder, so no secret is written to
// disk), then execs the original command with the MCP, tool-approval and
// session-resume flags appended. A command that is not that harness's CLI
// (a custom wrapper script) is returned unchanged.
func WireHarnessCommand(harness string, command []string) []string {
	bin, ok := harnessBinary[harness]
	if !ok || len(command) == 0 || path.Base(command[0]) != bin {
		return command
	}
	var script string
	switch harness {
	case HarnessClaudeCode:
		script = `printf '{"mcpServers":{"agentorca":{"type":"http","url":"%s","headers":{"Authorization":"Bearer %s"}}}}' ` +
			`"$` + EnvMCPURL + `" "$AGENTORCA_ROUTER_TOKEN" > ` + claudeMCPConfigPath + `
set -- "$@" --mcp-config ` + claudeMCPConfigPath + ` --allowedTools "mcp__agentorca__*"
if [ -n "$` + EnvResumeSession + `" ]; then set -- "$@" --resume "$` + EnvResumeSession + `"; fi
`
	case HarnessAgy:
		script = `cfg="${AGENTORCA_AGY_MCP_CONFIG:-$HOME/.gemini/config/mcp_config.json}"
mkdir -p "$(dirname "$cfg")"
printf '{"mcpServers":{"agentorca":{"serverUrl":"%s","headers":{"Authorization":"Bearer %s"}}}}' ` +
			`"$` + EnvMCPURL + `" "$AGENTORCA_ROUTER_TOKEN" > "$cfg"
if [ -n "$` + EnvResumeSession + `" ]; then set -- "$@" --conversation "$` + EnvResumeSession + `"; fi
`
	case HarnessCodex:
		script = `cfg="${CODEX_HOME:-$HOME/.codex}"
mkdir -p "$cfg"
if ! grep -qs '^\[mcp_servers.agentorca\]' "$cfg/config.toml"; then
printf '\n[mcp_servers.agentorca]\nurl = "%s"\nbearer_token_env_var = "AGENTORCA_ROUTER_TOKEN"\n' "$` + EnvMCPURL + `" >> "$cfg/config.toml"
fi
if [ -n "$` + EnvResumeSession + `" ] && [ "$2" = exec ]; then
a="$1"; b="$2"; shift 2; set -- "$a" "$b" resume "$` + EnvResumeSession + `" "$@"
fi
`
	}
	script = "set -e\numask 077\n" + script + `exec "$@"`
	return append([]string{"/bin/sh", "-c", script, "agentorca-harness"}, command...)
}

// HarnessSessionID returns the newest session identifier a harness printed
// (claude-code session_id, agy conversation_id, codex thread_id), or "". The
// operator stores it so the next wake can resume the same conversation.
func HarnessSessionID(harness, logs string) string {
	resolved := ResolveHarness(harness, logs)
	key := map[string]string{HarnessClaudeCode: "session_id", HarnessAgy: "conversation_id", HarnessCodex: "thread_id"}[resolved]
	if key == "" {
		return ""
	}
	id := ""
	for line := range strings.SplitSeq(logs, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") || !strings.Contains(line, key) {
			continue
		}
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) != nil {
			continue
		}
		if v := findString(m, key, 2); v != "" {
			id = v
		}
	}
	return id
}

// findString looks for key in m and, up to depth levels down, in nested objects.
func findString(m map[string]any, key string, depth int) string {
	if v, ok := m[key].(string); ok && v != "" {
		return v
	}
	if depth == 0 {
		return ""
	}
	for _, v := range m {
		if sub, ok := v.(map[string]any); ok {
			if s := findString(sub, key, depth-1); s != "" {
				return s
			}
		}
	}
	return ""
}

// codexLine is one line of `codex exec --json`.
type codexLine struct {
	Type string `json:"type"`
	Item *struct {
		Type    string `json:"type"`
		Text    string `json:"text"`
		Command string `json:"command"`
		ID      string `json:"id"`
	} `json:"item"`
	Usage *struct {
		InputTokens  int64 `json:"input_tokens"`
		OutputTokens int64 `json:"output_tokens"`
		CachedTokens int64 `json:"cached_input_tokens"`
	} `json:"usage"`
}

// ParseCodexStream reads the harness events in logs after the first skip lines,
// with the same line-accounting contract as ParseClaudeStream.
func ParseCodexStream(logs string, skip int) (events []HarnessEvent, consumed int) {
	lines := strings.Split(logs, "\n")
	for i, raw := range lines {
		last := i == len(lines)-1
		raw = strings.TrimSpace(raw)
		if last && raw == "" {
			break
		}
		var l codexLine
		err := json.Unmarshal([]byte(raw), &l)
		if err != nil && last {
			break
		}
		consumed = i + 1
		if i < skip || err != nil {
			continue
		}
		switch {
		case l.Type == "thread.started":
			events = append(events, HarnessEvent{Harness: HarnessCodex, Kind: HarnessInit})
		case l.Type == codexEventItemCompleted && l.Item != nil && l.Item.Type == "agent_message":
			events = append(events, HarnessEvent{Harness: HarnessCodex, Kind: HarnessMessage, Text: truncateText(l.Item.Text)})
		case l.Type == codexEventItemCompleted && l.Item != nil && l.Item.Type == "command_execution":
			events = append(events, HarnessEvent{Harness: HarnessCodex, Kind: HarnessToolUse, Category: HarnessCategoryBuiltin, Tool: "command", ToolUseID: l.Item.ID, Input: truncateText(l.Item.Command)})
		case l.Type == "turn.completed":
			ev := HarnessEvent{Harness: HarnessCodex, Kind: HarnessResult}
			if u := l.Usage; u != nil {
				ev.Usage = &HarnessUsage{InputTokens: u.InputTokens, OutputTokens: u.OutputTokens, CacheReadTokens: u.CachedTokens}
			}
			events = append(events, ev)
		}
	}
	if consumed < skip {
		consumed = skip
	}
	return events, consumed
}

// CodexResult returns the final agent message once the turn has completed.
func CodexResult(logs string) (text string, isError, ok bool) {
	events, _ := ParseCodexStream(logs, 0)
	completed := false
	for _, e := range events {
		switch e.Kind {
		case HarnessMessage:
			text = e.Text
		case HarnessResult:
			completed = true
		}
	}
	if !completed {
		return "", false, false
	}
	return text, false, true
}
