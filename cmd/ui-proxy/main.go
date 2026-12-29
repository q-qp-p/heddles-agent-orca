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

/*
ui-proxy — Backend-for-Frontend for the agent-orca React UI.

Serves the pre-built React SPA (embedded at compile time from ./dist) and
reverse-proxies all /api/* requests to the operator's UI API server. Every
proxied request is authenticated using a Kubernetes projected ServiceAccount
token (audience: agentorca/ui) mounted into the pod at runtime.

Browser requests require no authentication — access control is enforced at
the network layer (NetworkPolicy + Ingress). OIDC/SAML can be added later as
an Ingress annotation or a separate proxy in front of this pod.

Build:

	cd ui && npm run build
	cp -r ui/dist cmd/ui-proxy/dist/
	go build ./cmd/ui-proxy

Note: go:embed ignores dotfiles, so cmd/ui-proxy/dist must contain at least one
non-hidden file (for example index.html) even before copying the SPA build.

Flags:

	--port           listening port (default 8080)
	--operator-addr  upstream operator UI API (default http://localhost:8083)
	--token-file     projected SA token path (default /var/run/secrets/agentorca/ui/token)
*/
package main

import (
	"embed"
	"encoding/json"
	"flag"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/heddles/agent-orca/internal/buildinfo"
)

//go:embed dist
var embeddedUI embed.FS

// versionHandler reports the build version of this binary. It is never cached,
// so a rollout shows up on the next page load.
func versionHandler(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]string{"version": buildinfo.Version})
}

func main() {
	port := flag.String("port", "8080", "Listening port")
	operatorAddr := flag.String("operator-addr", "http://localhost:8083", "Upstream operator UI API address")
	tokenFile := flag.String("token-file", "/var/run/secrets/agentorca/ui/token", "Path to projected SA token")
	flag.Parse()

	upstream, err := url.Parse(*operatorAddr)
	if err != nil {
		slog.Error("invalid operator-addr", "err", err)
		os.Exit(1)
	}

	tm := newTokenManager(*tokenFile)
	go tm.refreshLoop()

	proxy := &httputil.ReverseProxy{
		Director: func(req *http.Request) {
			req.URL.Scheme = upstream.Scheme
			req.URL.Host = upstream.Host
			req.Host = upstream.Host
			// Strip any Authorization the browser may have sent, then inject the SA token.
			req.Header.Del("Authorization")
			if tok := tm.get(); tok != "" {
				req.Header.Set("Authorization", "Bearer "+tok)
			}
		},
		// FlushInterval -1 means flush immediately — required for SSE streams.
		FlushInterval: -1,
	}

	uiFS, err := fs.Sub(embeddedUI, "dist")
	if err != nil {
		slog.Error("failed to sub embedded FS", "err", err)
		os.Exit(1)
	}
	fileServer := http.FileServer(http.FS(uiFS))

	mux := http.NewServeMux()

	// /api/version — this build's version, answered here (no session, no
	// upstream call). The more specific pattern wins over /api/ below.
	mux.HandleFunc("GET /api/version", versionHandler)

	// /api/* — proxy to the operator with SA token auth.
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		proxy.ServeHTTP(w, r)
	})

	// /hooks/* — webhook triggers. They carry no session: the operator checks the
	// request's HMAC signature, so the proxy only forwards them.
	mux.HandleFunc("/hooks/", func(w http.ResponseWriter, r *http.Request) {
		proxy.ServeHTTP(w, r)
	})

	// /inbound/* — channels that call us (a mail provider's inbound webhook). Signed
	// like the hooks, no session: the proxy only forwards them.
	mux.HandleFunc("/inbound/", func(w http.ResponseWriter, r *http.Request) {
		proxy.ServeHTTP(w, r)
	})

	// /widget/* — the embeddable chat widget: its script and its API. Sessions are
	// the widget's own (X-Widget-Session) and the operator checks the page's
	// Origin, so the proxy only forwards.
	mux.HandleFunc("/widget/", func(w http.ResponseWriter, r *http.Request) {
		proxy.ServeHTTP(w, r)
	})

	// /oauth/* — proxy the OIDC login flow to the operator. The Director only
	// strips Authorization (to inject the SA token); ReverseProxy forwards
	// Cookie/Set-Cookie by default, so the agent-orca session cookie round-trips.
	mux.HandleFunc("/oauth/", func(w http.ResponseWriter, r *http.Request) {
		proxy.ServeHTTP(w, r)
	})

	// Everything else — serve the React SPA with index.html fallback for client-side routing.
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		p := path.Clean(r.URL.Path)
		// Serve real files directly. Build assets that do not exist stay a 404
		// rather than falling back to index.html. Resource names may contain
		// dots (for example /runs/live/team/my.run), so a dot in the last
		// segment does not make a path a file; the embedded FS decides.
		if p != "/" {
			info, err := fs.Stat(uiFS, strings.TrimPrefix(p, "/"))
			if (err == nil && !info.IsDir()) || strings.HasPrefix(p, "/assets/") {
				fileServer.ServeHTTP(w, r)
				return
			}
		}
		// For all other paths (client-side routes), serve index.html.
		r2 := r.Clone(r.Context())
		r2.URL.Path = "/"
		fileServer.ServeHTTP(w, r2)
	})

	addr := ":" + *port
	slog.Info("ui-proxy starting", "addr", addr, "upstream", *operatorAddr)
	if err := http.ListenAndServe(addr, mux); err != nil {
		slog.Error("ui-proxy exited", "err", err)
		os.Exit(1)
	}
}

// tokenManager holds the current SA token and refreshes it from disk.
// Kubelet rotates the token roughly every 12 minutes; we re-read every 30s.
type tokenManager struct {
	path  string
	mu    sync.RWMutex
	value string
}

func newTokenManager(tokenPath string) *tokenManager {
	tm := &tokenManager{path: tokenPath}
	tm.reload() // load immediately so the first request has a token
	return tm
}

func (tm *tokenManager) get() string {
	tm.mu.RLock()
	defer tm.mu.RUnlock()
	return tm.value
}

func (tm *tokenManager) reload() {
	f, err := os.Open(tm.path)
	if err != nil {
		slog.Warn("could not read SA token", "path", tm.path, "err", err)
		return
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(f)
	if err != nil {
		slog.Warn("could not read SA token contents", "err", err)
		return
	}
	tok := strings.TrimSpace(string(b))
	tm.mu.Lock()
	tm.value = tok
	tm.mu.Unlock()
}

func (tm *tokenManager) refreshLoop() {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for range ticker.C {
		tm.reload()
	}
}
