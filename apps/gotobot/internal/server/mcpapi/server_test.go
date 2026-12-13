package mcpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const testToken = "unit-test-token-not-a-real-secret"

func serve(s *Server, method, path string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	req.RemoteAddr = "127.0.0.1:54321"
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func authHeaders() map[string]string {
	return map[string]string{"X-MCP-Token": testToken}
}

func codeOf(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var env errorEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("response is not an error envelope: %s (status %d)", rec.Body.String(), rec.Code)
	}
	return env.Error.Code
}

func assertNoSensitive(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	body := strings.ToLower(rec.Body.String())
	for _, needle := range []string{
		"cookie", "authorization", "x-mcp-token", "api_token", "integration_token",
		"x-auth-token", "/home/", "/opt/", "c:\\", "stack trace", "artifactpaths", "externalll",
	} {
		if strings.Contains(body, needle) {
			t.Errorf("sensitive token %q leaked in body: %s", needle, rec.Body.String())
		}
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control=%q, want no-store", got)
	}
}

// ---- New / disabled (AUTH-02) ----

func TestNewRejectsEmptyToken(t *testing.T) {
	if _, err := New(Config{Token: "   "}); err == nil {
		t.Fatal("empty token must be rejected, not silently allowed")
	}
}

func TestEmptyScopeAllowlistDeniesAll(t *testing.T) {
	s := newTestServer(t, &fixtureProvider{}) // no scopes
	rec := serve(s, http.MethodGet, "/api/mcp/v1/health", authHeaders())
	if rec.Code != http.StatusForbidden || codeOf(t, rec) != ErrForbidden {
		t.Fatalf("empty allowlist: status=%d code=%s", rec.Code, codeOf(t, rec))
	}
}

// ---- Credential gate (AUTH-01, AUTH-04, AUTH-05) ----

func TestMissingToken401(t *testing.T) {
	s := newTestServer(t, &fixtureProvider{}, ScopeStatus, ScopeTasks)
	rec := serve(s, http.MethodGet, "/api/mcp/v1/health", nil)
	if rec.Code != http.StatusUnauthorized || codeOf(t, rec) != ErrUnauthenticated {
		t.Fatalf("missing token: status=%d code=%s", rec.Code, codeOf(t, rec))
	}
}

func TestWrongToken401(t *testing.T) {
	s := newTestServer(t, &fixtureProvider{}, ScopeStatus)
	rec := serve(s, http.MethodGet, "/api/mcp/v1/health", map[string]string{"X-MCP-Token": "wrong"})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong token status=%d", rec.Code)
	}
}

func TestLegacyCredentialsRejected(t *testing.T) {
	s := newTestServer(t, &fixtureProvider{}, ScopeStatus, ScopeTasks)
	// Legacy credentials used on their own must never authenticate an MCP
	// request: no X-MCP-Token means 401 even if every other token is present.
	legacy := []map[string]string{
		{"X-Auth-Token": testToken},
		{"Authorization": "Bearer " + testToken},
		{"X-Integration-Token": testToken},
		{"Cookie": "ops_session=" + testToken},
		{"X-Ops-Token": testToken},
	}
	for i, h := range legacy {
		rec := serve(s, http.MethodGet, "/api/mcp/v1/tasks", h)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("legacy credential set #%d: status=%d, want 401", i, rec.Code)
		}
	}
}

func TestScopeFromHeaderIgnored(t *testing.T) {
	// Server only allows read:status; a client asking for read:tasks via header
	// must still be denied by the server-side allowlist.
	s := newTestServer(t, &fixtureProvider{}, ScopeStatus)
	h := authHeaders()
	h["X-MCP-Scope"] = ScopeTasks
	rec := serve(s, http.MethodGet, "/api/mcp/v1/tasks", h)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("client-declared scope bypassed allowlist: status=%d", rec.Code)
	}
}

