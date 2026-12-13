package tools

import (
	"bufio"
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

const fixtureAuth = "fixture-auth-only-not-production-0123456789"
const fixtureClient = "fixture-client-only-not-production-1234567890"

type withFixtureToken struct{ base http.RoundTripper }

func (r withFixtureToken) RoundTrip(req *http.Request) (*http.Response, error) {
	c := req.Clone(req.Context())
	c.Header.Set("X-MCP-Client-Token", fixtureClient)
	return r.base.RoundTrip(c)
}

func TestRealBusinessE2E(t *testing.T) {
	fixture, adapter := os.Getenv("MCP_FIXTURE_EXE"), os.Getenv("MCP_ADAPTER_EXE")
	if fixture == "" || adapter == "" {
		t.Skip("run the acceptance script to build isolated fixture and adapter")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, fixture)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		in.Close()
		if e := cmd.Wait(); e != nil {
			t.Errorf("fixture exit: %v", e)
		}
	}()
	reader := bufio.NewReader(out)
	read := func() string {
		v, e := reader.ReadString('\n')
		if e != nil {
			t.Fatal(e)
		}
		return strings.TrimSpace(v)
	}
	command := func(s string) string {
		if _, e := fmt.Fprintln(in, s); e != nil {
			t.Fatal(e)
		}
		return read()
	}
	origins := strings.Fields(read())
	if len(origins) != 2 {
		t.Fatal("fixture startup failed")
	}
	origin, restricted := origins[0], origins[1]
	before := command("snapshot")
	req := func(method, url, token string, want int) {
		t.Helper()
		r, e := http.NewRequestWithContext(ctx, method, url, nil)
		if e != nil {
			t.Fatal(e)
		}
		if token != "" {
			r.Header.Set("X-MCP-Token", token)
		}
		res, e := http.DefaultClient.Do(r)
		if e != nil {
			t.Fatal(e)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		if res.StatusCode != want {
			t.Errorf("%s: status %d want %d: %s", r.URL.Path, res.StatusCode, want, b)
		}
	}
	path := "/api/mcp/v1/tasks"
	req("GET", origin+path, "", 401)
	req("GET", origin+path, "fixture-legacy-token", 401)
	req("GET", restricted+path, fixtureAuth, 403)
	req("GET", origin+path+"?limit=1&limit=2", fixtureAuth, 400)
	req("GET", origin+path+"?limit=101", fixtureAuth, 400)
	req("GET", origin+path+"?cursor=invalid", fixtureAuth, 400)
	req("GET", origin+"/api/mcp/v1/not-a-route", fixtureAuth, 404)
	req("POST", origin+path, fixtureAuth, 405)
	req("GET", origin+"/api/mcp/v1/monitor/cookies", "", 401)

	connectStdio := func(upstream string) *mcp.ClientSession {
		c := exec.CommandContext(ctx, adapter, "-transport=stdio")
		c.Env = append(os.Environ(), "GOTORELAY_MCP_API_ORIGIN="+upstream, "GOTORELAY_MCP_TOKEN="+fixtureAuth)
		c.Stderr = os.Stderr
		s, e := mcp.NewClient(&mcp.Implementation{Name: "business-e2e", Version: "1"}, nil).Connect(ctx, &mcp.CommandTransport{Command: c}, nil)
		if e != nil {
			t.Fatal(e)
		}
		return s
	}
	cfg, e := config.NewForTest(origin, fixtureAuth)
	if e != nil {
		t.Fatal(e)
	}
	sdk := NewServer(gotobotclient.New(cfg))
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return sdk }, nil)
	httpSrv := httptest.NewServer(httpserve.NewGuard(&config.HTTPServerConfig{ClientToken: fixtureClient, MaxBodyBytes: 65536, MaxConcurrent: 16}).Wrap(h))
	defer httpSrv.Close()
	httpClient := &http.Client{Transport: withFixtureToken{http.DefaultTransport}}
	req("POST", httpSrv.URL, "", 401)
	hs, e := mcp.NewClient(&mcp.Implementation{Name: "business-http-e2e", Version: "1"}, nil).Connect(ctx, &mcp.StreamableClientTransport{Endpoint: httpSrv.URL, HTTPClient: httpClient, DisableStandaloneSSE: true}, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer hs.Close()
	ss := connectStdio(origin)
	defer ss.Close()
	call := func(t *testing.T, s *mcp.ClientSession, name string, args map[string]any, wantError bool) map[string]any {
		t.Helper()
		if args == nil {
			args = map[string]any{}
		}
		res, e := s.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if e != nil {
			t.Fatal(e)
		}
		b, e := json.Marshal(res.StructuredContent)
		if e != nil {
			t.Fatal(e)
		}
		if res.IsError != wantError {
			t.Fatalf("%s: is_error=%v want %v: %s", name, res.IsError, wantError, b)
		}
		var m map[string]any
		if e = json.Unmarshal(b, &m); e != nil {
			t.Fatal(e)
		}
		if !wantError && m["ok"] != true {
			t.Fatalf("%s failed: %s", name, b)
		}
		for _, bad := range []string{"fixture-secret-marker", "fixture-signing-only", "fixture-auth-only", "fixture-client-only", "100123456789", "example.invalid", "fixture-receipt"} {
			if strings.Contains(string(b), bad) {
				t.Fatalf("%s leaked %s", name, bad)
			}
		}
		return m
	}
	obj := func(t *testing.T, v any) map[string]any {
		t.Helper()
		m, ok := v.(map[string]any)
		if !ok {
			t.Fatalf("expected object, got %v", v)
		}
		return m
	}
	items := func(t *testing.T, v any) []any {
		t.Helper()
		a, ok := obj(t, v)["items"].([]any)
		if !ok || len(a) == 0 {
			t.Fatalf("expected seeded items, got %v", v)
		}
		return a
	}
	// Explicit expected tool set and representative seed checks. All advertised
	// tools must be exercised on both real transports, not just a mock upstream.
	raw, e := os.ReadFile("../../domain-contract.json")
	if e != nil {
		t.Fatal(e)
	}
	var manifest []struct{ Name, Kind string }
	if e = json.Unmarshal(raw, &manifest); e != nil {
		t.Fatal(e)
	}
	for _, mode := range []struct {
		name string
		s    *mcp.ClientSession
	}{{"stdio", ss}, {"http", hs}} {
		t.Run(mode.name, func(t *testing.T) {
			s := mode.s
			list, e := s.ListTools(ctx, nil)
			if e != nil {
				t.Fatal(e)
			}
			if len(list.Tools) != len(manifest)+6 {
				t.Fatalf("tool count=%d", len(list.Tools))
			}
			seen := map[string]bool{}
			run := func(name string, args map[string]any) map[string]any {
				seen[name] = true
				return call(t, s, name, args, false)
			}
			status := obj(t, run("get_system_status", nil)["status"])
			if status["api_reachable"] != true {
				t.Fatal(status)
			}
			tasks := obj(t, run("list_tasks", map[string]any{"limit": 1})["tasks"])
			if len(items(t, tasks)) != 1 {
				t.Fatal(tasks)
			}
			cursor, _ := tasks["next_cursor"].(string)
			if cursor == "" {
				t.Fatal("missing task cursor")
			}
			next := obj(t, call(t, s, "list_tasks", map[string]any{"limit": 1, "cursor": cursor}, false)["tasks"])
			if obj(t, items(t, tasks)[0])["task_id"] == obj(t, items(t, next)[0])["task_id"] {
				t.Fatal("duplicate page")
			}
			call(t, s, "list_tasks", map[string]any{"limit": 2, "cursor": cursor}, true)
			call(t, s, "list_tasks", map[string]any{"limit": 1, "cursor": "a" + cursor}, true)
			task := obj(t, run("get_task", map[string]any{"task_id": "fixture-001"})["task"])
			if task["task_id"] != "fixture-001" || task["uncertain_deliveries"] != float64(1) || task["required_deliveries_complete"] != false {
				t.Fatal(task)
			}
			receipt := run("get_delivery_receipts", map[string]any{"task_id": "fixture-001"})["receipts"]
			if len(items(t, receipt)) != 3 {
				t.Fatal(receipt)
			}
			media := run("get_media_info", map[string]any{"task_id": "fixture-001"})["media"]
			if len(items(t, media)) != 1 {
				t.Fatal(media)
			}
			if obj(t, task["retention"])["storage_presence"] != "present" {
				t.Fatal(task)
			}
			a := obj(t, items(t, media)[0])
			if a["storage_presence"] != "present" {
				t.Fatal(a)
			}
			recordings := items(t, run("list_tasks", map[string]any{"kind": "recording"})["tasks"])
			if len(recordings) != 1 {
				t.Fatal(recordings)
			}
			recording := obj(t, run("get_task", map[string]any{"task_id": obj(t, recordings[0])["task_id"]})["task"])
			if recording["recording_room_name"] != "Fixture Room" || recording["recording_group_name"] != "Fixture Group" {
				t.Fatal(recording)
			}
			call(t, s, "get_task", map[string]any{"task_id": "fixture-absent"}, true)
			receiptPage := obj(t, call(t, s, "get_delivery_receipts", map[string]any{"task_id": "fixture-001", "limit": 1}, false)["receipts"])
			rc := receiptPage["next_cursor"]
			if rc == nil || rc == "" {
				t.Fatal(receiptPage)
			}
			call(t, s, "get_delivery_receipts", map[string]any{"task_id": "fixture-001", "limit": 1, "cursor": rc}, false)
			call(t, s, "get_media_info", map[string]any{"task_id": "fixture-001", "limit": 1, "cursor": rc}, true)
			invalid, unknownErr := s.CallTool(ctx, &mcp.CallToolParams{Name: "not-a-tool"})
			if unknownErr == nil && (invalid == nil || !invalid.IsError) {
				t.Fatal("unknown tool accepted")
			}
			run("get_task_overview", nil)
			people := items(t, run("list_people", nil)["data"])
			person := obj(t, people[0])
			if person["display_name"] != "Fixture Person" {
				t.Fatal(person)
			}
			sources := items(t, run("list_sources", nil)["data"])
			src := obj(t, sources[0])
			if src["display_name"] != "Fixture X" || src["account_alias"] != obj(t, task["source"])["account_alias"] {
				t.Fatalf("source linkage mismatch %v %v", src, task)
			}
			filtered := items(t, call(t, s, "list_tasks", map[string]any{"source_alias": src["account_alias"], "target_alias": obj(t, items(t, receipt)[0])["target_alias"], "site": "x", "status": "failed", "failed_only": true, "time_range": "24h", "q": "fixture"}, false)["tasks"])
			if len(filtered) != 1 || obj(t, filtered[0])["task_id"] != "fixture-001" {
				t.Fatal(filtered)
			}
			for _, m := range manifest {
				if seen[m.Name] {
					continue
				}
				args := map[string]any{}
				switch m.Kind {
				case "person":
					args["person_alias"] = person["person_alias"]
				case "source":
					args["source_alias"] = src["source_alias"]
				}
				t.Run(m.Name, func(t *testing.T) {
					out := run(m.Name, args)
					data := obj(t, out["data"])
					switch m.Kind {
					case "page", "opsplatform", "opsstate", "platform", "opspage", "opsstatus", "freshpage":
						items(t, data)
					}
					switch m.Name {
					case "get_recent_events":
						e := items(t, call(t, s, "get_recent_events", map[string]any{"severity": "failed", "module": "x", "time_range": "24h"}, false)["data"])
						if len(e) != 1 || obj(t, e[0])["status"] != "failed" {
							t.Fatal(e)
						}
					case "get_system_overview":
						if obj(t, data["event_summary"])["x:failed"] != float64(1) {
							t.Fatal(data)
						}
					case "get_recording_upload_config":
						if obj(t, items(t, data)[0])["mode"] != "serial" {
							t.Fatal(data)
						}
					case "get_cookie_health":
						for _, c := range items(t, data) {
							if obj(t, c)["health_state"] != "unknown" {
								t.Fatal(c)
							}
						}
					case "get_person":
						if data["person_alias"] != person["person_alias"] {
							t.Fatal(data)
						}
					case "get_showroom_overview":
						if out["freshness"] != "stale" || data["room_count"] != float64(1) {
							t.Fatal(out)
						}
					case "list_collector_archive":
						if obj(t, items(t, data)[0])["task_id"] != "fixture-001" {
							t.Fatal(data)
						}
					case "get_collector_status":
						if obj(t, items(t, data)[0])["baseline_ready"] != true {
							t.Fatal(data)
						}
					case "list_replay_jobs":
						if obj(t, items(t, data)[0])["completed"] != float64(1) {
							t.Fatal(data)
						}
					}
				})
			}
			for _, tool := range list.Tools {
				if !seen[tool.Name] {
					t.Errorf("unexercised tool %s", tool.Name)
				}
				if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
					t.Errorf("missing readonly annotation %s", tool.Name)
				}
			}
			if mode.name == "stdio" && os.Getenv("MCP_SCHEMA_OUT") != "" {
				b, e := json.MarshalIndent(list, "", "  ")
				if e != nil {
					t.Fatal(e)
				}
				if e = os.WriteFile(os.Getenv("MCP_SCHEMA_OUT"), b, 0600); e != nil {
					t.Fatal(e)
				}
			}
		})
	}
	rs := connectStdio(restricted)
	call(t, rs, "list_tasks", nil, true)
	rs.Close()
	if after := command("snapshot"); after != before {
		t.Fatal("read calls changed fixture storage")
	}
	if command("mutate") != "ok" {
		t.Fatal("mutation fixture failed")
	}
	for _, s := range []*mcp.ClientSession{ss, hs} {
		task := obj(t, call(t, s, "get_task", map[string]any{"task_id": "fixture-003"}, false)["task"])
		state := obj(t, items(t, call(t, s, "get_collector_status", nil, false)["data"])[0])
		if state["baseline_ready"] != false {
			t.Fatal(state)
		}
		if task["task_id"] != "fixture-003" {
			t.Fatal(task)
		}
	}
	t.Log("real business fixture, both transports, authorization, signed cursors, source linkage and post-mutation observation exercised")
}
