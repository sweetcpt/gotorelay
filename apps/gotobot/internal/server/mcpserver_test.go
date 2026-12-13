package server

import (
	"context"
	"io"
	"net/http"
	"testing"
	"time"

	"gotobot/internal/config"
)

func mcpTestConfig(enabled bool) config.Config {
	return config.Config{
		MCPEnabled: enabled,
		MCPListen:  "127.0.0.1:0",
		MCPToken:   "mcp-unit-test-token-not-a-real-secret",
		MCPScopes:  []string{"read:status", "read:tasks"},
		MCPOwner:   "owner-1",
		MCPNode:    "node-1",
	}
}

func TestMCPDisabledIsNoOp(t *testing.T) {
	m, err := buildMCP(mcpTestConfig(false), nil)
	if err != nil {
		t.Fatalf("disabled MCP should not error: %v", err)
	}
	if m != nil {
		t.Fatal("disabled MCP must return nil control")
	}
}

func TestMCPEnabledBindsLoopbackAndReturns503WithoutProvider(t *testing.T) {
	cfg := mcpTestConfig(true)
	cfg.APIListen, cfg.OpsUIListen = "127.0.0.1:0", "127.0.0.1:0"
	control, err := Bind(cfg, &http.Server{}, http.NewServeMux(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer control.Close()
	fatal := control.Serve()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client := &http.Client{Timeout: 2 * time.Second}
	url := "http://" + control.endpoints[2].listener.Addr().String() + "/api/mcp/v1/health"
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("X-MCP-Token", "mcp-unit-test-token-not-a-real-secret")
	var resp *http.Response
	for attempt := 0; attempt < 50; attempt++ {
		resp, err = client.Do(req)
		if err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("MCP listener not serving: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("no provider: status=%d body=%s", resp.StatusCode, body)
	}
	if err := control.Shutdown(ctx); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	select {
	case e := <-fatal:
		t.Fatalf("graceful shutdown reported as fatal: %v", e)
	default:
	}
}
