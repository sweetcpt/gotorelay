package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gotorelay/mcp/internal/config"
	"gotorelay/mcp/internal/gotobotclient"
	"gotorelay/mcp/internal/mcpapi"
)

func connectInMemory(t *testing.T, upstreamURL string) (*mcp.ClientSession, *mcp.InitializeResult) {
	t.Helper()
	cfg, err := config.NewForTest(upstreamURL, "synthetic-token")
	if err != nil {
		t.Fatal(err)
	}
	server := NewServer(gotobotclient.New(cfg))
	st, ct := mcp.NewInMemoryTransports()
	go func() { _ = server.Run(context.Background(), st) }()

	client := mcp.NewClient(&mcp.Implementation{Name: "mcp-v2-test-client", Version: "2.0.0"}, nil)
	session, err := client.Connect(context.Background(), ct, nil)
	if err != nil {
		t.Fatalf("initialize handshake failed: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session, session.InitializeResult()
}

func TestInitializeProtocolVersion(t *testing.T) {
	srv := httptest.NewServer(mockUpstream())
	defer srv.Close()
	_, init := connectInMemory(t, srv.URL)
	if init == nil || init.ProtocolVersion == "" {
		t.Fatal("no/empty initialize result")
	}
	t.Logf("InMemory negotiated protocolVersion=%s", init.ProtocolVersion)
}

func TestToolsListApprovedReadOnlyTools(t *testing.T) {
	srv := httptest.NewServer(mockUpstream())
	defer srv.Close()
	session, _ := connectInMemory(t, srv.URL)

	res, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("tools/list failed: %v", err)
	}
	if len(res.Tools) != 7 {
		t.Fatalf("expected 7 consolidated read-only tools (6 business + vps_monitor), got %d", len(res.Tools))
	}
	want := map[string]bool{
		"relay_overview":  false,
		"relay_tasks":     false,
		"relay_monitor":   false,
		"relay_recording": false,
		"relay_config":    false,
		"relay_logs":      false,
		"vps_monitor":     false,
	}
	for _, tool := range res.Tools {
		if _, ok := want[tool.Name]; !ok {
			t.Fatalf("unexpected/extra tool registered: %s", tool.Name)
		}
		want[tool.Name] = true
		if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
			t.Errorf("tool %s missing readOnlyHint=true", tool.Name)
		}
		if tool.Annotations.DestructiveHint == nil || *tool.Annotations.DestructiveHint {
			t.Errorf("tool %s has wrong destructiveHint", tool.Name)
		}
		if tool.Annotations.OpenWorldHint == nil || *tool.Annotations.OpenWorldHint {
			t.Errorf("tool %s has wrong openWorldHint", tool.Name)
		}
		if !tool.Annotations.IdempotentHint {
			t.Errorf("tool %s missing idempotentHint", tool.Name)
		}
		if tool.InputSchema == nil || tool.OutputSchema == nil {
			t.Errorf("tool %s missing input/output schema", tool.Name)
		}
		blob, _ := json.Marshal(tool)
		for _, forbidden := range []string{"http_request", "shell", "exec", "read_file", "write_file"} {
			if strings.Contains(strings.ToLower(string(blob)), `"name":"`+forbidden+`"`) {
				t.Errorf("forbidden tool leaked: %s", forbidden)
			}
		}
	}
	for name, seen := range want {
		if !seen {
			t.Errorf("required tool missing: %s", name)
		}
	}
}

