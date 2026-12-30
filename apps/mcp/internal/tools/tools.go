// Package tools registers the consolidated MCP v2 tools (6 read-only tools +
// 1 unified write tool when write mode is enabled) using the official Go SDK's
// generic AddTool[In,Out].
package tools

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gotorelay/mcp/internal/gotobotclient"
	"gotorelay/mcp/internal/mcpapi"
)

// --- Unified output envelope for consolidated view tools --------------------

type ViewOutput struct {
	OK         bool              `json:"ok" jsonschema:"true when the query or action succeeded"`
	View       string            `json:"view,omitempty" jsonschema:"selected sub-view or mode"`
	Data       any               `json:"data,omitempty" jsonschema:"typed upstream payload"`
	ObservedAt string            `json:"observed_at,omitempty" jsonschema:"RFC3339 timestamp when observed"`
	Freshness  string            `json:"freshness,omitempty" jsonschema:"data freshness indicator"`
	Error      *mcpapi.SafeError `json:"error,omitempty" jsonschema:"fixed safe error; present when ok=false"`
}

func okView(view string, data any, observedAt, freshness string) (*mcp.CallToolResult, ViewOutput, error) {
	return nil, ViewOutput{
		OK:         true,
		View:       view,
		Data:       data,
		ObservedAt: observedAt,
		Freshness:  freshness,
	}, nil
}

func failView(view string, e *mcpapi.SafeError) ViewOutput {
	return ViewOutput{OK: false, View: view, Error: e}
}

func viewErrResult(view string, e *mcpapi.SafeError) (*mcp.CallToolResult, ViewOutput, error) {
	out := failView(view, e)
	blob, _ := json.Marshal(out)
	return &mcp.CallToolResult{
		IsError: true,
		Content: []mcp.Content{&mcp.TextContent{Text: string(blob)}},
	}, out, nil
}

func unsupportedViewResult(view string, allowed []string) (*mcp.CallToolResult, ViewOutput, error) {
	return viewErrResult(view, &mcpapi.SafeError{
		Code:      "INVALID_ARGUMENT",
		Message:   "unsupported view; allowed: " + strings.Join(allowed, ", "),
		Retriable: false,
	})
}

func invalidArgumentResult(view, message string) (*mcp.CallToolResult, ViewOutput, error) {
	return viewErrResult(view, &mcpapi.SafeError{Code: "INVALID_ARGUMENT", Message: message, Retriable: false})
}

func invalidEnum(field, value string, allowed []string) string {
	if value == "" {
		return ""
	}
	for _, candidate := range allowed {
		if value == candidate {
			return ""
		}
	}
	return field + " is unsupported; allowed: " + strings.Join(allowed, ", ")
}

