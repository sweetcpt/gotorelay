package mcpapi

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"gotobot/internal/server/mcpaction"
	"log"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultMaxPage          = 100
	DefaultPageSize         = 20
	DefaultMaxResponseBytes = 256 * 1024
	DefaultRequestTimeout   = 10 * time.Second
	DefaultMaxConcurrent    = 8
	DefaultRatePerSecond    = 20
	DefaultBurst            = 40
)

// Config is the server-side, trusted configuration. Nothing in it is populated
// from request headers. Token is mandatory; an empty token disables the API
// outright (it never falls back to loopback like the legacy guard does).
type Config struct {
	// Token is the dedicated X-MCP-Token credential. Required.
	Token string
	// AllowedScopes is the server-side scope allowlist for this instance.
	// Empty means deny all.
	AllowedScopes []string
	// Owner and Node are fixed by the deployment; the client may not declare
	// them. They are used only for audit correlation and provider filtering.
	Owner string
	Node  string
	// QueryProvider supplies read data. Nil disables business endpoints (503).
	Provider QueryProvider

	// Actions is independently enabled; the owner token is never passed to the adapter.
	Actions       *mcpaction.Service
	WriteToken    string
	ApprovalToken string

	MaxPage          int
	MaxResponseBytes int64
	RequestTimeout   time.Duration
	MaxConcurrent    int
	RatePerSecond    float64
	Burst            float64
}

func (c Config) normalized() Config {
	if c.MaxPage <= 0 {
		c.MaxPage = DefaultMaxPage
	}
	if c.MaxResponseBytes <= 0 {
		c.MaxResponseBytes = DefaultMaxResponseBytes
	}
	if c.RequestTimeout <= 0 {
		c.RequestTimeout = DefaultRequestTimeout
	}
	if c.MaxConcurrent <= 0 {
		c.MaxConcurrent = DefaultMaxConcurrent
	}
	if c.RatePerSecond <= 0 {
		c.RatePerSecond = DefaultRatePerSecond
	}
	if c.Burst <= 0 {
		c.Burst = DefaultBurst
	}
	return c
}

// Server owns the dedicated mux. It keeps query state behind Provider and
// never imports GotoBot's ledger, Redis or admin API.
type Server struct {
	cfg     Config
	scopes  map[string]struct{}
	limiter *rateLimiter
	sema    chan struct{}
	mux     *http.ServeMux
}

// New validates the mandatory token and builds the server. It returns an error
// for an empty token so callers cannot accidentally run an unauthenticated MCP
// API. A missing provider is allowed (endpoints answer 503, not fake data).
func New(cfg Config) (*Server, error) {
	if strings.TrimSpace(cfg.Token) == "" {
		return nil, errors.New("mcpapi: token is required")
	}
	if len(cfg.Token) < 32 || strings.TrimSpace(cfg.Token) != cfg.Token {
		return nil, errors.New("mcpapi: invalid authentication credential")
	}
	if cfg.Actions != nil {
		for _, token := range []string{cfg.WriteToken, cfg.ApprovalToken} {
			if len(token) < 32 || strings.TrimSpace(token) != token || subtle.ConstantTimeCompare([]byte(token), []byte(cfg.Token)) == 1 {
				return nil, errors.New("invalid independent action credential")
			}
		}
		if subtle.ConstantTimeCompare([]byte(cfg.WriteToken), []byte(cfg.ApprovalToken)) == 1 {
			return nil, errors.New("action and owner approval credentials must differ")
		}
	} else if cfg.WriteToken != "" || cfg.ApprovalToken != "" {
		return nil, errors.New("action credentials without enabled provider")
	}
	cfg = cfg.normalized()
	scopes := make(map[string]struct{}, len(cfg.AllowedScopes))
	for _, s := range cfg.AllowedScopes {
		s = strings.TrimSpace(s)
		switch s {
		case ScopeStatus, ScopeTasks, ScopeMonitor, ScopeRecording, ScopeSensitive, ScopeConfig, ScopeAudit, ScopeDiagnostics, ScopeRelease:
			scopes[s] = struct{}{}
		default:
			return nil, errors.New("mcpapi: unsupported scope")
		}
	}
	s := &Server{
		cfg:     cfg,
		scopes:  scopes,
		limiter: newRateLimiter(cfg.RatePerSecond, cfg.Burst),
		sema:    make(chan struct{}, cfg.MaxConcurrent),
	}
	s.mux = s.routes()
	return s, nil
}

