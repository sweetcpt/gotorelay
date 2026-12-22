package tools

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"gotorelay/mcp/internal/config"
	"gotorelay/mcp/internal/gotobotclient"
	"gotorelay/mcp/internal/httpserve"
)

func TestRealPythonOwnerE2E(t *testing.T) {
	fixture, adapter := os.Getenv("MCP_FIXTURE_EXE"), os.Getenv("MCP_ADAPTER_EXE")
	if fixture == "" || adapter == "" || os.Getenv("MCP_FIXTURE_PYTHON") == "" || os.Getenv("MCP_PYTHON_OWNER_FIXTURE") == "" {
		t.Skip("run acceptance.py to build isolated fixture and adapter")
	}
	for _, mode := range []string{"stdio", "http"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, fixture, "--python-owner")
			stdin, e := cmd.StdinPipe()
			if e != nil {
				t.Fatal(e)
			}
			stdout, e := cmd.StdoutPipe()
			if e != nil {
				t.Fatal(e)
			}
			cmd.Stderr = os.Stderr
			if e = cmd.Start(); e != nil {
				t.Fatal(e)
			}
			defer func() {
				stdin.Close()
				if e := cmd.Wait(); e != nil {
					t.Errorf("fixture exit: %v", e)
				}
			}()
			r := bufio.NewReader(stdout)
			read := func() string {
				v, e := r.ReadString('\n')
				if e != nil {
					t.Fatal(e)
				}
				return strings.TrimSpace(v)
			}
			command := func(s string) string {
				t.Helper()
				if _, e := fmt.Fprintln(stdin, s); e != nil {
					t.Fatal(e)
				}
				return read()
			}
			origin := strings.Fields(read())
			if len(origin) != 2 {
				t.Fatal(origin)
			}
			direct := func(method, path, header, token string, body any, want int) map[string]any {
				t.Helper()
				var b []byte
				if raw, ok := body.([]byte); ok {
					b = raw
				} else if body != nil {
					b, _ = json.Marshal(body)
				}
				req, e := http.NewRequestWithContext(ctx, method, origin[0]+"/api/mcp/v1/"+path, bytes.NewReader(b))
				if e != nil {
					t.Fatal(e)
				}
				if header != "" {
					req.Header.Set(header, token)
				}
				req.Header.Set("Content-Type", "application/json")
				resp, e := http.DefaultClient.Do(req)
				if e != nil {
					t.Fatal(e)
				}
				defer resp.Body.Close()
				data, e := io.ReadAll(resp.Body)
				if e != nil {
					t.Fatal(e)
				}
				if resp.StatusCode != want {
					t.Fatalf("%s status=%d want=%d body=%s", path, resp.StatusCode, want, data)
				}
				var out map[string]any
				_ = json.Unmarshal(data, &out)
				return out
			}
			direct("GET", "actions/capabilities", "X-MCP-Token", fixtureAuth, nil, 401)
			direct("GET", "actions/capabilities", "X-MCP-Write-Token", "fixture-legacy-token", nil, 401)
			direct("GET", "actions/capabilities", "X-MCP-Write-Token", actionApprovalToken, nil, 401)
			direct("POST", "actions/preview", "X-MCP-Write-Token", actionWriteToken, []byte(`{"action":"rename_person","action":"submit_media","object":"new:media"}`), 400)
			direct("POST", "actions/preview", "X-MCP-Write-Token", actionWriteToken, map[string]any{"action": "rename_person", "object": "per_ungranted", "name": "Bad"}, 403)
			direct("POST", "actions/preview", "X-MCP-Write-Token", actionWriteToken, map[string]any{"action": "submit_media", "object": "new:media", "url": "https://127.0.0.1/private"}, 422)
			direct("POST", "actions/preview", "X-MCP-Write-Token", actionWriteToken, map[string]any{"action": "submit_media", "object": "new:media", "url": "https://www.tiktok.com/@demo/video/123", "confirm": true}, 400)
			direct("POST", "owner/approve", "X-MCP-Write-Token", actionWriteToken, map[string]any{}, 401)
			var session *mcp.ClientSession
			if mode == "stdio" {
				c := exec.CommandContext(ctx, adapter, "-transport=stdio")
				c.Env = append(os.Environ(), "GOTORELAY_MCP_API_ORIGIN="+origin[0], "GOTORELAY_MCP_TOKEN="+fixtureAuth, "GOTORELAY_MCP_ADAPTER_WRITE_ENABLED=true", "GOTORELAY_MCP_WRITE_TOKEN="+actionWriteToken)
				c.Stderr = os.Stderr
				session, e = mcp.NewClient(&mcp.Implementation{Name: "action-e2e", Version: "1"}, nil).Connect(ctx, &mcp.CommandTransport{Command: c}, nil)
			} else {
				cfg, e2 := config.NewForTest(origin[0], fixtureAuth)
				if e2 != nil {
					t.Fatal(e2)
				}
				if e2 = cfg.EnableActions(actionWriteToken); e2 != nil {
					t.Fatal(e2)
				}
				sdk, e2 := NewConfiguredServer(ctx, gotobotclient.New(cfg))
				if e2 != nil {
					t.Fatal(e2)
				}
				h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return sdk }, nil)
				srv := httptest.NewServer(httpserve.NewGuard(&config.HTTPServerConfig{ClientToken: fixtureClient, MaxBodyBytes: 65536, MaxConcurrent: 16}).Wrap(h))
				defer srv.Close()
				session, e = mcp.NewClient(&mcp.Implementation{Name: "action-http-e2e", Version: "1"}, nil).Connect(ctx, &mcp.StreamableClientTransport{Endpoint: srv.URL, HTTPClient: &http.Client{Transport: withFixtureToken{http.DefaultTransport}}, DisableStandaloneSSE: true}, nil)
			}
			if e != nil {
				t.Fatal(e)
			}
			defer session.Close()
			list, e := session.ListTools(ctx, nil)
			if e != nil {
				t.Fatal(e)
			}
			if len(list.Tools) != 11 {
				t.Fatalf("registry length=%d want=11", len(list.Tools))
			}
			for _, tool := range list.Tools {
				if strings.Contains(tool.Name, "approve") || strings.Contains(tool.Name, "shell") {
					t.Fatal("forbidden tool", tool.Name)
				}
			}
			call := func(name string, args map[string]any, wantErr bool) map[string]any {
				t.Helper()
				if args == nil {
					args = map[string]any{}
				}
				v, e := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
				if e != nil {
					t.Fatal(e)
				}
				b, _ := json.Marshal(v.StructuredContent)
				if v.IsError != wantErr {
					t.Fatalf("%s %+v is_error=%v want=%v %s", name, args, v.IsError, wantErr, b)
				}
				for _, bad := range []string{"fixture-secret-marker", "fixture-owner-only", "fixture-write-only", "fixture-signing-only", "100123456789", "100123456780", "offline-fixture", "fixture-receipt"} {
					if strings.Contains(string(b), bad) {
						t.Fatalf("leaked %q in %s", bad, name)
					}
				}
				var out map[string]any
				if e = json.Unmarshal(b, &out); e != nil {
					t.Fatal(e)
				}
				if wantErr {
					return out
				}
				if out["ok"] != true {
					t.Fatalf("%s failed: %s", name, b)
				}
				d, ok := out["data"].(map[string]any)
				if !ok {
					t.Fatalf("%s no object data: %s", name, b)
				}
				return d
			}

			caps := call("relay_mutate", map[string]any{"mode": "capabilities"}, false)
			actions := make(map[string]bool)
			for _, entry := range caps["actions"].([]any) {
				actions[entry.(map[string]any)["action"].(string)] = true
			}
			if len(actions) != 26 || !actions["run_collector"] {
				t.Fatalf("unexpected action capabilities: count=%d", len(actions))
			}
			sourcePage := call("relay_monitor", map[string]any{"view": "sources"}, false)
			aliases := map[string]string{}
			for _, x := range sourcePage["items"].([]any) {
				row := x.(map[string]any)
				name, _ := row["display_name"].(string)
				if strings.HasPrefix(name, "Python ") {
					aliases[name] = row["source_alias"].(string)
				}
			}
			if len(aliases) != 3 {
				t.Fatalf("Python source registry missing: %v", aliases)
			}
			specs := []struct{ name, platform, account, content, stream string }{
				{"Python X", "x", "py_fixture", "123456789012", ""},
				{"Python IG", "instagram", "py_fixture", "123456789123", "stories"},
				{"Python IG", "instagram", "py_fixture", "AbCdEf", "feed_reels"},
				{"Python YT", "youtube", "UCabcdefghijklmno1234567", "abcdefghijk", ""},
			}
			for i, v := range specs {
				previewArgs := map[string]any{"mode": "preview", "action": "run_collector", "object": aliases[v.name]}
				prepArgs := map[string]any{"mode": "prepare", "action": "run_collector", "object": aliases[v.name], "idempotency_key": fmt.Sprintf("python-e2e-%d", i)}
				if v.stream != "" {
					previewArgs["related"] = v.stream
					prepArgs["related"] = v.stream
				}
				p := call("relay_mutate", previewArgs, false)
				if !strings.Contains(fmt.Sprint(p["effect"]), "Python monitor") {
					t.Fatalf("not Python owner: %v", p)
				}
				op := call("relay_mutate", prepArgs, false)
				id, digest := op["operation_id"], op["plan_digest"]
				approveArgs := map[string]any{"operation_id": id, "plan_digest": digest}
				execArgs := map[string]any{"mode": "execute", "operation_id": id, "plan_digest": digest}
				direct("POST", "owner/approve", "X-MCP-Owner-Approval-Token", actionApprovalToken, approveArgs, 200)
				call("relay_mutate", execArgs, false)
				var result map[string]any
				for end := time.Now().Add(12 * time.Second); time.Now().Before(end); {
					result = call("relay_mutate", map[string]any{"mode": "get_operation", "operation_id": id}, false)
					if st := result["state"]; st != "running" && st != "queued" {
						break
					}
					time.Sleep(25 * time.Millisecond)
				}
				if result["state"] != "succeeded" || result["outcome"].(map[string]any)["evidence"] != "python_monitor_signed_result" {
					t.Fatalf("Python owner result %s/%s: %+v", v.name, v.stream, result)
				}
				sum := sha256.Sum256([]byte(v.platform + "\x00" + strings.ToLower(v.account) + "\x00" + v.content))
				prefix := "legacy-social-get-"
				if v.platform == "youtube" {
					prefix = "source-forward-"
				}
				taskID := prefix + hex.EncodeToString(sum[:16])
				outcome := result["outcome"].(map[string]any)
				scan, ok := outcome["scan"].(map[string]any)
				if !ok || scan["discovered"] != float64(1) || scan["accepted"] != float64(1) ||
					scan["skipped"] != float64(0) || scan["failed"] != float64(0) ||
					scan["counts_complete"] != true || scan["task_ids_truncated"] != false {
					t.Fatalf("missing precise scan evidence: %+v", outcome)
				}
				ids, ok := scan["task_ids"].([]any)
				if !ok || len(ids) != 1 || ids[0] != taskID || outcome["business_started_at"] == nil {
					t.Fatalf("missing exact accepted child ID/start timestamp: %+v", outcome)
				}
				complete := false
				for end := time.Now().Add(12 * time.Second); time.Now().Before(end); {
					res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "relay_tasks", Arguments: map[string]any{"view": "detail", "task_id": taskID}})
					if err == nil && !res.IsError {
						b, _ := json.Marshal(res.StructuredContent)
						var out map[string]any
						if json.Unmarshal(b, &out) == nil {
							// Delivery receipt can precede the final worker ledger write. Do
							// not end the fixture before the queue has durably settled.
							if task, ok := out["data"].(map[string]any); ok && task["required_deliveries_complete"] == true && task["queue_state"] == "completed" {
								complete = true
								break
							}
						}
					}
					time.Sleep(50 * time.Millisecond)
				}
				if !complete {
					t.Fatalf("Python signed forward did not produce verified durable task %s", taskID)
				}
				before := command("counts")
				call("relay_mutate", execArgs, false)
				if command("counts") != before {
					t.Fatal("replayed Python operation changed boundaries")
				}
				t.Logf("verified %s/%s signed owner + durable delivery %s", v.platform, v.stream, taskID)
			}
			call("relay_mutate", map[string]any{"mode": "preview", "action": "run_collector", "object": aliases["Python IG"]}, true)
			call("relay_mutate", map[string]any{"mode": "preview", "action": "run_collector", "object": aliases["Python X"], "related": "stories"}, true)
			var downloads, sends, polls, checks int
			if _, err := fmt.Sscan(command("counts"), &downloads, &sends, &polls, &checks); err != nil {
				t.Fatal(err)
			}
			if downloads != 3 || sends < 4 || polls != 0 || checks != 0 {
				t.Fatalf("unexpected Python side effects: %s", command("counts"))
			}
		})
	}
}