func TestNodeFromHeaderIgnored(t *testing.T) {
	// The node is fixed by server config and bound into signed cursors. A client
	// must not be able to switch nodes through a request header.
	s := newTestServer(t, &fixtureProvider{}, ScopeTasks)
	h := authHeaders()
	h["X-MCP-Node"] = "node-other"
	rec := serve(s, http.MethodGet, "/api/mcp/v1/tasks", h)
	if rec.Code != http.StatusOK {
		t.Fatalf("unexpected header effect on node: status=%d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "node-other") {
		t.Fatal("client-declared node leaked into response")
	}
}

// ---- Transport gate (non-loopback) ----

func TestNonLoopback403(t *testing.T) {
	s := newTestServer(t, &fixtureProvider{}, ScopeStatus)
	req := httptest.NewRequest(http.MethodGet, "/api/mcp/v1/health", nil)
	req.RemoteAddr = "10.0.0.5:1234"
	req.Header.Set("X-MCP-Token", testToken)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || codeOf(t, rec) != ErrForbidden {
		t.Fatalf("non-loopback: status=%d code=%s", rec.Code, codeOf(t, rec))
	}
}

func TestForwardedForIgnored(t *testing.T) {
	s := newTestServer(t, &fixtureProvider{}, ScopeStatus)
	req := httptest.NewRequest(http.MethodGet, "/api/mcp/v1/health", nil)
	req.RemoteAddr = "192.168.1.9:1234"
	req.Header.Set("X-MCP-Token", testToken)
	req.Header.Set("X-Forwarded-For", "127.0.0.1")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("spoofed X-Forwarded-For bypassed loopback check: %d", rec.Code)
	}
}

// ---- Method gate (CAP-01, AUTHZ-07) ----

func TestNonGET405(t *testing.T) {
	s := newTestServer(t, &fixtureProvider{}, ScopeStatus, ScopeTasks)
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodHead} {
		rec := serve(s, method, "/api/mcp/v1/tasks", authHeaders())
		if rec.Code != http.StatusMethodNotAllowed || codeOf(t, rec) != ErrMethodNotAllowed {
			t.Fatalf("%s: status=%d code=%s", method, rec.Code, codeOf(t, rec))
		}
	}
}

// ---- Unknown / legacy routes (CAP-03, AUTHZ old-write-routes) ----

func TestLegacyAndUnknownRoutes404(t *testing.T) {
	s := newTestServer(t, &fixtureProvider{}, ScopeStatus, ScopeTasks)
	paths := []string{
		"/forward",
		"/api/v1/tasks",
		"/api/v1/tasks/task-001/retry",
		"/tasks/task-001/cancel",
		"/api/audit",
		"/integrations/showroom/v1/recordings",
		"/api/mcp/v1/unknown",
		"/api/mcp/v1/tasks/task-001/submit",
		"/",
	}
	for _, p := range paths {
		rec := serve(s, http.MethodGet, p, authHeaders())
		if rec.Code != http.StatusNotFound {
			t.Fatalf("path %q: status=%d, want 404", p, rec.Code)
		}
	}
}

// ---- Path traversal / encoding bypass (AUTHZ-05, INPUT-06) ----

func TestPathTraversalAndEncodingRejected(t *testing.T) {
	s := newTestServer(t, &fixtureProvider{}, ScopeStatus, ScopeTasks)
	paths := []string{
		"/api/mcp/v1/tasks/..%2f..%2fhealth",
		"/api/mcp/v1/tasks/%2e%2e/overview",
		"/api/mcp/v1/tasks//task-001",
		"/api/mcp/v1/tasks/task-001/receipts/../../health",
		"/api/mcp/v1/tasks/..%5c..%5cforward",
	}
	for _, p := range paths {
		rec := serve(s, http.MethodGet, p, authHeaders())
		if rec.Code == http.StatusOK {
			t.Fatalf("traversal path %q unexpectedly succeeded", p)
		}
	}
}

// ---- Provider nil / upstream unavailable (503, no fake data) ----

func TestNilProvider503(t *testing.T) {
	s := newTestServer(t, nil, ScopeStatus, ScopeTasks)
	for _, p := range []string{
		"/api/mcp/v1/health",
		"/api/mcp/v1/overview",
		"/api/mcp/v1/tasks",
		"/api/mcp/v1/tasks/task-001",
		"/api/mcp/v1/tasks/task-001/receipts",
		"/api/mcp/v1/tasks/task-001/media",
	} {
		rec := serve(s, http.MethodGet, p, authHeaders())
		if rec.Code != http.StatusServiceUnavailable || codeOf(t, rec) != ErrProviderUnavailable {
			t.Fatalf("nil provider %q: status=%d code=%s", p, rec.Code, codeOf(t, rec))
		}
		assertNoSensitive(t, rec)
	}
}

