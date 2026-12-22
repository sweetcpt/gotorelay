package gotobotclient

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"gotorelay/mcp/internal/mcpapi"
	"io"
	"net/http"
	"net/url"
	"strconv"
)

type actionRoute int

const (
	actionCapabilities actionRoute = iota
	actionPreview
	actionPrepare
	actionExecute
	actionDirect
	actionGet
	actionList
)

type ActionPrepareInput struct {
	Request        mcpapi.ActionRequest `json:"request"`
	IdempotencyKey string               `json:"idempotency_key"`
}
type ActionDirectInput struct {
	Request        mcpapi.ActionRequest `json:"request"`
	IdempotencyKey string               `json:"idempotency_key,omitempty"`
	Confirm        bool                 `json:"confirm,omitempty"`
}
type ActionExecuteInput struct {
	ID     string `json:"operation_id"`
	Digest string `json:"plan_digest"`
}

func (c *Client) ActionEnabled() bool { return c.cfg.WriteEnabled }
func validDigest(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, e := hex.DecodeString(s)
	return e == nil
}

// The adapter has no owner approval route or credential, and accepts neither
// origin nor method nor arbitrary body from a tool. All routes are fixed.
func actionCall[T any](ctx context.Context, c *Client, route actionRoute, input any, q url.Values) (DomainResult[T], *SafeError) {
	var out DomainResult[T]
	if !c.cfg.WriteEnabled || len(c.cfg.WriteToken) < 32 {
		return out, ErrForbidden
	}
	var path, method string
	switch route {
	case actionCapabilities:
		path = "/api/mcp/v1/actions/capabilities"
		method = "GET"
	case actionPreview:
		path = "/api/mcp/v1/actions/preview"
		method = "POST"
	case actionPrepare:
		path = "/api/mcp/v1/actions/prepare"
		method = "POST"
	case actionExecute:
		path = "/api/mcp/v1/actions/execute"
		method = "POST"
	case actionDirect:
		path = "/api/mcp/v1/actions/direct"
		method = "POST"
	case actionGet:
		path = "/api/mcp/v1/operation"
		method = "GET"
	case actionList:
		path = "/api/mcp/v1/operations"
		method = "GET"
	default:
		return out, ErrForbidden
	}
	var body io.Reader
	if method == "POST" {
		b, e := json.Marshal(input)
		if e != nil || len(b) > 16*1024 {
			return out, ErrInvalidArgument
		}
		body = bytes.NewReader(b)
	}
	u := c.origin + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	ctx, cancel := context.WithTimeout(ctx, c.cfg.TotalTimeout)
	defer cancel()
	req, e := http.NewRequestWithContext(ctx, method, u, body)
	if e != nil {
		return out, ErrInvalidArgument
	}
	req.Header.Set("Accept", "application/json")
	if method == "POST" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("X-MCP-Write-Token", c.cfg.WriteToken)
	resp, e := c.http.Do(req)
	if e != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) || isTimeout(e) {
			return out, ErrTimeout
		}
		return out, ErrUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return out, ErrRedirect
	}
	b, serr := c.readBounded(resp)
	if serr != nil {
		return out, serr
	}
	if resp.StatusCode != 200 {
		return out, mcpapi.DecodeErrorEnvelope(b, mcpapi.FromHTTPStatus(resp.StatusCode))
	}
	var data T
	if se := mcpapi.DecodeEnvelope(b, &data); se != nil {
		return out, se
	}
	var meta struct {
		ObservedAt string `json:"observed_at"`
		Freshness  string `json:"freshness"`
	}
	_ = json.Unmarshal(b, &meta)
	return DomainResult[T]{Data: &data, ObservedAt: meta.ObservedAt, Freshness: meta.Freshness}, nil
}
func (c *Client) Capabilities(ctx context.Context) (DomainResult[mcpapi.ActionCapabilities], *SafeError) {
	return actionCall[mcpapi.ActionCapabilities](ctx, c, actionCapabilities, nil, nil)
}
func (c *Client) PreviewAction(ctx context.Context, in mcpapi.ActionRequest) (DomainResult[mcpapi.ActionPlan], *SafeError) {
	return actionCall[mcpapi.ActionPlan](ctx, c, actionPreview, in, nil)
}
func (c *Client) PrepareAction(ctx context.Context, in ActionPrepareInput) (DomainResult[mcpapi.Operation], *SafeError) {
	if validateTaskID(in.IdempotencyKey) != nil || len(in.IdempotencyKey) < 8 || len(in.IdempotencyKey) > 128 {
		return DomainResult[mcpapi.Operation]{}, ErrInvalidArgument
	}
	return actionCall[mcpapi.Operation](ctx, c, actionPrepare, in, nil)
}
func (c *Client) ExecuteAction(ctx context.Context, in ActionExecuteInput) (DomainResult[mcpapi.Operation], *SafeError) {
	if validateTaskID(in.ID) != nil || !validDigest(in.Digest) {
		return DomainResult[mcpapi.Operation]{}, ErrInvalidArgument
	}
	return actionCall[mcpapi.Operation](ctx, c, actionExecute, in, nil)
}
func (c *Client) DirectAction(ctx context.Context, in ActionDirectInput) (DomainResult[mcpapi.Operation], *SafeError) {
	if in.IdempotencyKey != "" && (validateTaskID(in.IdempotencyKey) != nil || len(in.IdempotencyKey) < 8 || len(in.IdempotencyKey) > 128) {
		return DomainResult[mcpapi.Operation]{}, ErrInvalidArgument
	}
	return actionCall[mcpapi.Operation](ctx, c, actionDirect, in, nil)
}
func (c *Client) GetOperation(ctx context.Context, id string) (DomainResult[mcpapi.Operation], *SafeError) {
	if validateTaskID(id) != nil {
		return DomainResult[mcpapi.Operation]{}, ErrInvalidArgument
	}
	return actionCall[mcpapi.Operation](ctx, c, actionGet, nil, url.Values{"id": []string{id}})
}
func (c *Client) ListOperations(ctx context.Context, limit int, cursor string) (DomainResult[mcpapi.OperationPage], *SafeError) {
	if validatePageQuery(PageQuery{Limit: limit, Cursor: cursor}) != nil || len(cursor) > 512 {
		return DomainResult[mcpapi.OperationPage]{}, ErrInvalidArgument
	}
	q := url.Values{}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	return actionCall[mcpapi.OperationPage](ctx, c, actionList, nil, q)
}
