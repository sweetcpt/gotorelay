// Package poc validates the frozen six-route machine API contract and the
// generated typed client (A-vs-C comparison). Build-time artifact only: nothing
// here is linked into the MCP runtime (HANDOFF.md second batch).
package poc

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"

	"gotorelay/mcp/poc/generated"
)

const healthEnvelope = `{"api_version":"mcp-v1","data":{"ok":true},"observed_at":"2026-11-24T00:00:00Z","freshness":"current"}`
const taskEnvelope = `{"api_version":"mcp-v1","data":{"task_id":"task-001","status":"succeeded","terminal":true,"required_deliveries_complete":true,"retryable":false,"failed_deliveries":0,"uncertain_deliveries":0,"pending_deliveries":0,"updated_at":"2026-11-24T00:00:00Z"},"observed_at":"2026-11-24T00:00:00Z","freshness":"current"}`

func TestFrozenSpecValid(t *testing.T) {
	loader := openapi3.NewLoader()
	loader.IsExternalRefsAllowed = false
	doc, err := loader.LoadFromFile("../spec/gotobot-curated.v2-archived.yaml")
	if err != nil {
		t.Fatalf("load frozen spec: %v", err)
	}
	if err := doc.Validate(context.Background()); err != nil {
		t.Fatalf("validate frozen spec: %v", err)
	}
	paths := doc.Paths.Map()
	if len(paths) != 6 {
		t.Fatalf("expected 6 frozen paths, got %d", len(paths))
	}
	want := map[string]bool{
		"getSystemStatus": false, "listTasks": false, "getTask": false,
		"getDeliveryReceipts": false, "getMediaInfo": false, "getTaskOverview": false,
	}
	for _, item := range paths {
		for _, op := range []*openapi3.Operation{item.Get, item.Post, item.Put, item.Delete} {
			if op == nil {
				continue
			}
			if _, ok := want[op.OperationID]; !ok {
				t.Fatalf("unapproved operation in frozen spec: %s", op.OperationID)
			}
			want[op.OperationID] = true
			if op.Extensions["x-mcp"] == nil {
				t.Errorf("operation %s missing x-mcp extension", op.OperationID)
			}
		}
	}
	for id, seen := range want {
		if !seen {
			t.Errorf("required operation missing: %s", id)
		}
	}
	// The frozen spec must require X-MCP-Token security.
	if doc.Components.SecuritySchemes["MCPToken"] == nil {
		t.Fatal("frozen spec missing MCPToken (X-MCP-Token) security scheme")
	}
}

// TestGeneratedClientAgainstMock drives all six generated methods against a
// loopback mock that returns the unified envelope.
func TestGeneratedClientAgainstMock(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if got := r.Header.Get("X-MCP-Token"); got != "synthetic" {
			t.Errorf("expected X-MCP-Token=synthetic, got %q", got)
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/health"):
			_, _ = w.Write([]byte(healthEnvelope))
		case strings.HasSuffix(r.URL.Path, "/overview"):
			_, _ = w.Write([]byte(`{"api_version":"mcp-v1","data":{"total_tasks":3,"active_tasks":1},"observed_at":"2026-11-24T00:00:00Z","freshness":"current"}`))
		case strings.HasSuffix(r.URL.Path, "/receipts"):
			_, _ = w.Write([]byte(`{"api_version":"mcp-v1","data":{"items":[{"target_alias":"tgt_a","status":"done","status_evidence":"receipt","has_receipt_id":true}],"limit":20},"observed_at":"2026-11-24T00:00:00Z","freshness":"current"}`))
		case strings.HasSuffix(r.URL.Path, "/media"):
			_, _ = w.Write([]byte(`{"api_version":"mcp-v1","data":{"items":[{"artifact_id":"art_a","state":"ready","size_bytes":100}],"limit":20},"observed_at":"2026-11-24T00:00:00Z","freshness":"current"}`))
		case r.URL.Path == "/api/mcp/v1/tasks":
			_, _ = w.Write([]byte(`{"api_version":"mcp-v1","data":{"items":[{"task_id":"task-001","status":"succeeded","updated_at":"2026-11-24T00:00:00Z","deliveries":{"total":1,"done":1}}],"limit":20},"observed_at":"2026-11-24T00:00:00Z","freshness":"current"}`))
		default: // /api/mcp/v1/tasks/{id}
			_, _ = w.Write([]byte(taskEnvelope))
		}
	}))
	defer srv.Close()

	client, err := generated.NewClientWithResponses(srv.URL,
		func(c *generated.Client) error {
			c.RequestEditors = append(c.RequestEditors, func(ctx context.Context, req *http.Request) error {
				req.Header.Set("X-MCP-Token", "synthetic")
				return nil
			})
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}

	hres, err := client.GetSystemStatusWithResponse(context.Background())
	if err != nil || hres.JSON200 == nil || hres.JSON200.Data.Ok == nil || !*hres.JSON200.Data.Ok {
		t.Fatalf("get_system_status failed: err=%v res=%+v", err, hres)
	}
	tres, err := client.GetTaskWithResponse(context.Background(), "task-001")
	if err != nil || tres.JSON200 == nil || tres.JSON200.Data.TaskId != "task-001" {
		b, _ := json.Marshal(tres)
		t.Fatalf("get_task failed: err=%v res=%s", err, b)
	}
	lres, err := client.ListTasksWithResponse(context.Background(), &generated.ListTasksParams{})
	if err != nil || lres.JSON200 == nil || len(lres.JSON200.Data.Items) != 1 {
		t.Fatalf("list_tasks failed: err=%v res=%+v", err, lres)
	}
	rres, err := client.GetDeliveryReceiptsWithResponse(context.Background(), "task-001", &generated.GetDeliveryReceiptsParams{})
	if err != nil || rres.JSON200 == nil || len(rres.JSON200.Data.Items) != 1 {
		t.Fatalf("get_delivery_receipts failed: err=%v res=%+v", err, rres)
	}
	mres, err := client.GetMediaInfoWithResponse(context.Background(), "task-001", &generated.GetMediaInfoParams{})
	if err != nil || mres.JSON200 == nil || len(mres.JSON200.Data.Items) != 1 {
		t.Fatalf("get_media_info failed: err=%v res=%+v", err, mres)
	}
	ores, err := client.GetTaskOverviewWithResponse(context.Background())
	if err != nil || ores.JSON200 == nil || ores.JSON200.Data.TotalTasks == nil || *ores.JSON200.Data.TotalTasks != 3 {
		t.Fatalf("get_task_overview failed: err=%v res=%+v", err, ores)
	}
}
