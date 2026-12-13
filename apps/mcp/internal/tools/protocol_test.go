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

// connectInMemory wires a real SDK client to our server over an in-memory
// transport. Connect performs a real MCP initialize handshake.
func connectInMemory(t *testing.T, upstreamURL string) (*mcp.ClientSession, *mcp.InitializeResult) {
	t.Helper()
	cfg, err := config.NewForTest(upstreamURL, "synthetic-token")
	if err != nil {
		t.Fatal(err)
	}
	server := NewServer(gotobotclient.New(cfg))
	st, ct := mcp.NewInMemoryTransports()
	go func() { _ = server.Run(context.Background(), st) }()

	client := mcp.NewClient(&mcp.Implementation{Name: "mcp001-test-client", Version: "1.0.0"}, nil)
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
	if len(res.Tools) != 42 {
		t.Fatalf("expected approved tool set, got %d", len(res.Tools))
	}
	want := map[string]bool{
		"get_system_status": false, "list_tasks": false, "get_task": false,
		"get_delivery_receipts": false, "get_media_info": false, "get_task_overview": false,
		"get_system_overview":            false,
		"get_resource_summary":           false,
		"get_recent_events":              false,
		"get_audit_summary":              false,
		"list_people":                    false,
		"get_person":                     false,
		"list_sources":                   false,
		"list_monitored_accounts":        false,
		"get_monitor_config":             false,
		"get_collector_status":           false,
		"get_collector_runtime":          false,
		"list_collector_archive":         false,
		"list_replay_jobs":               false,
		"list_replay_cache":              false,
		"get_cookie_health":              false,
		"list_cookie_scopes":             false,
		"get_showroom_overview":          false,
		"list_showroom_rooms":            false,
		"list_recorder_rooms":            false,
		"list_showroom_history":          false,
		"get_showroom_delivery_status":   false,
		"get_streamlink_status":          false,
		"get_streamlink_overview":        false,
		"get_showroom_integration":       false,
		"list_upload_accounts":           false,
		"list_delivery_targets":          false,
		"get_delivery_failures":          false,
		"list_delivery_rules":            false,
		"list_delivery_routes":           false,
		"preview_route":                  false,
		"list_notification_rules":        false,
		"list_integrations":              false,
		"get_qqlink_status":              false,
		"list_recording_upload_accounts": false,
		"get_recording_upload_config":    false,
		"get_upload_priority":            false,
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
		// Snapshot: no generic HTTP/shell/file capability leaked in.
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

func TestAllSixToolsStructuredContent(t *testing.T) {
	srv := httptest.NewServer(mockUpstream())
	defer srv.Close()
	session, _ := connectInMemory(t, srv.URL)

	calls := []struct {
		name  string
		args  map[string]any
		field string
	}{
		{"get_system_status", map[string]any{}, "status"},
		{"list_tasks", map[string]any{"limit": 20}, "tasks"},
		{"get_task", map[string]any{"task_id": "task-001"}, "task"},
		{"get_delivery_receipts", map[string]any{"task_id": "task-001"}, "receipts"},
		{"get_media_info", map[string]any{"task_id": "task-001"}, "media"},
		{"get_task_overview", map[string]any{}, "overview"},
	}
	for _, c := range calls {
		t.Run(c.name, func(t *testing.T) {
			res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: c.name, Arguments: c.args})
			if err != nil {
				t.Fatalf("tools/call %s: %v", c.name, err)
			}
			assertStructuredOK(t, res, c.field)
			blob, _ := json.Marshal(res.StructuredContent)
			if strings.Contains(strings.ToLower(string(blob)), "leak") || strings.Contains(string(blob), "/private") {
				t.Fatalf("sensitive data in %s structuredContent: %s", c.name, blob)
			}
		})
	}
}

