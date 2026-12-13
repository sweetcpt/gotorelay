package ops

import (
	"context"
	"sort"
	"strings"
	"time"
)

type MCPCookieUsageView struct {
	ScopeAlias    string    `json:"scope_alias"`
	Status        string    `json:"status"`
	CooldownUntil time.Time `json:"cooldown_until,omitempty"`
	FailureStreak int       `json:"failure_streak"`
	AlertLevel    int       `json:"alert_level"`
	SafeErrorCode string    `json:"safe_error_code,omitempty"`
	UpdatedAt     time.Time `json:"updated_at,omitempty"`
}
type MCPCookieView struct {
	SlotAlias        string               `json:"slot_alias"`
	Platform         string               `json:"platform"`
	DisplayName      string               `json:"display_name,omitempty"`
	Kind             string               `json:"kind,omitempty"`
	SizeBytes        int64                `json:"size_bytes"`
	Present          bool                 `json:"present"`
	FormatValid      *bool                `json:"format_valid"`
	UsingFallback    bool                 `json:"using_fallback"`
	UpdatedAt        time.Time            `json:"updated_at,omitempty"`
	HealthState      string               `json:"health_state"`
	SelectedScopes   []string             `json:"selected_scopes"`
	CompatibleScopes []string             `json:"compatible_scopes"`
	Usage            []MCPCookieUsageView `json:"usage"`
}

func (s *MCPReadService) Cookies(ctx context.Context, limit int, cursor string) (MCPPage[MCPCookieView], error) {
	if s.d.cookieManager == nil && s.d.instagramCookies == nil {
		return MCPPage[MCPCookieView]{}, errMCPUnavailable
	}
	items := []MCPCookieView{}
	keys := []string{}
	if s.d.cookieManager != nil {
		entries, e := s.d.cookieManager.List()
		if e != nil {
			return MCPPage[MCPCookieView]{}, e
		}
		for _, a := range entries {
			if e := boundNested(len(a.UsageStates) + len(a.CompatibleScopes) + len(a.UsageScopes)); e != nil {
				return MCPPage[MCPCookieView]{}, e
			}
			valid := a.FormatValid
			v := MCPCookieView{SlotAlias: s.alias("slot_", a.ID), Platform: mcpPlatform(a.Platform), DisplayName: mcpDisplay(a.Name), Kind: mcpEnum(a.Kind, "file", "slot", "directory", "legacy", "upload", "download"), SizeBytes: a.SizeBytes, Present: a.Present, FormatValid: &valid, UsingFallback: a.UsingFallback, UpdatedAt: a.UpdatedAt, HealthState: "unknown", SelectedScopes: s.aliases("scope_", a.UsageScopes), CompatibleScopes: s.aliases("scope_", a.CompatibleScopes), Usage: []MCPCookieUsageView{}}
			for id, u := range a.UsageStates {
				v.Usage = append(v.Usage, MCPCookieUsageView{ScopeAlias: s.alias("scope_", id), Status: mcpEnum(u.Status, "cooling", "ready", "available", "active", "unknown", "cooldown", "cooling_down", "needs_login", "disabled", "failed", "paused", "missing", "unavailable", "rate_limited"), CooldownUntil: u.CooldownUntil, FailureStreak: u.FailureStreak, AlertLevel: u.AlertLevel, SafeErrorCode: mcpClassifyCollectorError(u.LastError), UpdatedAt: u.UpdatedAt})
			}
			sort.Slice(v.Usage, func(i, j int) bool { return v.Usage[i].ScopeAlias < v.Usage[j].ScopeAlias })
			items = append(items, v)
			keys = append(keys, "manager:"+v.SlotAlias)
		}
	}
	if s.d.instagramCookies != nil {
		slots, e := s.d.instagramCookies.List()
		if e != nil {
			return MCPPage[MCPCookieView]{}, e
		}
		for _, a := range AuthHealthFromSlots(slots, time.Now(), s.key) {
			v := MCPCookieView{SlotAlias: a.SlotAlias, Platform: "instagram", Kind: "slot", SizeBytes: a.SizeBytes, Present: true, UpdatedAt: a.UpdatedAt, HealthState: "unknown", SelectedScopes: []string{}, CompatibleScopes: []string{}, Usage: []MCPCookieUsageView{}}
			items = append(items, v)
			keys = append(keys, "instagram:"+v.SlotAlias)
		}
	}
	if ctx.Err() != nil {
		return MCPPage[MCPCookieView]{}, ctx.Err()
	}
	return domainPage(s, "cookies", items, keys, limit, cursor)
}

type MCPCookieScopeView struct {
	ScopeAlias   string `json:"scope_alias"`
	Category     string `json:"category"`
	Platform     string `json:"platform"`
	RuntimeAlias string `json:"runtime_alias,omitempty"`
}

