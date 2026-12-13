package ops

import (
	"context"
	"errors"
	"fmt"
	"gotobot/internal/scheduler/tasks"
	"sort"
	"strings"
	"time"
)

// MCPReadService holds only the existing local read stores. Its methods do not
// call a dashboard HTTP handler, platform probe, collector, or delivery writer.
type MCPReadService struct {
	d         *Dashboard
	key       string
	Monitor   *MonitorReader
	Recording *RecordingReader
}

func NewMCPReadService(d *Dashboard, key string) (*MCPReadService, error) {
	if d == nil || len(key) < 16 {
		return nil, errors.New("MCP read dependencies unavailable")
	}
	m := MonitorStores{CursorKey: key}
	if d.sourcesTargets != nil {
		m.People = d.sourcesTargets
	}
	if d.sourceRegistry != nil {
		m.Sources = d.sourceRegistry
	}
	if d.collectorState != nil {
		m.State = d.collectorState
	}
	if d.collectorArchive != nil {
		m.Archive = d.collectorArchive
	}
	r := RecordingStores{CursorKey: key}
	if d.showroom != nil {
		r.ShowroomOverview = d.showroom
	}
	if d.showroomDelivery != nil {
		r.ShowroomDelivery = d.showroomDelivery
	}
	if d.showroomBilibili != nil {
		r.RecorderRooms = d.showroomBilibili
		r.ShowroomIntegration = d.showroomBilibili
	}
	if d.streamlink != nil {
		r.Streamlink = d.streamlink
	}
	return &MCPReadService{d: d, key: key, Monitor: NewMonitorReader(m), Recording: NewRecordingReader(r)}, nil
}

var ErrMCPMissing = errors.New("object not found")
var errMCPUnavailable = errors.New("query dependency unavailable")

type MCPPage[T any] struct {
	Items      []T    `json:"items"`
	NextCursor string `json:"next_cursor,omitempty"`
	Limit      int    `json:"limit"`
	Total      int    `json:"total"`
}

// Paged inventories are bound to the full ordered set of keys; if records enter
// or leave between requests the old cursor is rejected, rather than skipping.
func domainPage[T any](s *MCPReadService, route string, items []T, keys []string, limit int, cursor string) (MCPPage[T], error) {
	n, e := mcpValidateLimit(limit)
	if e != nil {
		return MCPPage[T]{}, e
	}
	p, e := mcpSlicePage(keys, n, cursor, mcpCursorFingerprint(s.key, route), s.key, time.Now().UTC())
	if e != nil {
		return MCPPage[T]{}, e
	}
	idx := map[string]int{}
	for i, k := range keys {
		if _, exists := idx[k]; exists {
			return MCPPage[T]{}, errors.New("duplicate query identity")
		}
		idx[k] = i
	}
	out := MCPPage[T]{Items: []T{}, Limit: n, Total: p.Total, NextCursor: p.NextCursor}
	for _, k := range p.Items.([]string) {
		out.Items = append(out.Items, items[idx[k]])
	}
	return out, nil
}
func (s *MCPReadService) alias(prefix, raw string) string { return mcpAlias(s.key, prefix, raw) }
func (s *MCPReadService) aliases(prefix string, raw []string) []string {
	out := []string{}
	for _, a := range raw {
		if a != "" {
			out = append(out, s.alias(prefix, a))
		}
	}
	return out
}
func boundNested(n int) error {
	if n > 100 {
		return errors.New("nested record set exceeds bound")
	}
	return nil
}

type MCPSystemView struct {
	EventSummary                   map[string]int `json:"event_summary"`
	Targets                        int            `json:"targets"`
	Routes                         int            `json:"routes"`
	RouteAuthority                 string         `json:"route_authority"`
	TaskWarnings                   int            `json:"task_warnings"`
	AccountsConfigured             bool           `json:"accounts_configured"`
	ShowroomConfigured             bool           `json:"showroom_configured"`
	P3Configured                   bool           `json:"p3_configured"`
	TelegramVerificationConfigured bool           `json:"telegram_verification_configured"`
	CollectorRuntimeConfigured     bool           `json:"collector_runtime_configured"`
	StreamlinkConfigured           bool           `json:"streamlink_configured"`
	QQLinkConfigured               bool           `json:"qq_link_configured"`
}