func TestAllConsolidatedTaskAndOverviewViews(t *testing.T) {
	srv := httptest.NewServer(mockUpstream())
	defer srv.Close()
	session, _ := connectInMemory(t, srv.URL)

	calls := []struct {
		name string
		view string
		args map[string]any
	}{
		{"relay_overview", "health", map[string]any{"view": "health"}},
		{"relay_overview", "tasks", map[string]any{"view": "tasks"}},
		{"relay_tasks", "list", map[string]any{"limit": 20}},
		{"relay_tasks", "detail", map[string]any{"view": "detail", "task_id": "task-001"}},
		{"relay_tasks", "receipts", map[string]any{"view": "receipts", "task_id": "task-001"}},
		{"relay_tasks", "media", map[string]any{"view": "media", "task_id": "task-001"}},
	}
	for _, c := range calls {
		t.Run(c.name+"/"+c.view, func(t *testing.T) {
			res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: c.name, Arguments: c.args})
			if err != nil {
				t.Fatalf("tools/call %s: %v", c.name, err)
			}
			assertStructuredOK(t, res, c.view)
			blob, _ := json.Marshal(res.StructuredContent)
			if strings.Contains(strings.ToLower(string(blob)), "leak") || strings.Contains(string(blob), "/private") {
				t.Fatalf("sensitive data in %s structuredContent: %s", c.name, blob)
			}
		})
	}
}

func TestUnsupportedViewReturnsInvalidArgumentWithoutCallingUpstream(t *testing.T) {
	var upstreamHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	session, _ := connectInMemory(t, srv.URL)

	for _, toolName := range []string{"relay_overview", "relay_tasks", "relay_monitor", "relay_recording", "relay_config", "relay_logs"} {
		res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
			Name: toolName, Arguments: map[string]any{"view": "nonexistent_view"},
		})
		if err != nil {
			t.Fatalf("%s returned protocol err: %v", toolName, err)
		}
		if !res.IsError {
			t.Fatalf("%s expected isError=true for unknown view", toolName)
		}
		blob, _ := json.Marshal(res.StructuredContent)
		var out ViewOutput
		_ = json.Unmarshal(blob, &out)
		if out.OK || out.Error == nil || out.Error.Code != "INVALID_ARGUMENT" || !strings.Contains(out.Error.Message, "allowed:") {
			t.Fatalf("%s expected INVALID_ARGUMENT with allowed list, got %s", toolName, blob)
		}
	}
	if upstreamHits.Load() != 0 {
		t.Fatalf("expected 0 upstream calls on invalid views, got %d", upstreamHits.Load())
	}
}

func TestMCPArgumentErrorsExplainAcceptedFiltersWithoutCallingUpstream(t *testing.T) {
	var upstreamHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	session, _ := connectInMemory(t, srv.URL)

	cases := []struct {
		tool string
		args map[string]any
		want string
	}{
		{"relay_logs", map[string]any{"view": "events", "severity": "error"}, "allowed: failed, warning, success"},
		{"relay_logs", map[string]any{"view": "logs", "module": "made_up"}, "module is unsupported; allowed:"},
		{"relay_logs", map[string]any{"view": "logs", "platform": "made_up"}, "platform is unsupported; allowed:"},
		{"relay_logs", map[string]any{"view": "made_up"}, "unsupported view; allowed: logs, sources, errors, events, audit, diagnose_operation"},
		{"relay_logs", map[string]any{"view": "diagnose_operation"}, "operation_id is required"},
		{"relay_tasks", map[string]any{"view": "receipts"}, "task_id is required"},
		{"relay_monitor", map[string]any{"view": "diagnose"}, "source_alias is required"},
		{"relay_config", map[string]any{"view": "route_preview"}, "source_alias is required"},
	}
	for _, tc := range cases {
		res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: tc.tool, Arguments: tc.args})
		if err != nil {
			t.Fatalf("%s call returned protocol error: %v", tc.tool, err)
		}
		blob, _ := json.Marshal(res.StructuredContent)
		var out ViewOutput
		if err := json.Unmarshal(blob, &out); err != nil {
			t.Fatal(err)
		}
		if !res.IsError || out.Error == nil || out.Error.Code != "INVALID_ARGUMENT" || !strings.Contains(out.Error.Message, tc.want) {
			t.Fatalf("%s args=%v got %s", tc.tool, tc.args, blob)
		}
	}
	if got := upstreamHits.Load(); got != 0 {
		t.Fatalf("invalid MCP arguments reached upstream %d times", got)
	}
}

