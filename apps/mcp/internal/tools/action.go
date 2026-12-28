package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gotorelay/mcp/internal/gotobotclient"
	"gotorelay/mcp/internal/mcpapi"
)

// MutateInput is the unified input schema for relay_mutate.
type MutateInput struct {
	Mode           string   `json:"mode,omitempty" jsonschema:"direct (default) | preview | capabilities | get_operation | list_operations | prepare | execute"`
	Action         string   `json:"action,omitempty" jsonschema:"business action name (e.g. submit_media, retry_task, redeliver_target, cancel_task, resolve_task, rename_person, etc.)"`
	Object         string   `json:"object,omitempty" jsonschema:"target object id/alias or fixed new:<kind>"`
	Related        string   `json:"related,omitempty" jsonschema:"optional related target/source alias"`
	Name           string   `json:"name,omitempty" jsonschema:"optional display name or decision"`
	Platform       string   `json:"platform,omitempty"`
	PublicID       string   `json:"public_id,omitempty"`
	URL            string   `json:"url,omitempty"`
	Enabled        *bool    `json:"enabled,omitempty"`
	Number         *int     `json:"number,omitempty"`
	Number2        *int     `json:"number2,omitempty"`
	Values         []string `json:"values,omitempty"`
	Targets        []string `json:"targets,omitempty"`
	Required       *bool    `json:"required,omitempty"`
	Confirm        bool     `json:"confirm,omitempty" jsonschema:"must be true for high-impact actions (redeliver_target, cancel_task)"`
	IdempotencyKey string   `json:"idempotency_key,omitempty" jsonschema:"optional idempotency key (8-128 safe chars); required for prepare mode"`
	OperationID    string   `json:"operation_id,omitempty" jsonschema:"operation_id for execute or get_operation mode"`
	PlanDigest     string   `json:"plan_digest,omitempty" jsonschema:"plan_digest for execute mode"`
	Limit          int      `json:"limit,omitempty" jsonschema:"page size 1-100 for list_operations"`
	Cursor         string   `json:"cursor,omitempty" jsonschema:"opaque cursor for list_operations"`
}

var mutateModes = []string{"direct", "preview", "capabilities", "get_operation", "list_operations", "prepare", "execute"}

// NewConfiguredServer registers the 6 consolidated read tools, and adds the
// single unified write tool (relay_mutate) when write mode is enabled and
// authorized by GotoBot.
func NewConfiguredServer(ctx context.Context, c *gotobotclient.Client) (*mcp.Server, error) {
	s := NewServer(c)
	if !c.ActionEnabled() {
		return s, nil
	}
	r, e := c.Capabilities(ctx)
	if e != nil {
		return nil, fmt.Errorf("write capability discovery failed: %w", e)
	}
	if r.Data == nil || !r.Data.ReadOperations || len(r.Data.Actions) == 0 {
		return nil, fmt.Errorf("write capability unavailable or unauthorized: %w", mcpapi.ErrForbidden)
	}
	registerMutateTool(s, c)
	registerVPSWriteTools(s, c)
	return s, nil
}

func actionAnnotations(name string, readonly, destructive, openWorld bool) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{Title: name, ReadOnlyHint: readonly, DestructiveHint: &destructive, OpenWorldHint: &openWorld, IdempotentHint: false}
}

func (in MutateInput) toActionRequest() mcpapi.ActionRequest {
	return mcpapi.ActionRequest{
		Action:   strings.TrimSpace(in.Action),
		Object:   strings.TrimSpace(in.Object),
		Related:  strings.TrimSpace(in.Related),
		Name:     in.Name,
		Platform: strings.TrimSpace(in.Platform),
		PublicID: strings.TrimSpace(in.PublicID),
		URL:      strings.TrimSpace(in.URL),
		Enabled:  in.Enabled,
		Number:   in.Number,
		Number2:  in.Number2,
		Values:   in.Values,
		Targets:  in.Targets,
		Required: in.Required,
	}
}

func registerMutateTool(s *mcp.Server, c *gotobotclient.Client) {
	mcp.AddTool[MutateInput, ViewOutput](s, &mcp.Tool{
		Name:        "relay_mutate",
		Description: "Unified GotoRelay business write tool. Default mode=direct executes routine writes in one step when owner direct mode is enabled; redeliver_target and cancel_task require confirm=true. Also supports mode: preview, capabilities, get_operation, list_operations, prepare, execute.",
		Annotations: actionAnnotations("GotoRelay mutate", false, true, true),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in MutateInput) (*mcp.CallToolResult, ViewOutput, error) {
		mode := defaultView(in.Mode, "direct")
		switch mode {
		case "direct":
			r, serr := c.DirectAction(ctx, gotobotclient.ActionDirectInput{
				Request:        in.toActionRequest(),
				IdempotencyKey: strings.TrimSpace(in.IdempotencyKey),
				Confirm:        in.Confirm,
			})
			if serr != nil {
				return viewErrResult(mode, serr)
			}
			if r.Data != nil && r.Data.State == "confirmation_required" {
				out := ViewOutput{
					OK:         false,
					View:       mode,
					Data:       r.Data,
					ObservedAt: r.ObservedAt,
					Freshness:  r.Freshness,
					Error: &mcpapi.SafeError{
						Code:      "CONFIRMATION_REQUIRED",
						Message:   "High-impact action requires confirm=true; review plan in data and re-invoke with confirm=true",
						Retriable: false,
					},
				}
				blob, _ := json.Marshal(out)
				return &mcp.CallToolResult{
					IsError: true,
					Content: []mcp.Content{&mcp.TextContent{Text: string(blob)}},
				}, out, nil
			}
			return okView(mode, r.Data, r.ObservedAt, r.Freshness)
		case "preview":
			r, serr := c.PreviewAction(ctx, in.toActionRequest())
			if serr != nil {
				return viewErrResult(mode, serr)
			}
			return okView(mode, r.Data, r.ObservedAt, r.Freshness)
		case "capabilities":
			r, serr := c.Capabilities(ctx)
			if serr != nil {
				return viewErrResult(mode, serr)
			}
			return okView(mode, r.Data, r.ObservedAt, r.Freshness)
		case "get_operation":
			r, serr := c.GetOperation(ctx, strings.TrimSpace(in.OperationID))
			if serr != nil {
				return viewErrResult(mode, serr)
			}
			return okView(mode, r.Data, r.ObservedAt, r.Freshness)
		case "list_operations":
			r, serr := c.ListOperations(ctx, in.Limit, strings.TrimSpace(in.Cursor))
			if serr != nil {
				return viewErrResult(mode, serr)
			}
			return okView(mode, r.Data, r.ObservedAt, r.Freshness)
		case "prepare":
			r, serr := c.PrepareAction(ctx, gotobotclient.ActionPrepareInput{
				Request:        in.toActionRequest(),
				IdempotencyKey: strings.TrimSpace(in.IdempotencyKey),
			})
			if serr != nil {
				return viewErrResult(mode, serr)
			}
			return okView(mode, r.Data, r.ObservedAt, r.Freshness)
		case "execute":
			r, serr := c.ExecuteAction(ctx, gotobotclient.ActionExecuteInput{
				ID:     strings.TrimSpace(in.OperationID),
				Digest: strings.TrimSpace(in.PlanDigest),
			})
			if serr != nil {
				return viewErrResult(mode, serr)
			}
			return okView(mode, r.Data, r.ObservedAt, r.Freshness)
		default:
			return unsupportedViewResult(mode, mutateModes)
		}
	})
}