func validateRelayLogsInput(view string, in RelayLogsInput) string {
	if view == "events" {
		if message := invalidEnum("severity", in.Severity, []string{"failed", "warning", "success"}); message != "" {
			return message
		}
		if message := invalidEnum("module", in.Module, []string{"gotobot", "tgbot", "worker", "queue", "collector", "collectors", "showroom", "streamlink", "monitor", "qqlink", "telegram", "y2a", "delivery", "download", "system", "x", "instagram", "youtube", "melink", "joylink", "tiktok", "tiktoklive", "ops", "bilibili", "acfun", "openlist", "p3", "api", "unknown"}); message != "" {
			return message
		}
		if message := invalidEnum("time_range", in.TimeRange, []string{"24h", "7d"}); message != "" {
			return message
		}
		if in.Source != "" || in.Level != "" || in.Platform != "" || in.TaskID != "" || in.SourceAlias != "" || in.CorrelationID != "" || in.EventID != "" || in.ErrorCode != "" || in.OperationID != "" {
			return "events supports only severity, module, time_range, limit and cursor filters"
		}
		return ""
	}
	if view == "diagnose_operation" {
		if strings.TrimSpace(in.OperationID) == "" {
			return "operation_id is required for diagnose_operation"
		}
		if in.Source != "" || in.Module != "" || in.Level != "" || in.Severity != "" || in.TimeRange != "" || in.Platform != "" || in.TaskID != "" || in.SourceAlias != "" || in.CorrelationID != "" || in.EventID != "" || in.ErrorCode != "" {
			return "diagnose_operation supports only operation_id"
		}
		return ""
	}
	if view == "sources" || view == "audit" {
		if in.Source != "" || in.Module != "" || in.Level != "" || in.Severity != "" || in.TimeRange != "" || in.Platform != "" || in.TaskID != "" || in.SourceAlias != "" || in.CorrelationID != "" || in.EventID != "" || in.ErrorCode != "" || in.OperationID != "" {
			return view + " does not accept diagnostic filters"
		}
		return ""
	}
	if view != "logs" && view != "errors" {
		return "unsupported view; allowed: " + strings.Join(logViews, ", ")
	}
	if message := invalidEnum("source", in.Source, []string{"ops_events", "task_ledger", "collector_state", "collector_archive", "python_monitor_status", "operation_ledger"}); message != "" {
		return message
	}
	if message := invalidEnum("module", in.Module, []string{"gotobot", "worker", "queue", "collector", "monitor", "showroom", "streamlink", "qqlink", "telegram", "y2a", "delivery", "download", "system", "x", "instagram", "youtube", "melink", "joylink", "tiktok", "tiktoklive", "ops", "bilibili", "acfun", "openlist", "p3", "api", "task", "recording", "cleanup", "archive", "operation", "unknown"}); message != "" {
		return message
	}
	if message := invalidEnum("level", in.Level, []string{"info", "warning", "error"}); message != "" {
		return message
	}
	if message := invalidEnum("time_range", in.TimeRange, []string{"15m", "1h", "6h", "24h", "7d"}); message != "" {
		return message
	}
	if message := invalidEnum("platform", in.Platform, []string{"x", "instagram", "youtube", "showroom", "streamlink", "melink", "joylink", "tiktok", "tiktoklive", "telegram", "bilibili", "acfun", "openlist", "qq", "unknown"}); message != "" {
		return message
	}
	if in.Severity != "" {
		return "severity is only supported by the events view; allowed: failed, warning, success"
	}
	return ""
}

func requiredInput(view, field, value string) string {
	if strings.TrimSpace(value) != "" {
		return ""
	}
	return field + " is required for " + view
}

func defaultView(v, fallback string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return fallback
	}
	return v
}

// readOnlyAnnotations are honest hints, never an authorization mechanism.
func readOnlyAnnotations(title string) *mcp.ToolAnnotations {
	f := false
	return &mcp.ToolAnnotations{
		Title:           title,
		ReadOnlyHint:    true,
		DestructiveHint: &f,
		IdempotentHint:  true,
		OpenWorldHint:   &f,
	}
}

// --- Consolidated read tool inputs ------------------------------------------

type RelayOverviewInput struct {
	View string `json:"view,omitempty" jsonschema:"summary (default) | health | resources | tasks | versions | release"`
}

type RelayTasksInput struct {
	View          string `json:"view,omitempty" jsonschema:"list (default) | detail | receipts | media | failures | diagnose"`
	TaskID        string `json:"task_id,omitempty" jsonschema:"business task id (required for detail, receipts, media, diagnose)"`
	SourceAlias   string `json:"source_alias,omitempty"`
	Search        string `json:"q,omitempty"`
	Site          string `json:"site,omitempty"`
	TargetAlias   string `json:"target_alias,omitempty"`
	Kind          string `json:"kind,omitempty" jsonschema:"get | tag | forward | recording"`
	Status        string `json:"status,omitempty" jsonschema:"canonical task status"`
	TimeRange     string `json:"time_range,omitempty" jsonschema:"24h | 7d | 30d"`
	FailureKind   string `json:"failure_kind,omitempty" jsonschema:"download | telegram | file_missing | uncertain | legacy_import_failed | legacy_import_unverified"`
	Origin        string `json:"origin,omitempty" jsonschema:"live | legacy_import"`
	RetryableOnly bool   `json:"retryable_only,omitempty"`
	UncertainOnly bool   `json:"uncertain_only,omitempty"`
	FailedOnly    bool   `json:"failed_only,omitempty"`
	ActiveOnly    bool   `json:"active_only,omitempty"`
	FailedFirst   bool   `json:"failed_first,omitempty"`
	Limit         int    `json:"limit,omitempty" jsonschema:"page size 1-100, default 20"`
	Cursor        string `json:"cursor,omitempty" jsonschema:"opaque server-issued cursor"`
}

