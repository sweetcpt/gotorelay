package tools

import (
	"net/http"
	"strings"
)

// Synthetic machine-API envelopes for MCP protocol tests. Fabricated values
// only; mirrors apps/mcp/testdata/fixtures exported to MCP-005.

const healthEnvelope = `{"api_version":"mcp-v1","data":{"ok":true},"observed_at":"2026-11-24T00:00:00Z","freshness":"current"}`
const taskEnvelope = `{
  "api_version":"mcp-v1",
  "data":{"task_id":"task-001","status":"succeeded","terminal":true,"required_deliveries_complete":true,"retryable":false,"failed_deliveries":0,"uncertain_deliveries":0,"pending_deliveries":0,"updated_at":"2026-11-24T00:00:00Z"},
  "observed_at":"2026-11-24T00:00:00Z","freshness":"current"
}`
const taskListEnvelope = `{"api_version":"mcp-v1","data":{"items":[{"task_id":"task-001","status":"succeeded","updated_at":"2026-11-24T00:00:00Z"}],"next_cursor":"cursor-2","limit":20,"total":1},"observed_at":"2026-11-24T00:00:00Z","freshness":"current"}`
const receiptsEnvelope = `{"api_version":"mcp-v1","data":{"items":[{"target_alias":"tgt_a1","status":"done","status_evidence":"receipt","has_receipt_id":true}],"limit":20},"observed_at":"2026-11-24T00:00:00Z","freshness":"current"}`
const mediaEnvelope = `{"api_version":"mcp-v1","data":{"items":[{"artifact_id":"art_a1","state":"ready","size_bytes":100}],"limit":20},"observed_at":"2026-11-24T00:00:00Z","freshness":"current"}`
const overviewEnvelope = `{"api_version":"mcp-v1","data":{"tasks":{"done":7,"pending":3,"failed":2},"queue_states":{"completed":9,"pending":3},"retryable":2,"media_retained":8,"cleanup_pending":1,"today_done":2,"today_failed":1,"today_basis":"created_at_local","uncertain_targets":0,"observed_at":"2026-11-24T00:00:00Z","progress_percent":null},"observed_at":"2026-11-24T00:00:00Z","freshness":"current"}`

// mockUpstream returns a handler serving all six frozen routes with synthetic
// envelopes. Unknown paths return a 404 error envelope.
func mockUpstream() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/mcp/v1/health":
			_, _ = w.Write([]byte(healthEnvelope))
		case r.URL.Path == "/api/mcp/v1/tasks":
			_, _ = w.Write([]byte(taskListEnvelope))
		case r.URL.Path == "/api/mcp/v1/overview":
			_, _ = w.Write([]byte(overviewEnvelope))
		case strings.HasSuffix(r.URL.Path, "/receipts"):
			_, _ = w.Write([]byte(receiptsEnvelope))
		case strings.HasSuffix(r.URL.Path, "/media"):
			_, _ = w.Write([]byte(mediaEnvelope))
		case strings.HasPrefix(r.URL.Path, "/api/mcp/v1/tasks/"):
			_, _ = w.Write([]byte(taskEnvelope))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"api_version":"mcp-v1","error":{"code":"NOT_FOUND","message":"no","retriable":false}}`))
		}
	}
}
