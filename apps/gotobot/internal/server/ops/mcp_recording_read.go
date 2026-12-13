// Package ops — MCP recording read projections.
//
// Read-only projections of SHOWROOM and Streamlink recording state for the
// GotoRelay MCP control plane (tasks MCP-003). Strict separation is enforced:
// SHOWROOM and Streamlink have independent status files and delivery ledgers,
// and this file never fills one from the other.
//
// Semantic guards (GPT review 2026-11-24):
//   - "recording" is an observation of a recorder process, NOT proof a stream
//     is live. Live state is "unknown" unless a live-specific signal exists.
//   - delivery receipts are per-target; "queued"/"uploading" are not success.
//   - raw URLs, signed HLS, auth profiles, PIDs, file names and paths never
//     cross this boundary; only safe aliases, states and counts are emitted.
//
// No HTTP route is registered here; a later reviewed change wires these
// readers to /api/mcp/v1/recording/* on the dedicated loopback listener.
package ops

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"
)

// ---------------------------------------------------------------------------
// Narrow read interfaces (satisfied by existing stores; fixtures may inject)
// ---------------------------------------------------------------------------

// ShowroomOverviewReader is the read-only slice of ShowroomReader.
type ShowroomOverviewReader interface {
	Read() ShowroomOverview
}

// ShowroomDeliveryReaderIface is the read-only slice of ShowroomDeliveryReader.
type ShowroomDeliveryReaderIface interface {
	Read() ShowroomDeliveryOverview
}

// RecorderRoomConfigReader reads the recorder's configured room keys only.
type RecorderRoomConfigReader interface {
	ReadRecorderRooms() ([]string, error)
}

// ShowroomIntegrationReader reads the SHOWROOM-Bilibili integration config.
type ShowroomIntegrationReader interface {
	Read() (ShowroomBilibiliConfig, error)
}

// StreamlinkConfigReader reads the Streamlink config + recorder status view.
type StreamlinkConfigReader interface {
	Read() (StreamlinkConfigView, error)
}

// RecordingStores groups the independent sources. Keeping SHOWROOM and
// Streamlink as separate fields is deliberate: mixing them is a correctness
// bug that would fabricate one recorder's state from another's file.
type RecordingStores struct {
	ShowroomOverview    ShowroomOverviewReader
	ShowroomDelivery    ShowroomDeliveryReaderIface
	RecorderRooms       RecorderRoomConfigReader
	ShowroomIntegration ShowroomIntegrationReader
	Streamlink          StreamlinkConfigReader
	Now                 func() time.Time
	CursorKey           string
}

func (s RecordingStores) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// ---------------------------------------------------------------------------
// Safe DTOs
// ---------------------------------------------------------------------------

// ShowroomRoomView is a safe recorder-observation projection. `state` is the
// recorder's own state string; it is NOT a live indicator.
type ShowroomRoomView struct {
	RoomAlias      string    `json:"room_alias"`
	DisplayName    string    `json:"display_name,omitempty"`
	State          string    `json:"state,omitempty"` // recorder observation only
	LiveState      string    `json:"live_state"`      // always "unknown" here
	LastResult     string    `json:"last_result,omitempty"`
	LastDownloadAt time.Time `json:"last_download_at,omitempty"`
	DownloadCount  int       `json:"download_count"`
	EventCount     int       `json:"event_count"`
}

// ShowroomDeliveryView is a safe per-file delivery-stage projection. It does
// NOT carry a file name, path, URL or raw provider error.
type ShowroomDeliveryView struct {
	RecordAlias    string                         `json:"record_alias"`
	RecordedAt     string                         `json:"recorded_at,omitempty"`
	CurrentStage   string                         `json:"current_stage,omitempty"`
	BlockedChannel string                         `json:"blocked_channel,omitempty"`
	Channels       map[string]DeliveryChannelView `json:"channels"`
}