func (s *MCPReadService) System(ctx context.Context) (MCPSystemView, error) {
	d := s.d
	if d.ledger == nil || d.manager == nil {
		return MCPSystemView{}, errMCPUnavailable
	}
	v := MCPSystemView{Targets: len(d.manager.Targets()), Routes: len(d.manager.Routes()), RouteAuthority: string(d.manager.RouteAuthority()), AccountsConfigured: d.accounts != nil, ShowroomConfigured: d.showroom != nil, P3Configured: d.p3 != nil, TelegramVerificationConfigured: d.verifier != nil, CollectorRuntimeConfigured: d.collectorRuntime != nil, StreamlinkConfigured: d.streamlink != nil, QQLinkConfigured: d.qqLink != nil}
	if err := d.ledger.WalkRecords(ctx, func(a tasks.Record) bool {
		if a.Warning != "" {
			v.TaskWarnings++
		}
		return true
	}); err != nil {
		return MCPSystemView{}, err
	}
	if d.store != nil {
		v.EventSummary = map[string]int{}
		for _, event := range d.store.Events(0) {
			v.EventSummary[mcpEventSource(event.Source)+":"+mcpEventStatus(event.Status)]++
		}
	}
	return v, ctx.Err()
}

type MCPResourceView struct {
	FreeBytes       *int64 `json:"free_bytes"`
	WarnBytes       int64  `json:"warn_bytes"`
	PauseBytes      int64  `json:"pause_bytes"`
	CriticalBytes   int64  `json:"critical_bytes"`
	State           string `json:"state"`
	PausedTasks     int    `json:"paused_tasks"`
	RetainedRecords int    `json:"retained_records"`
}

func (s *MCPReadService) Resources(ctx context.Context) (MCPResourceView, error) {
	d := s.d
	if d.ledger == nil || d.diskProbePath == "" {
		return MCPResourceView{}, errMCPUnavailable
	}
	v := MCPResourceView{WarnBytes: 20 << 30, PauseBytes: 5 << 30, CriticalBytes: 1 << 30, State: "unknown"}
	n := diskFreeBytes(d.diskProbePath)
	if n >= 0 {
		v.FreeBytes = &n
		switch {
		case n < v.CriticalBytes:
			v.State = "critical"
		case n < v.PauseBytes:
			v.State = "paused"
		case n < v.WarnBytes:
			v.State = "warning"
		default:
			v.State = "ok"
		}
	}
	if err := d.ledger.WalkRecords(ctx, func(a tasks.Record) bool {
		switch {
		case a.Status == tasks.StatusPending && strings.HasPrefix(a.Warning, "磁盘空间"):
			v.PausedTasks++
		case a.Status == tasks.StatusCleanupPending || a.Status == tasks.StatusFailed:
			v.RetainedRecords++
		}
		return true
	}); err != nil {
		return MCPResourceView{}, err
	}
	return v, ctx.Err()
}

type MCPEventView struct {
	At           time.Time `json:"at"`
	Source       string    `json:"source"`
	SubjectAlias string    `json:"subject_alias"`
	Stage        string    `json:"stage"`
	Status       string    `json:"status"`
	Platform     string    `json:"platform,omitempty"`
	HasMedia     bool      `json:"has_media"`
	HasMessage   bool      `json:"has_message"`
}

func mcpEventSource(raw string) string {
	return mcpEnum(raw, "gotobot", "tgbot", "worker", "queue", "collector", "collectors", "showroom", "streamlink", "monitor", "qqlink", "telegram", "y2a", "delivery", "download", "system", "x", "instagram", "youtube", "melink", "joylink", "tiktok", "tiktoklive", "ops", "bilibili", "acfun", "openlist", "p3", "api", "unknown")
}
func mcpEventStatus(raw string) string {
	return mcpEnum(raw, "ok", "success", "done", "downloaded", "failed", "error", "warning", "warn", "info", "pending", "running", "skipped", "blocked", "uncertain", "started", "finished", "retrying", "timeout", "paused", "unknown")
}
func (s *MCPReadService) Events(ctx context.Context, limit int, cursor, severity, module, window string) (MCPPage[MCPEventView], error) {
	if s.d.store == nil {
		return MCPPage[MCPEventView]{}, errMCPUnavailable
	}
	if severity != "" && severity != "failed" && severity != "warning" && severity != "success" {
		return MCPPage[MCPEventView]{}, ErrMCPInvalidArgument
	}
	if module != "" && mcpEventSource(module) != module {
		return MCPPage[MCPEventView]{}, ErrMCPInvalidArgument
	}
	now := time.Now()
	cutoff := time.Time{}
	switch window {
	case "":
	case "24h":
		cutoff = now.Add(-24 * time.Hour)
	case "7d":
		cutoff = now.Add(-7 * 24 * time.Hour)
	default:
		return MCPPage[MCPEventView]{}, ErrMCPInvalidArgument
	}
	items := []MCPEventView{}
	keys := []string{}
	for i, a := range s.d.store.Events(0) {
		source, status := mcpEventSource(a.Source), mcpEventStatus(a.Status)
		if (module != "" && source != module) || a.At.Before(cutoff) {
			continue
		}
		if severity != "" && !(severity == "success" && (status == "success" || status == "done" || status == "downloaded")) && !(severity == "warning" && (status == "warning" || status == "uncertain")) && status != severity {
			continue
		}
		v := MCPEventView{At: a.At, Source: source, SubjectAlias: s.alias("subject_", a.Subject), Stage: mcpEnum(a.Stage, "download", "upload", "delivery", "cleanup", "task", "queue", "poll", "polling", "fetch", "recording", "notify", "notification", "start", "finish", "error", "replay", "heartbeat", "login", "verify", "collect", "dispatch"), Status: status, Platform: mcpPlatform(a.Platform), HasMedia: a.Media != "", HasMessage: a.Message != ""}
		items = append(items, v)
		keys = append(keys, s.alias("evt_", fmt.Sprintf("%d|%s|%s|%s|%s|%s", i, a.At.Format(time.RFC3339Nano), a.Source, a.Subject, a.Stage, a.Status)))
	}
	if ctx.Err() != nil {
		return MCPPage[MCPEventView]{}, ctx.Err()
	}
	return domainPage(s, "events:"+severity+":"+module+":"+window, items, keys, limit, cursor)
}