func TestErrorContractIsUnified(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"api_version":"mcp-v1","error":{"code":"NOT_FOUND","message":"SECRET /private/path","retriable":false}}`))
	}))
	defer srv.Close()
	session, _ := connectInMemory(t, srv.URL)

	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "relay_tasks", Arguments: map[string]any{"view": "detail", "task_id": "missing-id"},
	})
	if err != nil {
		t.Fatalf("tools/call returned protocol error: %v", err)
	}
	if !res.IsError {
		t.Fatal("expected isError=true on tool error")
	}
	blob, _ := json.Marshal(res.StructuredContent)
	var out ViewOutput
	if err := json.Unmarshal(blob, &out); err != nil {
		t.Fatalf("structuredContent is not ViewOutput: %s", blob)
	}
	if out.OK || out.Error == nil || out.Error.Code != "NOT_FOUND" {
		t.Fatalf("expected structured NOT_FOUND error, got %+v", out)
	}
	if strings.Contains(strings.ToLower(string(blob)), "secret") || strings.Contains(string(blob), "/private") {
		t.Fatalf("error leaked upstream body: %s", blob)
	}
}

func TestRateLimitedAndDisabledSemantics(t *testing.T) {
	for _, tc := range []struct {
		status int
		code   string
	}{
		{429, "RATE_LIMITED"},
		{503, "UPSTREAM_DISABLED"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(`{"api_version":"mcp-v1","error":{"code":"` + tc.code + `","message":"x","retriable":true}}`))
			}))
			defer srv.Close()
			session, _ := connectInMemory(t, srv.URL)
			res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
				Name: "relay_tasks", Arguments: map[string]any{"view": "detail", "task_id": "task-001"},
			})
			if err != nil {
				t.Fatal(err)
			}
			blob, _ := json.Marshal(res.StructuredContent)
			var out ViewOutput
			_ = json.Unmarshal(blob, &out)
			if !res.IsError || out.Error == nil || out.Error.Code != tc.code || !out.Error.Retriable {
				t.Fatalf("expected isError + retriable %s, got isError=%v out=%+v", tc.code, res.IsError, out)
			}
		})
	}
}

func TestUnknownToolAndBadInputRejected(t *testing.T) {
	srv := httptest.NewServer(mockUpstream())
	defer srv.Close()
	session, _ := connectInMemory(t, srv.URL)

	if _, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "http_request", Arguments: map[string]any{"url": "http://evil"},
	}); err == nil {
		t.Fatal("unknown tool should be rejected")
	}

	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "relay_tasks", Arguments: map[string]any{"view": "detail", "task_id": "../etc/passwd"},
	})
	if err != nil {
		t.Fatalf("unexpected protocol error: %v", err)
	}
	blob, _ := json.Marshal(res.StructuredContent)
	var out ViewOutput
	_ = json.Unmarshal(blob, &out)
	if !res.IsError || out.Error == nil || out.Error.Code != "INVALID_ARGUMENT" {
		t.Fatalf("expected INVALID_ARGUMENT, got isError=%v %s", res.IsError, blob)
	}

	res, err = session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "relay_tasks", Arguments: map[string]any{"view": "list", "limit": 999},
	})
	if err != nil {
		t.Fatal(err)
	}
	blob, _ = json.Marshal(res.StructuredContent)
	_ = json.Unmarshal(blob, &out)
	if out.Error == nil || out.Error.Code != "INVALID_ARGUMENT" {
		t.Fatalf("expected INVALID_ARGUMENT for limit=999, got %s", blob)
	}
}

func assertStructuredOK(t *testing.T, res *mcp.CallToolResult, wantView string) {
	t.Helper()
	if res == nil || res.IsError {
		t.Fatalf("tool result is error: %+v", res)
	}
	if res.StructuredContent == nil {
		t.Fatal("missing structuredContent")
	}
	blob, _ := json.Marshal(res.StructuredContent)
	var out ViewOutput
	if err := json.Unmarshal(blob, &out); err != nil {
		t.Fatalf("structuredContent not parseable: %s", blob)
	}
	if !out.OK || out.Data == nil {
		t.Fatalf("expected ok=true with non-nil data, got %s", blob)
	}
	if wantView != "" && out.View != wantView {
		t.Fatalf("expected view=%q, got %q (%s)", wantView, out.View, blob)
	}
}

func TestKeywordAfterAuthRecovery(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("q") != "示例成员10" {
			t.Error("keyword lost")
		}
		w.Header().Set("Content-Type", "application/json")
		switch attempts.Add(1) {
		case 1:
			w.WriteHeader(401)
		case 2:
			_, _ = w.Write([]byte(`{"api_version":"mcp-v1","data":{"items":[],"limit":20},"observed_at":"2026-12-01T00:00:00Z","freshness":"current"}`))
		default:
			w.WriteHeader(500)
			_, _ = w.Write([]byte("private"))
		}
	}))
	defer srv.Close()
	session, _ := connectInMemory(t, srv.URL)
	for _, bad := range []bool{true, false, true} {
		res, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "relay_tasks", Arguments: map[string]any{"view": "list", "q": "示例成员10"}})
		if err != nil || res.IsError != bad {
			t.Fatalf("protocol %v expected error=%v result=%v", err, bad, res)
		}
		if !bad {
			assertStructuredOK(t, res, "list")
		} else if e, ok := res.StructuredContent.(map[string]any)["error"].(map[string]any); !ok || e["code"] == "" {
			t.Fatal("missing structured error")
		}
	}
}

func TestListKeywordSDKOutputFailure(t *testing.T) {
	for _, guard := range []bool{false, true} {
		server := mcp.NewServer(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
		if guard {
			server.AddReceivingMiddleware(taskListErrors)
		}
		mcp.AddTool(server, &mcp.Tool{Name: "relay_tasks", OutputSchema: map[string]any{"type": "object", "required": []string{"missing"}}}, func(context.Context, *mcp.CallToolRequest, RelayTasksInput) (*mcp.CallToolResult, ViewOutput, error) {
			return nil, ViewOutput{}, nil
		})
		st, ct := mcp.NewInMemoryTransports()
		go func() { _ = server.Run(t.Context(), st) }()
		client := mcp.NewClient(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
		session, err := client.Connect(t.Context(), ct, nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "relay_tasks", Arguments: map[string]any{"q": "示例成员10"}})
		session.Close()
		if !guard {
			if err == nil {
				t.Fatal("invalid output accepted")
			}
			continue
		}
		if err != nil || !res.IsError || res.StructuredContent.(map[string]any)["error"].(map[string]any)["code"] != "CONTRACT_MISMATCH" {
			t.Fatalf("guard %v %+v", err, res)
		}
	}
}

func TestListTaskInternalErrorAfterAuth(t *testing.T) {
	server := mcp.NewServer(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
	server.AddReceivingMiddleware(taskListErrors)
	var calls atomic.Int32
	mcp.AddTool(server, &mcp.Tool{Name: "relay_tasks"}, func(_ context.Context, _ *mcp.CallToolRequest, in RelayTasksInput) (*mcp.CallToolResult, ViewOutput, error) {
		if in.Search != "示例成员10" {
			t.Error("keyword lost")
		}
		if calls.Add(1) == 1 {
			return viewErrResult("list", mcpapi.ErrUnauthenticated)
		}
		return nil, ViewOutput{}, &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "fixture-private"}
	})
	st, ct := mcp.NewInMemoryTransports()
	go func() { _ = server.Run(t.Context(), st) }()
	client := mcp.NewClient(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
	session, err := client.Connect(t.Context(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	for _, code := range []string{mcpapi.ErrUnauthenticated.Code, "TASK_QUERY_FAILED"} {
		res, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "relay_tasks", Arguments: map[string]any{"q": "示例成员10"}})
		if err != nil || !res.IsError || res.StructuredContent.(map[string]any)["error"].(map[string]any)["code"] != code {
			t.Fatalf("expected %s, err %v", code, err)
		}
		b, _ := json.Marshal(res)
		if strings.Contains(string(b), "fixture-private") {
			t.Fatal("raw upstream leaked")
		}
	}
}
