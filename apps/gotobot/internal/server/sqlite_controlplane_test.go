package server

import (
	"context"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gotobot/internal/server/api"
	"gotobot/internal/server/mcpapi"
	"gotobot/internal/server/ops"
	"gotobot/internal/store"
	"gotobot/internal/scheduler/tasks"
)

func TestMCPBindConflictReleasesBothPrimaryListeners(t *testing.T) {
	cfg := mcpTestConfig(true)
	cfg.APIListen, cfg.OpsUIListen = freeLoopbackAddr(t), freeLoopbackAddr(t)
	var release func()
	cfg.MCPListen, release = occupiedLoopbackAddr(t)
	defer release()

	control, err := Bind(cfg, &http.Server{}, http.NewServeMux(), nil)
	if control != nil || err == nil || !strings.Contains(err.Error(), "MCP API listener") {
		t.Fatalf("occupied MCP address: control=%v error=%v", control != nil, err)
	}
	for _, address := range []string{cfg.APIListen, cfg.OpsUIListen} {
		ln, err := net.Listen("tcp", address)
		if err != nil {
			t.Fatalf("primary listener was leaked: %v", err)
		}
		_ = ln.Close()
	}
}

func TestControlPlaneReadsOneSQLiteTaskAndItsReceipt(t *testing.T) {
	root := t.TempDir()
	db, err := store.OpenRuntime(t.Context(), filepath.Join(root, "runtime.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ledger, err := tasks.NewSQLiteLedger(db)
	if err != nil {
		t.Fatal(err)
	}
	manager, err := ops.NewManager(filepath.Join(root, "targets.json"), filepath.Join(root, "routes.json"), filepath.Join(root, "audit.json"))
	if err != nil {
		t.Fatal(err)
	}
	panel := ops.NewDashboard(nil, "")
	panel.SetAdmin(manager, ledger, nil)
	ui := http.NewServeMux()
	panel.Register(ui)

	cfg := mcpTestConfig(true)
	cfg.APIListen, cfg.OpsUIListen = "127.0.0.1:0", "127.0.0.1:0"
	provider, err := mcpapi.NewBusinessProvider(ledger, panel, cfg.MCPToken, strings.Repeat("r", 40), cfg.MCPOwner, cfg.MCPNode)
	if err != nil {
		t.Fatal(err)
	}
	control, err := Bind(cfg, api.New(nil, nil, nil, ledger, "producer-fixture", nil).HTTPServer(), ui, provider)
	if err != nil {
		t.Fatal(err)
	}
	defer control.Close()
	control.Serve()

	now := time.Now().UTC()
	task := tasks.Task{
		ID: "sqlite-shared", Kind: tasks.KindForward, Status: tasks.StatusPending, Text: "fixture",
		Source:     tasks.RouteSource{Site: "x", Account: "fixture", ContentID: "sqlite-shared"},
		ProducerID: "server-test", ExternalKey: "sqlite-shared", PayloadClass: tasks.PayloadText,
		Deliveries: []tasks.Delivery{{TargetID: "telegram:fixture", Platform: tasks.PlatformTelegram, Required: true, Status: tasks.DeliveryUncertain, UpdatedAt: now}},
		CreatedAt:  now, UpdatedAt: now,
	}
	if _, _, err := ledger.CreateOrGet(tasks.RecordForTask(task, "server-test", true)); err != nil {
		t.Fatal(err)
	}

	check := func(listener int, path, header, token, expected string, status int) {
		t.Helper()
		client := &http.Client{Timeout: 2 * time.Second}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+control.endpoints[listener].listener.Addr().String()+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if header != "" {
			req.Header.Set(header, token)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if err != nil || resp.StatusCode != status || !strings.Contains(string(body), expected) {
			t.Fatalf("%s: got status %d, want %d and %q: %s (%v)", path, resp.StatusCode, status, expected, body, err)
		}
	}

	check(0, "/tasks/sqlite-shared", "X-Auth-Token", "producer-fixture", "sqlite-shared", http.StatusOK)
	check(1, "/api/tasks/sqlite-shared", "", "", "uncertain", http.StatusOK)
	check(2, "/api/mcp/v1/tasks/sqlite-shared/receipts", "X-MCP-Token", "producer-fixture", "", http.StatusUnauthorized)
	check(2, "/api/mcp/v1/tasks/sqlite-shared/receipts", "X-MCP-Token", cfg.MCPToken, "uncertain", http.StatusOK)
	shutdown, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := control.Shutdown(shutdown); err != nil {
		t.Fatal(err)
	}
	control.wg.Wait()
}