type MCPAuditView struct {
	At           time.Time `json:"at"`
	Action       string    `json:"action"`
	SubjectAlias string    `json:"subject_alias"`
	HasDetail    bool      `json:"has_detail"`
}

func (s *MCPReadService) Audit(ctx context.Context, limit int, cursor string) (MCPPage[MCPAuditView], error) {
	if s.d.manager == nil {
		return MCPPage[MCPAuditView]{}, errMCPUnavailable
	}
	items := []MCPAuditView{}
	keys := []string{}
	for i, a := range s.d.manager.Audit() {
		v := MCPAuditView{At: a.At, Action: mcpEnum(a.Action, "target.create", "target.update", "target.delete", "route.create", "route.update", "route.delete", "task.retry", "task.cancel", "media.release", "delivery.abandon", "account.create", "account.update", "account.delete", "source.create", "source.update", "source.delete", "source.archive", "source.restore", "cookie.import", "cookie.delete", "cookie.check", "integration.update", "person.create", "person.update", "person.delete", "notification.update", "delivery.update", "login", "logout"), SubjectAlias: s.alias("subject_", a.Subject), HasDetail: a.Detail != ""}
		items = append(items, v)
		keys = append(keys, s.alias("audit_", fmt.Sprintf("%d|%s|%s|%s", i, a.At.Format(time.RFC3339Nano), a.Action, a.Subject)))
	}
	if ctx.Err() != nil {
		return MCPPage[MCPAuditView]{}, ctx.Err()
	}
	return domainPage(s, "audit", items, keys, limit, cursor)
}

type MCPSourceOptionView struct {
	SourceAlias       string          `json:"source_alias,omitempty"`
	AccountAlias      string          `json:"account_alias"`
	RuntimeAlias      string          `json:"runtime_alias,omitempty"`
	Platform          string          `json:"platform"`
	DisplayName       string          `json:"display_name,omitempty"`
	PublicHandle      string          `json:"public_handle,omitempty"`
	PersonAlias       string          `json:"person_alias,omitempty"`
	PersonDisplayName string          `json:"person_display_name,omitempty"`
	BindingAlias      string          `json:"binding_alias,omitempty"`
	Enabled           bool            `json:"enabled"`
	Bound             bool            `json:"bound"`
	Legacy            bool            `json:"legacy"`
	BindingConflict   bool            `json:"binding_conflict"`
	RegistryState     string          `json:"registry_state,omitempty"`
	RegistryRevision  uint64          `json:"registry_revision"`
	Runtime           *MCPRuntimeView `json:"runtime,omitempty"`
}
type MCPRuntimeView struct {
	NativeConfigured bool   `json:"native_configured"`
	Managed          bool   `json:"managed"`
	StartupPaused    bool   `json:"startup_paused"`
	PollingEnabled   bool   `json:"polling_enabled"`
	EnabledApplied   bool   `json:"enabled_applied"`
	Reason           string `json:"reason,omitempty"`
}