// TestErrorContractIsUnified verifies BOTH protocol-level isError AND the typed
// structured error {ok:false,error:{code,message,retriable}}.
func TestErrorContractIsUnified(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"api_version":"mcp-v1","error":{"code":"NOT_FOUND","message":"SECRET /private/path","retriable":false}}`))
	}))
	defer srv.Close()
	session, _ := connectInMemory(t, srv.URL)

	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "get_task", Arguments: map[string]any{"task_id": "missing-id"},
	})
	if err != nil {
		t.Fatalf("tools/call returned protocol error: %v", err)
	}
	if !res.IsError {
		t.Fatal("expected isError=true on tool error")
	}
	blob, _ := json.Marshal(res.StructuredContent)
	var out ToolOutput
	if err := json.Unmarshal(blob, &out); err != nil {
		t.Fatalf("structuredContent is not ToolOutput: %s", blob)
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
				Name: "get_task", Arguments: map[string]any{"task_id": "task-001"},
			})
			if err != nil {
				t.Fatal(err)
			}
			blob, _ := json.Marshal(res.StructuredContent)
			var out ToolOutput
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

	// Unknown tool: SDK rejects at protocol level.
	if _, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "http_request", Arguments: map[string]any{"url": "http://evil"},
	}); err == nil {
		t.Fatal("unknown tool should be rejected")
	}

	// Malicious task_id: rejected locally with isError + INVALID_ARGUMENT.
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "get_task", Arguments: map[string]any{"task_id": "../etc/passwd"},
	})
	if err != nil {
		t.Fatalf("unexpected protocol error: %v", err)
	}
	blob, _ := json.Marshal(res.StructuredContent)
	var out ToolOutput
	_ = json.Unmarshal(blob, &out)
	if !res.IsError || out.Error == nil || out.Error.Code != "INVALID_ARGUMENT" {
		t.Fatalf("expected INVALID_ARGUMENT, got isError=%v %s", res.IsError, blob)
	}

	// Invalid list filter: upstream must not be contacted (guarded by mock 404).
	res, err = session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "list_tasks", Arguments: map[string]any{"limit": 999},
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

func assertStructuredOK(t *testing.T, res *mcp.CallToolResult, field string) {
	t.Helper()
	if res == nil || res.IsError {
		t.Fatalf("tool result is error: %+v", res)
	}
	if res.StructuredContent == nil {
		t.Fatal("missing structuredContent")
	}
	blob, _ := json.Marshal(res.StructuredContent)
	var out ToolOutput
	if err := json.Unmarshal(blob, &out); err != nil {
		t.Fatalf("structuredContent not parseable: %s", blob)
	}
	if !out.OK {
		t.Fatalf("expected ok=true, got %s", blob)
	}
	present := map[string]bool{
		"status": out.Status != nil, "task": out.Task != nil, "tasks": out.Tasks != nil,
		"receipts": out.Receipts != nil, "media": out.Media != nil, "overview": out.Overview != nil,
	}
	if !present[field] {
		t.Fatalf("missing %s result: %s", field, blob)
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
		res, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "list_tasks", Arguments: map[string]any{"q": "示例成员10"}})
		if err != nil || res.IsError != bad {
			t.Fatalf("protocol %v expected error=%v result=%v", err, bad, res)
		}
		if !bad {
			assertStructuredOK(t, res, "tasks")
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
		mcp.AddTool(server, &mcp.Tool{Name: "list_tasks", OutputSchema: map[string]any{"type": "object", "required": []string{"missing"}}}, func(context.Context, *mcp.CallToolRequest, ListTasksInput) (*mcp.CallToolResult, ToolOutput, error) {
			return nil, ToolOutput{}, nil
		})
		st, ct := mcp.NewInMemoryTransports()
		go func() { _ = server.Run(t.Context(), st) }()
		client := mcp.NewClient(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
		session, err := client.Connect(t.Context(), ct, nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "list_tasks", Arguments: map[string]any{"q": "示例成员10"}})
		session.Close()
		if !guard {
			if err == nil {
				t.Fatal("invalid output accepted")
			}
			t.Logf("unguarded SDK failure: %v", err)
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
	mcp.AddTool(server, &mcp.Tool{Name: "list_tasks"}, func(_ context.Context, _ *mcp.CallToolRequest, in ListTasksInput) (*mcp.CallToolResult, ToolOutput, error) {
		if in.Search != "示例成员10" {
			t.Error("keyword lost")
		}
		if calls.Add(1) == 1 {
			return errResult(mcpapi.ErrUnauthenticated, failOut(mcpapi.ErrUnauthenticated))
		}
		return nil, ToolOutput{}, &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "fixture-private"}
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
		res, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "list_tasks", Arguments: map[string]any{"q": "示例成员10"}})
		if err != nil || !res.IsError || res.StructuredContent.(map[string]any)["error"].(map[string]any)["code"] != code {
			t.Fatalf("expected %s, err %v", code, err)
		}
		b, _ := json.Marshal(res)
		if strings.Contains(string(b), "fixture-private") {
			t.Fatal("raw upstream leaked")
		}
	}
}
