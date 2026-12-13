// Package tools registers the approved read-only MCP tools using the
// official Go SDK's generic AddTool[In,Out], which infers JSON schemas and
// populates structuredContent automatically.
//
// Error contract (GPT review): errors are NOT signalled by ok=false alone. The
// handler returns a *mcp.CallToolResult with IsError=true (per MCP spec, a tool
// error is a result with isError, never a protocol-level error) AND a typed
// ToolOutput with ok=false + error{code,message,retriable} as structuredContent,
// so every caller sees a consistent, machine-readable error shape.
package tools

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gotorelay/mcp/internal/gotobotclient"
	"gotorelay/mcp/internal/mcpapi"
)

// --- Inputs: no origin/token/url/method/header/node/actor/scope fields -------

type StatusInput struct{}

type TaskInput struct {
	TaskID string `json:"task_id" jsonschema:"business task id; single path segment, letters/digits/-_.: only, max 160 chars"`
}

type ListTasksInput struct {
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

type ReceiptsInput struct {
	TaskID string `json:"task_id" jsonschema:"business task id"`
	Limit  int    `json:"limit,omitempty" jsonschema:"page size 1-100, default 20"`
	Cursor string `json:"cursor,omitempty" jsonschema:"opaque server-issued cursor"`
}

type MediaInput struct {
	TaskID string `json:"task_id" jsonschema:"business task id"`
	Limit  int    `json:"limit,omitempty" jsonschema:"page size 1-100, default 20"`
	Cursor string `json:"cursor,omitempty" jsonschema:"opaque server-issued cursor"`
}

type OverviewInput struct{}

// --- Single typed output envelope for all six tools -------------------------

// ToolOutput is the typed Out parameter, so the SDK builds one output schema
// and fills structuredContent on both success and error. Exactly one data
// field plus ok/error is set.
type ToolOutput struct {
	OK       bool                           `json:"ok" jsonschema:"true when the query succeeded"`
	Status   *gotobotclient.Status          `json:"status,omitempty" jsonschema:"get_system_status result"`
	Task     *gotobotclient.TaskDetail      `json:"task,omitempty" jsonschema:"get_task result"`
	Tasks    *gotobotclient.TaskListData    `json:"tasks,omitempty" jsonschema:"list_tasks result"`
	Receipts *gotobotclient.ReceiptListData `json:"receipts,omitempty" jsonschema:"get_delivery_receipts result"`
	Media    *gotobotclient.MediaListData   `json:"media,omitempty" jsonschema:"get_media_info result"`
	Overview *gotobotclient.TaskOverview    `json:"overview,omitempty" jsonschema:"get_task_overview result"`
	Error    *mcpapi.SafeError              `json:"error,omitempty" jsonschema:"fixed safe error; present when ok=false"`
}

func okOut(mutate func(*ToolOutput)) ToolOutput {
	var o ToolOutput
	o.OK = true
	if mutate != nil {
		mutate(&o)
	}
	return o
}

func failOut(e *mcpapi.SafeError) ToolOutput {
	return ToolOutput{OK: false, Error: e}
}

// errResult builds the unified error result: IsError=true at the protocol
// level AND the typed structured error for machine-readable handling.
func errResult(e *mcpapi.SafeError, out ToolOutput) (*mcp.CallToolResult, ToolOutput, error) {
	blob, _ := json.Marshal(out)
	return &mcp.CallToolResult{
		IsError: true,
		Content: []mcp.Content{&mcp.TextContent{Text: string(blob)}},
	}, out, nil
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

// Register adds the approved read-only tools. No generic HTTP,
// shell, file, or other tool is registered anywhere in this adapter.
func Register(server *mcp.Server, client *gotobotclient.Client) {
	registerDomainTools(server, client)
	mcp.AddTool[StatusInput, ToolOutput](server, &mcp.Tool{
		Name:        "get_system_status",
		Description: "Probe the dedicated GotoBot machine API /api/mcp/v1/health. Reports API reachability only, not whole-host health.",
		Annotations: readOnlyAnnotations("System status (API probe only)"),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ StatusInput) (*mcp.CallToolResult, ToolOutput, error) {
		status, serr := client.GetSystemStatus(ctx)
		if serr != nil {
			return errResult(serr, failOut(serr))
		}
		return nil, okOut(func(o *ToolOutput) { o.Status = status }), nil
	})

	mcp.AddTool[ListTasksInput, ToolOutput](server, &mcp.Tool{
		Name:        "list_tasks",
		Description: "List GotoBot tasks with bounded, sanitized filters and cursor pagination. No paths, URLs, account ids or raw errors.",
		Annotations: readOnlyAnnotations("Task list (sanitized, paginated)"),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in ListTasksInput) (*mcp.CallToolResult, ToolOutput, error) {
		data, serr := client.ListTasks(ctx, gotobotclient.ListTasksQuery{
			Site: in.Site, TargetAlias: in.TargetAlias, SourceAlias: in.SourceAlias, Search: in.Search, Kind: in.Kind, Status: in.Status, TimeRange: in.TimeRange, FailureKind: in.FailureKind, Origin: in.Origin,
			RetryableOnly: in.RetryableOnly, UncertainOnly: in.UncertainOnly, FailedOnly: in.FailedOnly, ActiveOnly: in.ActiveOnly,
			FailedFirst: in.FailedFirst, Limit: in.Limit, Cursor: in.Cursor,
		})
		if serr != nil {
			return errResult(serr, failOut(serr))
		}
		return nil, okOut(func(o *ToolOutput) { o.Tasks = data }), nil
	})

	mcp.AddTool[TaskInput, ToolOutput](server, &mcp.Tool{
		Name:        "get_task",
		Description: "Return a sanitized detail projection of one GotoBot task by id (nine original fields plus safe source/media summary).",
		Annotations: readOnlyAnnotations("Task detail (sanitized)"),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in TaskInput) (*mcp.CallToolResult, ToolOutput, error) {
		task, serr := client.GetTask(ctx, in.TaskID)
		if serr != nil {
			return errResult(serr, failOut(serr))
		}
		return nil, okOut(func(o *ToolOutput) { o.Task = task }), nil
	})

	mcp.AddTool[ReceiptsInput, ToolOutput](server, &mcp.Tool{
		Name:        "get_delivery_receipts",
		Description: "Return one task's per-target delivery receipts (aliases only, paginated). Uncertain targets stay frozen, never replayed.",
		Annotations: readOnlyAnnotations("Delivery receipts (sanitized, paginated)"),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in ReceiptsInput) (*mcp.CallToolResult, ToolOutput, error) {
		data, serr := client.GetDeliveryReceipts(ctx, in.TaskID, gotobotclient.PageQuery{Limit: in.Limit, Cursor: in.Cursor})
		if serr != nil {
			return errResult(serr, failOut(serr))
		}
		return nil, okOut(func(o *ToolOutput) { o.Receipts = data }), nil
	})

	mcp.AddTool[MediaInput, ToolOutput](server, &mcp.Tool{
		Name:        "get_media_info",
		Description: "Return one task's path-free media lifecycle/cleanup evidence (paginated). Never returns file paths, URLs, or SHA256.",
		Annotations: readOnlyAnnotations("Media info (path-free, paginated)"),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in MediaInput) (*mcp.CallToolResult, ToolOutput, error) {
		data, serr := client.GetMediaInfo(ctx, in.TaskID, gotobotclient.PageQuery{Limit: in.Limit, Cursor: in.Cursor})
		if serr != nil {
			return errResult(serr, failOut(serr))
		}
		return nil, okOut(func(o *ToolOutput) { o.Media = data }), nil
	})

	mcp.AddTool[OverviewInput, ToolOutput](server, &mcp.Tool{
		Name:        "get_task_overview",
		Description: "Return aggregate task/queue/failure/retention/cleanup counters. Reuses WebUI statistics semantics.",
		Annotations: readOnlyAnnotations("Task overview (aggregate)"),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ OverviewInput) (*mcp.CallToolResult, ToolOutput, error) {
		data, serr := client.GetTaskOverview(ctx)
		if serr != nil {
			return errResult(serr, failOut(serr))
		}
		return nil, okOut(func(o *ToolOutput) { o.Overview = data }), nil
	})
}

// DescribeErr is kept as a small helper for tests/logging that need a fixed,
// non-sensitive one-line description of a safe error.
func DescribeErr(e *mcpapi.SafeError) string {
	if e == nil {
		return ""
	}
	b, _ := json.Marshal(e)
	return strings.TrimSpace(string(b))
}