func (s *MCPReadService) SourceCatalog(ctx context.Context, platform string, limit int, cursor string) (MCPPage[MCPSourceOptionView], error) {
	if platform != "" && !mcpKnownPlatform(platform) {
		return MCPPage[MCPSourceOptionView]{}, ErrMCPInvalidArgument
	}
	if s.d.sourceRegistry == nil && s.d.sourcesTargets == nil {
		return MCPPage[MCPSourceOptionView]{}, errMCPUnavailable
	}
	entries, e := s.d.SourceOptions()
	if e != nil {
		return MCPPage[MCPSourceOptionView]{}, e
	}
	items := []MCPSourceOptionView{}
	keys := []string{}
	for _, a := range entries {
		if platform != "" && string(a.Platform) != platform {
			continue
		}
		v := MCPSourceOptionView{SourceAlias: s.alias("src_", a.SourceID), AccountAlias: s.alias("acct_", a.AccountID), Platform: mcpPlatform(string(a.Platform)), DisplayName: mcpDisplay(a.DisplayName), PublicHandle: mcpPublicHandle(string(a.Platform), a.Handle), PersonAlias: s.alias("per_", a.PersonID), PersonDisplayName: mcpDisplay(a.PersonDisplayName), BindingAlias: s.alias("bnd_", a.BindingID), Enabled: a.Enabled, Bound: a.Bound, Legacy: a.Legacy, BindingConflict: a.BindingConflict, RegistryState: mcpEnum(string(a.RegistryState), "pending_apply", "pending_credential", "applied", "disabled", "archived"), RegistryRevision: a.RegistryRevision}
		if r := a.Runtime; r != nil {
			v.RuntimeAlias = s.alias("runtime_", r.SourceKey)
			v.Runtime = &MCPRuntimeView{NativeConfigured: r.NativeConfigured, Managed: r.Managed, StartupPaused: r.StartupPaused, PollingEnabled: r.PollingEnabled, EnabledApplied: r.EnabledApplied, Reason: mcpEnum(r.Reason, "source_not_registered", "source_registry_unavailable", "requires_configuration", "legacy_source_requires_migration", "shared_runtime_requires_configuration", "control_not_attached", "configuration_changed", "configuration_mismatch", "applied", "disabled", "startup_paused", "enabled", "managed", "source_disabled", "shared_room_control")}
		}
		items = append(items, v)
		keys = append(keys, v.Platform+":"+v.AccountAlias+":"+v.SourceAlias)
	}
	if ctx.Err() != nil {
		return MCPPage[MCPSourceOptionView]{}, ctx.Err()
	}
	return domainPage(s, "source-catalog:"+platform, items, keys, limit, cursor)
}

type MCPMonitorConfigView struct {
	Platform          string    `json:"platform"`
	Enabled           bool      `json:"enabled"`
	FetchLimit        int       `json:"fetch_limit"`
	CooldownMinutes   int       `json:"cooldown_minutes"`
	UsingLegacyCookie bool      `json:"using_legacy_cookie"`
	AccountCount      int       `json:"account_count"`
	UpdatedAt         time.Time `json:"updated_at"`
}

func (s *MCPReadService) MonitorConfig(ctx context.Context, limit int, cursor string) (MCPPage[MCPMonitorConfigView], error) {
	items := []MCPMonitorConfigView{}
	keys := []string{}
	for _, p := range []struct {
		name  string
		store *SourcesXStore
	}{{"x", s.d.sourcesX}, {"instagram", s.d.sourcesInstagram}, {"youtube", s.d.sourcesYoutube}} {
		if p.store == nil {
			continue
		}
		a, e := p.store.Read()
		if e != nil {
			return MCPPage[MCPMonitorConfigView]{}, e
		}
		items = append(items, MCPMonitorConfigView{Platform: p.name, Enabled: a.Enabled, FetchLimit: a.FetchLimit, CooldownMinutes: a.CooldownMinutes, UsingLegacyCookie: a.UsingLegacyCookie, AccountCount: len(a.Accounts), UpdatedAt: a.UpdatedAt})
		keys = append(keys, p.name)
	}
	if len(items) == 0 {
		return MCPPage[MCPMonitorConfigView]{}, errMCPUnavailable
	}
	if ctx.Err() != nil {
		return MCPPage[MCPMonitorConfigView]{}, ctx.Err()
	}
	return domainPage(s, "monitor-config", items, keys, limit, cursor)
}
func (s *MCPReadService) Person(ctx context.Context, alias string) (PersonView, MCPFreshness, error) {
	if s.d.sourcesTargets == nil {
		return PersonView{}, MCPFreshUnknown, errMCPUnavailable
	}
	cursor := ""
	for {
		e, p, err := s.Monitor.ListPeople(ctx, "", cursor, 100)
		if err != nil {
			return PersonView{}, MCPFreshUnknown, err
		}
		for _, person := range p.Items.([]PersonView) {
			if person.PersonAlias == alias {
				return person, e.Freshness, nil
			}
		}
		if p.NextCursor == "" {
			break
		}
		cursor = p.NextCursor
	}
	return PersonView{}, MCPFreshUnknown, ErrMCPMissing
}

