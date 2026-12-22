package mcpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"gotobot/internal/server/mcpaction"
)

type directRouteFixture struct{}

func (directRouteFixture) Supports(a string) bool {
	return a == "rename_person" || a == "cancel_task"
}

func (directRouteFixture) Preview(_ context.Context, r mcpaction.Request) (mcpaction.Plan, error) {
	return mcpaction.Plan{Action: r.Action, Object: r.Object, Revision: "r1", Effect: "fixture"}, nil
}

func (directRouteFixture) Apply(_ context.Context, r mcpaction.Request, _ mcpaction.Plan, _ string) (mcpaction.Outcome, error) {
	return mcpaction.Outcome{State: "succeeded", Object: r.Object, Evidence: "done"}, nil
}

func TestActionDirectRouteWithoutApprovalToken(t *testing.T) {
	svc, err := mcpaction.Open(mcpaction.Config{
		Path:            filepath.Join(t.TempDir(), "ops.json"),
		Owner:           "owner",
		Node:            "node",
		Identity:        "operator",
		CredentialID:    strings.Repeat("c", 64),
		Key:             []byte(strings.Repeat("k", 32)),
		Scopes:          []string{mcpaction.ScopeOperations, mcpaction.ScopeMonitor, mcpaction.ScopeTask},
		OwnerDirectMode: true,
		Backend:         directRouteFixture{},
	})
	if err != nil {
		t.Fatalf("open action service: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	srv, err := New(Config{
		Token:           "read-" + strings.Repeat("a", 32),
		AllowedScopes:   []string{ScopeStatus},
		Owner:           "owner",
		Node:            "node",
		Actions:         svc,
		WriteToken:      "write-" + strings.Repeat("b", 32),
		OwnerDirectMode: true,
	})
	if err != nil {
		t.Fatalf("mcpapi.New in owner direct mode without approval token: %v", err)
	}

	callDirect := func(body map[string]any) (int, map[string]any) {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8767/api/mcp/v1/actions/direct", bytes.NewReader(raw))
		req.RemoteAddr = "127.0.0.1:43210"
		req.Host = "127.0.0.1:8767"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-MCP-Write-Token", "write-" + strings.Repeat("b", 32))
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		var resp map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		return rec.Code, resp
	}

	// Routine write executes directly.
	code, resp := callDirect(map[string]any{
		"request": map[string]any{"action": "rename_person", "object": "per_1", "name": "Alice"},
	})
	if code != 200 {
		t.Fatalf("expected 200 for routine direct action, got %d body=%v", code, resp)
	}
	data := resp["data"].(map[string]any)
	if data["state"] != "succeeded" {
		t.Fatalf("expected state=succeeded, got %v", data["state"])
	}

	// cancel_task without confirm -> confirmation_required.
	code, resp = callDirect(map[string]any{
		"request": map[string]any{"action": "cancel_task", "object": "task_1"},
	})
	if code != 200 {
		t.Fatalf("expected 200 for cancel_task preview, got %d body=%v", code, resp)
	}
	data = resp["data"].(map[string]any)
	if data["state"] != "confirmation_required" {
		t.Fatalf("expected state=confirmation_required, got %v", data["state"])
	}

	// cancel_task with confirm=true -> succeeded.
	code, resp = callDirect(map[string]any{
		"request": map[string]any{"action": "cancel_task", "object": "task_1"},
		"confirm": true,
	})
	if code != 200 {
		t.Fatalf("expected 200 for confirmed cancel_task, got %d body=%v", code, resp)
	}
	data = resp["data"].(map[string]any)
	if data["state"] != "succeeded" {
		t.Fatalf("expected state=succeeded, got %v", data["state"])
	}
}
