package tools

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"gotorelay/mcp/internal/gotobotclient"
	"gotorelay/mcp/internal/mcpapi"
)

type OperationInput struct {
	ID string `json:"operation_id"`
}

// NewConfiguredServer preserves the exact legacy 42-tool registry when writes
// are disabled. The opt-in adapter discovers actual server-side grants once;
// every call is independently authorized at the machine API and object layer.
func NewConfiguredServer(ctx context.Context, c *gotobotclient.Client) (*mcp.Server, error) {
	s := NewServerWithOptionalReads(c, c.DiscoverOptionalReads(ctx))
	if !c.ActionEnabled() {
		return s, nil
	}
	r, e := c.Capabilities(ctx)
	if e != nil || r.Data == nil || !r.Data.ReadOperations || len(r.Data.Actions) == 0 {
		return nil, errors.New("write capability unavailable or unauthorized")
	}
	registerActionTools(s, c, *r.Data)
	return s, nil
}

func actionAnnotations(name string, readonly, destructive, openWorld bool) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{Title: name, ReadOnlyHint: readonly, DestructiveHint: &destructive, OpenWorldHint: &openWorld, IdempotentHint: true}
}
func actionTool[I, T any](s *mcp.Server, name, desc string, schema any, annotations *mcp.ToolAnnotations, f func(context.Context, I) (gotobotclient.DomainResult[T], *mcpapi.SafeError)) {
	mcp.AddTool[I, DomainOutput[T]](s, &mcp.Tool{Name: name, Description: desc, InputSchema: schema, Annotations: annotations}, func(ctx context.Context, _ *mcp.CallToolRequest, in I) (*mcp.CallToolResult, DomainOutput[T], error) {
		r, e := f(ctx, in)
		if e != nil {
			out := DomainOutput[T]{Error: e}
			b, _ := json.Marshal(out)
			return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}, out, nil
		}
		return nil, DomainOutput[T]{OK: true, Data: r.Data, ObservedAt: r.ObservedAt, Freshness: r.Freshness}, nil
	})
}
func actionSchema(c mcpapi.ActionCapabilities) map[string]any {
	actions := []string{}
	objects := []string{}
	seen := map[string]bool{}
	enabledFields := map[string]bool{}
	for _, a := range c.Actions {
		actions = append(actions, a.Action)
		for _, o := range a.Objects {
			if !seen[o] {
				seen[o] = true
				objects = append(objects, o)
			}
		}
		for _, f := range a.Fields {
			enabledFields[f] = true
		}
	}
	p := map[string]any{
		"action": map[string]any{"type": "string", "enum": actions},
		"object": map[string]any{"type": "string", "enum": objects, "description": "exact allowed object alias or fixed new:<kind> scope"},
	}
	for _, f := range []string{"related", "name", "platform", "public_id", "url"} {
		if enabledFields[f] {
			p[f] = map[string]any{"type": "string", "maxLength": 1024}
		}
	}
	for _, f := range []string{"enabled", "required", "no_orphan_verified"} {
		if enabledFields[f] {
			p[f] = map[string]any{"type": "boolean"}
		}
	}
	for _, f := range []string{"number", "number2"} {
		if enabledFields[f] {
			p[f] = map[string]any{"type": "integer", "minimum": 0, "maximum": 86400}
		}
	}
	for _, f := range []string{"previous_generation", "next_generation"} {
		if enabledFields[f] {
			p[f] = map[string]any{"type": "integer", "minimum": 0, "maximum": (int64(1) << 53) - 1}
		}
	}
	for _, f := range []string{"targets", "values"} {
		if enabledFields[f] {
			p[f] = map[string]any{"type": "array", "maxItems": 16, "items": map[string]any{"type": "string", "maxLength": 160}}
		}
	}
	return map[string]any{"type": "object", "properties": p, "required": []string{"action", "object"}, "additionalProperties": false}
}
func registerActionTools(s *mcp.Server, c *gotobotclient.Client, caps mcpapi.ActionCapabilities) {
	for _, cap := range caps.Actions {
		switch cap.Action {
		case "retry_task", "redeliver_target", "resolve_task":
			registerTaskRequest(s, c, cap)
		}
	}
	schema := actionSchema(caps)
	prepareSchema := map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{
		"request": schema, "idempotency_key": map[string]any{"type": "string", "minLength": 8, "maxLength": 128}}, "required": []string{"request", "idempotency_key"}}
	actionTool(s, "list_action_capabilities", "Read actual scoped action names, permitted object aliases, input fields and trusted direct policy; no owner secrets.", nil, readOnlyAnnotations("Action permissions"), func(ctx context.Context, _ StatusInput) (gotobotclient.DomainResult[mcpapi.ActionCapabilities], *mcpapi.SafeError) {
		return c.Capabilities(ctx)
	})
	actionTool(s, "preview_operation", "Pure preview of a typed business action. Shows exact approved object, revision, targets, changes and side effects. Does not run, queue, or approve.", schema, readOnlyAnnotations("Preview business operation"), c.PreviewAction)
	actionTool(s, "prepare_operation", "Persist an operation request and exact plan with a stable idempotency key. This creates an approval record, not approval or execution. Reuse the same key for the same request.", prepareSchema, actionAnnotations("Request approval", false, false, false), c.PrepareAction)
	actionTool(s, "execute_operation", "Immediately claim and execute the exact prepared operation only after independent owner approval or trusted narrow direct policy. Return operation_id; acceptance is not delivery success. On timeout query same operation; do not generate a new key.", nil, actionAnnotations("Execute approved operation", false, true, true), c.ExecuteAction)
	actionTool(s, "get_operation", "Read one operation and re-observe its existing task ledger evidence. Never replays work.", nil, readOnlyAnnotations("Operation result"), func(ctx context.Context, in OperationInput) (gotobotclient.DomainResult[mcpapi.Operation], *mcpapi.SafeError) {
		return c.GetOperation(ctx, in.ID)
	})
	actionTool(s, "list_operations", "Bounded persisted operation audit and approval status. No raw credentials or requests; use get_operation to re-observe an accepted task.", nil, readOnlyAnnotations("Operation audit"), func(ctx context.Context, in DomainPageInput) (gotobotclient.DomainResult[mcpapi.OperationPage], *mcpapi.SafeError) {
		return c.ListOperations(ctx, in.Limit, in.Cursor)
	})
}

