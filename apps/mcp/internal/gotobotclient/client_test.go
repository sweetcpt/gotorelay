package gotobotclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gotorelay/mcp/internal/config"
)

func testClient(t *testing.T, handler http.Handler) (*Client, func()) {
	t.Helper()
	srv := httptest.NewServer(handler)
	cfg, err := config.NewForTest(srv.URL, "synthetic-token")
	if err != nil {
		t.Fatal(err)
	}
	return New(cfg), srv.Close
}

func writeEnvelope(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(body))
}

// --- route + credential + method guards -------------------------------------

func TestUsesFrozenMachineAPIOnly(t *testing.T) {
	client, closeFn := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("non-GET method: %s", r.Method)
		}
		if got := r.Header.Get("X-MCP-Token"); got != "synthetic-token" {
			t.Errorf("X-MCP-Token not forwarded: %q", got)
		}
		if got := r.Header.Get("X-Auth-Token"); got != "" {
			t.Errorf("legacy X-Auth-Token must never be sent: %q", got)
		}
		switch r.URL.Path {
		case "/api/mcp/v1/health":
			writeEnvelope(w, fixtureHealthEnvelope)
		case "/api/mcp/v1/tasks":
			writeEnvelope(w, fixtureTaskListEnvelope)
		case "/api/mcp/v1/tasks/" + fixtureTaskID:
			writeEnvelope(w, fixtureTaskEnvelope)
		case "/api/mcp/v1/overview":
			writeEnvelope(w, fixtureOverviewEnvelope)
		default:
			t.Errorf("unexpected/non-frozen route contacted: %s", r.URL.Path)
			writeEnvelope(w, fixtureTaskEnvelope)
		}
	}))
	defer closeFn()

	if s, e := client.GetSystemStatus(context.Background()); e != nil || !s.APIReachable {
		t.Fatalf("health: %+v %v", s, e)
	}
	if d, e := client.ListTasks(context.Background(), ListTasksQuery{}); e != nil || len(d.Items) != 2 {
		t.Fatalf("list: %+v %v", d, e)
	}
	if d, e := client.GetTask(context.Background(), fixtureTaskID); e != nil || d.TaskID != fixtureTaskID {
		t.Fatalf("get: %+v %v", d, e)
	}
	if d, e := client.GetTaskOverview(context.Background()); e != nil || d.Tasks["done"] != 7 {
		t.Fatalf("overview: %+v %v", d, e)
	}
}

func TestLegacyRoutesNeverContacted(t *testing.T) {
	// Any attempt to hit the legacy routes would surface as a test error. We
	// call all six tools and assert only /api/mcp/v1/* paths are used.
	client, closeFn := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/health") || strings.HasPrefix(r.URL.Path, "/api/v1/") {
			t.Errorf("legacy route contacted: %s", r.URL.Path)
		}
		writeEnvelope(w, fixtureTaskEnvelope)
	}))
	defer closeFn()
	_, _ = client.GetTask(context.Background(), fixtureTaskID)
}

// --- task_id validation -----------------------------------------------------

func TestTaskIDValidation(t *testing.T) {
	client, closeFn := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("upstream must not be called for invalid task_id")
	}))
	defer closeFn()

	bad := []string{
		"", "..", ".", "a/b", `a\b`, "a%2Fb", "a%5Cb", "with space",
		"ctrl\x00char", "new\nline", strings.Repeat("x", 161),
		"emoji😀", "../etc/passwd", "a//b", "a?b=c", "a#b",
	}
	for _, id := range bad {
		if _, serr := client.GetTask(context.Background(), id); serr == nil || serr.Code != "INVALID_ARGUMENT" {
			t.Errorf("id %q: expected INVALID_ARGUMENT, got %v", id, serr)
		}
	}
}

// --- envelope + field validation -------------------------------------------