type RelayMonitorInput struct {
	View        string `json:"view,omitempty" jsonschema:"status (default) | people | person | sources | catalog | config | runtime | archive | replays | replay_cache | cookies | cookie_scopes | diagnose"`
	Platform    string `json:"platform,omitempty"`
	State       string `json:"state,omitempty"`
	Status      string `json:"status,omitempty"`
	PersonAlias string `json:"person_alias,omitempty"`
	SourceAlias string `json:"source_alias,omitempty"`
	Limit       int    `json:"limit,omitempty" jsonschema:"page size 1-100, default 20"`
	Cursor      string `json:"cursor,omitempty" jsonschema:"opaque server-issued cursor"`
}

type RelayRecordingInput struct {
	View   string `json:"view,omitempty" jsonschema:"showroom_overview (default) | showroom_rooms | recorder_rooms | showroom_history | showroom_deliveries | showroom_integration | streamlink_targets | streamlink_overview"`
	Limit  int    `json:"limit,omitempty" jsonschema:"page size 1-100, default 20"`
	Cursor string `json:"cursor,omitempty" jsonschema:"opaque server-issued cursor"`
}

type RelayConfigInput struct {
	View        string `json:"view,omitempty" jsonschema:"priority (default) | accounts | targets | delivery_rules | routes | route_preview | notifications | integrations | qqlink | p3_accounts | p3_routes"`
	SourceAlias string `json:"source_alias,omitempty" jsonschema:"registered source_alias for route_preview"`
	Limit       int    `json:"limit,omitempty" jsonschema:"page size 1-100, default 20"`
	Cursor      string `json:"cursor,omitempty" jsonschema:"opaque server-issued cursor"`
}

type RelayLogsInput struct {
	View          string `json:"view,omitempty" jsonschema:"logs (default) | sources | errors | events | audit | diagnose_operation"`
	Limit         int    `json:"limit,omitempty" jsonschema:"1-100, default 20"`
	Cursor        string `json:"cursor,omitempty" jsonschema:"opaque server-issued cursor"`
	Source        string `json:"source,omitempty" jsonschema:"fixed diagnostic source name"`
	Module        string `json:"module,omitempty" jsonschema:"fixed module classification"`
	Level         string `json:"level,omitempty" jsonschema:"info | warning | error"`
	Severity      string `json:"severity,omitempty" jsonschema:"failed | warning | success (events view only)"`
	TimeRange     string `json:"time_range,omitempty" jsonschema:"15m | 1h | 6h | 24h | 7d"`
	Platform      string `json:"platform,omitempty"`
	TaskID        string `json:"task_id,omitempty"`
	SourceAlias   string `json:"source_alias,omitempty"`
	CorrelationID string `json:"correlation_id,omitempty"`
	EventID       string `json:"event_id,omitempty"`
	ErrorCode     string `json:"error_code,omitempty"`
	OperationID   string `json:"operation_id,omitempty" jsonschema:"required for diagnose_operation"`
}

var (
	overviewViews  = []string{"summary", "health", "resources", "tasks", "versions", "release"}
	taskViews      = []string{"list", "detail", "receipts", "media", "failures", "diagnose"}
	monitorViews   = []string{"status", "people", "person", "sources", "catalog", "config", "runtime", "archive", "replays", "replay_cache", "cookies", "cookie_scopes", "diagnose"}
	recordingViews = []string{"showroom_overview", "showroom_rooms", "recorder_rooms", "showroom_history", "showroom_deliveries", "showroom_integration", "streamlink_targets", "streamlink_overview"}
	configViews    = []string{"priority", "accounts", "targets", "delivery_rules", "routes", "route_preview", "notifications", "integrations", "qqlink", "p3_accounts", "p3_routes"}
	logViews       = []string{"logs", "sources", "errors", "events", "audit", "diagnose_operation"}
)

