package tools

import (
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gotorelay/mcp/internal/gotobotclient"
)

// RegisterOptionalReadTools is retained as a no-op for caller compatibility.
// Diagnostics and release views are served by relay_overview, relay_tasks,
// relay_monitor, and relay_logs, with upstream scope enforcement intact.
func RegisterOptionalReadTools(_ *mcp.Server, _ *gotobotclient.Client, _ gotobotclient.OptionalReadCapabilities) {
}