type MCPCollectorRuntimeView struct {
	RuntimeAlias string `json:"runtime_alias"`
	Platform     string `json:"platform"`
	Configured   bool   `json:"configured"`
	Paused       bool   `json:"paused"`
}

func (s *MCPReadService) CollectorRuntime(ctx context.Context, limit int, cursor string) (MCPPage[MCPCollectorRuntimeView], error) {
	if s.d.collectorRuntime == nil {
		return MCPPage[MCPCollectorRuntimeView]{}, errMCPUnavailable
	}
	items := []MCPCollectorRuntimeView{}
	keys := []string{}
	paused := map[string]bool{}
	for _, k := range s.d.collectorRuntime.PausedSourceKeys() {
		paused[k] = true
	}
	src := s.d.collectorRuntime.SourceKeys()
	sort.Strings(src)
	for _, k := range src {
		p, _, _ := strings.Cut(k, ":")
		v := MCPCollectorRuntimeView{RuntimeAlias: s.alias("runtime_", k), Platform: mcpPlatform(p), Configured: true, Paused: paused[k]}
		items = append(items, v)
		keys = append(keys, v.RuntimeAlias)
	}
	if ctx.Err() != nil {
		return MCPPage[MCPCollectorRuntimeView]{}, ctx.Err()
	}
	return domainPage(s, "collector-runtime", items, keys, limit, cursor)
}

type MCPReplayView struct {
	RuntimeAlias  string    `json:"runtime_alias"`
	RoomAlias     string    `json:"room_alias"`
	TargetAlias   string    `json:"target_alias"`
	Status        string    `json:"status"`
	TotalSeen     int       `json:"total_seen"`
	Completed     int       `json:"completed"`
	SafeErrorCode string    `json:"safe_error_code,omitempty"`
	UpdatedAt     time.Time `json:"updated_at"`
	CompletedAt   time.Time `json:"completed_at,omitempty"`
}

func (s *MCPReadService) Replays(ctx context.Context, limit int, cursor string) (MCPPage[MCPReplayView], error) {
	if s.d.collectorReplay == nil {
		return MCPPage[MCPReplayView]{}, errMCPUnavailable
	}
	items := []MCPReplayView{}
	keys := []string{}
	for _, a := range s.d.collectorReplay.List() {
		v := MCPReplayView{RuntimeAlias: s.alias("runtime_", a.SourceKey), RoomAlias: s.alias("acct_", a.RoomID), TargetAlias: s.alias("tgt_", a.TargetID), Status: mcpEnum(string(a.Status), "queued", "reading_history", "running", "completed", "failed", "attention"), TotalSeen: a.TotalSeen, Completed: a.Completed, SafeErrorCode: mcpClassifyCollectorError(a.LastError), UpdatedAt: a.UpdatedAt, CompletedAt: a.CompletedAt}
		items = append(items, v)
		keys = append(keys, s.alias("replay_", a.ID))
	}
	if ctx.Err() != nil {
		return MCPPage[MCPReplayView]{}, ctx.Err()
	}
	return domainPage(s, "replays", items, keys, limit, cursor)
}

type MCPReplayCacheView struct {
	Platform         string `json:"platform"`
	RoomAlias        string `json:"room_alias"`
	Count            int    `json:"count"`
	MissingPublished int    `json:"missing_published"`
}

func (s *MCPReadService) ReplayCache(ctx context.Context, limit int, cursor string) (MCPPage[MCPReplayCacheView], error) {
	if s.d.collectorReplay == nil {
		return MCPPage[MCPReplayCacheView]{}, errMCPUnavailable
	}
	items := []MCPReplayCacheView{}
	keys := []string{}
	for _, a := range s.d.collectorReplay.CachedRooms() {
		v := MCPReplayCacheView{Platform: mcpPlatform(a.Platform), RoomAlias: s.alias("acct_", a.RoomID), Count: a.Count, MissingPublished: a.MissingPublished}
		items = append(items, v)
		keys = append(keys, v.Platform+":"+v.RoomAlias)
	}
	if ctx.Err() != nil {
		return MCPPage[MCPReplayCacheView]{}, ctx.Err()
	}
	return domainPage(s, "replay-cache", items, keys, limit, cursor)
}
