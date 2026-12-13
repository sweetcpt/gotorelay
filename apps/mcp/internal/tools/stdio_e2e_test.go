package tools

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
)

// TestStdioEndToEnd launches the real gotorelay-mcp binary as a child process,
// drives a real MCP initialize/tools/list/tools/call exchange over stdin/stdout
// using newline-delimited JSON-RPC, against a loopback mock upstream. It proves
// the stdio transport works end to end without any production connection.
func TestStdioEndToEnd(t *testing.T) {
	srv := httptest.NewServer(mockUpstream())
	defer srv.Close()

	cmd := exec.Command("go", "run", "../../cmd/gotorelay-mcp", "-transport=stdio")
	cmd.Env = append(cmd.Environ(),
		"GOTORELAY_MCP_API_ORIGIN="+srv.URL,
		"GOTORELAY_MCP_TOKEN=synthetic-token",
		"GOTOOLCHAIN=local",
	)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	reader := bufio.NewReader(stdout)
	send := func(v any) {
		b, _ := json.Marshal(v)
		if _, err := stdin.Write(append(b, '\n')); err != nil {
			t.Fatalf("write stdin: %v (stderr=%s)", err, stderr.String())
		}
	}
	recv := func() map[string]any {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read stdout: %v (stderr=%s)", err, stderr.String())
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("bad JSON-RPC response: %s", line)
		}
		return m
	}

	// 1) initialize
	send(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
		"params": map[string]any{
			"protocolVersion": "2026-07-28",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "stdio-e2e", "version": "1.0"},
		},
	})
	init := recv()
	res, _ := init["result"].(map[string]any)
	if res == nil || res["protocolVersion"] == nil {
		t.Fatalf("initialize failed: %+v (stderr=%s)", init, stderr.String())
	}
	t.Logf("stdio negotiated protocolVersion=%v", res["protocolVersion"])

	// 2) initialized notification
	send(map[string]any{
		"jsonrpc": "2.0", "method": "notifications/initialized", "params": map[string]any{},
	})

	// 3) tools/list -> must be exactly six
	send(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list", "params": map[string]any{}})
	list := recv()
	lres, _ := list["result"].(map[string]any)
	toolList, _ := lres["tools"].([]any)
	if len(toolList) != 42 {
		t.Fatalf("stdio tools/list expected approved tool set, got %d", len(toolList))
	}

	// 4) tools/call get_task (frozen envelope) -> typed structuredContent
	send(map[string]any{
		"jsonrpc": "2.0", "id": 3, "method": "tools/call",
		"params": map[string]any{
			"name":      "get_task",
			"arguments": map[string]any{"task_id": "task-001"},
		},
	})
	call := recv()
	cres, _ := call["result"].(map[string]any)
	sc, _ := json.Marshal(cres["structuredContent"])
	if !strings.Contains(string(sc), `"task_id":"task-001"`) || strings.Contains(string(sc), "LEAK") {
		t.Fatalf("stdio tools/call bad result: %s", sc)
	}
}
