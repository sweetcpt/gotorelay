package tools

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gotorelay/mcp/internal/gotobotclient"
	"gotorelay/mcp/internal/mcpapi"
)

func queryDomainView[T any](ctx context.Context, c *gotobotclient.Client, view, path string, limit int, cursor string, filters map[string]string) (*mcp.CallToolResult, ViewOutput, error) {
	r, e := gotobotclient.QueryDomain[T](ctx, c, path, limit, cursor, filters)
	if e != nil {
		return viewErrResult(view, e)
	}
	return okView(view, r.Data, r.ObservedAt, r.Freshness)
}

func queryCookieView[T any](ctx context.Context, c *gotobotclient.Client, view, path string, limit int, cursor string) (*mcp.CallToolResult, ViewOutput, error) {
	r, e := gotobotclient.QueryDomain[T](ctx, c, path, limit, cursor, nil)
	if e != nil {
		if e.Code == "FORBIDDEN" {
			e = &mcpapi.SafeError{Code: e.Code, Message: "Cookie metadata requires read:monitor:sensitive in GotoBot mcp_scopes"}
		}
		return viewErrResult(view, e)
	}
	return okView(view, r.Data, r.ObservedAt, r.Freshness)
}
