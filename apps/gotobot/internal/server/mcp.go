package server

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"gotobot/internal/config"
	"gotobot/internal/server/mcpapi"
	"gotobot/internal/server/vpsops"
)

func buildMCP(cfg config.Config, provider mcpapi.QueryProvider) (*http.Server, error) {
	if !cfg.MCPEnabled {
		return nil, nil
	}
	host, _, err := net.SplitHostPort(cfg.MCPListen)
	if err != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() {
		return nil, fmt.Errorf("MCP listener must be a literal loopback address")
	}
	var actionFields mcpapi.Config
	if cfg.MCPWriteEnabled {
		p, ok := provider.(*mcpapi.LedgerProvider)
		if !ok || p.ActionService() == nil {
			return nil, fmt.Errorf("MCP action provider unavailable")
		}
		actionFields.Actions = p.ActionService()
		actionFields.WriteToken = cfg.MCPWriteToken
		actionFields.ApprovalToken = cfg.MCPApprovalToken
		actionFields.OwnerDirectMode = cfg.MCPOwnerDirectMode
	}
	allowedServices := append([]string(nil), cfg.MCPVPSServices...)
	if len(allowedServices) == 0 {
		allowedServices = []string{"gotobot", "gotorelay-mcp", "showroom-recorder", "cloudflared"}
	}
	if name := strings.TrimSpace(cfg.SystemdServiceName); name != "" {
		allowedServices = append(allowedServices, name)
	}
	vpsService := vpsops.New(vpsops.Config{
		ConfigPath: cfg.ConfigPath,
		ValidateConfig: func(data []byte) error {
			_, err := config.LoadFromBytes(data, config.LoadOptions{DataDir: cfg.DataDir})
			return err
		},
		AllowedServices: allowedServices,
		ExecSafeEnabled: cfg.MCPVPSExecSafeEnabled,
		RuntimeStats: func(ctx context.Context) vpsops.RuntimeStats {
			st := vpsops.RuntimeStats{
				FailedArtifactRetention: cfg.FailedArtifactRetention.String(),
				CleanupAfter:            "2h",
			}
			if provider != nil {
				if ov, err := provider.Overview(ctx); err == nil {
					st.ActiveTasks = ov.Tasks["running"] + ov.Tasks["downloading"] + ov.Tasks["uploading"]
					st.QueuedTasks = ov.Tasks["queued"] + ov.Tasks["pending"]
				}
			}
			return st
		},
	})
	mcpServer, err := mcpapi.New(mcpapi.Config{
		Actions: actionFields.Actions, VPS: vpsService, WriteToken: actionFields.WriteToken, ApprovalToken: actionFields.ApprovalToken, OwnerDirectMode: actionFields.OwnerDirectMode,
		Token:         cfg.MCPToken,
		AllowedScopes: cfg.MCPScopes,
		Owner:         cfg.MCPOwner,
		Node:          cfg.MCPNode,
		Provider:      provider,
	})
	if err != nil {
		return nil, fmt.Errorf("MCP API init: %w", err)
	}
	return &http.Server{
		Handler:           mcpServer.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       60 * time.Second,
		WriteTimeout:      15 * time.Second,
		MaxHeaderBytes:    16 * 1024,
	}, nil
}