// Handler returns the dedicated mux behind a strict path gate. It must be
// mounted ONLY on the dedicated MCP listener; it is never registered on the
// producer API or panel mux.
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !cleanPath(r.URL.Path) || hasSuspiciousRawPath(r.URL.RawPath) {
			writeError(w, http.StatusNotFound, ErrNotFound)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		h, pattern := s.mux.Handler(r)
		if pattern == "" {
			writeError(w, 404, ErrNotFound)
			return
		}
		aw := &auditWriter{ResponseWriter: w}
		h.ServeHTTP(aw, r)
		log.Printf("[mcpapi] route=%s status=%d", pattern, aw.status)
	})
}

// cleanPath rejects traversal and non-canonical forms before ServeMux can
// redirect them. No path may contain "..", "//", a backslash, a percent sign
// or a control character, and the path must be an allowed prefix.
func cleanPath(path string) bool {
	if !strings.HasPrefix(path, "/api/mcp/v1/") || strings.HasSuffix(path, "/") || strings.Contains(path, "/./") {
		return false
	}
	if strings.Contains(path, "..") || strings.Contains(path, "//") ||
		strings.Contains(path, "\\") || strings.Contains(path, "%") {
		return false
	}
	for _, r := range path {
		if r <= 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// hasSuspiciousRawPath rejects percent-encoded separators/traversal that the
// decoded Path alone would not reveal (e.g. %2e%2e, %2f, %5c).
func hasSuspiciousRawPath(raw string) bool {
	return raw != ""
}

// routes registers the complete, explicit route set. No catch-all handler and
// no method-agnostic fallback exist: unknown paths return 404 and non-GET
// methods return 405 without reaching any business handler.
func (s *Server) routes() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/mcp/v1/health", s.wrap(ScopeStatus, s.handleHealth))
	mux.HandleFunc("/api/mcp/v1/overview", s.wrap(ScopeStatus, s.handleOverview))
	mux.HandleFunc("/api/mcp/v1/tasks", s.wrap(ScopeTasks, s.handleTasksCollection))
	mux.HandleFunc("/api/mcp/v1/tasks/", s.wrap(ScopeTasks, s.handleTaskSubresource))
	// Any other path, including the legacy write routes, is intentionally not
	// registered and therefore returns 404 from ServeMux.
	s.registerDomainRoutes(mux)
	s.registerDiagnosticRoutes(mux)
	if s.cfg.Actions != nil {
		s.registerActionRoutes(mux)
	}
	return mux
}

// wrap is the single authorization choke point. Every request passes through
// it before a business handler runs. Checks are ordered so the cheapest and
// least information-revealing failure comes first.
func (s *Server) wrap(scope string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// 1. Method gate: GET only, including probes and HEAD.
		if r.Method != http.MethodGet {
			writeError(w, http.StatusMethodNotAllowed, ErrMethodNotAllowed)
			return
		}
		// 2. Credential gate: dedicated token, constant-time compare. The legacy
		// api_token, integration token and panel session are never accepted.
		got := r.Header.Get("X-MCP-Token")
		if len(r.Header.Values("X-MCP-Token")) != 1 || got == "" || subtle.ConstantTimeCompare([]byte(got), []byte(s.cfg.Token)) != 1 {
			writeError(w, http.StatusUnauthorized, ErrUnauthenticated)
			return
		}
		// 3. Transport gate: RemoteAddr must be a genuine loopback IP. Proxy
		// headers (X-Forwarded-For / X-Real-IP) are ignored entirely.
		if !isLoopbackRemote(r) {
			writeError(w, http.StatusForbidden, ErrForbidden)
			return
		}
		// 4. Scope gate: server-side allowlist only; client-declared scope in
		// any header is ignored.
		if _, ok := s.scopes[scope]; !ok {
			writeError(w, http.StatusForbidden, ErrForbidden)
			return
		}
		s.serveBounded(w, r, next)
	}
}

func (s *Server) serveBounded(w http.ResponseWriter, r *http.Request, next http.HandlerFunc) {
	// 5. Resource gates: per-instance rate limit and global concurrency.
	if !s.limiter.allow(time.Now()) {
		writeError(w, http.StatusTooManyRequests, ErrRateLimited)
		return
	}
	select {
	case s.sema <- struct{}{}:
	default:
		writeError(w, http.StatusTooManyRequests, ErrRateLimited)
		return
	}
	// 6. Bounded request context. Provider work observes this deadline.
	// TimeoutHandler bounds response time; the semaphore is released only
	// when the actual query exits, so stuck I/O cannot create unbounded work.
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	b, _ := json.Marshal(errorEnvelope{APIVersion: APIVersion, Error: errorBody{Code: ErrTimeout, Message: safeMessage(ErrTimeout), Retriable: true}})
	http.TimeoutHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() { <-s.sema }()
		next(w, r)
	}), s.cfg.RequestTimeout, string(b)).ServeHTTP(w, r)
}

