package tools

import (
	"context"
	"encoding/json"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"gotorelay/mcp/internal/gotobotclient"
	"gotorelay/mcp/internal/mcpapi"
)

type DiagnosticQueryInput struct {
	Limit         int    `json:"limit,omitempty" jsonschema:"1-100, default 20"`
	Cursor        string `json:"cursor,omitempty" jsonschema:"opaque server-issued cursor"`
	Source        string `json:"source,omitempty" jsonschema:"fixed diagnostic source name returned by list_log_sources"`
	Module        string `json:"module,omitempty" jsonschema:"fixed module classification"`
	Level         string `json:"level,omitempty" jsonschema:"info | warning | error"`
	TimeRange     string `json:"time_range,omitempty" jsonschema:"15m | 1h | 6h | 24h | 7d"`
	Platform      string `json:"platform,omitempty" jsonschema:"known platform name"`
	TaskID        string `json:"task_id,omitempty" jsonschema:"existing task id"`
	SourceAlias   string `json:"source_alias,omitempty" jsonschema:"opaque source/runtime alias returned by other tools"`
	CorrelationID string `json:"correlation_id,omitempty" jsonschema:"opaque correlation id returned by diagnostics"`
	EventID       string `json:"event_id,omitempty" jsonschema:"opaque event id returned by diagnostics"`
	ErrorCode     string `json:"error_code,omitempty" jsonschema:"safe classified error code"`
	OperationID   string `json:"operation_id,omitempty" jsonschema:"existing authorized operation id"`
}

type DiagnoseTaskInput struct {
	TaskID string `json:"task_id" jsonschema:"existing task id"`
}

type DiagnoseSourceInput struct {
	SourceAlias string `json:"source_alias" jsonschema:"opaque source or runtime alias returned by source tools"`
}

type DiagnoseOperationInput struct {
	OperationID string `json:"operation_id" jsonschema:"existing operation id"`
}

func diagnosticQuery(in DiagnosticQueryInput) gotobotclient.DiagnosticQuery {
	return gotobotclient.DiagnosticQuery{
		Limit: in.Limit, Cursor: in.Cursor, Source: in.Source, Module: in.Module, Level: in.Level,
		TimeRange: in.TimeRange, Platform: in.Platform, TaskID: in.TaskID, SourceAlias: in.SourceAlias,
		CorrelationID: in.CorrelationID, EventID: in.EventID, ErrorCode: in.ErrorCode, OperationID: in.OperationID,
	}
}

func optionalReadTool[I, T any](s *mcp.Server, name, desc string, f func(context.Context, I) (gotobotclient.DomainResult[T], *mcpapi.SafeError)) {
	mcp.AddTool[I, DomainOutput[T]](s, &mcp.Tool{Name: name, Description: desc, Annotations: readOnlyAnnotations(name)}, func(ctx context.Context, _ *mcp.CallToolRequest, in I) (*mcp.CallToolResult, DomainOutput[T], error) {
		r, e := f(ctx, in)
		if e != nil {
			out := DomainOutput[T]{Error: e}
			b, _ := json.Marshal(out)
			return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}, out, nil
		}
		return nil, DomainOutput[T]{OK: true, Data: r.Data, ObservedAt: r.ObservedAt, Freshness: r.Freshness}, nil
	})
}