type DeliveryChannelView struct {
	Status         string `json:"status,omitempty"`
	CompletedParts int    `json:"completed_parts,omitempty"`
	TotalParts     int    `json:"total_parts,omitempty"`
	Finalized      bool   `json:"finalized,omitempty"`
	SafeErrorCode  string `json:"safe_error_code,omitempty"`
}

// StreamlinkTargetView is the safe Streamlink projection. It is sourced ONLY
// from StreamlinkConfigReader — never from SHOWROOM data.
type StreamlinkTargetView struct {
	DisplayName         string    `json:"display_name,omitempty"`
	Quality             string    `json:"quality,omitempty"`
	RecordOnce          bool      `json:"record_once"`
	RemuxToMP4          bool      `json:"remux_to_mp4"`
	DeleteAfterDelivery bool      `json:"delete_after_delivery"`
	RetryStreamsSeconds int       `json:"retry_streams_seconds"`
	RetryOpenAttempts   int       `json:"retry_open_attempts"`
	StartedAt           time.Time `json:"started_at,omitempty"`
	CleanupAttempts     int       `json:"cleanup_attempts,omitempty"`
	SafeErrorCode       string    `json:"safe_error_code,omitempty"`
	TargetAlias         string    `json:"target_alias"`
	Enabled             bool      `json:"enabled"`
	State               string    `json:"state,omitempty"` // recorder run state
	LiveState           string    `json:"live_state"`      // unknown: no live evidence in config view
	LastCheckedAt       time.Time `json:"last_checked_at,omitempty"`
	LastFinishedAt      time.Time `json:"last_finished_at,omitempty"`
	SourceDisposition   string    `json:"source_disposition,omitempty"`
	CleanupState        string    `json:"cleanup_state,omitempty"`
	HasPID              bool      `json:"has_pid"` // no raw PID
}

// RecordingIntegrationView is a safe integration config summary (no paths).
type RecordingIntegrationView struct {
	Enabled   bool      `json:"enabled"`
	RoomCount int       `json:"room_count"`
	UpdatedAt time.Time `json:"updated_at,omitempty"`
}

// ---------------------------------------------------------------------------
// Reader
// ---------------------------------------------------------------------------

type RecordingReader struct {
	stores RecordingStores
}

func NewRecordingReader(stores RecordingStores) *RecordingReader {
	return &RecordingReader{stores: stores}
}

// ListConfiguredShowroomRooms returns the recorder's configured room keys as
// aliases. "configured" is distinct from "observed/active" — a configured
// room may have no recording yet.
func (r *RecordingReader) ListConfiguredShowroomRooms(ctx context.Context, cursor string, limit int) (Envelope, Page, error) {
	if err := ctx.Err(); err != nil {
		return Envelope{}, Page{}, err
	}
	limit, err := mcpValidateLimit(limit)
	if err != nil {
		return Envelope{}, Page{}, err
	}
	if len(r.stores.CursorKey) < 16 || r.stores.RecorderRooms == nil {
		return Envelope{}, Page{}, errors.New("recorder room config source is not configured")
	}
	rooms, err := r.stores.RecorderRooms.ReadRecorderRooms()
	if err != nil {
		return Envelope{}, Page{}, err
	}
	sort.Strings(rooms)
	aliases := make([]string, 0, len(rooms))
	for _, room := range rooms {
		aliases = append(aliases, mcpAlias(r.stores.CursorKey, "room_", room))
	}
	fp := mcpCursorFingerprint(r.stores.CursorKey, "showroom_rooms")
	page, err := mcpSlicePage(aliases, limit, cursor, fp, r.stores.CursorKey, r.stores.now())
	if err != nil {
		return Envelope{}, Page{}, err
	}
	// Config-only read has no observation timestamp; freshness is unknown.
	return r.envelope(page, r.stores.now(), MCPFreshUnknown), page, nil
}

