package tools

import (
	"context"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gotorelay/mcp/internal/gotobotclient"
)

type VPSMonitorInput struct{}

type VPSConfigInput struct {
	Action  string         `json:"action,omitempty" jsonschema:"get (default) | patch | rollback"`
	Group   string         `json:"group,omitempty" jsonschema:"optional parameter group filter for action=get (queue_retry | cleanup_retention | notifications | collector | upload_recording)"`
	Updates map[string]any `json:"updates,omitempty" jsonschema:"allowlisted config key-value pairs for action=patch; sensitive credential fields are rejected"`
	Backup  string         `json:"backup,omitempty" jsonschema:"optional backup filename for action=rollback (defaults to latest .bak)"`
}

type VPSServiceInput struct {
	Service string `json:"service" jsonschema:"allowlisted systemd unit (gotobot | gotorelay-mcp | showroom-recorder | cloudflared)"`
	Action  string `json:"action,omitempty" jsonschema:"status (default) | logs | restart"`
	Lines   int    `json:"lines,omitempty" jsonschema:"number of journalctl log lines for action=logs (1-200, default 50)"`
}

type VPSExecSafeInput struct {
	Program string   `json:"program" jsonschema:"allowlisted read-only/diagnostic binary (ss, ps, df, du, ls, tail, head, stat, uptime, free, uname, date, whoami, id, journalctl, systemctl, sqlite3)"`
	Args    []string `json:"args,omitempty" jsonschema:"arguments passed directly without a shell; shell metacharacters are rejected"`
}

func registerVPSMonitorTool(s *mcp.Server, client *gotobotclient.Client) {
	mcp.AddTool[VPSMonitorInput, ViewOutput](s, &mcp.Tool{
		Name:        "vps_monitor",
		Description: "Read-only VPS health tri-check: df -h disk capacity, bounded 2-level du (/opt /var), CPU/memory load, diskguard pause threshold, cleanup retention, and active task/recording counts.",
		Annotations: readOnlyAnnotations("VPS monitor tri-check"),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ VPSMonitorInput) (*mcp.CallToolResult, ViewOutput, error) {
		r, serr := client.VPSMonitor(ctx)
		if serr != nil {
			return viewErrResult("monitor", serr)
		}
		return okView("monitor", r.Data, r.ObservedAt, r.Freshness)
	})
}

func registerVPSWriteTools(s *mcp.Server, client *gotobotclient.Client) {
	mcp.AddTool[VPSConfigInput, ViewOutput](s, &mcp.Tool{
		Name:        "vps_config",
		Description: "Read (redacted), patch (allowlisted 5 parameter groups with pre-write YAML validation + automatic .bak backup), or rollback GotoBot config.yaml. Sensitive credentials are strictly redacted and cannot be modified.",
		Annotations: actionAnnotations("VPS config manager", false, false, false),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in VPSConfigInput) (*mcp.CallToolResult, ViewOutput, error) {
		action := defaultView(in.Action, "get")
		switch action {
		case "get", "patch", "rollback":
			r, serr := client.VPSConfig(ctx, gotobotclient.VPSConfigInput{
				Action:  action,
				Group:   strings.TrimSpace(in.Group),
				Updates: in.Updates,
				Backup:  strings.TrimSpace(in.Backup),
			})
			if serr != nil {
				return viewErrResult(action, serr)
			}
			return okView(action, r.Data, r.ObservedAt, r.Freshness)
		default:
			return unsupportedViewResult(action, []string{"get", "patch", "rollback"})
		}
	})

	mcp.AddTool[VPSServiceInput, ViewOutput](s, &mcp.Tool{
		Name:        "vps_service",
		Description: "Manage allowlisted systemd services (gotobot, gotorelay-mcp, showroom-recorder, cloudflared): status, redacted logs, or restart.",
		Annotations: actionAnnotations("VPS systemd service control", false, true, false),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in VPSServiceInput) (*mcp.CallToolResult, ViewOutput, error) {
		action := defaultView(in.Action, "status")
		switch action {
		case "status", "logs", "restart":
			r, serr := client.VPSService(ctx, gotobotclient.VPSServiceInput{
				Service: strings.TrimSpace(in.Service),
				Action:  action,
				Lines:   in.Lines,
			})
			if serr != nil {
				return viewErrResult(action, serr)
			}
			return okView(action, r.Data, r.ObservedAt, r.Freshness)
		default:
			return unsupportedViewResult(action, []string{"status", "logs", "restart"})
		}
	})

	mcp.AddTool[VPSExecSafeInput, ViewOutput](s, &mcp.Tool{
		Name:        "vps_exec_safe",
		Description: "Run allowlisted read-only/diagnostic commands directly without a shell when mcp_vps_exec_safe_enabled=true. Rejects shell chaining, pipes, redirects, and destructive operations.",
		Annotations: actionAnnotations("VPS safe diagnostic exec", true, false, false),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in VPSExecSafeInput) (*mcp.CallToolResult, ViewOutput, error) {
		r, serr := client.VPSExecSafe(ctx, gotobotclient.VPSExecSafeInput{
			Program: strings.TrimSpace(in.Program),
			Args:    in.Args,
		})
		if serr != nil {
			return viewErrResult("exec", serr)
		}
		return okView("exec", r.Data, r.ObservedAt, r.Freshness)
	})
}
