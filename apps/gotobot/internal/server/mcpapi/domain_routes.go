package mcpapi

import (
	"context"
	"gotobot/internal/server/ops"
	"net/http"
	"net/url"
)

type domainQuery func(context.Context, *ops.MCPReadService, Page, url.Values) (any, Freshness, error)

func (s *Server) domain(scope string, keys []string, query domainQuery) http.HandlerFunc {
	allowed := map[string]struct{}{}
	for _, k := range keys {
		allowed[k] = struct{}{}
	}
	return s.wrap(scope, func(w http.ResponseWriter, r *http.Request) {
		page, bad := parsePage(r, s.cfg.MaxPage, allowed)
		if bad != "" {
			writeError(w, 400, bad)
			return
		}
		p, ok := s.cfg.Provider.(*LedgerProvider)
		if !ok || p == nil || p.domain == nil {
			writeError(w, 503, ErrProviderUnavailable)
			return
		}
		data, fresh, err := query(r.Context(), p.domain, page, r.URL.Query())
		if err != nil {
			queryError(w, err)
			return
		}
		s.respond(w, data, fresh)
	})
}
func opsPage[T any](e ops.Envelope, p ops.Page, err error) (any, Freshness, error) {
	if err != nil {
		return nil, FreshnessUnknown, err
	}
	items, ok := p.Items.([]T)
	if !ok {
		return nil, FreshnessUnknown, errInvalidQuery
	}
	return ops.MCPPage[T]{Items: items, NextCursor: p.NextCursor, Limit: p.Limit, Total: p.Total}, Freshness(e.Freshness), nil
}
func (s *Server) registerDomainRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/mcp/v1/system", s.domain(ScopeStatus, []string{}, func(ctx context.Context, d *ops.MCPReadService, p Page, q url.Values) (any, Freshness, error) {
		v, e := d.System(ctx)
		return v, FreshnessUnknown, e
	}))
	mux.HandleFunc("/api/mcp/v1/resources", s.domain(ScopeStatus, []string{}, func(ctx context.Context, d *ops.MCPReadService, p Page, q url.Values) (any, Freshness, error) {
		v, e := d.Resources(ctx)
		return v, FreshnessUnknown, e
	}))
	mux.HandleFunc("/api/mcp/v1/events", s.domain(ScopeStatus, []string{"limit", "cursor", "severity", "module", "time_range"}, func(ctx context.Context, d *ops.MCPReadService, p Page, q url.Values) (any, Freshness, error) {
		v, e := d.Events(ctx, p.Limit, p.Cursor, q.Get("severity"), q.Get("module"), q.Get("time_range"))
		return v, FreshnessUnknown, e
	}))
	mux.HandleFunc("/api/mcp/v1/audit", s.domain(ScopeAudit, []string{"limit", "cursor"}, func(ctx context.Context, d *ops.MCPReadService, p Page, q url.Values) (any, Freshness, error) {
		v, e := d.Audit(ctx, p.Limit, p.Cursor)
		return v, FreshnessUnknown, e
	}))
	mux.HandleFunc("/api/mcp/v1/monitor/people", s.domain(ScopeMonitor, []string{"limit", "cursor", "platform"}, func(ctx context.Context, d *ops.MCPReadService, p Page, q url.Values) (any, Freshness, error) {
		return opsPage[ops.PersonView](d.Monitor.ListPeople(ctx, q.Get("platform"), p.Cursor, p.Limit))
	}))
	mux.HandleFunc("/api/mcp/v1/monitor/person", s.domain(ScopeMonitor, []string{"person_alias"}, func(ctx context.Context, d *ops.MCPReadService, p Page, q url.Values) (any, Freshness, error) {
		if _, ok := parseSingleID(q.Get("person_alias")); !ok {
			return nil, FreshnessUnknown, errInvalidQuery
		}
		v, f, e := d.Person(ctx, q.Get("person_alias"))
		return v, Freshness(f), e
	}))
	mux.HandleFunc("/api/mcp/v1/monitor/sources", s.domain(ScopeMonitor, []string{"limit", "cursor", "platform", "state"}, func(ctx context.Context, d *ops.MCPReadService, p Page, q url.Values) (any, Freshness, error) {
		return opsPage[ops.SourceAccountView](d.Monitor.ListSourceAccounts(ctx, q.Get("platform"), q.Get("state"), p.Cursor, p.Limit))
	}))
	mux.HandleFunc("/api/mcp/v1/monitor/catalog", s.domain(ScopeMonitor, []string{"limit", "cursor", "platform"}, func(ctx context.Context, d *ops.MCPReadService, p Page, q url.Values) (any, Freshness, error) {
		v, e := d.SourceCatalog(ctx, q.Get("platform"), p.Limit, p.Cursor)
		return v, FreshnessUnknown, e
	}))
	mux.HandleFunc("/api/mcp/v1/monitor/config", s.domain(ScopeMonitor, []string{"limit", "cursor"}, func(ctx context.Context, d *ops.MCPReadService, p Page, q url.Values) (any, Freshness, error) {
		v, e := d.MonitorConfig(ctx, p.Limit, p.Cursor)
		return v, FreshnessUnknown, e
	}))
	mux.HandleFunc("/api/mcp/v1/monitor/status", s.domain(ScopeMonitor, []string{"limit", "cursor"}, func(ctx context.Context, d *ops.MCPReadService, p Page, q url.Values) (any, Freshness, error) {
		return opsPage[ops.CollectorStateView](d.Monitor.ListCollectorStates(ctx, p.Cursor, p.Limit))
	}))
	mux.HandleFunc("/api/mcp/v1/monitor/runtime", s.domain(ScopeMonitor, []string{"limit", "cursor"}, func(ctx context.Context, d *ops.MCPReadService, p Page, q url.Values) (any, Freshness, error) {
		v, e := d.CollectorRuntime(ctx, p.Limit, p.Cursor)
		return v, FreshnessUnknown, e
	}))
	mux.HandleFunc("/api/mcp/v1/monitor/archive", s.domain(ScopeMonitor, []string{"limit", "cursor", "platform", "status"}, func(ctx context.Context, d *ops.MCPReadService, p Page, q url.Values) (any, Freshness, error) {
		return opsPage[ops.UpdateView](d.Monitor.ListRecentUpdates(ctx, q.Get("platform"), q.Get("status"), p.Cursor, p.Limit))
	}))
	mux.HandleFunc("/api/mcp/v1/monitor/replays", s.domain(ScopeMonitor, []string{"limit", "cursor"}, func(ctx context.Context, d *ops.MCPReadService, p Page, q url.Values) (any, Freshness, error) {
		v, e := d.Replays(ctx, p.Limit, p.Cursor)
		return v, FreshnessUnknown, e
	}))
	mux.HandleFunc("/api/mcp/v1/monitor/replay-cache", s.domain(ScopeMonitor, []string{"limit", "cursor"}, func(ctx context.Context, d *ops.MCPReadService, p Page, q url.Values) (any, Freshness, error) {
		v, e := d.ReplayCache(ctx, p.Limit, p.Cursor)
		return v, FreshnessUnknown, e
	}))
	mux.HandleFunc("/api/mcp/v1/monitor/cookies", s.domain(ScopeSensitive, []string{"limit", "cursor"}, func(ctx context.Context, d *ops.MCPReadService, p Page, q url.Values) (any, Freshness, error) {
		v, e := d.Cookies(ctx, p.Limit, p.Cursor)
		return v, FreshnessUnknown, e
	}))
	mux.HandleFunc("/api/mcp/v1/monitor/cookie-scopes", s.domain(ScopeSensitive, []string{"limit", "cursor"}, func(ctx context.Context, d *ops.MCPReadService, p Page, q url.Values) (any, Freshness, error) {
		v, e := d.CookieScopes(ctx, p.Limit, p.Cursor)
		return v, FreshnessUnknown, e
	}))
	mux.HandleFunc("/api/mcp/v1/recording/showroom/overview", s.domain(ScopeRecording, []string{}, func(ctx context.Context, d *ops.MCPReadService, p Page, q url.Values) (any, Freshness, error) {
		v, f, e := d.ShowroomOverview(ctx)
		return v, Freshness(f), e
	}))
	mux.HandleFunc("/api/mcp/v1/recording/showroom/observed-rooms", s.domain(ScopeRecording, []string{"limit", "cursor"}, func(ctx context.Context, d *ops.MCPReadService, p Page, q url.Values) (any, Freshness, error) {
		return opsPage[ops.ShowroomRoomView](d.Recording.ListShowroomRooms(ctx, p.Cursor, p.Limit))
	}))
	mux.HandleFunc("/api/mcp/v1/recording/showroom/configured-rooms", s.domain(ScopeRecording, []string{"limit", "cursor"}, func(ctx context.Context, d *ops.MCPReadService, p Page, q url.Values) (any, Freshness, error) {
		return opsPage[string](d.Recording.ListConfiguredShowroomRooms(ctx, p.Cursor, p.Limit))
	}))
	mux.HandleFunc("/api/mcp/v1/recording/showroom/history", s.domain(ScopeRecording, []string{"limit", "cursor"}, func(ctx context.Context, d *ops.MCPReadService, p Page, q url.Values) (any, Freshness, error) {
		v, f, e := d.ShowroomHistory(ctx, p.Limit, p.Cursor)
		return v, Freshness(f), e
	}))
	mux.HandleFunc("/api/mcp/v1/recording/showroom/deliveries", s.domain(ScopeRecording, []string{"limit", "cursor"}, func(ctx context.Context, d *ops.MCPReadService, p Page, q url.Values) (any, Freshness, error) {
		return opsPage[ops.ShowroomDeliveryView](d.Recording.ListShowroomDeliveries(ctx, p.Cursor, p.Limit))
	}))
	mux.HandleFunc("/api/mcp/v1/recording/streamlink/targets", s.domain(ScopeRecording, []string{"limit", "cursor"}, func(ctx context.Context, d *ops.MCPReadService, p Page, q url.Values) (any, Freshness, error) {
		return opsPage[ops.StreamlinkTargetView](d.Recording.ListStreamlinkTargets(ctx, p.Cursor, p.Limit))
	}))
	mux.HandleFunc("/api/mcp/v1/recording/streamlink/overview", s.domain(ScopeRecording, []string{}, func(ctx context.Context, d *ops.MCPReadService, p Page, q url.Values) (any, Freshness, error) {
		v, f, e := d.StreamlinkOverview(ctx)
		return v, Freshness(f), e
	}))
	mux.HandleFunc("/api/mcp/v1/recording/showroom/integration", s.domain(ScopeRecording, []string{}, func(ctx context.Context, d *ops.MCPReadService, p Page, q url.Values) (any, Freshness, error) {
		f, v, e := d.Recording.ShowroomIntegrationSummary(ctx)
		return v, Freshness(f.Freshness), e
	}))
	mux.HandleFunc("/api/mcp/v1/config/accounts", s.domain(ScopeConfig, []string{"limit", "cursor"}, func(ctx context.Context, d *ops.MCPReadService, p Page, q url.Values) (any, Freshness, error) {
		v, e := d.Accounts(ctx, p.Limit, p.Cursor)
		return v, FreshnessUnknown, e
	}))
	mux.HandleFunc("/api/mcp/v1/config/targets", s.domain(ScopeConfig, []string{"limit", "cursor"}, func(ctx context.Context, d *ops.MCPReadService, p Page, q url.Values) (any, Freshness, error) {
		v, e := d.Targets(ctx, p.Limit, p.Cursor)
		return v, FreshnessUnknown, e
	}))
	mux.HandleFunc("/api/mcp/v1/config/failures", s.domain(ScopeConfig, []string{"limit", "cursor"}, func(ctx context.Context, d *ops.MCPReadService, p Page, q url.Values) (any, Freshness, error) {
		_, includeLedger := s.scopes[ScopeTasks]
		v, e := d.ScopedFailures(ctx, p.Limit, p.Cursor, includeLedger)
		return v, FreshnessUnknown, e
	}))
	mux.HandleFunc("/api/mcp/v1/config/delivery-rules", s.domain(ScopeConfig, []string{"limit", "cursor"}, func(ctx context.Context, d *ops.MCPReadService, p Page, q url.Values) (any, Freshness, error) {
		v, e := d.DeliveryRules(ctx, p.Limit, p.Cursor)
		return v, FreshnessUnknown, e
	}))
	mux.HandleFunc("/api/mcp/v1/config/routes", s.domain(ScopeConfig, []string{"limit", "cursor"}, func(ctx context.Context, d *ops.MCPReadService, p Page, q url.Values) (any, Freshness, error) {
		v, e := d.Routes(ctx, p.Limit, p.Cursor)
		return v, FreshnessUnknown, e
	}))
	mux.HandleFunc("/api/mcp/v1/config/route-preview", s.domain(ScopeConfig, []string{"source_alias"}, func(ctx context.Context, d *ops.MCPReadService, p Page, q url.Values) (any, Freshness, error) {
		if _, ok := parseSingleID(q.Get("source_alias")); !ok {
			return nil, FreshnessUnknown, errInvalidQuery
		}
		v, e := d.Preview(ctx, q.Get("source_alias"))
		return v, FreshnessUnknown, e
	}))
	mux.HandleFunc("/api/mcp/v1/config/notifications", s.domain(ScopeConfig, []string{"limit", "cursor"}, func(ctx context.Context, d *ops.MCPReadService, p Page, q url.Values) (any, Freshness, error) {
		v, e := d.Notifications(ctx, p.Limit, p.Cursor)
		return v, FreshnessUnknown, e
	}))
	mux.HandleFunc("/api/mcp/v1/config/integrations", s.domain(ScopeConfig, []string{"limit", "cursor"}, func(ctx context.Context, d *ops.MCPReadService, p Page, q url.Values) (any, Freshness, error) {
		v, e := d.Integrations(ctx, p.Limit, p.Cursor)
		return v, FreshnessUnknown, e
	}))
	mux.HandleFunc("/api/mcp/v1/config/qq-link", s.domain(ScopeConfig, []string{"limit", "cursor"}, func(ctx context.Context, d *ops.MCPReadService, p Page, q url.Values) (any, Freshness, error) {
		v, e := d.QQ(ctx, p.Limit, p.Cursor)
		return v, FreshnessUnknown, e
	}))
	mux.HandleFunc("/api/mcp/v1/config/p3/accounts", s.domain(ScopeConfig, []string{"limit", "cursor"}, func(ctx context.Context, d *ops.MCPReadService, p Page, q url.Values) (any, Freshness, error) {
		v, e := d.P3Accounts(ctx, p.Limit, p.Cursor)
		return v, FreshnessUnknown, e
	}))
	mux.HandleFunc("/api/mcp/v1/config/p3/routes", s.domain(ScopeConfig, []string{"limit", "cursor"}, func(ctx context.Context, d *ops.MCPReadService, p Page, q url.Values) (any, Freshness, error) {
		v, e := d.P3Routes(ctx, p.Limit, p.Cursor)
		return v, FreshnessUnknown, e
	}))
	mux.HandleFunc("/api/mcp/v1/config/priority", s.domain(ScopeConfig, []string{}, func(ctx context.Context, d *ops.MCPReadService, p Page, q url.Values) (any, Freshness, error) {
		v, e := d.Priority(ctx)
		return v, FreshnessUnknown, e
	}))
}