// isLoopbackRemote parses RemoteAddr strictly. It does not trust any forwarded
// address header and rejects malformed values.
func isLoopbackRemote(r *http.Request) bool {
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err != nil {
		host = strings.TrimSpace(r.RemoteAddr)
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// cappedWriter bounds the response body. If a handler writes beyond the cap,
// the overflow is dropped and the error is recorded so the caller can replace
// the partial body with a fixed error response when still possible.
type cappedWriter struct {
	http.ResponseWriter
	limit    int64
	written  int64
	overflow bool
	status   int
}

func (c *cappedWriter) WriteHeader(status int) {
	if c.status != 0 {
		return
	}
	c.status = status
	c.ResponseWriter.WriteHeader(status)
}

func (c *cappedWriter) Write(p []byte) (int, error) {
	if c.status == 0 {
		c.WriteHeader(http.StatusOK)
	}
	remaining := c.limit - c.written
	if remaining <= 0 {
		c.overflow = true
		return len(p), nil
	}
	if int64(len(p)) > remaining {
		c.overflow = true
		c.written = c.limit
		return c.ResponseWriter.Write(p[:int(remaining)])
	}
	c.written += int64(len(p))
	return c.ResponseWriter.Write(p)
}

// writeCappedJSON serialises first, then writes only if the payload fits. This
// avoids emitting a partial JSON document on overflow.
func (s *Server) writeCappedJSON(w http.ResponseWriter, value interface{}) {
	buf, err := marshalBounded(value, s.cfg.MaxResponseBytes)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, ErrResponseTooLarge)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf)
}

func requireProvider(s *Server, w http.ResponseWriter) bool {
	if s.cfg.Provider == nil {
		writeError(w, http.StatusServiceUnavailable, ErrProviderUnavailable)
		return false
	}
	return true
}

// parsePage applies strict, bounded query parsing. Unknown query keys are
// rejected so clients cannot smuggle filters, hosts or raw cursors.
func parsePage(r *http.Request, maxPage int, allowed map[string]struct{}) (Page, string) {
	if len(r.URL.RawQuery) > 8192 {
		return Page{}, ErrInvalidArgument
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return Page{}, ErrInvalidArgument
	}
	for key, values := range q {
		if len(values) != 1 || values[0] == "" {
			return Page{}, ErrInvalidArgument
		}
		if _, ok := allowed[key]; !ok {
			return Page{}, ErrInvalidArgument
		}
	}
	page := Page{Limit: DefaultPageSize}
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 || n > maxPage {
			return Page{}, ErrInvalidArgument
		}
		page.Limit = n
	}
	page.Cursor = strings.TrimSpace(q.Get("cursor"))
	if len(page.Cursor) > 2048 {
		return Page{}, ErrInvalidArgument
	}
	return page, ""
}

// parseSingleID validates a path ID: no separators, traversal, control chars
// or percent-encoded tricks. Go's ServeMux already cleans paths, but the ID is
// checked again at the handler entrance (defence in depth).
func parseSingleID(raw string) (string, bool) {
	if raw == "" || len(raw) > 160 {
		return "", false
	}
	if strings.ContainsAny(raw, "/\\%") || strings.Contains(raw, "..") || raw == "." {
		return "", false
	}
	for _, r := range raw {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_.:", r)) {
			return "", false
		}
	}
	return raw, true
}

// auditLog writes a sanitised line. It never includes tokens, headers, raw
// errors, IDs beyond a fixed safe form, or request bodies.
func auditLog(action, owner, node string, err error) {
	status := "ok"
	if err != nil {
		status = "error"
	}
	log.Printf("[mcpapi] action=%s owner=%s node=%s status=%s", action, owner, node, status)
}

type auditWriter struct {
	http.ResponseWriter
	status int
}

func (w *auditWriter) WriteHeader(code int) {
	if w.status != 0 {
		return
	}
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}
func (w *auditWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(200)
	}
	return w.ResponseWriter.Write(b)
}
