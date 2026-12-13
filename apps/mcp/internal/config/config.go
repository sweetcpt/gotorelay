// Package config holds the startup-time configuration for the GotoRelay MCP
// adapter. Every network-relevant value is fixed here at process start; tool
// inputs are never allowed to override the upstream origin, token, HTTP
// method, or route (see MCP-001 HANDOFF / COMMON.md frozen machine API).
//
// Second-batch hardening (COMMON.md 2026-11-24):
//   - the upstream is ONLY the dedicated machine API /api/mcp/v1/*, protected
//     by the dedicated X-MCP-Token. The legacy /health and /api/v1/tasks/{id}
//     endpoints and the legacy X-Auth-Token are never contacted.
//   - the adapter's own Streamable HTTP transport is OFF by default and, when
//     enabled, requires its OWN client credential that must differ from the
//     upstream machine token, plus a strict loopback listener.
package config

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	defaultConnectTimeout = 3 * time.Second
	defaultTotalTimeout   = 10 * time.Second
	defaultMaxResponse    = 256 * 1024 // 256 KiB

	// DefaultLoopbackListen is only used when -transport=http is explicitly
	// selected and a distinct HTTP client token is configured. The host is an
	// explicit loopback IP (never ":port", "0.0.0.0", or a hostname).
	DefaultLoopbackListen = "127.0.0.1:0"
)

// Config is the immutable upstream configuration. Fields are exported only so
// tests can construct a config; production code must build it with Load.
type Config struct {
	// UpstreamOrigin is the fixed GotoBot *machine API* origin, e.g.
	// http://127.0.0.1:8767. It has no path, query, or userinfo and is set from
	// startup env, never from a tool call.
	UpstreamOrigin string

	// MCPToken is the dedicated X-MCP-Token credential for the machine API.
	// It is required: an empty token is never treated as "loopback is enough".
	MCPToken     string
	WriteEnabled bool
	WriteToken   string

	ConnectTimeout time.Duration
	TotalTimeout   time.Duration
	MaxResponse    int64
}

// Load builds the upstream config from the environment.
//   - GOTORELAY_MCP_API_ORIGIN (required): frozen machine API origin.
//   - GOTORELAY_MCP_TOKEN (required): dedicated X-MCP-Token value.
func Load() (*Config, error) {
	origin := strings.TrimSpace(os.Getenv("GOTORELAY_MCP_API_ORIGIN"))
	if origin == "" {
		return nil, errors.New("GOTORELAY_MCP_API_ORIGIN is required")
	}
	token := os.Getenv("GOTORELAY_MCP_TOKEN")
	if token == "" {
		return nil, errors.New("GOTORELAY_MCP_TOKEN is required (dedicated machine credential)")
	}
	c, e := newConfig(origin, token)
	if e != nil {
		return nil, e
	}
	switch os.Getenv("GOTORELAY_MCP_ADAPTER_WRITE_ENABLED") {
	case "", "false", "0":
	case "true", "1":
		if e = c.EnableActions(os.Getenv("GOTORELAY_MCP_WRITE_TOKEN")); e != nil {
			return nil, e
		}
	default:
		return nil, errors.New("GOTORELAY_MCP_ADAPTER_WRITE_ENABLED must be true or false")
	}
	return c, nil
}

// EnableActions is explicit and never implicitly derives a write credential.
func (c *Config) EnableActions(token string) error {
	if len(token) < 32 || strings.TrimSpace(token) != token || subtle.ConstantTimeCompare([]byte(c.MCPToken), []byte(token)) == 1 {
		return errors.New("independent MCP write token required")
	}
	c.WriteEnabled = true
	c.WriteToken = token
	return nil
}

// NewForTest builds an upstream config for mock/loopback tests with explicit
// values. testToken may be empty only in tests that exercise unauthenticated
// error mapping; production always goes through Load.
func NewForTest(origin, testToken string) (*Config, error) { return newConfig(origin, testToken) }

func newConfig(origin, token string) (*Config, error) {
	u, err := url.Parse(origin)
	if err != nil {
		return nil, fmt.Errorf("invalid upstream origin: %w", err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("upstream origin must be http(s)://host[:port]")
	}
	// Reject anything that would let a tool steer requests: userinfo, path,
	// query, fragment. Only scheme://host[:port] is accepted.
	if u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("upstream origin must not contain userinfo, path, query, or fragment")
	}
	host := u.Hostname()
	if !isLoopbackIP(host) {
		return nil, errors.New("upstream origin host must be an explicit loopback IP (dedicated machine API)")
	}
	return &Config{
		UpstreamOrigin: strings.TrimSuffix(origin, "/"),
		MCPToken:       token,
		ConnectTimeout: defaultConnectTimeout,
		TotalTimeout:   defaultTotalTimeout,
		MaxResponse:    defaultMaxResponse,
	}, nil
}

