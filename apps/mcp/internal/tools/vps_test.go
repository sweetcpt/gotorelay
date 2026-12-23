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

func TestAll11V2ToolsRegisteredAndVPSRoutesWork(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/mcp/v1/actions/capabilities":
			_, _ = w.Write([]byte(`{"api_version":"mcp-v1","data":{"read_operations":true,"owner_direct_mode":true,"actions":[{"action":"retry_task","scope":"write:tasks","requires_confirm":false}]},"observed_at":"2026-12-22T00:00:00Z","freshness":"current"}`))
		case "/api/mcp/v1/vps/monitor":
			_, _ = w.Write([]byte(`{"api_version":"mcp-v1","data":{"disk_usage":"/dev/vda1 40G 10G 30G 25% /"},"observed_at":"2026-12-22T00:00:00Z","freshness":"current"}`))
		case "/api/mcp/v1/vps/config":
			_, _ = w.Write([]byte(`{"api_version":"mcp-v1","data":{"config_path":"config.yaml","values":{"queue_capacity":32}},"observed_at":"2026-12-22T00:00:00Z","freshness":"current"}`))
		case "/api/mcp/v1/vps/service":
			_, _ = w.Write([]byte(`{"api_version":"mcp-v1","data":{"service":"gotobot","action":"status","exit_code":0,"output":"active"},"observed_at":"2026-12-22T00:00:00Z","freshness":"current"}`))
		case "/api/mcp/v1/vps/exec":
			_, _ = w.Write([]byte(`{"api_version":"mcp-v1","data":{"program":"uptime","exit_code":0,"stdout":"up 5 days"},"observed_at":"2026-12-22T00:00:00Z","freshness":"current"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg, err := config.NewForTest(srv.URL, "read-token-aaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.EnableActions("write-token-bbbbbbbbbbbbbbbbbbbbbbbbbbb"); err != nil {
		t.Fatal(err)
	}
	server, err := NewConfiguredServer(context.Background(), gotobotclient.New(cfg))
	if err != nil {
		t.Fatalf("NewConfiguredServer: %v", err)
	}
	st, ct := mcp.NewInMemoryTransports()
	go func() { _ = server.Run(context.Background(), st) }()
	client := mcp.NewClient(&mcp.Implementation{Name: "vps-test", Version: "2.0.0"}, nil)
	session, err := client.Connect(context.Background(), ct, nil)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })

	list, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(list.Tools) != 11 {
		t.Fatalf("expected 11 v2 tools (6 business read + 1 relay_mutate + 4 VPS ops), got %d", len(list.Tools))
	}

	// Verify all 4 VPS tools execute cleanly end-to-end.
	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"vps_monitor", map[string]any{}},
		{"vps_config", map[string]any{"action": "get"}},
		{"vps_service", map[string]any{"service": "gotobot", "action": "status"}},
		{"vps_exec_safe", map[string]any{"program": "uptime"}},
	} {
		res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: tc.name, Arguments: tc.args})
		if err != nil || res.IsError {
			b, _ := json.Marshal(res)
			t.Fatalf("CallTool(%s) failed: err=%v res=%s", tc.name, err, string(b))
		}
	}
}