type taskRequest struct {
	TaskID   string `json:"task_id"`
	Alias    string `json:"target_alias,omitempty"`
	Decision string `json:"decision,omitempty"`
	Key      string `json:"idempotency_key"`
}

func registerTaskRequest(s *mcp.Server, c *gotobotclient.Client, cap mcpapi.ActionCapability) {
	fields := map[string]any{"task_id": map[string]any{"type": "string", "enum": cap.Objects}, "idempotency_key": map[string]any{"type": "string", "minLength": 8, "maxLength": 128}}
	required := []string{"task_id", "idempotency_key"}
	desc := "Prepare retry of failed destinations with retained media."
	if cap.Action != "retry_task" {
		fields["target_alias"] = map[string]any{"type": "string"}
		if cap.Action == "redeliver_target" {
			required = append(required, "target_alias")
			desc = "Prepare one failed target for redelivery using retained media."
		} else {
			fields["decision"] = map[string]any{"type": "string", "enum": []string{"sent", "not_sent", "acknowledge"}}
			required = append(required, "decision")
			desc = "Prepare manual reconciliation of an uncertain target (sent or not_sent), or acknowledge a missing-source failure without target_alias."
		}
	}
	schema := map[string]any{"type": "object", "properties": fields, "required": required, "additionalProperties": false}
	actionTool(s, cap.Action, desc+" Requires independent owner approval then execute_operation. Reuse the same key.", schema, actionAnnotations(cap.Action, false, false, false), func(ctx context.Context, in taskRequest) (gotobotclient.DomainResult[mcpapi.Operation], *mcpapi.SafeError) {
		return c.PrepareAction(ctx, gotobotclient.ActionPrepareInput{Request: mcpapi.ActionRequest{Action: cap.Action, Object: in.TaskID, Related: in.Alias, Name: in.Decision}, IdempotencyKey: in.Key})
	})
}