// ---- Parameter limits (INPUT-01, INPUT-04, INPUT-05) ----

func TestLimitBounds(t *testing.T) {
	s := newTestServer(t, &fixtureProvider{}, ScopeTasks)
	for _, q := range []string{"limit=101", "limit=0", "limit=-1", "limit=abc"} {
		rec := serve(s, http.MethodGet, "/api/mcp/v1/tasks?"+q, authHeaders())
		if rec.Code != http.StatusBadRequest || codeOf(t, rec) != ErrInvalidArgument {
			t.Fatalf("%q: status=%d code=%s", q, rec.Code, codeOf(t, rec))
		}
	}
	rec := serve(s, http.MethodGet, "/api/mcp/v1/tasks?limit=100", authHeaders())
	if rec.Code != http.StatusOK {
		t.Fatalf("limit=100 should be allowed: %d", rec.Code)
	}
}

func TestUnknownQueryKeyRejected(t *testing.T) {
	s := newTestServer(t, &fixtureProvider{}, ScopeTasks)
	rec := serve(s, http.MethodGet, "/api/mcp/v1/tasks?host=127.0.0.1&method=DELETE", authHeaders())
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown query key: status=%d", rec.Code)
	}
}

func TestHugeCursorRejected(t *testing.T) {
	s := newTestServer(t, &fixtureProvider{}, ScopeTasks)
	rec := serve(s, http.MethodGet, "/api/mcp/v1/tasks?cursor="+strings.Repeat("a", 5000), authHeaders())
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("oversized cursor: status=%d", rec.Code)
	}
}

// ---- Signed cursor binding (INPUT-02) ----

// ---- Response redaction / no side effects (LEAK-01..04, AUTHZ-07) ----

func TestSuccessResponsesAreRedactedAndNoStore(t *testing.T) {
	s := newTestServer(t, &fixtureProvider{}, ScopeStatus, ScopeTasks)
	paths := []string{
		"/api/mcp/v1/health",
		"/api/mcp/v1/overview",
		"/api/mcp/v1/tasks",
		"/api/mcp/v1/tasks/task-001",
		"/api/mcp/v1/tasks/task-001/receipts",
		"/api/mcp/v1/tasks/task-001/media",
	}
	for _, p := range paths {
		rec := serve(s, http.MethodGet, p, authHeaders())
		if rec.Code != http.StatusOK {
			t.Fatalf("%q: status=%d %s", p, rec.Code, rec.Body.String())
		}
		assertNoSensitive(t, rec)
		if !strings.Contains(rec.Body.String(), APIVersion) {
			t.Errorf("%q response missing api_version", p)
		}
	}
}

func TestNotFoundDoesNotLeak(t *testing.T) {
	s := newTestServer(t, &fixtureProvider{getMiss: true}, ScopeTasks)
	rec := serve(s, http.MethodGet, "/api/mcp/v1/tasks/missing-id", authHeaders())
	if rec.Code != http.StatusNotFound || codeOf(t, rec) != ErrNotFound {
		t.Fatalf("missing task: status=%d code=%s", rec.Code, codeOf(t, rec))
	}
	assertNoSensitive(t, rec)
}

func TestUpstreamErrorIsFixedMessage(t *testing.T) {
	s := newTestServer(t, &fixtureProvider{healthErr: errFixtureUpstream}, ScopeStatus)
	rec := serve(s, http.MethodGet, "/api/mcp/v1/health", authHeaders())
	if rec.Code != http.StatusServiceUnavailable || codeOf(t, rec) != ErrUpstreamUnavailable {
		t.Fatalf("upstream error: status=%d code=%s", rec.Code, codeOf(t, rec))
	}
	if strings.Contains(rec.Body.String(), "synthetic upstream failure") {
		t.Fatal("raw upstream error leaked to client")
	}
	assertNoSensitive(t, rec)
}

