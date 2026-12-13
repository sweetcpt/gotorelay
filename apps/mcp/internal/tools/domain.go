package tools

import (
	"context"
	"encoding/json"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"gotorelay/mcp/internal/gotobotclient"
	"gotorelay/mcp/internal/mcpapi"
)

type DomainPageInput struct {
	Limit  int    `json:"limit,omitempty" jsonschema:"1-100, default 20"`
	Cursor string `json:"cursor,omitempty" jsonschema:"opaque cursor"`
}
type DomainEventInput struct {
	DomainPageInput
	Severity  string `json:"severity,omitempty"`
	Module    string `json:"module,omitempty"`
	TimeRange string `json:"time_range,omitempty"`
}
type DomainPlatformInput struct {
	DomainPageInput
	Platform string `json:"platform,omitempty"`
}
type DomainStateInput struct {
	DomainPlatformInput
	State string `json:"state,omitempty"`
}
type DomainStatusInput struct {
	DomainPlatformInput
	Status string `json:"status,omitempty"`
}
type PersonAliasInput struct {
	PersonAlias string `json:"person_alias"`
}
type SourceAliasInput struct {
	SourceAlias string `json:"source_alias"`
}
type DomainOutput[T any] struct {
	OK         bool              `json:"ok"`
	Data       *T                `json:"data,omitempty"`
	ObservedAt string            `json:"observed_at,omitempty"`
	Freshness  string            `json:"freshness,omitempty"`
	Error      *mcpapi.SafeError `json:"error,omitempty"`
}

