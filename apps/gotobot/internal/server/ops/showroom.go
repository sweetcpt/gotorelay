package ops

import (
	"gotobot/internal/media"

	"encoding/json"
	"sort"
	"strings"
	"time"
)

// ShowroomOverview is the deliberately small, read-only projection exposed to
// the operations dashboard. It contains no file, URL, credential, or error data.
type ShowroomOverview struct {
	Status          string                 `json:"status"`
	UpdatedAt       time.Time              `json:"updated_at,omitempty"`
	Rooms           []ShowroomRoom         `json:"rooms,omitempty"`
	Today           ShowroomToday          `json:"today"`
	Recent          []ShowroomRecentRecord `json:"recent,omitempty"`
	RecentDownloads []ShowroomRecentRecord `json:"recent_downloads,omitempty"`
}

type ShowroomRoom struct {
	RoomKey        string             `json:"room_key"`
	DisplayName    string             `json:"display_name,omitempty"`
	State          string             `json:"state,omitempty"`
	LastResult     string             `json:"last_result,omitempty"`
	LastDownloadAt time.Time          `json:"last_download_at,omitempty"`
	Downloads      []ShowroomDownload `json:"downloads,omitempty"`
	Events         []ShowroomEvent    `json:"events,omitempty"`
}

type ShowroomDownload struct {
	FinishedAt time.Time `json:"finished_at,omitempty"`
	Result     string    `json:"result,omitempty"`
}

type ShowroomEvent struct {
	At   time.Time `json:"at,omitempty"`
	Kind string    `json:"kind,omitempty"`
}

type ShowroomToday struct {
	Date       string `json:"date,omitempty"`
	Timezone   string `json:"timezone,omitempty"`
	Coverage   string `json:"coverage,omitempty"`
	Downloaded int    `json:"downloaded"`
	Failed     int    `json:"failed"`
}

type ShowroomRecentRecord struct {
	RoomKey    string    `json:"room_key"`
	FinishedAt time.Time `json:"finished_at,omitempty"`
	Result     string    `json:"result,omitempty"`
}

type ShowroomReader struct {
	path string
	now  func() time.Time
	// roomNames supplies a human-readable name per room key. The recorder's
	// dashboard file only carries the raw key (ROOM_DEMO_18), so without this
	// the panel can only show that key.
	roomNames map[string]string
}

// ShowroomDeliveryOverview is a read-only, redacted projection of the
// recorder's three independent delivery ledgers. It intentionally contains
// no local paths, URLs, credentials, or raw provider errors.
type ShowroomDeliveryOverview struct {
	Status    string                 `json:"status"`
	UpdatedAt time.Time              `json:"updated_at,omitempty"`
	Items     []ShowroomDeliveryItem `json:"items,omitempty"`
}

type ShowroomDeliveryItem struct {
	FileName       string                  `json:"file_name"`
	RecordedAt     string                  `json:"recorded_at,omitempty"`
	CurrentStage   string                  `json:"current_stage,omitempty"`
	BlockedChannel string                  `json:"blocked_channel,omitempty"`
	Bilibili       ShowroomDeliveryChannel `json:"bilibili"`
	Telegram       ShowroomDeliveryChannel `json:"telegram"`
	OpenList       ShowroomDeliveryChannel `json:"openlist"`
}

type ShowroomDeliveryChannel struct {
	Status         string `json:"status,omitempty"`
	CompletedParts int    `json:"completed_parts,omitempty"`
	TotalParts     int    `json:"total_parts,omitempty"`
	Finalized      bool   `json:"finalized,omitempty"`
	ErrorCode      string `json:"error_code,omitempty"`
}

type ShowroomDeliveryReader struct {
	path string
	now  func() time.Time
}

func NewShowroomDeliveryReader(path string, now func() time.Time) *ShowroomDeliveryReader {
	if now == nil {
		now = time.Now
	}
	return &ShowroomDeliveryReader{path: strings.TrimSpace(path), now: now}
}

func safeDeliveryValue(value string, allowed map[string]struct{}) string {
	value = strings.TrimSpace(value)
	if _, ok := allowed[value]; ok {
		return value
	}
	return "unknown"
}

func safeDeliveryChannel(value ShowroomDeliveryChannel) ShowroomDeliveryChannel {
	value.Status = safeDeliveryValue(value.Status, map[string]struct{}{
		"not_started": {}, "pending": {}, "uploading": {}, "success": {}, "blocked": {}, "unknown": {},
		"disabled": {}, "queued": {}, "failed": {}, "uncertain": {}, "skipped": {}, "waiting": {}, "unconfigured": {}, "done": {},
	})
	if value.CompletedParts < 0 {
		value.CompletedParts = 0
	}
	if value.TotalParts < 0 {
		value.TotalParts = 0
	}
	if value.TotalParts > 100000 {
		value.TotalParts = 100000
	}
	if value.CompletedParts > value.TotalParts && value.TotalParts > 0 {
		value.CompletedParts = value.TotalParts
	}
	value.ErrorCode = safeDeliveryValue(value.ErrorCode, map[string]struct{}{
		"": {}, "credential_missing": {}, "timeout": {}, "unauthorized": {}, "remote_server": {}, "disk_full": {}, "blocked": {}, "delivery_failed": {}, "unknown": {},
	})
	return value
}

