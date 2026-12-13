package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"gotorelay/mcp/internal/mcpapi"

	"gotorelay/mcp/internal/gotobotclient"
)

const (
	serverName    = "gotorelay-mcp"
	serverVersion = "0.2.0-mcp001-batch2"
)

// NewServer builds an MCP server carrying only the six approved read-only
// tools, backed by the fixed-origin machine-API client. Both transports share it.
func NewServer(client *gotobotclient.Client) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{
		Name:    serverName,
		Version: serverVersion,
	}, nil)
	s.AddReceivingMiddleware(taskListErrors)
	Register(s, client)
	return s
}

// NewServerWithOptionalReads preserves the legacy registry by default and adds
// only the independently authorized optional read groups selected by caps.
func NewServerWithOptionalReads(client *gotobotclient.Client, caps gotobotclient.OptionalReadCapabilities) *mcp.Server {
	s := NewServer(client)
	RegisterOptionalReadTools(s, client, caps)
	return s
}

// The SDK validates output after the typed handler returns. A contract
// failure here would otherwise escape as a JSON-RPC internal error.
func taskListErrors(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		res, err := next(ctx, method, req)
		call, ok := req.(*mcp.CallToolRequest)
		if !ok || method != "tools/call" || call.Params == nil || call.Params.Name != "list_tasks" {
			return res, err
		}
		var safe *mcpapi.SafeError
		if err != nil {
			var rpc *jsonrpc.Error
			switch {
			case strings.HasPrefix(err.Error(), "validating tool output:"), strings.HasPrefix(err.Error(), "marshaling output:"):
				safe = mcpapi.ErrContract
			case errors.As(err, &rpc) && rpc.Code == jsonrpc.CodeInternalError:
				safe = &mcpapi.SafeError{Code: "TASK_QUERY_FAILED", Message: "Task query could not be completed", Retriable: true}
			default:
				return res, err
			}
		} else if result, ok := res.(*mcp.CallToolResult); ok && result.IsError && result.StructuredContent == nil {
			safe = mcpapi.ErrInvalidArgument
		} else {
			return res, err
		}
		out := failOut(safe)
		b, _ := json.Marshal(out)
		return &mcp.CallToolResult{IsError: true, StructuredContent: out, Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}, nil
	}
}