// RegisterDiagnosticTools adds only tools protected by read:diagnostics on the
// machine API. Call it only after DiscoverOptionalReads reports Diagnostics.
func RegisterDiagnosticTools(s *mcp.Server, c *gotobotclient.Client) {
	optionalReadTool[StatusInput, []mcpapi.DiagnosticLogSource](s, "list_log_sources", "List the fixed structured diagnostic sources and whether each real source is available. No filesystem paths or arbitrary log targets.", func(ctx context.Context, _ StatusInput) (gotobotclient.DomainResult[[]mcpapi.DiagnosticLogSource], *mcpapi.SafeError) {
		return c.DiagnosticSources(ctx)
	})
	optionalReadTool[DiagnosticQueryInput, mcpapi.DiagnosticPage[mcpapi.DiagnosticLogEntry]](s, "query_logs", "Query bounded structured diagnostic evidence from fixed sources using signed cursor pagination. Truncation and unavailable sources are explicit; raw logs, paths, argv, environment and credentials are never returned.", func(ctx context.Context, in DiagnosticQueryInput) (gotobotclient.DomainResult[mcpapi.DiagnosticPage[mcpapi.DiagnosticLogEntry]], *mcpapi.SafeError) {
		return c.QueryLogs(ctx, diagnosticQuery(in))
	})
	optionalReadTool[DiagnosticQueryInput, mcpapi.DiagnosticPage[mcpapi.DiagnosticErrorBucket]](s, "get_error_summary", "Aggregate real diagnostic evidence by safe error code, module and stage with bounded signed pagination; check truncation and unavailable sources.", func(ctx context.Context, in DiagnosticQueryInput) (gotobotclient.DomainResult[mcpapi.DiagnosticPage[mcpapi.DiagnosticErrorBucket]], *mcpapi.SafeError) {
		return c.ErrorSummary(ctx, diagnosticQuery(in))
	})
	optionalReadTool[DiagnoseTaskInput, mcpapi.Diagnosis](s, "diagnose_task", "Diagnose an existing task from its durable task/queue/delivery/artifact evidence. Facts, possible causes and suggested checks are kept separate.", func(ctx context.Context, in DiagnoseTaskInput) (gotobotclient.DomainResult[mcpapi.Diagnosis], *mcpapi.SafeError) {
		return c.DiagnoseTask(ctx, in.TaskID)
	})
	optionalReadTool[DiagnoseSourceInput, mcpapi.Diagnosis](s, "diagnose_source", "Diagnose a known source alias from registry and collector state evidence without exposing raw account ids, URLs or credentials.", func(ctx context.Context, in DiagnoseSourceInput) (gotobotclient.DomainResult[mcpapi.Diagnosis], *mcpapi.SafeError) {
		return c.DiagnoseSource(ctx, in.SourceAlias)
	})
	optionalReadTool[DiagnoseOperationInput, mcpapi.Diagnosis](s, "diagnose_operation", "Diagnose an existing durable MCP operation and its linked task evidence. The operation is observed only; it is never replayed.", func(ctx context.Context, in DiagnoseOperationInput) (gotobotclient.DomainResult[mcpapi.Diagnosis], *mcpapi.SafeError) {
		return c.DiagnoseOperation(ctx, in.OperationID)
	})
}

// RegisterReleaseTools adds only tools protected by read:release.
func RegisterReleaseTools(s *mcp.Server, c *gotobotclient.Client) {
	optionalReadTool[StatusInput, []mcpapi.ComponentVersion](s, "get_component_versions", "Return actual embedded Go build/VCS metadata where available and explicit unknown state for components without version evidence.", func(ctx context.Context, _ StatusInput) (gotobotclient.DomainResult[[]mcpapi.ComponentVersion], *mcpapi.SafeError) {
		return c.ComponentVersions(ctx)
	})
	optionalReadTool[StatusInput, mcpapi.ReleaseStatus](s, "get_release_status", "Return runtime commit/release/artifact evidence. Missing manifest or artifact metadata remains explicit unknown and is never guessed.", func(ctx context.Context, _ StatusInput) (gotobotclient.DomainResult[mcpapi.ReleaseStatus], *mcpapi.SafeError) {
		return c.ReleaseStatus(ctx)
	})
}

func RegisterOptionalReadTools(s *mcp.Server, c *gotobotclient.Client, caps gotobotclient.OptionalReadCapabilities) {
	if caps.Diagnostics {
		RegisterDiagnosticTools(s, c)
	}
	if caps.Release {
		RegisterReleaseTools(s, c)
	}
}