func (r *ShowroomDeliveryReader) Read() ShowroomDeliveryOverview {
	out := ShowroomDeliveryOverview{Status: "unavailable", Items: []ShowroomDeliveryItem{}}
	if r == nil || r.path == "" {
		return out
	}
	b, err := media.ReadBoundedFile(r.path, media.MaxMetadataFileBytes)
	if err != nil {
		return out
	}
	var wire struct {
		Version   int                    `json:"version"`
		UpdatedAt json.RawMessage        `json:"updated_at"`
		Items     []ShowroomDeliveryItem `json:"items"`
	}
	if err := json.Unmarshal(b, &wire); err != nil || wire.Version != 1 {
		return out
	}
	// The Python v1 producer writes Unix seconds. Older snapshots use RFC3339.
	var updated time.Time
	if err := json.Unmarshal(wire.UpdatedAt, &updated); err != nil {
		var seconds int64
		if json.Unmarshal(wire.UpdatedAt, &seconds) != nil || seconds <= 0 || seconds > 253402300799 {
			return out
		}
		updated = time.Unix(seconds, 0).UTC()
	}
	if updated.IsZero() {
		return out
	}
	if r.now().Sub(updated) > 10*time.Minute {
		out.Status = "stale"
	} else {
		out.Status = "ready"
	}
	out.UpdatedAt = updated
	out.Items = make([]ShowroomDeliveryItem, 0, len(wire.Items))
	for _, item := range wire.Items {
		item.FileName = strings.TrimSpace(item.FileName)
		if item.FileName == "" || len(item.FileName) > 255 {
			continue
		}
		item.CurrentStage = safeDeliveryValue(item.CurrentStage, map[string]struct{}{
			"bilibili": {}, "telegram": {}, "openlist": {}, "complete": {}, "blocked": {}, "unknown": {},
			"required_complete": {}, "optional_cloud_waived": {},
		})
		item.BlockedChannel = safeDeliveryValue(item.BlockedChannel, map[string]struct{}{
			"": {}, "bilibili": {}, "telegram": {}, "openlist": {}, "unknown": {},
		})
		item.Bilibili = safeDeliveryChannel(item.Bilibili)
		item.Telegram = safeDeliveryChannel(item.Telegram)
		item.OpenList = safeDeliveryChannel(item.OpenList)
		out.Items = append(out.Items, item)
	}
	return out
}

func NewShowroomReader(path string, now func() time.Time) *ShowroomReader {
	if now == nil {
		now = time.Now
	}
	return &ShowroomReader{path: strings.TrimSpace(path), now: now}
}

// SetRoomNames installs the room key -> display name map. A name already
// present in the dashboard file always wins, so the recorder can start
// publishing its own names later without a conflict.
func (r *ShowroomReader) SetRoomNames(names map[string]string) {
	if len(names) == 0 {
		r.roomNames = nil
		return
	}
	cloned := make(map[string]string, len(names))
	for key, name := range names {
		key = strings.TrimSpace(key)
		name = strings.TrimSpace(name)
		if key == "" || name == "" {
			continue
		}
		cloned[key] = name
	}
	r.roomNames = cloned
}

func (r *ShowroomReader) displayNameFor(roomKey, existing string) string {
	if strings.TrimSpace(existing) != "" {
		return existing
	}
	return r.roomNames[roomKey]
}

type showroomWire struct {
	SchemaVersion int             `json:"schema_version"`
	UpdatedAt     time.Time       `json:"updated_at"`
	Date          string          `json:"date"`
	Timezone      string          `json:"timezone"`
	Coverage      json.RawMessage `json:"coverage"`
	Downloads     int             `json:"downloads"`
	Failures      int             `json:"failures"`
	Today         struct {
		Date       string `json:"date"`
		Timezone   string `json:"timezone"`
		Coverage   string `json:"coverage"`
		Downloaded int    `json:"downloaded"`
		Failed     int    `json:"failed"`
	} `json:"today"`
	Rooms         json.RawMessage `json:"rooms"`
	RecentRecords []struct {
		RoomKey string    `json:"room"`
		Status  string    `json:"status"`
		At      time.Time `json:"at"`
	} `json:"recent_records"`
	Recent []struct {
		RoomKey    string    `json:"room_key"`
		FinishedAt time.Time `json:"finished_at"`
		Result     string    `json:"result"`
	} `json:"recent_downloads"`
}

