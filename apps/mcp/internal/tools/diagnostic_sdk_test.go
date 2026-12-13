package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"gotorelay/mcp/internal/config"
	"gotorelay/mcp/internal/gotobotclient"
)

func TestDiagnosticToolsRealSDKFixture(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-MCP-Token") != "fixture-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		data := "null"
		switch r.URL.Path {
		case "/api/mcp/v1/diagnostics/sources":
			data = `[{"name":"ops_events","kind":"structured_event_store","available":true,"freshness":"runtime"}]`
		case "/api/mcp/v1/diagnostics/logs":
			if r.URL.Query().Get("source") != "ops_events" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"api_version":"mcp-v1","error":{"code":"INVALID_ARGUMENT","message":"secret raw message","retriable":false}}`))
				return
			}
			data = `{"items":[{"at":"2026-11-24T00:00:00Z","event_id":"diag_evt_a","correlation_id":"corr_a","source":"ops_events","module":"delivery","stage":"upload","level":"error","status":"failed","error_code":"timeout","summary":"upload timeout","retryable":true}],"limit":20,"total":1}`
		case "/api/mcp/v1/release/components":
			data = `[{"component":"gotobot","state":"available","version":"unknown","commit":"abc123","release_id":"unknown","artifact_sha256":"unknown","source":"go_build_info","observed_at":"2026-11-24T00:00:00Z"}]`
		case "/api/mcp/v1/release/status":
			data = `{"state":"partial","runtime_commit":"abc123","release_id":"unknown","artifact_sha256":"unknown","manifest_state":"unavailable","components":[],"missing":["release_id","artifact_sha256"],"observed_at":"2026-11-24T00:00:00Z"}`
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"api_version":"mcp-v1","data":` + data + `,"observed_at":"2026-11-24T00:00:00Z","freshness":"current"}`))
	}))
	defer upstream.Close()
	cfg, err := config.NewForTest(upstream.URL, "fixture-token")
	if err != nil {
		t.Fatal(err)
	}
	client := gotobotclient.New(cfg)
	server := NewServerWithOptionalReads(client, gotobotclient.OptionalReadCapabilities{Diagnostics: true, Release: true})
	st, ct := mcp.NewInMemoryTransports()
	go func() { _ = server.Run(context.Background(), st) }()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "diagnostic-sdk-fixture", Version: "1"}, nil).Connect(context.Background(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	listed, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"list_log_sources": false, "query_logs": false, "get_error_summary": false, "diagnose_task": false, "diagnose_source": false, "diagnose_operation": false, "get_component_versions": false, "get_release_status": false}
	for _, tool := range listed.Tools {
		if _, ok := want[tool.Name]; ok {
			want[tool.Name] = true
			if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
				t.Fatalf("optional tool %s missing readOnly annotation", tool.Name)
			}
		}
	}
	for name, found := range want {
		if !found {
			t.Fatalf("optional tool missing from real SDK tools/list: %s", name)
		}
	}
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "query_logs", Arguments: map[string]any{"source": "ops_events", "limit": 20}})
	if err != nil || result.IsError {
		t.Fatalf("query_logs SDK call err=%v result=%+v", err, result)
	}
	b, _ := json.Marshal(result.StructuredContent)
	if string(b) == "" || !containsAll(string(b), []string{"diag_evt_a", "corr_a", "timeout", "upload timeout"}) {
		t.Fatalf("unexpected structured diagnostic output: %s", b)
	}
}

func containsAll(v string, needles []string) bool {
	for _, needle := range needles {
		found := false
		for i := 0; i+len(needle) <= len(v); i++ {
			if v[i:i+len(needle)] == needle {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}
