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

	client := mcp.NewClient(&mcp.Implementation{Name: "http-e2e-client", Version: "2.0.0"}, nil)
	session, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint: mcpHTTP.URL,
	}, nil)
	if err != nil {
		t.Fatalf("HTTP initialize failed: %v", err)
	}
	defer session.Close()

	list, err := session.ListTools(context.Background(), nil)
	if err != nil || len(list.Tools) != 7 {
		t.Fatalf("HTTP tools/list: err=%v count=%d", err, len(list.Tools))
	}

	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "relay_overview", Arguments: map[string]any{"view": "health"},
	})
	if err != nil {
		t.Fatalf("HTTP tools/call failed: %v", err)
	}
	blob, _ := json.Marshal(res.StructuredContent)
	var out ViewOutput
	_ = json.Unmarshal(blob, &out)
	if !out.OK || out.View != "health" || out.Data == nil {
		t.Fatalf("HTTP call result unexpected: %s", blob)
	}
	dataMap, _ := out.Data.(map[string]any)
	if reachable, _ := dataMap["api_reachable"].(bool); !reachable {
		t.Fatalf("HTTP api_reachable unexpected: %s", blob)
	}
	if healthOK, _ := dataMap["health_ok"].(bool); !healthOK {
		t.Fatalf("HTTP health_ok unexpected: %s", blob)
	}
}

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

	call := func(body, headerName, headerVal string) (*http.Response, map[string]any) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, httpServer.URL, bytes.NewBufferString(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("MCP-Protocol-Version", "2025-11-25")
		if headerName != "" {
			req.Header.Set(headerName, headerVal)
		}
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
	if res, _ := call(list, "X-MCP-Client-Token", "wrong"); res.StatusCode != http.StatusUnauthorized {
		t.Fatal("X-MCP-Client-Token bypass")
	}
	if res, _ := call(list, "Authorization", "Bearer wrong"); res.StatusCode != http.StatusUnauthorized {
		t.Fatal("Bearer token bypass")
	}

	res, out := call(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"gateway-fixture","version":"1"}}}`, "X-MCP-Client-Token", "fixture-client")
	if res.StatusCode != http.StatusOK || out["result"] == nil || res.Header.Get("Mcp-Session-Id") != "" {
		t.Fatalf("initialize: %d %v", res.StatusCode, out)
	}

	// Verify both X-MCP-Client-Token and Authorization: Bearer work end-to-end.
	for _, auth := range [][2]string{
		{"X-MCP-Client-Token", "fixture-client"},
		{"Authorization", "Bearer fixture-client"},
	} {
		res, out = call(list, auth[0], auth[1])
		if res.StatusCode != http.StatusOK || out["result"] == nil || res.Header.Get("Mcp-Session-Id") != "" {
			t.Fatalf("tools/list (%s): %d %v", auth[0], res.StatusCode, out)
		}
		tools, ok := out["result"].(map[string]any)["tools"].([]any)
		if !ok || len(tools) != 7 {
			t.Fatalf("registry mismatch (%s): got %d tools", auth[0], len(tools))
		}
	}

	res, out = call(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"relay_overview","arguments":{"view":"health"}}}`, "Authorization", "Bearer fixture-client")
	if res.StatusCode != http.StatusOK || out["result"] == nil || out["error"] != nil {
		t.Fatalf("tools/call: %d %v", res.StatusCode, out)
	}
}