type showroomRoomWire struct {
	RoomKey        string    `json:"room_key"`
	DisplayName    string    `json:"display_name"`
	State          string    `json:"state"`
	Status         string    `json:"status"`
	LastHeartbeat  time.Time `json:"last_heartbeat"`
	LastResult     string    `json:"last_result"`
	LastDownloadAt time.Time `json:"last_download_at"`
	Downloads      []struct {
		FinishedAt time.Time `json:"finished_at"`
		Result     string    `json:"result"`
	} `json:"downloads"`
	Events []struct {
		At   time.Time `json:"at"`
		Kind string    `json:"kind"`
	} `json:"events"`
}

func showroomCoverage(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var value string
	if json.Unmarshal(raw, &value) == nil {
		return value
	}
	var object struct {
		Mode string `json:"mode"`
	}
	if json.Unmarshal(raw, &object) == nil {
		return object.Mode
	}
	return ""
}

func (r *ShowroomReader) Read() ShowroomOverview {
	out := ShowroomOverview{Status: "unavailable"}
	if r == nil || r.path == "" {
		return out
	}
	b, err := media.ReadBoundedFile(r.path, media.MaxMetadataFileBytes)
	if err != nil {
		return out
	}
	var wire showroomWire
	if err := json.Unmarshal(b, &wire); err != nil || wire.SchemaVersion != 1 || wire.UpdatedAt.IsZero() {
		return out
	}
	var rooms []showroomRoomWire
	if len(wire.Rooms) > 0 && wire.Rooms[0] == '[' {
		if err := json.Unmarshal(wire.Rooms, &rooms); err != nil {
			return out
		}
	} else if len(wire.Rooms) > 0 && wire.Rooms[0] == '{' {
		var roomMap map[string]showroomRoomWire
		if err := json.Unmarshal(wire.Rooms, &roomMap); err != nil {
			return out
		}
		keys := make([]string, 0, len(roomMap))
		for key := range roomMap {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		rooms = make([]showroomRoomWire, 0, len(keys))
		for _, key := range keys {
			room := roomMap[key]
			room.RoomKey = key
			rooms = append(rooms, room)
		}
	}
	out.Status = "ready"
	out.UpdatedAt = wire.UpdatedAt
	if r.now().Sub(wire.UpdatedAt) > 10*time.Minute {
		out.Status = "stale"
	}
	today := ShowroomToday{Date: wire.Date, Timezone: wire.Timezone, Coverage: showroomCoverage(wire.Coverage), Downloaded: wire.Downloads, Failed: wire.Failures}
	if today.Date == "" {
		today.Date = wire.Today.Date
	}
	if today.Timezone == "" {
		today.Timezone = wire.Today.Timezone
	}
	if today.Coverage == "" {
		today.Coverage = wire.Today.Coverage
	}
	if today.Downloaded == 0 {
		today.Downloaded = wire.Today.Downloaded
	}
	if today.Failed == 0 {
		today.Failed = wire.Today.Failed
	}
	out.Today = today
	out.Rooms = make([]ShowroomRoom, 0, len(rooms))
	for _, room := range rooms {
		state := room.State
		if state == "" {
			state = room.Status
		}
		lastDownload := room.LastDownloadAt
		if lastDownload.IsZero() {
			lastDownload = room.LastHeartbeat
		}
		mapped := ShowroomRoom{RoomKey: room.RoomKey, DisplayName: r.displayNameFor(room.RoomKey, room.DisplayName), State: state, LastResult: room.LastResult, LastDownloadAt: lastDownload}
		downloadLimit := len(room.Downloads)
		if downloadLimit > 20 {
			downloadLimit = 20
		}
		mapped.Downloads = make([]ShowroomDownload, 0, downloadLimit)
		for _, item := range room.Downloads[:downloadLimit] {
			mapped.Downloads = append(mapped.Downloads, ShowroomDownload{FinishedAt: item.FinishedAt, Result: item.Result})
		}
		mapped.Events = make([]ShowroomEvent, 0, 30)
		for _, item := range room.Events {
			if !allowedShowroomEventKind(item.Kind) || len(mapped.Events) >= 30 {
				continue
			}
			mapped.Events = append(mapped.Events, ShowroomEvent{At: item.At, Kind: item.Kind})
		}
		out.Rooms = append(out.Rooms, mapped)
	}
	recent := make([]ShowroomRecentRecord, 0, len(wire.RecentRecords)+len(wire.Recent))
	for _, item := range wire.RecentRecords {
		recent = append(recent, ShowroomRecentRecord{RoomKey: item.RoomKey, FinishedAt: item.At, Result: item.Status})
	}
	for _, item := range wire.Recent {
		recent = append(recent, ShowroomRecentRecord{RoomKey: item.RoomKey, FinishedAt: item.FinishedAt, Result: item.Result})
	}
	limit := len(recent)
	if limit > 20 {
		limit = 20
	}
	out.Recent = make([]ShowroomRecentRecord, 0, limit)
	out.Recent = append(out.Recent, recent[:limit]...)
	out.RecentDownloads = out.Recent
	return out
}

func allowedShowroomEventKind(kind string) bool {
	switch kind {
	case "heartbeat", "recording_started", "downloaded", "failed", "idle":
		return true
	default:
		return false
	}
}
