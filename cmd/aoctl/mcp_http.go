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
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// `aoctl mcp serve --listen` serves the same tools over MCP's Streamable HTTP
// transport, stateless, behind a proxy that signs users in. Each request brings
// its own user's token in a header; the server holds no credential of its own.

const (
	// mcpMaxRequest bounds one HTTP request body.
	mcpMaxRequest      = 64 << 10
	mcpShutdownTimeout = 5 * time.Second
)

// mcpHTTPHandler answers MCP requests with a client made for the caller's token,
// read from tokenHeader ("Authorization" takes the Bearer form, others the bare token).
func mcpHTTPHandler(base *Client, tokenHeader string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("POST /", func(w http.ResponseWriter, r *http.Request) {
		token := mcpRequestToken(r, tokenHeader)
		if token == "" {
			http.Error(w, "no user token", http.StatusUnauthorized)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, mcpMaxRequest))
		if err != nil {
			http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
			return
		}
		var req mcpRequest
		if err := json.Unmarshal(body, &req); err != nil {
			mcpReply(w, http.StatusBadRequest, mcpResponse{
				ID: json.RawMessage("null"), Error: &mcpError{Code: -32700, Message: "parse error"},
			})
			return
		}
		if len(req.ID) == 0 || req.Method == "" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		client := &Client{Endpoint: base.Endpoint, ACP: base.ACP, UI: base.UI, HTTP: base.HTTP, token: token}
		result, rpcErr := handleMCP(r.Context(), client, req)
		mcpReply(w, http.StatusOK, mcpResponse{ID: req.ID, Result: result, Error: rpcErr})
	})
	return mux
}

func mcpRequestToken(r *http.Request, header string) string {
	token := r.Header.Get(header)
	if http.CanonicalHeaderKey(header) == "Authorization" {
		bearer, ok := strings.CutPrefix(token, "Bearer ")
		if !ok {
			return ""
		}
		token = bearer
	}
	if strings.ContainsAny(token, " \t,") {
		return ""
	}
	return token
}

func mcpReply(w http.ResponseWriter, status int, r mcpResponse) {
	r.JSONRPC = acpJSONRPCVersion
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(r)
}

// serveMCPHTTP serves handler on listener until ctx ends.
func serveMCPHTTP(ctx context.Context, listener net.Listener, handler http.Handler) error {
	server := &http.Server{Handler: handler, ReadHeaderTimeout: mcpShutdownTimeout}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), mcpShutdownTimeout)
		defer cancel()
		if err := server.Shutdown(stopCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}
