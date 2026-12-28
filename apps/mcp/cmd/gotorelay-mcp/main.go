// Command gotorelay-mcp is the GotoRelay MCP control-plane adapter. It exposes
// the approved read-only tools backed by the dedicated GotoBot machine API
// (/api/mcp/v1/*, X-MCP-Token). It never processes media, Redis, databases, or
// files, and never contacts the legacy business API.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gotorelay/mcp/internal/config"
	"gotorelay/mcp/internal/gotobotclient"
	"gotorelay/mcp/internal/httpserve"
	"gotorelay/mcp/internal/mcpapi"
	"gotorelay/mcp/internal/tools"
)

func classifyDiscoveryError(err error) (category string, retryable bool) {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return "canceled", false
	}
	var se *mcpapi.SafeError
	if errors.As(err, &se) && se != nil {
		code := strings.TrimSpace(se.Code)
		if code == "" {
			code = "upstream_error"
		}
		return code, se.Retriable
	}
	return "transient_unavailable", true
}

func discoverServerWithRetry(
	ctx context.Context,
	maxAttempts int,
	delay time.Duration,
	discover func(context.Context) (*mcp.Server, error),
	logf func(format string, args ...any),
) (*mcp.Server, error) {
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		server, err := discover(ctx)
		if err == nil {
			return server, nil
		}
		lastErr = err
		category, retryable := classifyDiscoveryError(err)
		if !retryable || attempt == maxAttempts {
			if logf != nil {
				logf("MCP action capability discovery stopped after %d/%d attempts (category=%s retryable=%t)\n", attempt, maxAttempts, category, retryable)
			}
			return nil, err
		}
		if logf != nil {
			logf("MCP action capability discovery attempt %d/%d failed (category=%s); retrying in %s\n", attempt, maxAttempts, category, delay)
		}
		if delay <= 0 {
			continue
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
	return nil, lastErr
}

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
	server, err := discoverServerWithRetry(ctx, 6, 2*time.Second, func(dctx context.Context) (*mcp.Server, error) {
		return tools.NewConfiguredServer(dctx, client)
	}, func(format string, args ...any) {
		fmt.Fprintf(os.Stderr, format, args...)
	})
	if err != nil {
		os.Exit(2)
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
