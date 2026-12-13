package gotobotclient

import (
	"context"
	"gotorelay/mcp/internal/mcpapi"
	"net/url"
	"strconv"
)

func isDomainPath(path string) bool {
	switch path {
	case "/api/mcp/v1/system", "/api/mcp/v1/resources", "/api/mcp/v1/events", "/api/mcp/v1/audit", "/api/mcp/v1/monitor/people", "/api/mcp/v1/monitor/person", "/api/mcp/v1/monitor/sources", "/api/mcp/v1/monitor/catalog", "/api/mcp/v1/monitor/config", "/api/mcp/v1/monitor/status", "/api/mcp/v1/monitor/runtime", "/api/mcp/v1/monitor/archive", "/api/mcp/v1/monitor/replays", "/api/mcp/v1/monitor/replay-cache", "/api/mcp/v1/monitor/cookies", "/api/mcp/v1/monitor/cookie-scopes", "/api/mcp/v1/recording/showroom/overview", "/api/mcp/v1/recording/showroom/observed-rooms", "/api/mcp/v1/recording/showroom/configured-rooms", "/api/mcp/v1/recording/showroom/history", "/api/mcp/v1/recording/showroom/deliveries", "/api/mcp/v1/recording/streamlink/targets", "/api/mcp/v1/recording/streamlink/overview", "/api/mcp/v1/recording/showroom/integration", "/api/mcp/v1/config/accounts", "/api/mcp/v1/config/targets", "/api/mcp/v1/config/failures", "/api/mcp/v1/config/delivery-rules", "/api/mcp/v1/config/routes", "/api/mcp/v1/config/route-preview", "/api/mcp/v1/config/notifications", "/api/mcp/v1/config/integrations", "/api/mcp/v1/config/qq-link", "/api/mcp/v1/config/p3/accounts", "/api/mcp/v1/config/p3/routes", "/api/mcp/v1/config/priority":
		return true
	}
	return false
}

type DomainResult[T any] struct {
	Data       *T
	ObservedAt string
	Freshness  string
}

// QueryDomain accepts a fixed route selected by the registered tool, never a caller URL.
func QueryDomain[T any](ctx context.Context, c *Client, path string, limit int, cursor string, filters map[string]string) (DomainResult[T], *SafeError) {
	var out DomainResult[T]
	if !isDomainPath(path) || validatePageQuery(PageQuery{Limit: limit, Cursor: cursor}) != nil {
		return out, ErrInvalidArgument
	}
	v := url.Values{}
	if limit > 0 {
		v.Set("limit", strconv.Itoa(limit))
	}
	if cursor != "" {
		v.Set("cursor", cursor)
	}
	for k, x := range filters {
		if x == "" {
			continue
		}
		if len(x) > 160 {
			return out, ErrInvalidArgument
		}
		v.Set(k, x)
	}
	ctx, cancel := context.WithTimeout(ctx, c.cfg.TotalTimeout)
	defer cancel()
	body, meta, e := c.get(ctx, path, v.Encode())
	if e != nil {
		return out, e
	}
	var data T
	if e := mcpapi.DecodeEnvelope(body, &data); e != nil {
		return out, e
	}
	out.Data = &data
	out.ObservedAt = meta.ObservedAt
	out.Freshness = meta.Freshness
	return out, nil
}
