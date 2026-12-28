// Command gotorelay-mcp is the GotoRelay MCP control-plane adapter. It exposes
// the approved read-only tools backed by the dedicated GotoBot machine API
// (/api/mcp/v1/*, X-MCP-Token). It never processes media, Redis, databases, or
// files, and never contacts the legacy business API.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gotorelay/mcp/internal/config"
	"gotorelay/mcp/internal/gotobotclient"
	"gotorelay/mcp/internal/httpserve"
	"gotorelay/mcp/internal/tools"
)

func main() {
	transport := flag.String("transport", "stdio", "transport: stdio or http")
	flag.Parse()

	// Upstream config is always required (machine origin + dedicated token).
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, "configuration error:", err)
		os.Exit(2)
	}
	client := gotobotclient.New(cfg)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var server *mcp.Server
	const maxDiscoverAttempts = 6
	for attempt := 1; attempt <= maxDiscoverAttempts; attempt++ {
		server, err = tools.NewConfiguredServer(ctx, client)
		if err == nil {
			break
		}
		if attempt == maxDiscoverAttempts {
			fmt.Fprintf(os.Stderr, "MCP action capability discovery failed after %d attempts: %v\n", attempt, err)
			os.Exit(2)
		}
		fmt.Fprintf(os.Stderr, "MCP action capability discovery attempt %d/%d failed: %v; retrying in 2s\n", attempt, maxDiscoverAttempts, err)
		select {
		case <-ctx.Done():
			os.Exit(2)
		case <-time.After(2 * time.Second):
		}
	}
	switch *transport {
	case "stdio":
		if err := server.Run(ctx, &mcp.StdioTransport{}); err != nil {
			log.Fatalf("stdio server exited: %v", err)
		}
	case "http":
		// HTTP transport is opt-in and needs its OWN client token. No implicit
		// open listener: without a distinct credential we refuse to start.
		httpCfg, err := config.LoadHTTPServer()
		if err != nil {
			fmt.Fprintln(os.Stderr, "http configuration error:", err)
			os.Exit(2)
		}
		if !httpCfg.Enabled() {
			fmt.Fprintln(os.Stderr, "refusing to open HTTP transport: GOTORELAY_MCP_HTTP_CLIENT_TOKEN is required")
			os.Exit(2)
		}
		if err := config.TokensMustDiffer(cfg.MCPToken, httpCfg.ClientToken); err != nil {
			fmt.Fprintln(os.Stderr, "http configuration error:", err)
			os.Exit(2)
		}
		if cfg.WriteEnabled {
			if err := config.TokensMustDiffer(cfg.WriteToken, httpCfg.ClientToken); err != nil {
				fmt.Fprintln(os.Stderr, "HTTP client and upstream write credentials must differ")
				os.Exit(2)
			}
		}
		handler := mcp.NewStreamableHTTPHandler(func(_ *http.Request) *mcp.Server {
			return server
		}, &mcp.StreamableHTTPOptions{
			Stateless:    httpCfg.StatelessJSON,
			JSONResponse: httpCfg.StatelessJSON,
		})
		guarded := httpserve.NewGuard(httpCfg).Wrap(handler)
		if err := httpserve.Serve(ctx, httpCfg, guarded); err != nil {
			log.Fatalf("http server exited: %v", err)
		}
	default:
		fmt.Fprintln(os.Stderr, "unknown transport:", *transport)
		os.Exit(2)
	}
}