func (s *MCPReadService) CookieScopes(ctx context.Context, limit int, cursor string) (MCPPage[MCPCookieScopeView], error) {
	if s.d.cookieManager == nil {
		return MCPPage[MCPCookieScopeView]{}, errMCPUnavailable
	}
	items := []MCPCookieScopeView{}
	keys := []string{}
	for _, a := range s.d.cookieManager.UsageScopes() {
		v := MCPCookieScopeView{ScopeAlias: s.alias("scope_", a.ID), Category: "unknown"}
		if prefix, rest, ok := strings.Cut(a.ID, "."); ok && (prefix == "download" || prefix == "legacy") {
			v.Category = prefix
			v.Platform = mcpPlatform(rest)
		}
		if strings.HasPrefix(a.ID, "collector:") {
			v.Category = "collector"
			key := strings.TrimPrefix(a.ID, "collector:")
			p, _, _ := strings.Cut(key, ":")
			v.Platform = mcpPlatform(p)
			v.RuntimeAlias = s.alias("runtime_", key)
		}
		items = append(items, v)
		keys = append(keys, v.ScopeAlias)
	}
	if ctx.Err() != nil {
		return MCPPage[MCPCookieScopeView]{}, ctx.Err()
	}
	return domainPage(s, "cookie-scopes", items, keys, limit, cursor)
}

type MCPQQGroupView struct {
	GroupAlias    string          `json:"group_alias"`
	Bound         bool            `json:"bound"`
	Enabled       bool            `json:"enabled"`
	ActiveAllowed *bool           `json:"active_allowed,omitempty"`
	SourceRooms   []MCPQQRoomView `json:"source_rooms"`
	NotBefore     time.Time       `json:"not_before,omitempty"`
	BoundAt       time.Time       `json:"bound_at,omitempty"`
}
type MCPQQRoomView struct {
	Platform  string `json:"platform"`
	RoomAlias string `json:"room_alias"`
}
type MCPQQView struct {
	Configured            bool                    `json:"configured"`
	Enabled               bool                    `json:"enabled"`
	Legacy                bool                    `json:"legacy"`
	SecretConfigured      bool                    `json:"secret_configured"`
	RestartRequired       bool                    `json:"restart_required"`
	UpdatedAt             time.Time               `json:"updated_at,omitempty"`
	RuntimeState          string                  `json:"runtime_state"`
	ObservedAt            time.Time               `json:"observed_at,omitempty"`
	HeartbeatAt           time.Time               `json:"heartbeat_at,omitempty"`
	ActiveAllowed         *bool                   `json:"active_allowed,omitempty"`
	CollectorSourcesReady bool                    `json:"collector_sources_ready"`
	SafeErrorCode         string                  `json:"safe_error_code,omitempty"`
	Groups                MCPPage[MCPQQGroupView] `json:"groups"`
	LedgerScope           string                  `json:"ledger_scope"`
}

func (s *MCPReadService) QQ(ctx context.Context, limit int, cursor string) (MCPQQView, error) {
	if s.d.qqLink == nil {
		return MCPQQView{}, errMCPUnavailable
	}
	a, e := s.d.qqLink.Read()
	if e != nil {
		return MCPQQView{}, e
	}
	items := []MCPQQGroupView{}
	keys := []string{}
	for _, t := range a.Targets {
		v := MCPQQGroupView{GroupAlias: s.alias("qq_", t.ID), Bound: t.Bound, Enabled: t.Enabled, NotBefore: t.NotBefore, BoundAt: t.BoundAt, SourceRooms: []MCPQQRoomView{}}
		if allowed, ok := a.Runtime.ActiveAllowedByGroup[t.ID]; ok {
			v.ActiveAllowed = &allowed
		}
		for p, rooms := range t.SourceRooms {
			for _, r := range rooms {
				v.SourceRooms = append(v.SourceRooms, MCPQQRoomView{Platform: mcpPlatform(p), RoomAlias: s.alias("acct_", r)})
			}
		}
		if e := boundNested(len(v.SourceRooms)); e != nil {
			return MCPQQView{}, e
		}
		sort.Slice(v.SourceRooms, func(i, j int) bool {
			return v.SourceRooms[i].Platform+v.SourceRooms[i].RoomAlias < v.SourceRooms[j].Platform+v.SourceRooms[j].RoomAlias
		})
		items = append(items, v)
		keys = append(keys, v.GroupAlias)
	}
	groups, e := domainPage(s, "qq", items, keys, limit, cursor)
	if e != nil {
		return MCPQQView{}, e
	}
	v := MCPQQView{Configured: a.Configured, Enabled: a.Enabled, Legacy: a.Legacy, SecretConfigured: a.SecretConfigured, RestartRequired: a.RestartRequired, UpdatedAt: a.UpdatedAt, RuntimeState: mcpEnum(a.Runtime.State, "unknown", "ready", "connected", "disconnected", "running", "stale", "unavailable", "disabled", "failed", "connecting", "waiting", "online", "offline"), ObservedAt: a.Runtime.ObservedAt, HeartbeatAt: a.Runtime.HeartbeatAt, ActiveAllowed: a.Runtime.ActiveAllowed, CollectorSourcesReady: a.Runtime.CollectorSourcesReady, SafeErrorCode: mcpClassifyCollectorError(a.Runtime.LastError), Groups: groups, LedgerScope: "independent_qq_group_ledger_not_task_receipts"}
	return v, ctx.Err()
}
