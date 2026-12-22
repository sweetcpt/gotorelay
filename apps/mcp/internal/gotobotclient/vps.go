package gotobotclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"gotorelay/mcp/internal/mcpapi"
)

type VPSConfigInput struct {
	Action  string         `json:"action"`
	Group   string         `json:"group,omitempty"`
	Updates map[string]any `json:"updates,omitempty"`
	Backup  string         `json:"backup,omitempty"`
}

type VPSServiceInput struct {
	Service string `json:"service"`
	Action  string `json:"action"`
	Lines   int    `json:"lines,omitempty"`
}

type VPSExecSafeInput struct {
	Program string   `json:"program"`
	Args    []string `json:"args,omitempty"`
}

// VPSMonitor calls GET /api/mcp/v1/vps/monitor using the read-only X-MCP-Token.
func (c *Client) VPSMonitor(ctx context.Context) (DomainResult[map[string]any], *SafeError) {
	ctx, cancel := context.WithTimeout(ctx, c.cfg.TotalTimeout)
	defer cancel()
	body, meta, serr := c.get(ctx, "/api/mcp/v1/vps/monitor", "")
	if serr != nil {
		return DomainResult[map[string]any]{}, serr
	}
	var data map[string]any
	if se := mcpapi.DecodeEnvelope(body, &data); se != nil {
		return DomainResult[map[string]any]{}, se
	}
	return DomainResult[map[string]any]{
		Data:       &data,
		ObservedAt: meta.ObservedAt,
		Freshness:  meta.Freshness,
	}, nil
}

func vpsWriteCall(ctx context.Context, c *Client, path string, input any) (DomainResult[map[string]any], *SafeError) {
	var out DomainResult[map[string]any]
	if !c.cfg.WriteEnabled || len(c.cfg.WriteToken) < 32 {
		return out, ErrForbidden
	}
	payload, err := json.Marshal(input)
	if err != nil || len(payload) > 32*1024 {
		return out, ErrInvalidArgument
	}
	ctx, cancel := context.WithTimeout(ctx, c.cfg.TotalTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.origin+path, bytes.NewReader(payload))
	if err != nil {
		return out, ErrInvalidArgument
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-MCP-Write-Token", c.cfg.WriteToken)
	resp, err := c.http.Do(req)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) || isTimeout(err) {
			return out, ErrTimeout
		}
		return out, ErrUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return out, ErrRedirect
	}
	b, serr := c.readBounded(resp)
	if serr != nil {
		return out, serr
	}
	if resp.StatusCode != http.StatusOK {
		return out, mcpapi.DecodeErrorEnvelope(b, mcpapi.FromHTTPStatus(resp.StatusCode))
	}
	var data map[string]any
	if se := mcpapi.DecodeEnvelope(b, &data); se != nil {
		return out, se
	}
	var meta struct {
		ObservedAt string `json:"observed_at"`
		Freshness  string `json:"freshness"`
	}
	_ = json.Unmarshal(b, &meta)
	return DomainResult[map[string]any]{Data: &data, ObservedAt: meta.ObservedAt, Freshness: meta.Freshness}, nil
}

func (c *Client) VPSConfig(ctx context.Context, in VPSConfigInput) (DomainResult[map[string]any], *SafeError) {
	return vpsWriteCall(ctx, c, "/api/mcp/v1/vps/config", in)
}

func (c *Client) VPSService(ctx context.Context, in VPSServiceInput) (DomainResult[map[string]any], *SafeError) {
	return vpsWriteCall(ctx, c, "/api/mcp/v1/vps/service", in)
}

func (c *Client) VPSExecSafe(ctx context.Context, in VPSExecSafeInput) (DomainResult[map[string]any], *SafeError) {
	return vpsWriteCall(ctx, c, "/api/mcp/v1/vps/exec", in)
}
