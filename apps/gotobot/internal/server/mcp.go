package server

import (
	"fmt"
	"net"
	"net/http"
	"time"

	"gotobot/internal/config"
	"gotobot/internal/server/mcpapi"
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
	mcpServer, err := mcpapi.New(mcpapi.Config{
		Actions: actionFields.Actions, WriteToken: actionFields.WriteToken, ApprovalToken: actionFields.ApprovalToken, OwnerDirectMode: actionFields.OwnerDirectMode,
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
