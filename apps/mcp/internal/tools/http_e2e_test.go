package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gotorelay/mcp/internal/config"
	"gotorelay/mcp/internal/gotobotclient"
	"gotorelay/mcp/internal/httpserve"
)

// TestStreamableHTTPEndToEnd serves our MCP server over a loopback Streamable
// HTTP handler on a random port and drives it with a real SDK client. It proves
// the HTTP transport negotiates, lists all six tools, and calls them correctly.
func TestStreamableHTTPEndToEnd(t *testing.T) {
	upstream := httptest.NewServer(mockUpstream())
	defer upstream.Close()

	cfg, err := config.NewForTest(upstream.URL, "synthetic-token")
	if err != nil {
		t.Fatal(err)
	}
	server := NewServer(gotobotclient.New(cfg))
	mcpHandler := mcp.NewStreamableHTTPHandler(func(_ *http.Request) *mcp.Server {
		return server
	}, nil)
	mcpHTTP := httptest.NewServer(mcpHandler)
	defer mcpHTTP.Close()

	client := mcp.NewClient(&mcp.Implementation{Name: "http-e2e-client", Version: "1.0.0"}, nil)
	session, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint: mcpHTTP.URL,
	}, nil)
	if err != nil {
		t.Fatalf("HTTP initialize failed: %v", err)
	}
	defer session.Close()

	t.Logf("Streamable HTTP negotiated protocolVersion=%s", session.InitializeResult().ProtocolVersion)

	list, err := session.ListTools(context.Background(), nil)
	if err != nil || len(list.Tools) != 42 {
		t.Fatalf("HTTP tools/list: err=%v count=%d", err, len(list.Tools))
	}

	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "get_system_status", Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("HTTP tools/call failed: %v", err)
	}
	blob, _ := json.Marshal(res.StructuredContent)
	var out ToolOutput
	_ = json.Unmarshal(blob, &out)
	if !out.OK || out.Status == nil || !out.Status.APIReachable {
		t.Fatalf("HTTP call result unexpected: %s", blob)
	}
	if out.Status.HealthOK == nil || !*out.Status.HealthOK {
		t.Fatalf("HTTP health_ok unexpected: %s", blob)
	}
}

// The gateway forwards single JSON-RPC messages to a guarded, sessionless
// adapter. Exercise the actual SDK rather than only a mocked Worker upstream.
func TestStatelessGatewayHTTP(t *testing.T) {
	upstream := httptest.NewServer(mockUpstream())
	defer upstream.Close()
	cfg, err := config.NewForTest(upstream.URL, "fixture-upstream")
	if err != nil {
		t.Fatal(err)
	}
	server := NewServer(gotobotclient.New(cfg))
	handler := mcp.NewStreamableHTTPHandler(func(_ *http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	guard := httpserve.NewGuard(&config.HTTPServerConfig{ClientToken: "fixture-client", MaxBodyBytes: 1048576})
	httpServer := httptest.NewServer(guard.Wrap(handler))
	defer httpServer.Close()
	call := func(body, token string) (*http.Response, map[string]any) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, httpServer.URL, bytes.NewBufferString(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("MCP-Protocol-Version", "2025-11-25")
		req.Header.Set("X-MCP-Client-Token", token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out map[string]any
		if res.StatusCode == http.StatusOK {
			if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
				t.Fatal(err)
			}
		}
		return res, out
	}
	const list = `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`
	if res, _ := call(list, "wrong"); res.StatusCode != http.StatusUnauthorized {
		t.Fatal("token bypass")
	}
	res, out := call(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"gateway-fixture","version":"1"}}}`, "fixture-client")
	if res.StatusCode != http.StatusOK || out["result"] == nil || res.Header.Get("Mcp-Session-Id") != "" {
		t.Fatalf("initialize: %d %v", res.StatusCode, out)
	}
	res, out = call(list, "fixture-client")
	if res.StatusCode != http.StatusOK || out["result"] == nil || res.Header.Get("Mcp-Session-Id") != "" {
		t.Fatalf("tools/list: %d %v", res.StatusCode, out)
	}
	if tools, ok := out["result"].(map[string]any)["tools"].([]any); !ok || len(tools) != 42 {
		t.Fatal("registry mismatch")
	}
	res, out = call(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"get_system_status","arguments":{}}}`, "fixture-client")
	if res.StatusCode != http.StatusOK || out["result"] == nil || out["error"] != nil {
		t.Fatalf("tools/call: %d %v", res.StatusCode, out)
	}
}
