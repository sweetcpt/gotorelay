package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gotorelay/mcp/internal/config"
	"gotorelay/mcp/internal/gotobotclient"
)

func TestConsolidatedSevenToolsAndMutateConfirmGate(t *testing.T) {
	const writeTok = "fixture-write-token-for-mutate-test-0123456789"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/mcp/v1/actions/capabilities":
			if r.Header.Get("X-MCP-Write-Token") != writeTok {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"api_version":"mcp-v1","data":{"policy_version":"local-actions-v1","read_operations":true,"owner_direct_mode":true,"actions":[{"action":"submit_media","scope":"write:tasks","risk":"may_deliver","fields":["url"],"direct_allowed":false,"objects":["*"],"related":["*"],"requires_approval":false,"requires_confirm":false},{"action":"redeliver_target","scope":"write:tasks:redeliver","risk":"may_deliver","fields":["related"],"direct_allowed":false,"objects":["*"],"related":["*"],"requires_approval":false,"requires_confirm":true},{"action":"cancel_task","scope":"write:tasks","risk":"management","fields":[],"direct_allowed":false,"objects":["*"],"related":["*"],"requires_approval":false,"requires_confirm":true}]},"observed_at":"2026-12-22T00:00:00Z","freshness":"current"}`))
		case "/api/mcp/v1/actions/direct":
			if r.Header.Get("X-MCP-Write-Token") != writeTok {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			var in struct {
				Request struct {
					Action string `json:"action"`
					Object string `json:"object"`
				} `json:"request"`
				Confirm bool `json:"confirm"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			if (in.Request.Action == "redeliver_target" || in.Request.Action == "cancel_task") && !in.Confirm {
				_, _ = w.Write([]byte(`{"api_version":"mcp-v1","data":{"state":"confirmation_required","plan":{"action":"` + in.Request.Action + `","object":"` + in.Request.Object + `","scope":"write:tasks","risk":"management","revision":"r1","changes":[],"targets":[],"effect":"preview","requires_approval":false,"policy_version":"local-actions-v1"},"outcome":{"state":"blocked","error_code":"confirmation_required","evidence":"pass_confirm_true_to_execute"}},"observed_at":"2026-12-22T00:00:00Z","freshness":"current"}`))
				return
			}
			_, _ = w.Write([]byte(`{"api_version":"mcp-v1","data":{"operation_id":"op_direct_1","state":"succeeded","approval_source":"owner_direct_mode","plan":{"action":"` + in.Request.Action + `","object":"` + in.Request.Object + `","scope":"write:tasks","risk":"may_deliver","revision":"r1","changes":[],"targets":[],"effect":"applied","requires_approval":false,"policy_version":"local-actions-v1"},"outcome":{"state":"succeeded","evidence":"applied"}},"observed_at":"2026-12-22T00:00:00Z","freshness":"current"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()

	cfg, err := config.NewForTest(upstream.URL, "fixture-read-token-for-mutate-test-0123456789")
	if err != nil {
		t.Fatal(err)
	}
	cfg.WriteEnabled = true
	cfg.WriteToken = writeTok

	srv, err := NewConfiguredServer(context.Background(), gotobotclient.New(cfg))
	if err != nil {
		t.Fatalf("NewConfiguredServer failed: %v", err)
	}
	st, ct := mcp.NewInMemoryTransports()
	go func() { _ = srv.Run(context.Background(), st) }()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "mutate-test", Version: "2"}, nil).Connect(context.Background(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	// Exactly 11 tools (6 business read + 1 relay_mutate + 4 VPS ops).
	listed, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Tools) != 11 {
		t.Fatalf("expected 11 consolidated tools (6 business read + 1 write + 4 VPS ops), got %d", len(listed.Tools))
	}
	foundMutate := false
	for _, tool := range listed.Tools {
		if tool.Name == "relay_mutate" {
			foundMutate = true
		}
	}
	if !foundMutate {
		t.Fatal("relay_mutate not registered when write mode enabled")
	}

	// Routine write executes directly without confirm=true.
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "relay_mutate",
		Arguments: map[string]any{
			"action": "submit_media",
			"object": "new:media",
			"url":    "https://x.com/test/status/123",
		},
	})
	if err != nil || res.IsError {
		t.Fatalf("routine relay_mutate failed: err=%v res=%+v", err, res)
	}
	assertStructuredOK(t, res, "direct")

	// High-impact redeliver_target & cancel_task without confirm=true -> CONFIRMATION_REQUIRED.
	for _, act := range []string{"redeliver_target", "cancel_task"} {
		res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
			Name: "relay_mutate",
			Arguments: map[string]any{
				"action": act,
				"object": "task-123",
			},
		})
		if err != nil {
			t.Fatalf("%s returned protocol err: %v", act, err)
		}
		if !res.IsError {
			t.Fatalf("%s without confirm must return isError=true", act)
		}
		blob, _ := json.Marshal(res.StructuredContent)
		var out ViewOutput
		_ = json.Unmarshal(blob, &out)
		if out.OK || out.Error == nil || out.Error.Code != "CONFIRMATION_REQUIRED" || out.Data == nil {
			t.Fatalf("%s expected CONFIRMATION_REQUIRED with plan data, got %s", act, blob)
		}

		// With confirm=true -> succeeds.
		res, err = session.CallTool(context.Background(), &mcp.CallToolParams{
			Name: "relay_mutate",
			Arguments: map[string]any{
				"action":  act,
				"object":  "task-123",
				"confirm": true,
			},
		})
		if err != nil || res.IsError {
			t.Fatalf("%s with confirm=true failed: err=%v res=%+v", act, err, res)
		}
		assertStructuredOK(t, res, "direct")
	}

	// Invalid mode -> INVALID_ARGUMENT.
	res, err = session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "relay_mutate",
		Arguments: map[string]any{"mode": "bogus"},
	})
	if err != nil || !res.IsError {
		t.Fatalf("expected error on invalid mode: err=%v res=%+v", err, res)
	}
}
