package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gotorelay/mcp/internal/gotobotclient"
	"gotorelay/mcp/internal/mcpapi"
)

const (
	serverName    = "gotorelay-mcp"
	serverVersion = "2.0.0"
)

// NewServer builds an MCP server carrying the 6 consolidated read-only tools
// (relay_overview, relay_tasks, relay_monitor, relay_recording, relay_config,
// relay_logs), backed by the fixed-origin machine-API client.
func NewServer(client *gotobotclient.Client) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{
		Name:    serverName,
		Version: serverVersion,
	}, nil)
	s.AddReceivingMiddleware(taskListErrors)
	Register(s, client)
	return s
}

// NewServerWithOptionalReads is kept for caller compatibility; diagnostics and
// release views are now served directly through the 6 consolidated read tools
// while upstream scope enforcement still gates read:diagnostics / read:release.
func NewServerWithOptionalReads(client *gotobotclient.Client, _ gotobotclient.OptionalReadCapabilities) *mcp.Server {
	return NewServer(client)
}

// The SDK validates output after the typed handler returns. A contract
// failure here would otherwise escape as a JSON-RPC internal error.
func taskListErrors(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		res, err := next(ctx, method, req)
		call, ok := req.(*mcp.CallToolRequest)
		if !ok || method != "tools/call" || call.Params == nil || (call.Params.Name != "relay_tasks" && call.Params.Name != "list_tasks") {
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
		out := failView("", safe)
		b, _ := json.Marshal(out)
		return &mcp.CallToolResult{IsError: true, StructuredContent: out, Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}, nil
	}
}