// Register adds the 6 consolidated read-only tools. No generic HTTP, shell, or
// file-access tool is registered anywhere in this adapter.
func Register(server *mcp.Server, client *gotobotclient.Client) {
	mcp.AddTool[RelayOverviewInput, ViewOutput](server, &mcp.Tool{
		Name:        "relay_overview",
		Description: "System overview, API health probe, disk/cleanup resources, aggregate task counters, component versions, and release status. Select via view: summary (default), health, resources, tasks, versions, release.",
		Annotations: readOnlyAnnotations("GotoRelay overview"),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in RelayOverviewInput) (*mcp.CallToolResult, ViewOutput, error) {
		view := defaultView(in.View, "summary")
		switch view {
		case "summary":
			return queryDomainView[mcpapi.MCPSystemView](ctx, client, view, "/api/mcp/v1/system", 0, "", nil)
		case "health":
			status, serr := client.GetSystemStatus(ctx)
			if serr != nil {
				return viewErrResult(view, serr)
			}
			return okView(view, status, status.ObservedAt, "current")
		case "resources":
			return queryDomainView[mcpapi.MCPResourceView](ctx, client, view, "/api/mcp/v1/resources", 0, "", nil)
		case "tasks":
			ov, serr := client.GetTaskOverview(ctx)
			if serr != nil {
				return viewErrResult(view, serr)
			}
			return okView(view, ov, "", "current")
		case "versions":
			r, serr := client.ComponentVersions(ctx)
			if serr != nil {
				return viewErrResult(view, serr)
			}
			return okView(view, r.Data, r.ObservedAt, r.Freshness)
		case "release":
			r, serr := client.ReleaseStatus(ctx)
			if serr != nil {
				return viewErrResult(view, serr)
			}
			return okView(view, r.Data, r.ObservedAt, r.Freshness)
		default:
			return unsupportedViewResult(view, overviewViews)
		}
	})

	mcp.AddTool[RelayTasksInput, ViewOutput](server, &mcp.Tool{
		Name:        "relay_tasks",
		Description: "Query GotoRelay tasks, detail projections, per-target delivery receipts, media lifecycle/cleanup evidence, delivery failures, and task diagnostics. Select via view: list (default), detail, receipts, media, failures, diagnose.",
		Annotations: readOnlyAnnotations("GotoRelay tasks"),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in RelayTasksInput) (*mcp.CallToolResult, ViewOutput, error) {
		view := defaultView(in.View, "list")
		if view == "detail" || view == "receipts" || view == "media" || view == "diagnose" {
			if message := requiredInput(view, "task_id", in.TaskID); message != "" {
				return invalidArgumentResult(view, message)
			}
		}
		switch view {
		case "list":
			data, serr := client.ListTasks(ctx, gotobotclient.ListTasksQuery{
				Site: in.Site, TargetAlias: in.TargetAlias, SourceAlias: in.SourceAlias, Search: in.Search,
				Kind: in.Kind, Status: in.Status, TimeRange: in.TimeRange, FailureKind: in.FailureKind, Origin: in.Origin,
				RetryableOnly: in.RetryableOnly, UncertainOnly: in.UncertainOnly, FailedOnly: in.FailedOnly,
				ActiveOnly: in.ActiveOnly, FailedFirst: in.FailedFirst, Limit: in.Limit, Cursor: in.Cursor,
			})
			if serr != nil {
				return viewErrResult(view, serr)
			}
			return okView(view, data, "", "current")
		case "detail":
			task, serr := client.GetTask(ctx, in.TaskID)
			if serr != nil {
				return viewErrResult(view, serr)
			}
			return okView(view, task, "", "current")
		case "receipts":
			data, serr := client.GetDeliveryReceipts(ctx, in.TaskID, gotobotclient.PageQuery{Limit: in.Limit, Cursor: in.Cursor})
			if serr != nil {
				return viewErrResult(view, serr)
			}
			return okView(view, data, "", "current")
		case "media":
			data, serr := client.GetMediaInfo(ctx, in.TaskID, gotobotclient.PageQuery{Limit: in.Limit, Cursor: in.Cursor})
			if serr != nil {
				return viewErrResult(view, serr)
			}
			return okView(view, data, "", "current")
		case "failures":
			return queryDomainView[mcpapi.MCPPage[mcpapi.MCPFailureView]](ctx, client, view, "/api/mcp/v1/config/failures", in.Limit, in.Cursor, nil)
		case "diagnose":
			r, serr := client.DiagnoseTask(ctx, in.TaskID)
			if serr != nil {
				return viewErrResult(view, serr)
			}
			return okView(view, r.Data, r.ObservedAt, r.Freshness)
		default:
			return unsupportedViewResult(view, taskViews)
		}
	})

	mcp.AddTool[RelayMonitorInput, ViewOutput](server, &mcp.Tool{
		Name:        "relay_monitor",
		Description: "Query collector status, people/bindings, source accounts, catalog, monitor config, runtime, archive, replay jobs/cache, cookie metadata, and source diagnostics. Select via view: status (default), people, person, sources, catalog, config, runtime, archive, replays, replay_cache, cookies, cookie_scopes, diagnose.",
		Annotations: readOnlyAnnotations("GotoRelay monitor"),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in RelayMonitorInput) (*mcp.CallToolResult, ViewOutput, error) {
		view := defaultView(in.View, "status")
		if view == "person" {
			if message := requiredInput(view, "person_alias", in.PersonAlias); message != "" {
				return invalidArgumentResult(view, message)
			}
		}
		if view == "diagnose" {
			if message := requiredInput(view, "source_alias", in.SourceAlias); message != "" {
				return invalidArgumentResult(view, message)
			}
		}
		switch view {
		case "status":
			return queryDomainView[mcpapi.MCPPage[mcpapi.CollectorStateView]](ctx, client, view, "/api/mcp/v1/monitor/status", in.Limit, in.Cursor, nil)
		case "people":
			return queryDomainView[mcpapi.MCPPage[mcpapi.PersonView]](ctx, client, view, "/api/mcp/v1/monitor/people", in.Limit, in.Cursor, map[string]string{"platform": in.Platform})
		case "person":
			return queryDomainView[mcpapi.PersonView](ctx, client, view, "/api/mcp/v1/monitor/person", 0, "", map[string]string{"person_alias": in.PersonAlias})
		case "sources":
			return queryDomainView[mcpapi.MCPPage[mcpapi.SourceAccountView]](ctx, client, view, "/api/mcp/v1/monitor/sources", in.Limit, in.Cursor, map[string]string{"platform": in.Platform, "state": in.State})
		case "catalog":
			return queryDomainView[mcpapi.MCPPage[mcpapi.MCPSourceOptionView]](ctx, client, view, "/api/mcp/v1/monitor/catalog", in.Limit, in.Cursor, map[string]string{"platform": in.Platform})
		case "config":
			return queryDomainView[mcpapi.MCPPage[mcpapi.MCPMonitorConfigView]](ctx, client, view, "/api/mcp/v1/monitor/config", in.Limit, in.Cursor, nil)
		case "runtime":
			return queryDomainView[mcpapi.MCPPage[mcpapi.MCPCollectorRuntimeView]](ctx, client, view, "/api/mcp/v1/monitor/runtime", in.Limit, in.Cursor, nil)
		case "archive":
			return queryDomainView[mcpapi.MCPPage[mcpapi.UpdateView]](ctx, client, view, "/api/mcp/v1/monitor/archive", in.Limit, in.Cursor, map[string]string{"platform": in.Platform, "status": in.Status})
		case "replays":
			return queryDomainView[mcpapi.MCPPage[mcpapi.MCPReplayView]](ctx, client, view, "/api/mcp/v1/monitor/replays", in.Limit, in.Cursor, nil)
		case "replay_cache":
			return queryDomainView[mcpapi.MCPPage[mcpapi.MCPReplayCacheView]](ctx, client, view, "/api/mcp/v1/monitor/replay-cache", in.Limit, in.Cursor, nil)
		case "cookies":
			return queryCookieView[mcpapi.MCPPage[mcpapi.MCPCookieView]](ctx, client, view, "/api/mcp/v1/monitor/cookies", in.Limit, in.Cursor)
		case "cookie_scopes":
			return queryCookieView[mcpapi.MCPPage[mcpapi.MCPCookieScopeView]](ctx, client, view, "/api/mcp/v1/monitor/cookie-scopes", in.Limit, in.Cursor)
		case "diagnose":
			r, serr := client.DiagnoseSource(ctx, in.SourceAlias)
			if serr != nil {
				return viewErrResult(view, serr)
			}
			return okView(view, r.Data, r.ObservedAt, r.Freshness)
		default:
			return unsupportedViewResult(view, monitorViews)
		}
	})

	mcp.AddTool[RelayRecordingInput, ViewOutput](server, &mcp.Tool{
		Name:        "relay_recording",
		Description: "Query SHOWROOM and Streamlink live recording overviews, observed/configured rooms, history, delivery receipts, and integration settings. Select via view: showroom_overview (default), showroom_rooms, recorder_rooms, showroom_history, showroom_deliveries, showroom_integration, streamlink_targets, streamlink_overview.",
		Annotations: readOnlyAnnotations("GotoRelay recording"),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in RelayRecordingInput) (*mcp.CallToolResult, ViewOutput, error) {
		view := defaultView(in.View, "showroom_overview")
		switch view {
		case "showroom_overview":
			return queryDomainView[mcpapi.MCPShowroomOverview](ctx, client, view, "/api/mcp/v1/recording/showroom/overview", 0, "", nil)
		case "showroom_rooms":
			return queryDomainView[mcpapi.MCPPage[mcpapi.ShowroomRoomView]](ctx, client, view, "/api/mcp/v1/recording/showroom/observed-rooms", in.Limit, in.Cursor, nil)
		case "recorder_rooms":
			return queryDomainView[mcpapi.MCPPage[string]](ctx, client, view, "/api/mcp/v1/recording/showroom/configured-rooms", in.Limit, in.Cursor, nil)
		case "showroom_history":
			return queryDomainView[mcpapi.MCPPage[mcpapi.MCPShowroomHistoryItem]](ctx, client, view, "/api/mcp/v1/recording/showroom/history", in.Limit, in.Cursor, nil)
		case "showroom_deliveries":
			return queryDomainView[mcpapi.MCPPage[mcpapi.ShowroomDeliveryView]](ctx, client, view, "/api/mcp/v1/recording/showroom/deliveries", in.Limit, in.Cursor, nil)
		case "showroom_integration":
			return queryDomainView[mcpapi.RecordingIntegrationView](ctx, client, view, "/api/mcp/v1/recording/showroom/integration", 0, "", nil)
		case "streamlink_targets":
			return queryDomainView[mcpapi.MCPPage[mcpapi.StreamlinkTargetView]](ctx, client, view, "/api/mcp/v1/recording/streamlink/targets", in.Limit, in.Cursor, nil)
		case "streamlink_overview":
			return queryDomainView[mcpapi.MCPStreamlinkOverview](ctx, client, view, "/api/mcp/v1/recording/streamlink/overview", 0, "", nil)
		default:
			return unsupportedViewResult(view, recordingViews)
		}
	})

	mcp.AddTool[RelayConfigInput, ViewOutput](server, &mcp.Tool{
		Name:        "relay_config",
		Description: "Query upload priority, accounts, delivery targets, delivery rules, routes, route previews, notification rules, integrations, QQ Link, and P3 recording upload config. Select via view: priority (default), accounts, targets, delivery_rules, routes, route_preview, notifications, integrations, qqlink, p3_accounts, p3_routes.",
		Annotations: readOnlyAnnotations("GotoRelay config"),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in RelayConfigInput) (*mcp.CallToolResult, ViewOutput, error) {
		view := defaultView(in.View, "priority")
		if view == "route_preview" {
			if message := requiredInput(view, "source_alias", in.SourceAlias); message != "" {
				return invalidArgumentResult(view, message)
			}
		}
		switch view {
		case "priority":
			return queryDomainView[mcpapi.MCPPriorityView](ctx, client, view, "/api/mcp/v1/config/priority", 0, "", nil)
		case "accounts":
			return queryDomainView[mcpapi.MCPPage[mcpapi.MCPAccountView]](ctx, client, view, "/api/mcp/v1/config/accounts", in.Limit, in.Cursor, nil)
		case "targets":
			return queryDomainView[mcpapi.MCPPage[mcpapi.MCPTargetView]](ctx, client, view, "/api/mcp/v1/config/targets", in.Limit, in.Cursor, nil)
		case "delivery_rules":
			return queryDomainView[mcpapi.MCPPage[mcpapi.MCPDeliveryRuleView]](ctx, client, view, "/api/mcp/v1/config/delivery-rules", in.Limit, in.Cursor, nil)
		case "routes":
			return queryDomainView[mcpapi.MCPPage[mcpapi.MCPRouteView]](ctx, client, view, "/api/mcp/v1/config/routes", in.Limit, in.Cursor, nil)
		case "route_preview":
			return queryDomainView[mcpapi.MCPRoutePreview](ctx, client, view, "/api/mcp/v1/config/route-preview", 0, "", map[string]string{"source_alias": in.SourceAlias})
		case "notifications":
			return queryDomainView[mcpapi.MCPPage[mcpapi.MCPNotificationView]](ctx, client, view, "/api/mcp/v1/config/notifications", in.Limit, in.Cursor, nil)
		case "integrations":
			return queryDomainView[mcpapi.MCPPage[mcpapi.MCPIntegrationView]](ctx, client, view, "/api/mcp/v1/config/integrations", in.Limit, in.Cursor, nil)
		case "qqlink":
			return queryDomainView[mcpapi.MCPQQView](ctx, client, view, "/api/mcp/v1/config/qq-link", in.Limit, in.Cursor, nil)
		case "p3_accounts":
			return queryDomainView[mcpapi.MCPPage[mcpapi.MCPP3AccountView]](ctx, client, view, "/api/mcp/v1/config/p3/accounts", in.Limit, in.Cursor, nil)
		case "p3_routes":
			return queryDomainView[mcpapi.MCPPage[mcpapi.MCPP3RouteView]](ctx, client, view, "/api/mcp/v1/config/p3/routes", in.Limit, in.Cursor, nil)
		default:
			return unsupportedViewResult(view, configViews)
		}
	})

	mcp.AddTool[RelayLogsInput, ViewOutput](server, &mcp.Tool{
		Name:        "relay_logs",
		Description: "Query structured diagnostic logs, log sources, error summaries, recent events, management audit summaries, and operation diagnostics. Select via view: logs (default), sources, errors, events, audit, diagnose_operation.",
		Annotations: readOnlyAnnotations("GotoRelay logs & diagnostics"),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in RelayLogsInput) (*mcp.CallToolResult, ViewOutput, error) {
		view := defaultView(in.View, "logs")
		if message := validateRelayLogsInput(view, in); message != "" {
			return invalidArgumentResult(view, message)
		}
		dq := gotobotclient.DiagnosticQuery{
			Limit: in.Limit, Cursor: in.Cursor, Source: in.Source, Module: in.Module, Level: in.Level,
			TimeRange: in.TimeRange, Platform: in.Platform, TaskID: in.TaskID, SourceAlias: in.SourceAlias,
			CorrelationID: in.CorrelationID, EventID: in.EventID, ErrorCode: in.ErrorCode, OperationID: in.OperationID,
		}
		switch view {
		case "logs":
			r, serr := client.QueryLogs(ctx, dq)
			if serr != nil {
				return viewErrResult(view, serr)
			}
			return okView(view, r.Data, r.ObservedAt, r.Freshness)
		case "sources":
			r, serr := client.DiagnosticSources(ctx)
			if serr != nil {
				return viewErrResult(view, serr)
			}
			return okView(view, r.Data, r.ObservedAt, r.Freshness)
		case "errors":
			r, serr := client.ErrorSummary(ctx, dq)
			if serr != nil {
				return viewErrResult(view, serr)
			}
			return okView(view, r.Data, r.ObservedAt, r.Freshness)
		case "events":
			return queryDomainView[mcpapi.MCPPage[mcpapi.MCPEventView]](ctx, client, view, "/api/mcp/v1/events", in.Limit, in.Cursor, map[string]string{
				"severity": in.Severity, "module": in.Module, "time_range": in.TimeRange,
			})
		case "audit":
			return queryDomainView[mcpapi.MCPPage[mcpapi.MCPAuditView]](ctx, client, view, "/api/mcp/v1/audit", in.Limit, in.Cursor, nil)
		case "diagnose_operation":
			r, serr := client.DiagnoseOperation(ctx, in.OperationID)
			if serr != nil {
				return viewErrResult(view, serr)
			}
			return okView(view, r.Data, r.ObservedAt, r.Freshness)
		default:
			return unsupportedViewResult(view, logViews)
		}
	})
	registerVPSMonitorTool(server, client)
}

// DescribeErr is kept as a small helper for tests/logging that need a fixed,
// non-sensitive one-line description of a safe error.
func DescribeErr(e *mcpapi.SafeError) string {
	if e == nil {
		return ""
	}
	return strings.TrimSpace(e.Code + ": " + e.Message)
}