// ListShowroomRooms returns recorder-observation projections from the
// SHOWROOM overview file projection only. Freshness follows its updated_at.
func (r *RecordingReader) ListShowroomRooms(ctx context.Context, cursor string, limit int) (Envelope, Page, error) {
	if err := ctx.Err(); err != nil {
		return Envelope{}, Page{}, err
	}
	limit, err := mcpValidateLimit(limit)
	if err != nil {
		return Envelope{}, Page{}, err
	}
	if len(r.stores.CursorKey) < 16 || r.stores.ShowroomOverview == nil {
		return Envelope{}, Page{}, errors.New("showroom overview source is not configured")
	}
	overview := r.stores.ShowroomOverview.Read()
	fresh := mcpFreshnessFromShowroom(overview, r.stores.now())
	views := make([]ShowroomRoomView, 0, len(overview.Rooms))
	aliases := make([]string, 0, len(overview.Rooms))
	for _, room := range overview.Rooms {
		view := ShowroomRoomView{
			RoomAlias:      mcpAlias(r.stores.CursorKey, "room_", room.RoomKey),
			DisplayName:    mcpDisplay(room.DisplayName),
			State:          mcpEnum(room.State, "recording", "waiting", "idle", "stopped", "failed", "downloaded", "offline", "online", "running", "ready", "unknown"),
			LiveState:      "unknown", // no live-specific signal in this projection
			LastResult:     mcpEnum(room.LastResult, "downloaded", "success", "failed", "skipped", "recording", "unknown"),
			LastDownloadAt: room.LastDownloadAt,
			DownloadCount:  len(room.Downloads),
			EventCount:     len(room.Events),
		}
		views = append(views, view)
		aliases = append(aliases, view.RoomAlias)
	}
	sort.Strings(aliases)
	sort.SliceStable(views, func(i, j int) bool { return views[i].RoomAlias < views[j].RoomAlias })
	fp := mcpCursorFingerprint(r.stores.CursorKey, "showroom_observed")
	page, err := mcpSlicePage(aliases, limit, cursor, fp, r.stores.CursorKey, r.stores.now())
	if err != nil {
		return Envelope{}, Page{}, err
	}
	byAlias := make(map[string]ShowroomRoomView, len(views))
	for _, v := range views {
		byAlias[v.RoomAlias] = v
	}
	items := make([]ShowroomRoomView, 0)
	for _, a := range page.Items.([]string) {
		items = append(items, byAlias[a])
	}
	page.Items = items
	return r.envelope(page, r.stores.now(), fresh), page, nil
}

// ListShowroomDeliveries returns SHOWROOM delivery-stage projections from its
// own delivery file only. It is never used as a Streamlink receipt source.
func (r *RecordingReader) ListShowroomDeliveries(ctx context.Context, cursor string, limit int) (Envelope, Page, error) {
	if err := ctx.Err(); err != nil {
		return Envelope{}, Page{}, err
	}
	limit, err := mcpValidateLimit(limit)
	if err != nil {
		return Envelope{}, Page{}, err
	}
	if len(r.stores.CursorKey) < 16 || r.stores.ShowroomDelivery == nil {
		return Envelope{}, Page{}, errors.New("showroom delivery source is not configured")
	}
	overview := r.stores.ShowroomDelivery.Read()
	fresh := mcpFreshness(overview.UpdatedAt, r.stores.now())
	views := make([]ShowroomDeliveryView, 0, len(overview.Items))
	aliases := make([]string, 0, len(overview.Items))
	for _, item := range overview.Items {
		channels := map[string]DeliveryChannelView{
			"bilibili": mcpDeliveryChannel(item.Bilibili),
			"telegram": mcpDeliveryChannel(item.Telegram),
			"openlist": mcpDeliveryChannel(item.OpenList),
		}
		view := ShowroomDeliveryView{
			RecordAlias:    mcpAlias(r.stores.CursorKey, "rec_", item.FileName),
			RecordedAt:     mcpRecordedAt(item.RecordedAt),
			CurrentStage:   mcpEnum(item.CurrentStage, "bilibili", "telegram", "openlist", "acfun", "recording", "downloaded", "complete", "completed", "done", "failed", "waiting", "pending", "blocked", "cleanup", "ready", "required_complete", "optional_cloud_waived"),
			BlockedChannel: mcpEnum(item.BlockedChannel, "bilibili", "telegram", "openlist", "acfun"),
			Channels:       channels,
		}
		views = append(views, view)
		aliases = append(aliases, view.RecordAlias)
	}
	sort.Strings(aliases)
	sort.SliceStable(views, func(i, j int) bool { return views[i].RecordAlias < views[j].RecordAlias })
	fp := mcpCursorFingerprint(r.stores.CursorKey, "showroom_delivery")
	page, err := mcpSlicePage(aliases, limit, cursor, fp, r.stores.CursorKey, r.stores.now())
	if err != nil {
		return Envelope{}, Page{}, err
	}
	byAlias := make(map[string]ShowroomDeliveryView, len(views))
	for _, v := range views {
		byAlias[v.RecordAlias] = v
	}
	items := make([]ShowroomDeliveryView, 0)
	for _, a := range page.Items.([]string) {
		items = append(items, byAlias[a])
	}
	page.Items = items
	return r.envelope(page, r.stores.now(), fresh), page, nil
}

