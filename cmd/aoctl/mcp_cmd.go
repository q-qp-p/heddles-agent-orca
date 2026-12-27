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
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os/signal"
	"strings"
	"sync"
	"syscall"

	"github.com/spf13/cobra"
)

// `aoctl mcp serve` is a Model Context Protocol server on stdio: newline-delimited
// JSON-RPC 2.0 on stdin/stdout, logs on stderr. It gives any MCP client agent-orca's
// agents, runs, tasks, workflows and boards as tools, with the caller's own token,
// so what each tool may do is decided by the API server, not here.

const (
	mcpProtocolVersion = "2025-06-18"
	// mcpMaxLine bounds one incoming JSON-RPC message and one API response.
	mcpMaxLine = 4 << 20
)

func newMCPCommand(s *settings) *cobra.Command {
	mcp := &cobra.Command{
		Use:   "mcp",
		Short: "Model Context Protocol server: agent-orca as tools for any MCP client",
	}
	var listen, tokenHeader string
	serve := &cobra.Command{
		Use:   "serve",
		Short: "Run the MCP server on stdio, or over HTTP with --listen",
		Long: `Run a Model Context Protocol server on stdio.

An MCP client (Claude Code, Claude Desktop, and other agent harnesses) launches
this command as a subprocess. It acts as the user saved by 'aoctl login', or as
the bearer token in --token / $AOCTL_TOKEN.

Client configuration:

  {"mcpServers": {"agent-orca": {"command": "aoctl", "args": ["mcp", "serve"]}}}

Set --endpoint (External Task API), --acp-endpoint (ACP API), and optionally
--ui-endpoint (UI API) if they are not in the saved login or environment. When
--ui-endpoint (or $AOCTL_UI_ENDPOINT) is set, additional tools for approvals,
workflows, schedules, knowledge bases, costs, evaluations, routing insights,
and CRD resources are exposed.

With --listen the server speaks MCP's Streamable HTTP transport instead, for use
behind a proxy that signs users in. It uses no saved login: each request must
carry its user's token in --token-header.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()
			if listen != "" {
				return s.runMCPListen(ctx, listen, tokenHeader)
			}
			return s.runMCPServe(ctx, cmd.InOrStdin(), s.out)
		},
	}
	serve.Flags().StringVar(&listen, "listen", "", "serve over HTTP on this address, e.g. :8080")
	serve.Flags().StringVar(&tokenHeader, "token-header", "Authorization",
		"with --listen, the request header that carries the user's token")
	serve.Flags().StringVar(&s.ui, "ui-endpoint", "",
		"UI API base URL (enables approvals, workflows, schedules, KBs, costs, evals, and resources; env: AOCTL_UI_ENDPOINT)")
	mcp.AddCommand(serve)
	return mcp
}

func (s *settings) runMCPServe(ctx context.Context, in io.Reader, out io.Writer) error {
	if s.token == "" {
		return errors.New("no bearer token: run `aoctl login` first, or pass --token")
	}
	client := s.client()
	s.keepTokenFresh(ctx, client)
	if client.UI != "" {
		_, _ = fmt.Fprintf(s.errw, "aoctl mcp serve: task API %s, ACP API %s, UI API %s\n",
			client.Endpoint, client.ACP, client.UI)
	} else {
		_, _ = fmt.Fprintf(s.errw, "aoctl mcp serve: task API %s, ACP API %s\n", client.Endpoint, client.ACP)
	}
	return serveMCP(ctx, client, in, out)
}

func (s *settings) runMCPListen(ctx context.Context, address, tokenHeader string) error {
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", address)
	if err != nil {
		return err
	}
	// No token: every request brings its own.
	client := s.client()
	client.token = ""
	if client.UI != "" {
		_, _ = fmt.Fprintf(s.errw, "aoctl mcp serve: listening on %s, task API %s, ACP API %s, UI API %s\n",
			listener.Addr(), client.Endpoint, client.ACP, client.UI)
	} else {
		_, _ = fmt.Fprintf(s.errw, "aoctl mcp serve: listening on %s, task API %s, ACP API %s\n",
			listener.Addr(), client.Endpoint, client.ACP)
	}
	return serveMCPHTTP(ctx, listener, mcpHTTPHandler(client, tokenHeader))
}

type mcpRequest struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

type mcpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type mcpResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *mcpError       `json:"error,omitempty"`
}

// serveMCP answers requests until in closes or ctx ends. Requests run
// concurrently, so a slow API call does not hold up a ping.
func serveMCP(ctx context.Context, client *Client, in io.Reader, out io.Writer) error {
	var (
		mu sync.Mutex
		wg sync.WaitGroup
	)
	defer wg.Wait()
	enc := json.NewEncoder(out)
	send := func(r mcpResponse) {
		r.JSONRPC = acpJSONRPCVersion
		mu.Lock()
		defer mu.Unlock()
		_ = enc.Encode(r)
	}

	lines := make(chan []byte)
	scanErr := make(chan error, 1)
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(in)
		scanner.Buffer(make([]byte, 0, 64*1024), mcpMaxLine)
		for scanner.Scan() {
			select {
			case lines <- append([]byte(nil), scanner.Bytes()...):
			case <-ctx.Done():
				return
			}
		}
		scanErr <- scanner.Err()
	}()

	for {
		select {
		case <-ctx.Done():
			return nil
		case line, ok := <-lines:
			if !ok {
				select {
				case err := <-scanErr:
					return err
				default:
					return nil
				}
			}
			var req mcpRequest
			if err := json.Unmarshal(line, &req); err != nil {
				send(mcpResponse{ID: json.RawMessage("null"), Error: &mcpError{Code: -32700, Message: "parse error"}})
				continue
			}
			if len(req.ID) == 0 || req.Method == "" {
				continue // a notification, or a reply to a request we never make
			}
			wg.Go(func() {
				result, rpcErr := handleMCP(ctx, client, req)
				send(mcpResponse{ID: req.ID, Result: result, Error: rpcErr})
			})
		}
	}
}

func handleMCP(ctx context.Context, client *Client, req mcpRequest) (any, *mcpError) {
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		if p.ProtocolVersion == "" {
			p.ProtocolVersion = mcpProtocolVersion
		}
		return map[string]any{
			"protocolVersion": p.ProtocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "agent-orca", "version": acpBridgeVersion},
		}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		return map[string]any{"tools": client.mcpTools()}, nil
	case "tools/call":
		var p struct {
			Name      string  `json:"name"`
			Arguments mcpArgs `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, &mcpError{Code: -32602, Message: "invalid params: " + err.Error()}
		}
		text, err := client.callMCPTool(ctx, p.Name, p.Arguments)
		if err != nil {
			return mcpText(err.Error(), true), nil
		}
		return mcpText(text, false), nil
	default:
		return nil, &mcpError{Code: -32601, Message: "method not found"}
	}
}

func mcpText(text string, isError bool) map[string]any {
	r := map[string]any{"content": []map[string]any{{"type": "text", "text": text}}}
	if isError {
		r["isError"] = true
	}
	return r
}

// mcpDo calls the API with an optional JSON body and returns the response body.
// A run that is still going answers with an event stream that stays open: that
// is reported as in progress and the stream is dropped, the run carries on.
func (c *Client) mcpDo(ctx context.Context, method, target string, body any) ([]byte, error) {
	if body == nil {
		return c.mcpDoRaw(ctx, method, target, "", nil)
	}
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	return c.mcpDoRaw(ctx, method, target, "application/json", b)
}

func (c *Client) mcpDoText(ctx context.Context, method, target, text string) ([]byte, error) {
	return c.mcpDoRaw(ctx, method, target, "text/plain; charset=utf-8", []byte(text))
}

func (c *Client) mcpDoRaw(ctx context.Context, method, target, contentType string, raw []byte) ([]byte, error) {
	var reader io.Reader
	if raw != nil {
		reader = bodyReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	c.tokenAuth(req)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		return []byte(`{"status":"in-progress"}`), nil
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, mcpMaxLine))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("agent-orca returned %d: %.500s", resp.StatusCode, data)
	}
	return data, nil
}
