package ops

import (
	"context"
	"errors"
	"fmt"
	"time"
)

type MCPShowroomOverview struct {
	Status     string    `json:"status"`
	UpdatedAt  time.Time `json:"updated_at"`
	RoomCount  int       `json:"room_count"`
	Date       string    `json:"date,omitempty"`
	Timezone   string    `json:"timezone,omitempty"`
	Coverage   string    `json:"coverage,omitempty"`
	Downloaded int       `json:"downloaded"`
	Failed     int       `json:"failed"`
	LiveState  string    `json:"live_state"`
}

func (s *MCPReadService) ShowroomOverview(ctx context.Context) (MCPShowroomOverview, MCPFreshness, error) {
	if s.d.showroom == nil {
		return MCPShowroomOverview{}, MCPFreshUnknown, errMCPUnavailable
	}
	v := s.d.showroom.Read()
	if err := ctx.Err(); err != nil {
		return MCPShowroomOverview{}, MCPFreshUnknown, err
	}
	if v.UpdatedAt.IsZero() {
		return MCPShowroomOverview{}, MCPFreshUnknown, errMCPUnavailable
	}
	date := ""
	if _, e := time.Parse("2006-01-02", v.Today.Date); e == nil {
		date = v.Today.Date
	}
	tz := ""
	if _, e := time.LoadLocation(v.Today.Timezone); e == nil {
		tz = v.Today.Timezone
	}
	return MCPShowroomOverview{Status: mcpEnum(v.Status, "ready", "stale", "unknown", "missing", "unavailable"), UpdatedAt: v.UpdatedAt, RoomCount: len(v.Rooms), Date: date, Timezone: tz, Coverage: mcpEnum(v.Today.Coverage, "complete", "partial", "unknown", "full", "today", "recent", "retained"), Downloaded: v.Today.Downloaded, Failed: v.Today.Failed, LiveState: "unknown"}, mcpFreshnessFromShowroom(v, time.Now()), nil
}

type MCPShowroomHistoryItem struct {
	RoomAlias string    `json:"room_alias"`
	At        time.Time `json:"at"`
	Kind      string    `json:"kind"`
	Result    string    `json:"result,omitempty"`
}

func (s *MCPReadService) ShowroomHistory(ctx context.Context, limit int, cursor string) (MCPPage[MCPShowroomHistoryItem], MCPFreshness, error) {
	if s.d.showroom == nil {
		return MCPPage[MCPShowroomHistoryItem]{}, MCPFreshUnknown, errMCPUnavailable
	}
	v := s.d.showroom.Read()
	if v.UpdatedAt.IsZero() {
		return MCPPage[MCPShowroomHistoryItem]{}, MCPFreshUnknown, errMCPUnavailable
	}
	items := []MCPShowroomHistoryItem{}
	keys := []string{}
	add := func(room, kind, result string, at time.Time) {
		alias := s.alias("room_", room)
		items = append(items, MCPShowroomHistoryItem{RoomAlias: alias, At: at, Kind: kind, Result: result})
		keys = append(keys, fmt.Sprintf("%s:%s:%s:%d", alias, kind, at.UTC().Format(time.RFC3339Nano), len(items)))
	}
	for _, room := range v.Rooms {
		if err := ctx.Err(); err != nil {
			return MCPPage[MCPShowroomHistoryItem]{}, MCPFreshUnknown, err
		}
		for _, d := range room.Downloads {
			add(room.RoomKey, "download", mcpEnum(d.Result, "downloaded", "success", "failed", "skipped", "done", "completed", "unknown"), d.FinishedAt)
		}
		for _, e := range room.Events {
			add(room.RoomKey, mcpEnum(e.Kind, "recording", "start", "stop", "download", "downloaded", "failed", "waiting", "error", "recording_started", "recording_finished", "download_failed", "download_finished", "unknown"), "", e.At)
		}
		if len(items) > 10000 {
			return MCPPage[MCPShowroomHistoryItem]{}, MCPFreshUnknown, errors.New("history exceeds bound")
		}
	}
	// Recent downloads are a separate panel projection; expose them even when
	// the per-room history was pruned. Label the evidence source explicitly.
	for _, r := range v.RecentDownloads {
		add(r.RoomKey, "recent_download", mcpEnum(r.Result, "downloaded", "success", "failed", "skipped", "done", "completed", "unknown"), r.FinishedAt)
	}
	for _, r := range v.Recent {
		add(r.RoomKey, "recent", mcpEnum(r.Result, "downloaded", "success", "failed", "skipped", "done", "completed", "unknown"), r.FinishedAt)
	}
	p, e := domainPage(s, "showroom_history", items, keys, limit, cursor)
	return p, mcpFreshnessFromShowroom(v, time.Now()), e
}

type MCPStreamlinkOverview struct {
	Enabled             bool      `json:"enabled"`
	PollIntervalSeconds int       `json:"poll_interval_seconds"`
	MaxConcurrent       int       `json:"max_concurrent"`
	TargetCount         int       `json:"target_count"`
	ConfigUpdatedAt     time.Time `json:"config_updated_at"`
	StatusUpdatedAt     time.Time `json:"status_updated_at"`
}

func (s *MCPReadService) StreamlinkOverview(ctx context.Context) (MCPStreamlinkOverview, MCPFreshness, error) {
	if s.d.streamlink == nil {
		return MCPStreamlinkOverview{}, MCPFreshUnknown, errMCPUnavailable
	}
	v, e := s.d.streamlink.Read()
	if e != nil {
		return MCPStreamlinkOverview{}, MCPFreshUnknown, e
	}
	return MCPStreamlinkOverview{Enabled: v.Enabled, PollIntervalSeconds: v.PollIntervalSeconds, MaxConcurrent: v.MaxConcurrent, TargetCount: len(v.Targets), ConfigUpdatedAt: v.UpdatedAt, StatusUpdatedAt: v.Status.UpdatedAt}, mcpFreshness(v.Status.UpdatedAt, time.Now()), ctx.Err()
}

type MCPPriorityView struct {
	UploadPlatforms []string `json:"upload_platforms"`
	RouteAuthority  string   `json:"route_authority"`
}

func (s *MCPReadService) Priority(ctx context.Context) (MCPPriorityView, error) {
	if s.d.manager == nil {
		return MCPPriorityView{}, errMCPUnavailable
	}
	m := s.d.manager
	m.mu.RLock()
	defer m.mu.RUnlock()
	v := MCPPriorityView{UploadPlatforms: []string{}, RouteAuthority: mcpEnum(string(m.routeAuthority), "legacy", "account_store", "account_store_first", "legacy_first", "legacy_only", "account_store_only", "unknown")}
	for _, platform := range m.uploadPriority {
		v.UploadPlatforms = append(v.UploadPlatforms, mcpPlatform(string(platform)))
	}
	return v, ctx.Err()
}