func registerDomain[I, T any](server *mcp.Server, c *gotobotclient.Client, name, path, desc string, params func(I) (int, string, map[string]string)) {
	mcp.AddTool[I, DomainOutput[T]](server, &mcp.Tool{Name: name, Description: desc, Annotations: readOnlyAnnotations(name)}, func(ctx context.Context, _ *mcp.CallToolRequest, in I) (*mcp.CallToolResult, DomainOutput[T], error) {
		l, cur, f := params(in)
		r, e := gotobotclient.QueryDomain[T](ctx, c, path, l, cur, f)
		if e != nil {
			if e.Code == "FORBIDDEN" && (name == "get_cookie_health" || name == "list_cookie_scopes") {
				e = &mcpapi.SafeError{Code: e.Code, Message: "Cookie metadata requires read:monitor:sensitive in GotoBot mcp_scopes"}
			}
			out := DomainOutput[T]{Error: e}
			b, _ := json.Marshal(out)
			return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}, out, nil
		}
		return nil, DomainOutput[T]{OK: true, Data: r.Data, ObservedAt: r.ObservedAt, Freshness: r.Freshness}, nil
	})
}
func registerDomainTools(server *mcp.Server, c *gotobotclient.Client) {
	registerDomain[StatusInput, mcpapi.MCPSystemView](server, c, "get_system_overview", "/api/mcp/v1/system", "System component configuration, tasks, routes and runtime availability.", func(in StatusInput) (int, string, map[string]string) { return 0, "", nil })
	registerDomain[StatusInput, mcpapi.MCPResourceView](server, c, "get_resource_summary", "/api/mcp/v1/resources", "Disk capacity and cleanup thresholds from the real resource projection.", func(in StatusInput) (int, string, map[string]string) { return 0, "", nil })
	registerDomain[DomainEventInput, mcpapi.MCPPage[mcpapi.MCPEventView]](server, c, "get_recent_events", "/api/mcp/v1/events", "Filter real events by severity, module and time range.", func(in DomainEventInput) (int, string, map[string]string) {
		return in.Limit, in.Cursor, map[string]string{"severity": in.Severity, "module": in.Module, "time_range": in.TimeRange}
	})
	registerDomain[DomainPageInput, mcpapi.MCPPage[mcpapi.MCPAuditView]](server, c, "get_audit_summary", "/api/mcp/v1/audit", "Management audit classifications, without credentials or raw text.", func(in DomainPageInput) (int, string, map[string]string) { return in.Limit, in.Cursor, nil })
	registerDomain[DomainPlatformInput, mcpapi.MCPPage[mcpapi.PersonView]](server, c, "list_people", "/api/mcp/v1/monitor/people", "People and their platform bindings, safe public handles and aliases.", func(in DomainPlatformInput) (int, string, map[string]string) {
		return in.Limit, in.Cursor, map[string]string{"platform": in.Platform}
	})
	registerDomain[PersonAliasInput, mcpapi.PersonView](server, c, "get_person", "/api/mcp/v1/monitor/person", "Person detail by returned person_alias.", func(in PersonAliasInput) (int, string, map[string]string) {
		return 0, "", map[string]string{"person_alias": in.PersonAlias}
	})
	registerDomain[DomainStateInput, mcpapi.MCPPage[mcpapi.SourceAccountView]](server, c, "list_sources", "/api/mcp/v1/monitor/sources", "Source registry accounts and configuration state.", func(in DomainStateInput) (int, string, map[string]string) {
		return in.Limit, in.Cursor, map[string]string{"platform": in.Platform, "state": in.State}
	})
	registerDomain[DomainPlatformInput, mcpapi.MCPPage[mcpapi.MCPSourceOptionView]](server, c, "list_monitored_accounts", "/api/mcp/v1/monitor/catalog", "Source catalog, bindings, conflicts and public account identity.", func(in DomainPlatformInput) (int, string, map[string]string) {
		return in.Limit, in.Cursor, map[string]string{"platform": in.Platform}
	})
	registerDomain[DomainPageInput, mcpapi.MCPPage[mcpapi.MCPMonitorConfigView]](server, c, "get_monitor_config", "/api/mcp/v1/monitor/config", "X, Instagram and YouTube monitor configuration, not evidence of collection.", func(in DomainPageInput) (int, string, map[string]string) { return in.Limit, in.Cursor, nil })
	registerDomain[DomainPageInput, mcpapi.MCPPage[mcpapi.CollectorStateView]](server, c, "get_collector_status", "/api/mcp/v1/monitor/status", "Real persisted collector status, latest success and failure evidence.", func(in DomainPageInput) (int, string, map[string]string) { return in.Limit, in.Cursor, nil })
	registerDomain[DomainPageInput, mcpapi.MCPPage[mcpapi.MCPCollectorRuntimeView]](server, c, "get_collector_runtime", "/api/mcp/v1/monitor/runtime", "Configured and paused Go collector runtime.", func(in DomainPageInput) (int, string, map[string]string) { return in.Limit, in.Cursor, nil })
	registerDomain[DomainStatusInput, mcpapi.MCPPage[mcpapi.UpdateView]](server, c, "list_collector_archive", "/api/mcp/v1/monitor/archive", "Bounded collected archive records and safe task links.", func(in DomainStatusInput) (int, string, map[string]string) {
		return in.Limit, in.Cursor, map[string]string{"platform": in.Platform, "status": in.Status}
	})
	registerDomain[DomainPageInput, mcpapi.MCPPage[mcpapi.MCPReplayView]](server, c, "list_replay_jobs", "/api/mcp/v1/monitor/replays", "Replay jobs and actual counters; never starts or resumes jobs.", func(in DomainPageInput) (int, string, map[string]string) { return in.Limit, in.Cursor, nil })
	registerDomain[DomainPageInput, mcpapi.MCPPage[mcpapi.MCPReplayCacheView]](server, c, "list_replay_cache", "/api/mcp/v1/monitor/replay-cache", "Existing replay cache summaries.", func(in DomainPageInput) (int, string, map[string]string) { return in.Limit, in.Cursor, nil })
	registerDomain[DomainPageInput, mcpapi.MCPPage[mcpapi.MCPCookieView]](server, c, "get_cookie_health", "/api/mcp/v1/monitor/cookies", "Credential slot metadata and usage evidence; no credential content.", func(in DomainPageInput) (int, string, map[string]string) { return in.Limit, in.Cursor, nil })
	registerDomain[DomainPageInput, mcpapi.MCPPage[mcpapi.MCPCookieScopeView]](server, c, "list_cookie_scopes", "/api/mcp/v1/monitor/cookie-scopes", "Cookie assignment scopes without raw private identifiers.", func(in DomainPageInput) (int, string, map[string]string) { return in.Limit, in.Cursor, nil })
	registerDomain[StatusInput, mcpapi.MCPShowroomOverview](server, c, "get_showroom_overview", "/api/mcp/v1/recording/showroom/overview", "SHOWROOM snapshot and today coverage. Live now remains unknown.", func(in StatusInput) (int, string, map[string]string) { return 0, "", nil })
	registerDomain[DomainPageInput, mcpapi.MCPPage[mcpapi.ShowroomRoomView]](server, c, "list_showroom_rooms", "/api/mcp/v1/recording/showroom/observed-rooms", "Recorder-observed room state; not a live assertion.", func(in DomainPageInput) (int, string, map[string]string) { return in.Limit, in.Cursor, nil })
	registerDomain[DomainPageInput, mcpapi.MCPPage[string]](server, c, "list_recorder_rooms", "/api/mcp/v1/recording/showroom/configured-rooms", "Configured recorder room aliases, not proof of current recording.", func(in DomainPageInput) (int, string, map[string]string) { return in.Limit, in.Cursor, nil })
	registerDomain[DomainPageInput, mcpapi.MCPPage[mcpapi.MCPShowroomHistoryItem]](server, c, "list_showroom_history", "/api/mcp/v1/recording/showroom/history", "Existing room downloads/events and recent recorder evidence.", func(in DomainPageInput) (int, string, map[string]string) { return in.Limit, in.Cursor, nil })
	registerDomain[DomainPageInput, mcpapi.MCPPage[mcpapi.ShowroomDeliveryView]](server, c, "get_showroom_delivery_status", "/api/mcp/v1/recording/showroom/deliveries", "Separate Bilibili, Telegram and OpenList receipt evidence.", func(in DomainPageInput) (int, string, map[string]string) { return in.Limit, in.Cursor, nil })
	registerDomain[DomainPageInput, mcpapi.MCPPage[mcpapi.StreamlinkTargetView]](server, c, "get_streamlink_status", "/api/mcp/v1/recording/streamlink/targets", "Independent Streamlink configuration and recorder/cleanup state.", func(in DomainPageInput) (int, string, map[string]string) { return in.Limit, in.Cursor, nil })
	registerDomain[StatusInput, mcpapi.MCPStreamlinkOverview](server, c, "get_streamlink_overview", "/api/mcp/v1/recording/streamlink/overview", "Streamlink switch, poll interval, concurrency and status freshness.", func(in StatusInput) (int, string, map[string]string) { return 0, "", nil })
	registerDomain[StatusInput, mcpapi.RecordingIntegrationView](server, c, "get_showroom_integration", "/api/mcp/v1/recording/showroom/integration", "Existing SHOWROOM integration configuration.", func(in StatusInput) (int, string, map[string]string) { return 0, "", nil })
	registerDomain[DomainPageInput, mcpapi.MCPPage[mcpapi.MCPAccountView]](server, c, "list_upload_accounts", "/api/mcp/v1/config/accounts", "Account inventory and local format/status evidence, not verified health.", func(in DomainPageInput) (int, string, map[string]string) { return in.Limit, in.Cursor, nil })
	registerDomain[DomainPageInput, mcpapi.MCPPage[mcpapi.MCPTargetView]](server, c, "list_delivery_targets", "/api/mcp/v1/config/targets", "Delivery target inventory, aliases and validation metadata.", func(in DomainPageInput) (int, string, map[string]string) { return in.Limit, in.Cursor, nil })
	registerDomain[DomainPageInput, mcpapi.MCPPage[mcpapi.MCPFailureView]](server, c, "get_delivery_failures", "/api/mcp/v1/config/failures", "Account failure events plus, with read:tasks, current ledger failures per target or task. Counts evidence rows, not unique tasks.", func(in DomainPageInput) (int, string, map[string]string) { return in.Limit, in.Cursor, nil })
	registerDomain[DomainPageInput, mcpapi.MCPPage[mcpapi.MCPDeliveryRuleView]](server, c, "list_delivery_rules", "/api/mcp/v1/config/delivery-rules", "Safe source-room-person delivery rule configuration.", func(in DomainPageInput) (int, string, map[string]string) { return in.Limit, in.Cursor, nil })
	registerDomain[DomainPageInput, mcpapi.MCPPage[mcpapi.MCPRouteView]](server, c, "list_delivery_routes", "/api/mcp/v1/config/routes", "Legacy route rules and safe target aliases.", func(in DomainPageInput) (int, string, map[string]string) { return in.Limit, in.Cursor, nil })
	registerDomain[SourceAliasInput, mcpapi.MCPRoutePreview](server, c, "preview_route", "/api/mcp/v1/config/route-preview", "Pure route calculation for a registered source_alias; no delivery.", func(in SourceAliasInput) (int, string, map[string]string) {
		return 0, "", map[string]string{"source_alias": in.SourceAlias}
	})
	registerDomain[DomainPageInput, mcpapi.MCPPage[mcpapi.MCPNotificationView]](server, c, "list_notification_rules", "/api/mcp/v1/config/notifications", "Configured notification rules and targets.", func(in DomainPageInput) (int, string, map[string]string) { return in.Limit, in.Cursor, nil })
	registerDomain[DomainPageInput, mcpapi.MCPPage[mcpapi.MCPIntegrationView]](server, c, "list_integrations", "/api/mcp/v1/config/integrations", "Platform integration configuration and presence evidence.", func(in DomainPageInput) (int, string, map[string]string) { return in.Limit, in.Cursor, nil })
	registerDomain[DomainPageInput, mcpapi.MCPQQView](server, c, "get_qqlink_status", "/api/mcp/v1/config/qq-link", "Independent QQ Link state and paginated group aliases.", func(in DomainPageInput) (int, string, map[string]string) { return in.Limit, in.Cursor, nil })
	registerDomain[DomainPageInput, mcpapi.MCPPage[mcpapi.MCPP3AccountView]](server, c, "list_recording_upload_accounts", "/api/mcp/v1/config/p3/accounts", "P3 recording upload account configuration without secrets.", func(in DomainPageInput) (int, string, map[string]string) { return in.Limit, in.Cursor, nil })
	registerDomain[DomainPageInput, mcpapi.MCPPage[mcpapi.MCPP3RouteView]](server, c, "get_recording_upload_config", "/api/mcp/v1/config/p3/routes", "P3 recording route configurations and safe binding evidence.", func(in DomainPageInput) (int, string, map[string]string) { return in.Limit, in.Cursor, nil })
	registerDomain[StatusInput, mcpapi.MCPPriorityView](server, c, "get_upload_priority", "/api/mcp/v1/config/priority", "Effective upload platform priority and routing authority.", func(in StatusInput) (int, string, map[string]string) { return 0, "", nil })
}
