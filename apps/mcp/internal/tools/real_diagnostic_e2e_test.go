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

func TestRealDiagnosticE2E(t *testing.T) {
	fixture, adapter := os.Getenv("MCP_FIXTURE_EXE"), os.Getenv("MCP_ADAPTER_EXE")
	if fixture == "" || adapter == "" {
		t.Skip("run acceptance with MCP_FIXTURE_EXE and MCP_ADAPTER_EXE")
	}
	fixtureBytes, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	fixtureSHA := sha256.Sum256(fixtureBytes)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, fixture, "--diagnostics", "--actions")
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
		_, _ = fmt.Fprintln(in, "quit")
		_ = in.Close()
		if e := cmd.Wait(); e != nil && ctx.Err() == nil {
			t.Errorf("diagnostic fixture exit: %v", e)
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
	command := func(v string) string {
		if _, e := fmt.Fprintln(in, v); e != nil {
			t.Fatal(e)
		}
		return read()
	}
	origins := strings.Fields(read())
	if len(origins) != 2 {
		t.Fatalf("diagnostic fixture startup: %v", origins)
	}
	origin, restricted := origins[0], origins[1]

	// The restricted fixture has only read:status. A caller cannot self-select
	// diagnostics or release through query/header input.
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, restricted+"/api/mcp/v1/diagnostics/sources", nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("X-MCP-Token", fixtureAuth)
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("restricted diagnostics status=%d want 403", resp.StatusCode)
	}

	connectStdio := func() *mcp.ClientSession {
		child := exec.CommandContext(ctx, adapter, "-transport=stdio")
		child.Env = append(os.Environ(),
			"GOTORELAY_MCP_API_ORIGIN="+origin,
			"GOTORELAY_MCP_TOKEN="+fixtureAuth,
			"GOTORELAY_MCP_ADAPTER_WRITE_ENABLED=true",
			"GOTORELAY_MCP_WRITE_TOKEN="+actionWriteToken,
		)
		child.Stderr = os.Stderr
		s, e := mcp.NewClient(&mcp.Implementation{Name: "diagnostic-stdio-e2e", Version: "1"}, nil).Connect(ctx, &mcp.CommandTransport{Command: child}, nil)
		if e != nil {
			t.Fatal(e)
		}
		return s
	}
	stdio := connectStdio()
	defer stdio.Close()

	cfg, err := config.NewForTest(origin, fixtureAuth)
	if err != nil {
		t.Fatal(err)
	}
	upstream := gotobotclient.New(cfg)
	caps := upstream.DiscoverOptionalReads(ctx)
	if !caps.Diagnostics || !caps.Release {
		t.Fatalf("optional read discovery failed: %+v", caps)
	}
	sdk := NewServerWithOptionalReads(upstream, caps)
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return sdk }, nil)
	httpSrv := httptest.NewServer(httpserve.NewGuard(&config.HTTPServerConfig{ClientToken: fixtureClient, MaxBodyBytes: 65536, MaxConcurrent: 16}).Wrap(h))
	defer httpSrv.Close()
	httpClient := &http.Client{Transport: withFixtureToken{http.DefaultTransport}}
	httpSession, err := mcp.NewClient(&mcp.Implementation{Name: "diagnostic-http-e2e", Version: "1"}, nil).Connect(ctx, &mcp.StreamableClientTransport{Endpoint: httpSrv.URL, HTTPClient: httpClient, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer httpSession.Close()

	call := func(t *testing.T, s *mcp.ClientSession, name string, args map[string]any, wantError bool) map[string]any {
		t.Helper()
		if args == nil {
			args = map[string]any{}
		}
		res, e := s.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if e != nil {
			t.Fatal(e)
		}
		b, _ := json.Marshal(res.StructuredContent)
		if res.IsError != wantError {
			t.Fatalf("%s is_error=%v want=%v: %s", name, res.IsError, wantError, b)
		}
		for _, forbidden := range []string{"fixture-secret-marker", "fixture-signing-only", "fixture-auth-only", "fixture-write-only", "fixture-python-hmac", "100123456789", "example.invalid", "demo_public", "cookies.txt", "C:\\", "/tmp/", "/opt/"} {
			if strings.Contains(string(b), forbidden) {
				t.Fatalf("%s leaked %q: %s", name, forbidden, b)
			}
		}
		var result map[string]any
		if e := json.Unmarshal(b, &result); e != nil {
			t.Fatal(e)
		}
		return result
	}
	data := func(t *testing.T, out map[string]any) map[string]any {
		t.Helper()
		v, ok := out["data"].(map[string]any)
		if !ok {
			t.Fatalf("missing object data: %v", out)
		}
		return v
	}
	items := func(t *testing.T, v any) []any {
		t.Helper()
		obj, ok := v.(map[string]any)
		if !ok {
			t.Fatalf("expected page object: %v", v)
		}
		list, ok := obj["items"].([]any)
		if !ok || len(list) == 0 {
			t.Fatalf("expected non-empty items: %v", obj)
		}
		return list
	}

	// Create one durable operation without executing it. This makes
	// diagnose_operation exercise actual operation-ledger evidence while keeping
	// the fixture fully offline and side-effect-free outside its temp directory.
	capOut := data(t, call(t, stdio, "relay_mutate", map[string]any{"mode": "capabilities"}, false))
	var operationObject string
	for _, raw := range capOut["actions"].([]any) {
		m := raw.(map[string]any)
		if m["action"] != "rename_person" {
			continue
		}
		operationObject = m["objects"].([]any)[0].(string)
	}
	if operationObject == "" {
		t.Fatal("rename_person capability missing from fixture")
	}
	prepared := data(t, call(t, stdio, "relay_mutate", map[string]any{"mode": "prepare", "action": "rename_person", "object": operationObject, "name": "Fixture Diagnostic Person", "idempotency_key": "diagnostic-op-fixture-0001"}, false))
	opID, _ := prepared["operation_id"].(string)
	if opID == "" {
		t.Fatalf("prepared operation missing id: %v", prepared)
	}
	beforeReads := command("snapshot")

	diagTools := map[string]bool{"relay_overview": false, "relay_tasks": false, "relay_monitor": false, "relay_logs": false}
	var sourceAlias string
	for _, mode := range []struct {
		name string
		s    *mcp.ClientSession
	}{{"stdio", stdio}, {"http", httpSession}} {
		t.Run(mode.name, func(t *testing.T) {
			listed, e := mode.s.ListTools(ctx, nil)
			if e != nil {
				t.Fatal(e)
			}
			for _, tool := range listed.Tools {
				if _, ok := diagTools[tool.Name]; ok {
					diagTools[tool.Name] = true
					if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
						t.Fatalf("consolidated diagnostic tool %s missing readOnly annotation", tool.Name)
					}
				}
			}
			if mode.name == "stdio" && os.Getenv("MCP_DIAGNOSTIC_SCHEMA_OUT") != "" {
				b, e := json.MarshalIndent(listed, "", "  ")
				if e != nil {
					t.Fatal(e)
				}
				if e = os.WriteFile(os.Getenv("MCP_DIAGNOSTIC_SCHEMA_OUT"), b, 0600); e != nil {
					t.Fatal(e)
				}
			}

			sources := call(t, mode.s, "relay_logs", map[string]any{"view": "sources"}, false)
			b, _ := json.Marshal(sources)
			if !strings.Contains(string(b), "python_monitor_status") || !strings.Contains(string(b), "signed_python_heartbeat") {
				t.Fatalf("signed Python heartbeat source missing: %s", b)
			}
			logs := data(t, call(t, mode.s, "relay_logs", map[string]any{"view": "logs", "source": "python_monitor_status", "time_range": "1h", "limit": 1}, false))
			logItems := items(t, logs)
			lb, _ := json.Marshal(logItems[0])
			if !strings.Contains(string(lb), "signed Python monitor heartbeat") || !strings.Contains(string(lb), "sources=1 running=1") {
				t.Fatalf("unexpected Python heartbeat diagnostic: %s", lb)
			}
			allLogs := data(t, call(t, mode.s, "relay_logs", map[string]any{"view": "logs", "time_range": "7d", "limit": 1}, false))
			cursor, _ := allLogs["next_cursor"].(string)
			if cursor == "" {
				t.Fatalf("missing signed diagnostic cursor: %v", allLogs)
			}
			call(t, mode.s, "relay_logs", map[string]any{"view": "logs", "time_range": "7d", "limit": 1, "cursor": "x" + cursor}, true)
			next := data(t, call(t, mode.s, "relay_logs", map[string]any{"view": "logs", "time_range": "7d", "limit": 1, "cursor": cursor}, false))
			if items(t, next)[0].(map[string]any)["event_id"] == items(t, allLogs)[0].(map[string]any)["event_id"] {
				t.Fatal("signed diagnostic pagination duplicated event")
			}
			call(t, mode.s, "relay_logs", map[string]any{"view": "logs", "time_range": "7d", "source": "ops_events", "limit": 1, "cursor": cursor}, true)
			opLogs := data(t, call(t, mode.s, "relay_logs", map[string]any{"view": "logs", "source": "operation_ledger", "operation_id": opID, "time_range": "7d"}, false))
			opItems := items(t, opLogs)
			if len(opItems) != 1 || opItems[0].(map[string]any)["operation_id"] != opID || opLogs["truncated"] != false {
				t.Fatalf("operation log filter mismatch: %v", opLogs)
			}
			if len(items(t, data(t, call(t, mode.s, "relay_logs", map[string]any{"view": "errors", "time_range": "7d"}, false)))) == 0 {
				t.Fatal("error summary empty")
			}
			taskDiag := data(t, call(t, mode.s, "relay_tasks", map[string]any{"view": "diagnose", "task_id": "fixture-001"}, false))
			if taskDiag["kind"] != "task" || taskDiag["subject"] != "fixture-001" {
				t.Fatalf("task diagnosis mismatch: %v", taskDiag)
			}
			if sourceAlias == "" {
				sourceOut := data(t, call(t, mode.s, "relay_monitor", map[string]any{"view": "sources"}, false))
				sourceAlias, _ = sourceOut["items"].([]any)[0].(map[string]any)["source_alias"].(string)
			}
			sourceDiag := data(t, call(t, mode.s, "relay_monitor", map[string]any{"view": "diagnose", "source_alias": sourceAlias}, false))
			if sourceDiag["kind"] != "source" {
				t.Fatalf("source diagnosis mismatch: %v", sourceDiag)
			}
			opDiag := data(t, call(t, mode.s, "relay_logs", map[string]any{"view": "diagnose_operation", "operation_id": opID}, false))
			if opDiag["kind"] != "operation" || opDiag["subject"] != opID {
				t.Fatalf("operation diagnosis mismatch: %v", opDiag)
			}
			versions := call(t, mode.s, "relay_overview", map[string]any{"view": "versions"}, false)
			vb, _ := json.Marshal(versions)
			if !strings.Contains(string(vb), "gotobot") || !strings.Contains(string(vb), "go_build_info") {
				t.Fatalf("component version evidence missing: %s", vb)
			}
			release := data(t, call(t, mode.s, "relay_overview", map[string]any{"view": "release"}, false))
			if release["state"] != "partial" && release["state"] != "verified" {
				t.Fatalf("release state=%v", release)
			}
			if release["artifact_sha256"] != hex.EncodeToString(fixtureSHA[:]) {
				t.Fatal("reported SHA does not match actual fixture executable")
			}
		})
	}
	for name, found := range diagTools {
		if !found {
			t.Fatalf("consolidated diagnostic/release tool missing: %s", name)
		}
	}
	if afterReads := command("snapshot"); afterReads != beforeReads {
		t.Fatal("diagnostic/release reads mutated fixture storage")
	}

	// Real durable worker regression: an upstream cancellation without
	// operator cancellation must not strand the scoped download in running.
	// All network/media/Telegram boundaries remain synthetic.
	var submitCapability map[string]any
	for _, raw := range capOut["actions"].([]any) {
		m := raw.(map[string]any)
		if m["action"] == "submit_media" {
			submitCapability = m
			break
		}
	}
	if submitCapability == nil {
		t.Fatal("submit_media capability missing")
	}
	op := data(t, call(t, stdio, "relay_mutate", map[string]any{
		"mode":            "prepare",
		"action":          "submit_media",
		"object":          submitCapability["objects"].([]any)[0],
		"url":             "https://www.tiktok.com/@demo/video/987654321",
		"targets":         submitCapability["related"],
		"idempotency_key": "diagnostic-cancel-download-0001",
	}, false))
	execArgs := map[string]any{"operation_id": op["operation_id"], "plan_digest": op["plan_digest"]}
	body, err := json.Marshal(execArgs)
	if err != nil {
		t.Fatal(err)
	}
	approve, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+"/api/mcp/v1/owner/approve", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	approve.Header.Set("Content-Type", "application/json")
	approve.Header.Set("X-MCP-Owner-Approval-Token", actionApprovalToken)
	approved, err := http.DefaultClient.Do(approve)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, approved.Body)
	_ = approved.Body.Close()
	if approved.StatusCode != http.StatusOK {
		t.Fatalf("trusted approval status=%d", approved.StatusCode)
	}
	if command("cancel-next-download") != "ok" {
		t.Fatal("fault injection did not arm")
	}
	var initialDownloads, initialMediaSends int
	if _, e := fmt.Sscan(command("fault-counts"), &initialDownloads, &initialMediaSends); e != nil {
		t.Fatal(e)
	}
	call(t, stdio, "relay_mutate", map[string]any{"mode": "execute", "operation_id": op["operation_id"], "plan_digest": op["plan_digest"]}, false)
	taskID := "mcp-media-" + op["operation_id"].(string)
	var diag, task map[string]any
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		// The operation and durable queue are asynchronous.
		v, e := stdio.CallTool(ctx, &mcp.CallToolParams{Name: "relay_tasks", Arguments: map[string]any{"view": "detail", "task_id": taskID}})
		if e != nil {
			t.Fatal(e)
		}
		if !v.IsError {
			b, _ := json.Marshal(v.StructuredContent)
			var result map[string]any
			if e = json.Unmarshal(b, &result); e != nil {
				t.Fatal(e)
			}
			task, _ = result["data"].(map[string]any)
			if task != nil && task["status"] == "failed" && task["queue_state"] == "completed" {
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if task == nil {
		t.Fatal("fault task not found in durable ledger")
	}
	diag = data(t, call(t, stdio, "relay_tasks", map[string]any{"view": "diagnose", "task_id": taskID}, false))
	logs := data(t, call(t, stdio, "relay_logs", map[string]any{"view": "logs", "task_id": taskID, "time_range": "1h"}, false))
	t.Logf("isolated cancellation fault: task=%v diagnosis=%v logs=%v", task, diag, logs)
	if task["status"] != "failed" || task["queue_state"] != "completed" || task["required_deliveries_complete"] != false {
		t.Fatalf("upstream cancellation stranded task or falsely claimed delivery: status=%v queue=%v required=%v", task["status"], task["queue_state"], task["required_deliveries_complete"])
	}
	foundInterrupted := false
	for _, raw := range items(t, logs) {
		item := raw.(map[string]any)
		if item["error_code"] == "download_interrupted" && item["task_id"] == taskID && item["retryable"] == false {
			foundInterrupted = true
		}
	}
	if diag["status"] != "failed" || !foundInterrupted || task["retry_count"] != float64(0) {
		t.Fatal("MCP failed to report durable download fault")
	}
	observed := data(t, call(t, stdio, "relay_mutate", map[string]any{"mode": "get_operation", "operation_id": op["operation_id"]}, false))
	outcome, _ := observed["outcome"].(map[string]any)
	if observed["state"] != "failed" || outcome["queue_state"] != "completed" || outcome["required_deliveries_complete"] != false {
		t.Fatalf("incorrect operation reconciliation: %v", observed)
	}
	call(t, stdio, "relay_mutate", map[string]any{"mode": "execute", "operation_id": op["operation_id"], "plan_digest": op["plan_digest"]}, false)
	var downloads, mediaSends int
	if _, e := fmt.Sscan(command("fault-counts"), &downloads, &mediaSends); e != nil {
		t.Fatal(e)
	}
	if downloads != initialDownloads+1 || mediaSends != initialMediaSends {
		t.Fatalf("interruption retried or published: downloads=%d media=%d", downloads-initialDownloads, mediaSends-initialMediaSends)
	}
	// The exact same settled business evidence must be visible over HTTP.
	httpDiag := data(t, call(t, httpSession, "relay_tasks", map[string]any{"view": "diagnose", "task_id": taskID}, false))
	if httpDiag["status"] != "failed" || httpDiag["correlation_id"] != diag["correlation_id"] {
		t.Fatalf("HTTP diagnosis differs from stdio: %v", httpDiag)
	}
	if path := os.Getenv("MCP_FAULT_EVIDENCE_OUT"); path != "" {
		record := command("fault-ledger")
		if !json.Valid([]byte(record)) {
			t.Fatal("fixture did not return valid synthetic ledger")
		}
		if e := os.WriteFile(path, []byte(record), 0600); e != nil {
			t.Fatal(e)
		}
	}
}