// ListStreamlinkTargets returns Streamlink config + recorder-state projections.
// Data source is exclusively the Streamlink reader; SHOWROOM stores are unused.
func (r *RecordingReader) ListStreamlinkTargets(ctx context.Context, cursor string, limit int) (Envelope, Page, error) {
	if err := ctx.Err(); err != nil {
		return Envelope{}, Page{}, err
	}
	limit, err := mcpValidateLimit(limit)
	if err != nil {
		return Envelope{}, Page{}, err
	}
	if len(r.stores.CursorKey) < 16 || r.stores.Streamlink == nil {
		return Envelope{}, Page{}, errors.New("streamlink source is not configured")
	}
	view, err := r.stores.Streamlink.Read()
	if err != nil {
		return Envelope{}, Page{}, err
	}
	statusByID := view.Status.Targets
	aliases := make([]string, 0, len(view.Targets))
	views := make([]StreamlinkTargetView, 0, len(view.Targets))
	for _, target := range view.Targets {
		status := statusByID[target.ID]
		view := StreamlinkTargetView{
			TargetAlias: mcpAlias(r.stores.CursorKey, "slt_", target.ID),
			DisplayName: mcpDisplay(target.DisplayName), Quality: mcpEnum(target.Quality, "best", "worst", "1080p", "720p", "480p", "360p", "audio_only"), RecordOnce: target.RecordOnce, RemuxToMP4: target.RemuxToMP4, DeleteAfterDelivery: target.DeleteAfterDelivery, RetryStreamsSeconds: target.RetryStreamsSeconds, RetryOpenAttempts: target.RetryOpenAttempts, StartedAt: status.StartedAt, CleanupAttempts: status.CleanupAttempts, SafeErrorCode: mcpClassifyCollectorError(status.LastError),
			Enabled:           target.Enabled,
			State:             mcpEnum(status.State, "waiting_or_recording", "recording", "stopped", "waiting", "idle", "failed", "completed", "running", "cooldown", "disabled", "unknown"),
			LiveState:         "unknown", // config/status view has no live proof
			LastCheckedAt:     status.LastCheckedAt,
			LastFinishedAt:    status.LastFinishedAt,
			SourceDisposition: mcpEnum(status.SourceDisposition, "caller_may_delete", "retain", "retained", "deleted", "unknown", "keep"),
			CleanupState:      mcpEnum(status.CleanupState, "cleanup_pending", "pending", "cleaned", "failed", "retained", "deleted", "unknown"),
			HasPID:            status.PID > 0,
		}
		views = append(views, view)
		aliases = append(aliases, view.TargetAlias)
	}
	sort.Strings(aliases)
	sort.SliceStable(views, func(i, j int) bool { return views[i].TargetAlias < views[j].TargetAlias })
	fp := mcpCursorFingerprint(r.stores.CursorKey, "streamlink_targets")
	page, err := mcpSlicePage(aliases, limit, cursor, fp, r.stores.CursorKey, r.stores.now())
	if err != nil {
		return Envelope{}, Page{}, err
	}
	byAlias := make(map[string]StreamlinkTargetView, len(views))
	for _, v := range views {
		byAlias[v.TargetAlias] = v
	}
	items := make([]StreamlinkTargetView, 0)
	for _, a := range page.Items.([]string) {
		items = append(items, byAlias[a])
	}
	page.Items = items
	return r.envelope(page, r.stores.now(), mcpFreshness(view.Status.UpdatedAt, r.stores.now())), page, nil
}