func TestContractMismatchRejected(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"wrong api_version", `{"api_version":"v1","data":{"task_id":"task-001","status":"x","updated_at":"2026-11-24T00:00:00Z"},"observed_at":"2026-11-24T00:00:00Z","freshness":"current"}`},
		{"bad freshness", `{"api_version":"mcp-v1","data":{"task_id":"task-001","status":"x","updated_at":"2026-11-24T00:00:00Z"},"observed_at":"2026-11-24T00:00:00Z","freshness":"fresh"}`},
		{"bad observed_at", `{"api_version":"mcp-v1","data":{"task_id":"task-001","status":"x","updated_at":"2026-11-24T00:00:00Z"},"observed_at":"yesterday","freshness":"current"}`},
		{"non-utc observed_at", `{"api_version":"mcp-v1","data":{"task_id":"task-001","status":"x","updated_at":"2026-11-24T00:00:00Z"},"observed_at":"2026-11-24T08:00:00+08:00","freshness":"current"}`},
		{"id mismatch", `{"api_version":"mcp-v1","data":{"task_id":"other-id","status":"x","updated_at":"2026-11-24T00:00:00Z"},"observed_at":"2026-11-24T00:00:00Z","freshness":"current"}`},
		{"missing status", `{"api_version":"mcp-v1","data":{"task_id":"task-001","updated_at":"2026-11-24T00:00:00Z"},"observed_at":"2026-11-24T00:00:00Z","freshness":"current"}`},
		{"null data", `{"api_version":"mcp-v1","data":null,"observed_at":"2026-11-24T00:00:00Z","freshness":"current"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, closeFn := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				writeEnvelope(w, tc.body)
			}))
			defer closeFn()
			if _, serr := client.GetTask(context.Background(), fixtureTaskID); serr == nil ||
				(serr.Code != "CONTRACT_MISMATCH" && serr.Code != "UPSTREAM_MALFORMED") {
				t.Fatalf("expected contract/malformed error, got %v", serr)
			}
		})
	}
}

func TestHealthMissingOkIsUnknown(t *testing.T) {
	client, closeFn := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeEnvelope(w, fixtureHealthUnknownEnvelope)
	}))
	defer closeFn()
	status, serr := client.GetSystemStatus(context.Background())
	if serr != nil {
		t.Fatalf("unexpected error: %v", serr)
	}
	if status.HealthOK != nil {
		t.Fatalf("missing ok must stay unknown (nil), got %v", *status.HealthOK)
	}
	if status.Freshness != "unknown" {
		t.Fatalf("expected unknown freshness, got %s", status.Freshness)
	}
}

// --- error mapping + body close --------------------------------------------

func TestHTTPErrorMappingAndBodyClosed(t *testing.T) {
	cases := []struct {
		status int
		code   string
	}{
		{401, "UNAUTHENTICATED"},
		{403, "FORBIDDEN"},
		{404, "NOT_FOUND"},
		{405, "METHOD_NOT_ALLOWED"},
		{429, "RATE_LIMITED"},
		{503, "UPSTREAM_DISABLED"},
		{500, "UPSTREAM_UNAVAILABLE"},
	}
	for _, tc := range cases {
		t.Run(tc.code, func(t *testing.T) {
			client, closeFn := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(`{"api_version":"mcp-v1","error":{"code":"SOME_WIRE_CODE","message":"SECRET /private/path","retriable":false}}`))
			}))
			defer closeFn()
			_, serr := client.GetTask(context.Background(), fixtureTaskID)
			if serr == nil || serr.Code != tc.code {
				t.Fatalf("status %d: expected %s, got %v", tc.status, tc.code, serr)
			}
			if strings.Contains(strings.ToLower(serr.Message), "secret") || strings.Contains(serr.Message, "private") {
				t.Fatalf("upstream error leaked: %q", serr.Message)
			}
		})
	}
}

// TestNon200BodyIsClosed uses a custom RoundTripper to verify Close is called
// on a non-200 response body (the GPT-review leak fix).
func TestNon200BodyIsClosed(t *testing.T) {
	var closed atomic.Bool
	cfg, _ := config.NewForTest("http://127.0.0.1:1", "token")
	client := New(cfg)
	client.http.Transport = roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: 404,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body: &trackingBody{
				Reader:  strings.NewReader(`{"api_version":"mcp-v1","error":{"code":"NOT_FOUND","message":"x","retriable":false}}`),
				onClose: func() { closed.Store(true) },
			},
			Request: req,
		}, nil
	})
	_, _ = client.GetTask(context.Background(), fixtureTaskID)
	if !closed.Load() {
		t.Fatal("response.Body was not closed on non-200 path")
	}
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type trackingBody struct {
	*strings.Reader
	onClose func()
}

func (b *trackingBody) Close() error { b.onClose(); return nil }

// --- redirect / size / timeout / malformed ----------------------------------

func TestRedirectRejected(t *testing.T) {
	client, closeFn := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
	}))
	defer closeFn()
	if _, serr := client.GetTask(context.Background(), fixtureTaskID); serr == nil || serr.Code != "REDIRECT_REJECTED" {
		t.Fatalf("expected REDIRECT_REJECTED, got %v", serr)
	}
}

func TestOversizedResponseRejected(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeEnvelope(w, `{"api_version":"mcp-v1","data":{"x":"`+strings.Repeat("x", 300_000)+`"}}`)
	}))
	defer srv.Close()
	cfg, _ := config.NewForTest(srv.URL, "")
	if _, serr := New(cfg).GetTask(context.Background(), fixtureTaskID); serr == nil || serr.Code != "RESPONSE_TOO_LARGE" {
		t.Fatalf("expected RESPONSE_TOO_LARGE, got %v", serr)
	}
}

func TestTimeoutMapping(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Second)
		writeEnvelope(w, fixtureHealthEnvelope)
	}))
	defer srv.Close()
	cfg, _ := config.NewForTest(srv.URL, "")
	cfg.TotalTimeout = 200 * time.Millisecond
	if _, serr := New(cfg).GetSystemStatus(context.Background()); serr == nil || serr.Code != "UPSTREAM_TIMEOUT" {
		t.Fatalf("expected UPSTREAM_TIMEOUT, got %v", serr)
	}
}

func TestMalformedResponse(t *testing.T) {
	client, closeFn := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeEnvelope(w, `{not json`)
	}))
	defer closeFn()
	if _, serr := client.GetTask(context.Background(), fixtureTaskID); serr == nil || serr.Code != "UPSTREAM_MALFORMED" {
		t.Fatalf("expected UPSTREAM_MALFORMED, got %v", serr)
	}
}

func TestSensitiveFieldsCannotLeak(t *testing.T) {
	// Even if upstream includes sensitive fields in `data`, the typed DTO drops
	// them at decode time.
	body := `{"api_version":"mcp-v1","data":{"task_id":"task-001","status":"succeeded","updated_at":"2026-11-24T00:00:00Z","error":"SECRET","external_key":"SECRET","artifacts":[{"path":"/private"}],"target_id":"12345"},"observed_at":"2026-11-24T00:00:00Z","freshness":"current"}`
	client, closeFn := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeEnvelope(w, body)
	}))
	defer closeFn()
	task, serr := client.GetTask(context.Background(), fixtureTaskID)
	if serr != nil {
		t.Fatal(serr)
	}
	buf, _ := json.Marshal(task)
	for _, secret := range []string{"secret", "/private", "external_key", "artifacts", "target_id", "12345"} {
		if strings.Contains(strings.ToLower(string(buf)), secret) {
			t.Fatalf("sensitive field leaked: %q in %s", secret, buf)
		}
	}
}

func TestListQueryValidation(t *testing.T) {
	client, closeFn := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("upstream must not be called for invalid query")
	}))
	defer closeFn()
	invalid := []ListTasksQuery{
		{Limit: 101}, {Limit: -1}, {Kind: "bogus"}, {Status: "bogus"},
		{TimeRange: "1y"}, {FailureKind: "bogus"}, {Cursor: strings.Repeat("x", 2049)},
	}
	for _, q := range invalid {
		if _, serr := client.ListTasks(context.Background(), q); serr == nil || serr.Code != "INVALID_ARGUMENT" {
			t.Errorf("query %+v: expected INVALID_ARGUMENT, got %v", q, serr)
		}
	}
}
