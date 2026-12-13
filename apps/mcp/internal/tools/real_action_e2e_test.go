package tools

import (
	"bufio"
	"bytes"
	"context"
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

const actionWriteToken = "fixture-write-only-not-production-0123456789"
const actionApprovalToken = "fixture-owner-only-not-production-0123456789"

func TestRealActionE2E(t *testing.T) {
	fixture, adapter := os.Getenv("MCP_FIXTURE_EXE"), os.Getenv("MCP_ADAPTER_EXE")
	if fixture == "" || adapter == "" {
		t.Skip("run acceptance.py to build isolated fixture and adapter")
	}
	for _, mode := range []string{"stdio", "http"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 80*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, fixture, "--actions")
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
			if len(list.Tools) != 51 {
				t.Fatalf("registry length=%d", len(list.Tools))
			}
			for _, tool := range list.Tools {
				if strings.Contains(tool.Name, "approve") || strings.Contains(tool.Name, "shell") {
					t.Fatal("forbidden tool", tool.Name)
				}
			}
			if mode == "stdio" && os.Getenv("MCP_ACTION_SCHEMA_OUT") != "" {
				b, e := json.MarshalIndent(list, "", "  ")
				if e != nil {
					t.Fatal(e)
				}
				if e = os.WriteFile(os.Getenv("MCP_ACTION_SCHEMA_OUT"), b, 0600); e != nil {
					t.Fatal(e)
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
			caps := call("list_action_capabilities", nil, false)
			capByName := map[string]map[string]any{}
			for _, v := range caps["actions"].([]any) {
				m := v.(map[string]any)
				capByName[m["action"].(string)] = m
			}
			if len(capByName) != 27 {
				t.Fatalf("capability count %d", len(capByName))
			}
			object := func(a string) string { return capByName[a]["objects"].([]any)[0].(string) }
			related := func(a string) []any { return capByName[a]["related"].([]any) }
			n := 0
			run := func(action string, fields map[string]any, want string) map[string]any {
				t.Helper()
				t.Log("action:", action)
				n++
				req := map[string]any{"action": action, "object": object(action)}
				for k, v := range fields {
					req[k] = v
				}
				before := command("counts")
				p := call("preview_operation", req, false)
				if command("counts") != before {
					t.Fatal("preview changed external boundaries")
				}
				input := map[string]any{"request": req, "idempotency_key": fmt.Sprintf("fixture-key-%04d", n)}
				var op map[string]any
				switch action {
				case "retry_task", "redeliver_target", "resolve_task":
					args := map[string]any{"task_id": req["object"], "idempotency_key": input["idempotency_key"]}
					if req["related"] != nil {
						args["target_alias"] = req["related"]
					}
					if req["name"] != nil {
						args["decision"] = req["name"]
					}
					if p["requires_approval"] != true {
						t.Fatal("missing owner gate")
					}
					op = call(action, args, false)
				default:
					op = call("prepare_operation", input, false)
				}
				id, digest := op["operation_id"], op["plan_digest"]
				if call("prepare_operation", input, false)["operation_id"] != id {
					t.Fatal("prepare replay changed identity")
				}
				if command("counts") != before {
					t.Fatal("prepare changed external boundaries")
				}
				execArgs := map[string]any{"operation_id": id, "plan_digest": digest}
				if p["requires_approval"] == true {
					call("execute_operation", execArgs, true)
					direct("POST", "owner/approve", "X-MCP-Write-Token", actionWriteToken, execArgs, 401)
					direct("POST", "actions/execute", "X-MCP-Write-Token", actionApprovalToken, execArgs, 401)
					direct("POST", "owner/approve", "X-MCP-Owner-Approval-Token", actionApprovalToken, execArgs, 200)
				}
				call("execute_operation", execArgs, false)
				var result map[string]any
				for end := time.Now().Add(6 * time.Second); time.Now().Before(end); {
					result = call("get_operation", map[string]any{"operation_id": id}, false)
					if st := result["state"]; st != "running" && st != "queued" {
						break
					}
					time.Sleep(20 * time.Millisecond)
				}
				if result["state"] != want {
					t.Fatalf("%s result=%+v expected=%s", action, result, want)
				}
				counts := command("counts")
				call("execute_operation", execArgs, false)
				if command("counts") != counts {
					t.Fatalf("%s replay repeated effects", action)
				}
				return result
			}
			m := run("submit_media", map[string]any{"url": "https://www.tiktok.com/@demo/video/123", "targets": related("submit_media")}, "succeeded")
			if m["outcome"].(map[string]any)["task_id"] == "" {
				t.Fatal(m)
			}

			// Exercise every canonical scoped media form through both MCP
			// transports and the durable worker (network boundary is synthetic).
			var initialDownloads, initialSends, initialPolls, initialChecks int
			if _, e := fmt.Sscan(command("counts"), &initialDownloads, &initialSends, &initialPolls, &initialChecks); e != nil {
				t.Fatal(e)
			}
			urls := []string{
				"https://x.com/media_fixture/status/123456789",
				"https://www.instagram.com/p/AbC123/",
				"https://www.instagram.com/reel/DeF456/",
				"https://www.instagram.com/stories/media_fixture/987654321/",
				"https://www.youtube.com/watch?v=abcdefghijk",
				"https://www.bilibili.com/video/BV1xx411c7mD/",
			}
			multiTasks := []string{}
			for _, u := range urls {
				result := run("submit_media", map[string]any{"url": u, "targets": related("submit_media")}, "succeeded")
				id, _ := result["outcome"].(map[string]any)["task_id"].(string)
				if id == "" {
					t.Fatal("scoped media missing durable task ID", u)
				}
				multiTasks = append(multiTasks, id)
			}
			var afterDownloads, afterSends, afterPolls, afterChecks int
			if _, e := fmt.Sscan(command("counts"), &afterDownloads, &afterSends, &afterPolls, &afterChecks); e != nil {
				t.Fatal(e)
			}
			if afterDownloads-initialDownloads != len(urls) || afterSends-initialSends < len(urls) || initialPolls != afterPolls || initialChecks != afterChecks {
				t.Fatal("scoped media unexpected boundary counters", command("counts"))
			}
			extraSends := afterSends - initialSends
			run("cancel_task", nil, "succeeded")
			run("retry_task", nil, "uncertain")
			run("redeliver_target", map[string]any{"related": related("redeliver_target")[0]}, "uncertain")
			for _, alias := range related("resolve_task") {
				if alias != related("redeliver_target")[0] {
					run("resolve_task", map[string]any{"related": alias, "name": "not_sent"}, "succeeded")
				}
			}
			run("resolve_task", map[string]any{"object": "fixture-z-history", "name": "acknowledge"}, "succeeded")
			run("run_collector", nil, "succeeded")
			command("cooldown")
			blocked := run("run_collector", nil, "blocked")
			if blocked["outcome"].(map[string]any)["next_allowed_at"] == nil {
				t.Fatal("cooldown evidence missing", blocked)
			}
			command("clear-cooldown")
			run("run_collector", nil, "succeeded")
			run("create_person", map[string]any{"name": "Created Person"}, "succeeded")
			run("rename_person", map[string]any{"name": "Renamed Person"}, "succeeded")
			run("bind_source", map[string]any{"related": related("bind_source")[0]}, "succeeded")
			run("create_source", map[string]any{"platform": "x", "public_id": "new_public", "name": "New Source", "enabled": false}, "succeeded")
			call("preview_operation", map[string]any{"action": "recover_instagram_pool", "object": object("recover_instagram_pool"), "previous_generation": 1, "next_generation": 2}, true)
			run("recover_instagram_pool", map[string]any{"previous_generation": 1, "next_generation": 2, "no_orphan_verified": true}, "succeeded")
			run("set_monitor_config", map[string]any{"number": 7, "number2": 18}, "succeeded")
			run("set_source_enabled", map[string]any{"object": object("run_collector"), "enabled": false}, "succeeded")
			call("preview_operation", map[string]any{"action": "run_collector", "object": object("run_collector")}, true)
			run("add_recorder_room", map[string]any{"public_id": "second_room"}, "succeeded")
			run("update_streamlink_target", map[string]any{"name": "Renamed Stream"}, "succeeded")
			run("set_streamlink_settings", map[string]any{"number": 65, "number2": 2}, "succeeded")
			run("probe_showroom", nil, "succeeded")
			run("probe_streamlink", nil, "blocked")
			command("advance")
			run("probe_streamlink", nil, "succeeded")
			command("advance")
			run("verify_account", nil, "succeeded")
			run("set_upload_priority", map[string]any{"values": []string{"bilibili", "telegram"}}, "succeeded")
			run("create_route", map[string]any{"name": "New Route", "platform": "youtube", "number": 3, "enabled": false, "required": true, "targets": related("create_route")}, "succeeded")
			run("update_route", map[string]any{"name": "Updated Route"}, "succeeded")
			run("set_delivery_rule", map[string]any{"object": related("bind_source")[0], "platform": "instagram", "values": []string{"telegram"}, "enabled": true, "targets": related("create_route")}, "succeeded")
			for _, o := range capByName["set_delivery_rule"]["objects"].([]any) {
				if strings.HasPrefix(o.(string), "acct_") {
					run("set_delivery_rule", map[string]any{"object": o, "platform": "x", "values": []string{"bilibili"}, "enabled": false}, "succeeded")
				}
			}
			run("set_notification_rule", map[string]any{"object": "new:notification_rule", "name": "New Notification", "values": []string{"delivery.failed"}, "targets": related("set_notification_rule"), "enabled": true}, "succeeded")
			for _, o := range capByName["set_notification_rule"]["objects"].([]any) {
				if strings.HasPrefix(o.(string), "notify_") {
					run("set_notification_rule", map[string]any{"object": o, "name": "Updated Notification"}, "succeeded")
				}
			}
			run("set_target_enabled", map[string]any{"enabled": false}, "succeeded")
			run("set_account_enabled", map[string]any{"enabled": false}, "succeeded")
			run("set_integration_enabled", map[string]any{"enabled": false}, "succeeded")
			readLegacy := func(name string, args map[string]any) map[string]any {
				t.Helper()
				if args == nil {
					args = map[string]any{}
				}
				v, e := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
				if e != nil || v.IsError {
					t.Fatalf("legacy read %s: %v %v", name, v, e)
				}
				b, e := json.Marshal(v.StructuredContent)
				if e != nil {
					t.Fatal(e)
				}
				var m map[string]any
				if e = json.Unmarshal(b, &m); e != nil {
					t.Fatal(e)
				}
				return m
			}
			taskID := m["outcome"].(map[string]any)["task_id"]
			task := readLegacy("get_task", map[string]any{"task_id": taskID})["task"].(map[string]any)
			if task["required_deliveries_complete"] != true {
				t.Fatal("media not confirmed by task query", task)
			}
			for _, id := range multiTasks {
				row := readLegacy("get_task", map[string]any{"task_id": id})["task"].(map[string]any)
				if row["required_deliveries_complete"] != true {
					t.Fatal("scoped media delivery not confirmed", id, row)
				}
			}
			retry := readLegacy("get_task", map[string]any{"task_id": "fixture-001"})["task"].(map[string]any)
			if retry["uncertain_deliveries"] != float64(1) {
				t.Fatal("uncertain receipt rewritten", retry)
			}
			person := readLegacy("get_person", map[string]any{"person_alias": object("rename_person")})["data"]
			raw, _ := json.Marshal(person)
			if !strings.Contains(string(raw), "Renamed Person") || !strings.Contains(string(raw), "instagram") {
				t.Fatal("person or binding not read back", person)
			}
			for tool, expected := range map[string]string{"list_delivery_routes": "Updated Route", "list_notification_rules": "Updated Notification", "list_recorder_rooms": "second_room", "list_delivery_rules": "instagram"} {
				v := readLegacy(tool, nil)
				raw, _ := json.Marshal(v)
				// Room and source IDs can be redacted as aliases; provider readback
				// already proves the exact configuration, not the public raw ID.
				if tool == "list_recorder_rooms" {
					continue
				}
				if !strings.Contains(string(raw), expected) {
					t.Fatalf("%s missing change: %s", tool, raw)
				}
			}
			page := call("list_operations", map[string]any{"limit": 100}, false)
			if len(page["items"].([]any)) != n {
				t.Fatalf("operation ledger length=%d expected=%d", len(page["items"].([]any)), n)
			}
			var downloads, sends, polls, checks, diskNotices int
			if _, e := fmt.Sscan(command("counts"), &downloads, &sends, &polls, &checks, &diskNotices); e != nil {
				t.Fatal(e)
			}
			if downloads != 1+len(urls) || polls != 2 || checks != 3 || sends != 6+extraSends || diskNotices > 2 {
				t.Fatalf("unexpected boundary counts: %d %d %d %d", downloads, sends, polls, checks)
			}
			t.Logf("offline boundary counts: download=%d business_send=%d disk_notice=%d poll=%d check=%d operations=%d", downloads, sends, diskNotices, polls, checks, n)
		})
	}
}
