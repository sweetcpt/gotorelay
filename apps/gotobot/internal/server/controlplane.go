package server

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"sync"
	"time"

	"gotobot/internal/config"
	"gotobot/internal/server/mcpapi"
)

type endpoint struct {
	name     string
	address  string
	http     *http.Server
	listener net.Listener
	optional bool
}

// ControlPlane owns the separately authenticated API, panel and optional MCP listeners.
type ControlPlane struct {
	endpoints []endpoint
	wg        sync.WaitGroup
}

// Bind opens every listener before any endpoint accepts requests.
func Bind(cfg config.Config, api *http.Server, panel http.Handler, provider mcpapi.QueryProvider) (*ControlPlane, error) {
	mcp, err := buildMCP(cfg, provider)
	if err != nil {
		return nil, err
	}
	c := &ControlPlane{endpoints: []endpoint{
		{name: "API", address: cfg.APIListen, http: api},
		{name: "panel UI", address: cfg.OpsUIListen, http: &http.Server{
			Handler:           panel,
			ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout:       30 * time.Second,
			WriteTimeout:      60 * time.Second,
			IdleTimeout:       60 * time.Second,
		}},
	}}
	if mcp != nil {
		c.endpoints = append(c.endpoints, endpoint{name: "MCP API", address: cfg.MCPListen, http: mcp, optional: true})
	}
	for i := range c.endpoints {
		e := &c.endpoints[i]
		e.listener, err = net.Listen("tcp", e.address)
		if err != nil {
			c.Close()
			return nil, fmt.Errorf("bind %s listener %s: %w", e.name, e.address, err)
		}
	}
	return c, nil
}

func (c *ControlPlane) Close() {
	for _, e := range c.endpoints {
		if e.listener != nil {
			_ = e.listener.Close()
		}
	}
}

// Serve reports unexpected exit of a required endpoint. Optional MCP failures
// are logged without interrupting producers or the admin panel.
func (c *ControlPlane) Serve() <-chan error {
	fatal := make(chan error, len(c.endpoints))
	for _, e := range c.endpoints {
		c.wg.Go(func() {
			if err := e.http.Serve(e.listener); !isGracefulShutdown(err) {
				failure := fmt.Errorf("%s server: %w", e.name, err)
				if e.optional {
					log.Printf("optional control plane stopped: %v", failure)
				} else {
					fatal <- failure
				}
			}
		})
	}
	return fatal
}

// Shutdown drains all endpoints concurrently within the same grace period.
func (c *ControlPlane) Shutdown(ctx context.Context) error {
	failures := make([]error, len(c.endpoints))
	var pending sync.WaitGroup
	for index, e := range c.endpoints {
		pending.Go(func() {
			if err := e.http.Shutdown(ctx); !isGracefulShutdown(err) {
				failures[index] = fmt.Errorf("%s server: %w", e.name, err)
			}
		})
	}
	pending.Wait()
	return errors.Join(failures...)
}

func isGracefulShutdown(err error) bool {
	return err == nil || errors.Is(err, http.ErrServerClosed)
}
