// Package mcpapi implements a dedicated, read-only control-plane HTTP API for
// the GotoRelay MCP adapter.
//
// It is deliberately isolated from the legacy producer API (internal/server/api) and
// the panel (internal/server/ops): it owns its own listener, mux, credential and
// middleware. It supports GET only, is disabled by default and never falls
// back to loopback when its token is empty.
//
// The package does not know about tasks.Ledger, Redis or any GotoBot internal
// store. All business reads go through the restricted QueryProvider injected
// by the caller. When no provider is configured, every business endpoint
// returns 503; the API never fabricates data.
package mcpapi

import (
	"context"
	"gotobot/internal/server/mcpquery/taskread"
)

// APIVersion is the stable version tag carried in every response envelope.
const APIVersion = "mcp-v1"

// Scope names accepted by the server-side allowlist. A request never supplies
// scopes itself; the server maps its configured allowlist onto these values.
const (
	ScopeStatus    = "read:status"
	ScopeTasks     = "read:tasks"
	ScopeMonitor   = "read:monitor"
	ScopeRecording = "read:recording"
	ScopeSensitive = "read:monitor:sensitive"
	ScopeConfig    = "read:config"
	ScopeAudit     = "read:audit"
)

// Freshness distinguishes the moment the API observed the data from the data's
// own updated_at. It is never derived from an untrusted client value.
type Freshness string

const (
	FreshnessCurrent Freshness = "current"
	FreshnessStale   Freshness = "stale"
	FreshnessUnknown Freshness = "unknown"
)

// Page is a bounded, validated pagination request. Limit is always within
// [1, MaxPage]; Cursor is an opaque, server-signed value (never raw SQL/Redis).
type Page struct {
	Limit  int
	Cursor string
}

// TaskFilter is the controlled filter surface for list_tasks. It intentionally
// exposes no free-form query, host, path or header. Unknown enum values are
// rejected before reaching the provider.
type TaskFilter struct {
	SourceAlias                                                       string
	Search                                                            string
	Kind                                                              string
	Status                                                            string
	Site                                                              string
	TargetAlias                                                       string
	TimeRange                                                         string
	FailureKind                                                       string
	Origin                                                            string
	RetryableOnly, UncertainOnly, FailedOnly, ActiveOnly, FailedFirst bool
}

// QueryProvider is the only business read seam of this package. Implementations
// must return already-redacted, bounded DTOs; they must not expose paths,
// cookies, tokens, chat IDs or raw upstream errors. A nil provider disables all
// business endpoints (503).
type QueryProvider interface {
	// HealthSnapshot reports only this API's own probe state. It must not claim
	// whole-host health; callers render it with scope=api_probe_only.
	HealthSnapshot(ctx context.Context) (HealthData, error)
	// ListTasks returns a bounded page plus an optional total.
	ListTasks(ctx context.Context, filter TaskFilter, page Page) (TaskPage, error)
	// GetTask returns the summary for one task, or (nil, nil) when absent.
	GetTask(ctx context.Context, id string) (*TaskDetail, error)
	// ListReceipts returns a bounded page of per-target delivery receipts.
	ListReceipts(ctx context.Context, taskID string, page Page) (ReceiptPage, error)
	// ListMedia returns a bounded page of safe media/artifact summaries.
	ListMedia(ctx context.Context, taskID string, page Page) (MediaPage, error)
	// Overview returns aggregated task/queue counters.
	Overview(ctx context.Context) (OverviewData, error)
}

// HealthData is an API probe result, not a machine-health claim.
type HealthData struct {
	OK           bool              `json:"ok"`
	APIName      string            `json:"api"`
	ObservedAt   string            `json:"observed_at"`
	Scope        string            `json:"scope"`
	APIReachable bool              `json:"api_reachable"`
	HealthOK     bool              `json:"health_ok"`
	Dependencies map[string]string `json:"dependencies,omitempty"`
}

// Wire types are the real taskread projections, not a second HTTP-specific DTO.
type TaskSummary = taskread.TaskSummary
type TaskDetail = taskread.TaskDetail
type TaskPage = taskread.Page
type Receipt = taskread.DeliveryReceipt
type ReceiptPage = taskread.ReceiptPage
type Media = taskread.MediaArtifact
type MediaPage = taskread.MediaPage
type OverviewData = taskread.TaskOverview