// ---- Bounded response (INPUT-09) ----

func TestResponseSizeBounded(t *testing.T) {
	cfg := Config{
		Token:            testToken,
		AllowedScopes:    []string{ScopeTasks},
		Owner:            "owner-1",
		Node:             "node-1",
		Provider:         &fixtureProvider{},
		MaxPage:          100,
		MaxResponseBytes: 256,
	}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	rec := serve(s, http.MethodGet, "/api/mcp/v1/tasks?limit=100", authHeaders())
	if rec.Code != http.StatusServiceUnavailable || codeOf(t, rec) != ErrResponseTooLarge {
		t.Fatalf("oversized response: status=%d code=%s", rec.Code, codeOf(t, rec))
	}
}

// ---- Rate limit / concurrency (INPUT-08) ----

func TestRateLimitReturns429(t *testing.T) {
	cfg := Config{
		Token:         testToken,
		AllowedScopes: []string{ScopeTasks},
		Owner:         "owner-1",
		Node:          "node-1",
		Provider:      &fixtureProvider{},
		RatePerSecond: 0.0001,
		Burst:         1,
	}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if rec := serve(s, http.MethodGet, "/api/mcp/v1/tasks", authHeaders()); rec.Code != http.StatusOK {
		t.Fatalf("first request should pass: %d", rec.Code)
	}
	rec := serve(s, http.MethodGet, "/api/mcp/v1/tasks", authHeaders())
	if rec.Code != http.StatusTooManyRequests || codeOf(t, rec) != ErrRateLimited {
		t.Fatalf("limited request: status=%d code=%s", rec.Code, codeOf(t, rec))
	}
}

type blockingQueryProvider struct {
	fixtureProvider
	entered chan struct{}
	release chan struct{}
}

func (p *blockingQueryProvider) ListTasks(context.Context, TaskFilter, Page) (TaskPage, error) {
	close(p.entered)
	<-p.release
	return TaskPage{}, nil
}
func TestTimeoutRetainsConcurrencyGate(t *testing.T) {
	p := &blockingQueryProvider{entered: make(chan struct{}), release: make(chan struct{})}
	defer close(p.release)
	s, err := New(Config{Token: testToken, AllowedScopes: []string{ScopeTasks}, Provider: p, RequestTimeout: 100 * time.Millisecond, MaxConcurrent: 1})
	if err != nil {
		t.Fatal(err)
	}
	result := make(chan *httptest.ResponseRecorder, 1)
	go func() { result <- serve(s, http.MethodGet, "/api/mcp/v1/tasks", authHeaders()) }()
	select {
	case <-p.entered:
	case <-time.After(time.Second):
		t.Fatal("provider not entered")
	}
	second := serve(s, http.MethodGet, "/api/mcp/v1/tasks", authHeaders())
	if second.Code != 429 {
		t.Fatal(second.Code)
	}
	select {
	case rec := <-result:
		if rec.Code != 503 || codeOf(t, rec) != ErrTimeout {
			t.Fatalf("timeout: %d %s", rec.Code, rec.Body)
		}
		assertNoSensitive(t, rec)
		if !strings.Contains(rec.Header().Get("Content-Type"), "application/json") {
			t.Fatal(rec.Header())
		}
	case <-time.After(time.Second):
		t.Fatal("timeout not bounded")
	}
	third := serve(s, http.MethodGet, "/api/mcp/v1/tasks", authHeaders())
	if third.Code != 429 {
		t.Fatal("timed out provider released capacity prematurely", third.Code)
	}
}

func TestCookieScopeIsolation(t *testing.T) {
	for _, route := range []string{"cookies", "cookie-scopes"} {
		for scope, want := range map[string]int{ScopeMonitor: 403, ScopeSensitive: 503} {
			// The fixture has no domain provider. Only an authorized call may reach it.
			s := newTestServer(t, &fixtureProvider{}, scope)
			if got := serve(s, "GET", "/api/mcp/v1/monitor/"+route, authHeaders()).Code; got != want {
				t.Fatalf("%s %s %d", scope, route, got)
			}
		}
	}
}