// ShowroomIntegrationSummary returns a safe integration config summary.
func (r *RecordingReader) ShowroomIntegrationSummary(ctx context.Context) (Envelope, RecordingIntegrationView, error) {
	if err := ctx.Err(); err != nil {
		return Envelope{}, RecordingIntegrationView{}, err
	}
	if len(r.stores.CursorKey) < 16 || r.stores.ShowroomIntegration == nil {
		return Envelope{}, RecordingIntegrationView{}, errors.New("showroom integration source is not configured")
	}
	cfg, err := r.stores.ShowroomIntegration.Read()
	if err != nil {
		return Envelope{}, RecordingIntegrationView{}, err
	}
	view := RecordingIntegrationView{Enabled: cfg.Enabled, RoomCount: cfg.RoomCount, UpdatedAt: cfg.UpdatedAt}
	return r.envelope(view, r.stores.now(), mcpFreshness(cfg.UpdatedAt, r.stores.now())), view, nil
}

func (r *RecordingReader) envelope(data interface{}, now time.Time, fresh MCPFreshness) Envelope {
	return Envelope{APIVersion: "mcp-v1", Data: data, ObservedAt: now, Freshness: fresh}
}

func mcpDeliveryChannel(ch ShowroomDeliveryChannel) DeliveryChannelView {
	// A success label cannot override contradictory part counts or an upload error.
	if (ch.Status == "done" || ch.Status == "success") && (ch.ErrorCode != "" || ch.CompletedParts != ch.TotalParts || ch.TotalParts < 0) {
		ch.Status = "uncertain"
	}
	return DeliveryChannelView{
		Status:         mcpEnum(ch.Status, "disabled", "not_started", "pending", "queued", "uploading", "done", "success", "failed", "blocked", "skipped", "uncertain", "waiting", "unconfigured", "unknown"),
		CompletedParts: ch.CompletedParts,
		TotalParts:     ch.TotalParts,
		Finalized:      ch.Finalized,
		SafeErrorCode:  mcpEnum(ch.ErrorCode, "timeout", "credential_missing", "upload_failed", "rate_limited", "file_missing", "unauthorized", "remote_server", "disk_full", "blocked", "delivery_failed", "unknown"),
	}
}

func mcpFreshnessFromShowroom(overview ShowroomOverview, now time.Time) MCPFreshness {
	// The existing reader already classifies status as ready/stale/unavailable.
	// Map that classification to the shared freshness vocabulary, but keep
	// "unknown" if there is no trustworthy updated_at.
	switch strings.ToLower(strings.TrimSpace(overview.Status)) {
	case "stale":
		return MCPFreshStale
	case "ready":
		return mcpFreshness(overview.UpdatedAt, now)
	default:
		return MCPFreshUnknown
	}
}

func mcpRecordedAt(raw string) string {
	for _, layout := range []string{time.RFC3339, "2006-01-02", "2006-01-02 15:04:05"} {
		if _, e := time.Parse(layout, raw); e == nil {
			return raw
		}
	}
	return ""
}
