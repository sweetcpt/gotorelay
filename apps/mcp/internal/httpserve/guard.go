// Package httpserve wraps the SDK's Streamable HTTP handler with the adapter's
// own security boundary. The MCP HTTP transport is OFF by default and, when
// explicitly enabled, enforces:
//   - a dedicated client credential (X-MCP-Client-Token or Authorization:
//     Bearer <token>), never the upstream X-MCP-Token, compared in constant time;
//   - a strict loopback listener (validated before ListenAndServe is called);
//   - an Origin allow-list (DNS-rebinding / cross-site POST defense);
//   - bounded request bodies, bounded concurrency, and HTTP timeouts.
package httpserve

import (
	"crypto/subtle"
	"net"
	"net/http"
	"strings"

	"gotorelay/mcp/internal/config"
)

// Guard is the HTTP middleware boundary.
type Guard struct {
	cfg *config.HTTPServerConfig
	sem chan struct{}
}

// NewGuard builds a guard. Callers must have already verified that the client
// token is non-empty and differs from the upstream token.
func NewGuard(cfg *config.HTTPServerConfig) *Guard {
	semSize := cfg.MaxConcurrent
	if semSize <= 0 {
		semSize = 16
	}
	return &Guard{cfg: cfg, sem: make(chan struct{}, semSize)}
}

// Wrap applies Origin check, client-token auth, body/concurrency limits and a
// method allow-list before delegating to the SDK handler.
func (g *Guard) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 1. Loopback peer check: the TCP remote must itself be loopback. This
		//    holds even if a listener is somehow bound to a wider interface.
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil || !isLoopback(host) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		// 2. Origin check. A missing Origin is allowed (native stdio-like MCP
		//    clients and curl do not send one); a present Origin must be allowed.
		if !g.originAllowed(r.Header.Get("Origin")) {
			http.Error(w, "forbidden origin", http.StatusForbidden)
			return
		}
		// 3. Method allow-list for Streamable HTTP (POST/GET/DELETE).
		switch r.Method {
		case http.MethodPost, http.MethodGet, http.MethodDelete:
		default:
			w.Header().Set("Allow", "POST, GET, DELETE")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		// 4. Dedicated client credential (X-MCP-Client-Token or Authorization: Bearer), constant-time compare.
		token, ok := extractClientToken(r)
		if !ok || !g.tokenOK(token) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		// 5. Bounded concurrency (non-blocking; reject with 429 when saturated).
		select {
		case g.sem <- struct{}{}:
			defer func() { <-g.sem }()
		default:
			w.Header().Set("Retry-After", "1")
			http.Error(w, "busy", http.StatusTooManyRequests)
			return
		}
		// 6. Bounded request body.
		if r.Body != nil && g.cfg.MaxBodyBytes > 0 {
			r.Body = http.MaxBytesReader(w, r.Body, g.cfg.MaxBodyBytes)
		}
		// 7. No caching of any MCP response.
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func extractClientToken(r *http.Request) (string, bool) {
	if tok := r.Header.Get("X-MCP-Client-Token"); tok != "" {
		return tok, true
	}
	auth := r.Header.Get("Authorization")
	if len(auth) > len("Bearer ") && strings.EqualFold(auth[:len("Bearer ")], "Bearer ") {
		tok := strings.TrimSpace(auth[len("Bearer "):])
		if tok != "" {
			return tok, true
		}
	}
	return "", false
}

func (g *Guard) tokenOK(provided string) bool {
	want := []byte(g.cfg.ClientToken)
	got := []byte(provided)
	return subtle.ConstantTimeCompare(want, got) == 1
}

func (g *Guard) originAllowed(origin string) bool {
	if origin == "" {
		return true
	}
	for _, allowed := range g.cfg.AllowedOrigins {
		if strings.EqualFold(origin, allowed) {
			return true
		}
	}
	return false
}

func isLoopback(host string) bool {
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