// HTTPServerConfig configures the adapter's own Streamable HTTP transport.
// It is separate from the upstream Config on purpose: the credential used to
// CALL this MCP server must never be the credential used to REACH GotoBot.
type HTTPServerConfig struct {
	Listen         string
	ClientToken    string
	AllowedOrigins []string
	// StatelessJSON is opt-in for a remote OAuth gateway. Local clients retain
	// the original session-based transport unless explicitly configured.
	StatelessJSON  bool
	ReadHeader     time.Duration
	ReadTimeout    time.Duration
	WriteTimeout   time.Duration
	IdleTimeout    time.Duration
	MaxHeaderBytes int64
	MaxBodyBytes   int64
	MaxConcurrent  int
}

// LoadHTTPServer builds the HTTP transport config. An empty GOTORELAY_MCP_HTTP_CLIENT_TOKEN
// means the transport stays disabled (the caller must treat that as "do not open").
func LoadHTTPServer() (*HTTPServerConfig, error) {
	listen := strings.TrimSpace(os.Getenv("GOTORELAY_MCP_HTTP_LISTEN"))
	if listen == "" {
		listen = DefaultLoopbackListen
	}
	if err := ValidateLoopbackListen(listen); err != nil {
		return nil, fmt.Errorf("invalid GOTORELAY_MCP_HTTP_LISTEN: %w", err)
	}
	clientToken := os.Getenv("GOTORELAY_MCP_HTTP_CLIENT_TOKEN")
	origins := splitList(os.Getenv("GOTORELAY_MCP_HTTP_ALLOWED_ORIGINS"))
	stateless := false
	switch os.Getenv("GOTORELAY_MCP_HTTP_STATELESS_JSON") {
	case "", "false", "0":
	case "true", "1":
		stateless = true
	default:
		return nil, errors.New("GOTORELAY_MCP_HTTP_STATELESS_JSON must be true or false")
	}
	return &HTTPServerConfig{
		Listen:         listen,
		ClientToken:    clientToken,
		AllowedOrigins: origins,
		StatelessJSON:  stateless,
		ReadHeader:     5 * time.Second,
		ReadTimeout:    15 * time.Second,
		WriteTimeout:   30 * time.Second,
		IdleTimeout:    60 * time.Second,
		MaxHeaderBytes: 16 * 1024,
		MaxBodyBytes:   1024 * 1024,
		MaxConcurrent:  16,
	}, nil
}

// Enabled reports whether HTTP transport may be opened. It requires an
// explicit, non-empty client credential.
func (h *HTTPServerConfig) Enabled() bool { return h != nil && h.ClientToken != "" }

// TokensMustDiffer rejects reusing the upstream machine token as the MCP HTTP
// client credential. Constant-time comparison avoids leaking length/content.
func TokensMustDiffer(upstreamToken, clientToken string) error {
	if clientToken != "" && subtle.ConstantTimeCompare([]byte(upstreamToken), []byte(clientToken)) == 1 {
		return errors.New("MCP HTTP client token must differ from upstream X-MCP-Token")
	}
	return nil
}

// ValidateLoopbackListen accepts only an explicit loopback IP and a legal port.
// It rejects ":port" (empty host), 0.0.0.0/::, hostnames (DNS-rebinding risk),
// malformed addresses, and out-of-range ports. Port 0 is allowed only as the
// OS-assigned ephemeral port for local tests.
func ValidateLoopbackListen(addr string) error {
	if addr == "" || strings.ContainsAny(addr, " \t\r\n") {
		return errors.New("listen address is empty or contains whitespace")
	}
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("listen must be host:port: %w", err)
	}
	if host == "" {
		return errors.New("listen host must be an explicit loopback IP, not empty (':port')")
	}
	if !isLoopbackIP(host) {
		return errors.New("listen host must be an explicit loopback IP (127.0.0.0/8 or ::1)")
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 0 || port > 65535 {
		return errors.New("listen port must be an integer in [0, 65535]")
	}
	return nil
}

func isLoopbackIP(host string) bool {
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func splitList(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
