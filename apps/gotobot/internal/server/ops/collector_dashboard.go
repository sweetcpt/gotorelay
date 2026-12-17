package ops

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"gotobot/internal/collector"
)

type CollectorOverview struct {
	ConfiguredSources []string                    `json:"configured_sources"`
	PausedSources     []string                    `json:"paused_sources,omitempty"`
	States            []collectors.CollectorState `json:"states"`
	Archive           []CollectorArchiveView      `json:"archive"`
	ByPlatform        map[string]int              `json:"by_platform"`
	ByArchiveState    map[string]int              `json:"by_archive_state"`
	Replays           []CollectorReplayView       `json:"replays,omitempty"`
	ReplayCache       []CollectorReplayCacheView  `json:"replay_cache,omitempty"`
	ReplayFormat      collectors.ReplayFormatView `json:"replay_format"`
}

// CollectorReplayView deliberately omits the per-message ledger. The durable
// record stays server-side; the panel only needs progress and a safe state.
type CollectorReplayView struct {
	SourceKey      string                  `json:"source_key"`
	RoomID         string                  `json:"room_id"`
	TargetID       string                  `json:"target_id"`
	Status         collectors.ReplayStatus `json:"status"`
	TotalSeen      int                     `json:"total_seen"`
	Completed      int                     `json:"completed"`
	UncertainCount int                     `json:"uncertain_count,omitempty"`
	UncertainKeys  []string                `json:"uncertain_keys,omitempty"`
	LastError      string                  `json:"last_error,omitempty"`
	UpdatedAt      time.Time               `json:"updated_at"`
	CompletedAt    time.Time               `json:"completed_at,omitempty"`
}

func newCollectorReplayView(replay collectors.ReplayRecord) CollectorReplayView {
	var uncertainKeys []string
	for key, msg := range replay.Messages {
		if msg.Status == collectors.ReplayMessageUncertain {
			uncertainKeys = append(uncertainKeys, key)
		}
	}
	sort.Strings(uncertainKeys)
	return CollectorReplayView{
		SourceKey:      replay.SourceKey,
		RoomID:         replay.RoomID,
		TargetID:       replay.TargetID,
		Status:         replay.Status,
		TotalSeen:      replay.TotalSeen,
		Completed:      replay.Completed,
		UncertainCount: len(uncertainKeys),
		UncertainKeys:  uncertainKeys,
		LastError:      replay.LastError,
		UpdatedAt:      replay.UpdatedAt,
		CompletedAt:    replay.CompletedAt,
	}
}

// CollectorReplayCacheView is deliberately an inventory only. The panel can
// use it to offer cached rooms without receiving message content or paths.
type CollectorReplayCacheView struct {
	Platform         string `json:"platform"`
	RoomID           string `json:"room_id"`
	Count            int    `json:"count"`
	MissingPublished int    `json:"missing_published"`
}

const collectorOverviewArchiveLimit = 100

func (d *Dashboard) collectorStateAPI(w http.ResponseWriter, r *http.Request) {
	if d.collectorState == nil {
		http.Error(w, "Collector state is unavailable", http.StatusServiceUnavailable)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	states, err := d.collectorState.List()
	if err != nil {
		http.Error(w, "Collector state could not be read", http.StatusBadGateway)
		return
	}
	writeJSON(w, states, http.StatusOK)
}

func (d *Dashboard) collectorArchiveAPI(w http.ResponseWriter, r *http.Request) {
	if d.collectorArchive == nil {
		http.Error(w, "Collector archive is unavailable", http.StatusServiceUnavailable)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	records, err := d.collectorArchive.ListPublic()
	if err != nil {
		http.Error(w, "Collector archive could not be read", http.StatusBadGateway)
		return
	}
	platform := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("platform")))
	status := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("status")))
	filtered := records[:0]
	for _, record := range records {
		if platform != "" && strings.ToLower(record.Source.Platform) != platform {
			continue
		}
		if status != "" && strings.ToLower(string(record.Status)) != status {
			continue
		}
		filtered = append(filtered, record)
	}
	limit := 500
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if parsed, parseErr := strconv.Atoi(raw); parseErr == nil && parsed > 0 && parsed < limit {
			limit = parsed
		}
	}
	sortArchivePublicRecords(filtered)
	if len(filtered) > limit {
		filtered = filtered[len(filtered)-limit:]
	}
	writeJSON(w, d.collectorArchiveViews(filtered), http.StatusOK)
}

func (d *Dashboard) collectorOverviewAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	overview, err := d.collectorOverviewSnapshot()
	if err != nil {
		status := http.StatusBadGateway
		var overviewErr collectorOverviewError
		if errors.As(err, &overviewErr) {
			status = overviewErr.status
		}
		http.Error(w, err.Error(), status)
		return
	}
	writeJSON(w, overview, http.StatusOK)
}

type collectorOverviewError struct {
	message string
	status  int
}

func (e collectorOverviewError) Error() string { return e.message }

func (d *Dashboard) collectorOverviewSnapshot() (CollectorOverview, error) {
	if d.collectorState == nil || d.collectorArchive == nil {
		return CollectorOverview{}, collectorOverviewError{message: "Collector overview is unavailable", status: http.StatusServiceUnavailable}
	}
	states, err := d.collectorState.List()
	if err != nil {
		return CollectorOverview{}, collectorOverviewError{message: "Collector state could not be read", status: http.StatusBadGateway}
	}
	records, err := d.collectorArchive.ListPublic()
	if err != nil {
		return CollectorOverview{}, collectorOverviewError{message: "Collector archive could not be read", status: http.StatusBadGateway}
	}
	recent := append([]collectors.ArchivePublicRecord(nil), records...)
	sortArchivePublicRecords(recent)
	if len(recent) > collectorOverviewArchiveLimit {
		recent = recent[len(recent)-collectorOverviewArchiveLimit:]
	}
	configuredSources := []string{}
	pausedSources := []string{}
	if d.collectorRuntime != nil {
		configuredSources = append(configuredSources, d.collectorRuntime.SourceKeys()...)
		sort.Strings(configuredSources)
		pausedSources = append(pausedSources, d.collectorRuntime.PausedSourceKeys()...)
		sort.Strings(pausedSources)
	}
	overview := CollectorOverview{ConfiguredSources: configuredSources, PausedSources: pausedSources, States: states, Archive: d.collectorArchiveViews(recent), ByPlatform: map[string]int{}, ByArchiveState: map[string]int{}, Replays: []CollectorReplayView{}, ReplayCache: []CollectorReplayCacheView{}, ReplayFormat: collectors.CurrentReplayFormat()}
	if d.collectorReplay != nil {
		for _, replay := range d.collectorReplay.List() {
			overview.Replays = append(overview.Replays, newCollectorReplayView(replay))
		}
		for _, room := range d.collectorReplay.CachedRooms() {
			overview.ReplayCache = append(overview.ReplayCache, CollectorReplayCacheView{Platform: room.Platform, RoomID: room.RoomID, Count: room.Count, MissingPublished: room.MissingPublished})
		}
	}
	// ByPlatform is a current-runtime inventory. Durable state entries survive
	// configuration removal and remain useful evidence in States, but they must
	// never make an unconfigured collector look active again.
	for _, sourceKey := range configuredSources {
		platform := strings.TrimSpace(strings.SplitN(sourceKey, ":", 2)[0])
		if platform != "" {
			overview.ByPlatform[platform]++
		}
	}
	for _, record := range records {
		overview.ByArchiveState[string(record.Status)]++
	}
	return overview, nil
}

func sortArchivePublicRecords(records []collectors.ArchivePublicRecord) {
	sort.SliceStable(records, func(i, j int) bool {
		iAt := records[i].UpdatedAt
		if iAt.IsZero() {
			iAt = records[i].CreatedAt
		}
		jAt := records[j].UpdatedAt
		if jAt.IsZero() {
			jAt = records[j].CreatedAt
		}
		if iAt.Equal(jAt) {
			iCreated := records[i].CreatedAt
			jCreated := records[j].CreatedAt
			if !iCreated.Equal(jCreated) {
				return iCreated.Before(jCreated)
			}
			return records[i].ExternalKey < records[j].ExternalKey
		}
		return iAt.Before(jAt)
	})
}

// collectorStreamAPI exposes sanitized snapshots only. It is a refresh channel,
// not a second source of truth; the stores remain authoritative.
func (d *Dashboard) collectorStreamAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "Streaming is unavailable", http.StatusHTTPVersionNotSupported)
		return
	}
	// Clear server-level WriteTimeout so long-lived SSE streams are not closed prematurely.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	var previous []byte
	writeSnapshot := func(force bool) bool {
		overview, err := d.collectorOverviewSnapshot()
		if err != nil {
			return false
		}
		data, marshalErr := json.Marshal(overview)
		if marshalErr != nil {
			return false
		}
		if !force && bytes.Equal(data, previous) {
			// Keep the SSE connection alive without asking the browser to redraw.
			if _, writeErr := fmt.Fprint(w, ": keepalive\n\n"); writeErr != nil {
				return false
			}
			flusher.Flush()
			return true
		}
		if _, writeErr := fmt.Fprintf(w, "event: collectors\ndata: %s\n\n", data); writeErr != nil {
			return false
		}
		previous = append(previous[:0], data...)
		flusher.Flush()
		return true
	}
	if !writeSnapshot(true) {
		http.Error(w, "Collector overview is unavailable", http.StatusServiceUnavailable)
		return
	}
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			if !writeSnapshot(false) {
				return
			}
		}
	}
}

func (d *Dashboard) collectorRunAPI(w http.ResponseWriter, r *http.Request) {
	if d.collectorRuntime == nil {
		http.Error(w, "Collector runtime is unavailable", http.StatusServiceUnavailable)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !d.requireAdminWrite(w, r) {
		return
	}
	var request struct {
		SourceKey string `json:"source_key"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16*1024))
	if err := decoder.Decode(&request); err != nil {
		http.Error(w, "Invalid collector scan request", http.StatusBadRequest)
		return
	}
	request.SourceKey = strings.TrimSpace(request.SourceKey)
	if request.SourceKey == "" {
		http.Error(w, "source_key is required", http.StatusBadRequest)
		return
	}
	report := d.collectorRuntime.RunOneBySource(r.Context(), request.SourceKey)
	response := map[string]any{
		"source_key": report.SourceKey,
		"baseline":   report.Baseline,
		"handled":    report.Handled,
		"skipped":    report.Skipped,
	}
	if report.Error != nil {
		response["status"] = "failed"
		// The detailed cause remains in the sanitized state store; the control
		// plane returns only a generic result to avoid leaking source internals.
		writeJSON(w, response, http.StatusBadGateway)
		return
	}
	response["status"] = "ok"
	writeJSON(w, response, http.StatusOK)
}

func (d *Dashboard) collectorReplayAPI(w http.ResponseWriter, r *http.Request) {
	if d.collectorReplay == nil || d.collectorRuntime == nil || d.accounts == nil {
		http.Error(w, "Collector replay is unavailable", http.StatusServiceUnavailable)
		return
	}
	if r.Method == http.MethodGet {
		views := make([]CollectorReplayView, 0)
		for _, replay := range d.collectorReplay.List() {
			views = append(views, newCollectorReplayView(replay))
		}
		writeJSON(w, views, http.StatusOK)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !d.requireAdminWrite(w, r) {
		return
	}
	var request struct {
		SourceKey      string `json:"source_key"`
		RoomID         string `json:"room_id"`
		TargetID       string `json:"target_id"`
		Confirm        bool   `json:"confirm"`
		Reset          bool   `json:"reset"`
		ResetConfirmed bool   `json:"reset_confirmed"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16*1024)).Decode(&request); err != nil {
		http.Error(w, "Invalid collector replay request", http.StatusBadRequest)
		return
	}
	request.SourceKey = strings.ToLower(strings.TrimSpace(request.SourceKey))
	request.RoomID = strings.TrimSpace(request.RoomID)
	request.TargetID = strings.TrimSpace(request.TargetID)
	if !request.Confirm || request.SourceKey == "" || request.RoomID == "" || request.TargetID == "" {
		http.Error(w, "source_key, room_id, target_id and confirm are required", http.StatusBadRequest)
		return
	}
	configured := false
	for _, key := range d.collectorRuntime.SourceKeys() {
		if key == request.SourceKey {
			configured = true
			break
		}
	}
	if !configured {
		http.Error(w, "Collector source is not configured", http.StatusNotFound)
		return
	}
	target, found := d.accounts.TelegramTarget(request.TargetID)
	if !found || !target.Enabled || target.Verification != TargetVerified {
		http.Error(w, "Telegram target must be verified and enabled", http.StatusBadRequest)
		return
	}
	record, err := d.collectorReplay.Start(r.Context(), target.ID, TelegramChannelTarget(target), request.SourceKey, request.RoomID, request.Reset, request.ResetConfirmed)
	response := newCollectorReplayView(record)
	if err != nil {
		if record.Status == collectors.ReplayCompleted && !request.Reset {
			writeJSON(w, response, http.StatusOK)
			return
		}
		if errors.Is(err, collectors.ErrReplayCacheEmpty) {
			http.Error(w, "VPS 缓存尚未导入；补发不会访问 ME LINK。请先同步该房间的已下载缓存。", http.StatusConflict)
			return
		}
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	writeJSON(w, response, http.StatusAccepted)
}

func (d *Dashboard) collectorReplayTimestampAPI(w http.ResponseWriter, r *http.Request) {
	if d.collectorReplay == nil || d.collectorRuntime == nil {
		http.Error(w, "Collector replay timestamp refresh is unavailable", http.StatusServiceUnavailable)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !d.requireAdminWrite(w, r) {
		return
	}
	var request struct {
		SourceKey string `json:"source_key"`
		RoomID    string `json:"room_id"`
		Confirm   bool   `json:"confirm"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16*1024)).Decode(&request); err != nil {
		http.Error(w, "Invalid collector replay timestamp refresh request", http.StatusBadRequest)
		return
	}
	request.SourceKey = strings.ToLower(strings.TrimSpace(request.SourceKey))
	request.RoomID = strings.TrimSpace(request.RoomID)
	if !request.Confirm || request.SourceKey == "" || request.RoomID == "" {
		http.Error(w, "source_key, room_id and confirm are required", http.StatusBadRequest)
		return
	}
	configured := false
	for _, key := range d.collectorRuntime.SourceKeys() {
		if strings.EqualFold(strings.TrimSpace(key), request.SourceKey) {
			configured = true
			break
		}
	}
	if !configured {
		http.Error(w, "Collector source is not configured", http.StatusNotFound)
		return
	}
	updated, missing, err := d.collectorRuntime.RefreshReplayTimestamps(r.Context(), request.SourceKey, request.RoomID, d.collectorReplay.RefreshCachedTimestamps)
	if err != nil {
		// Keep source/auth details server-side; the panel only needs a safe retry
		// result and the cache gate remains closed when refresh is incomplete.
		http.Error(w, "Collector replay timestamps could not be refreshed", http.StatusBadGateway)
		return
	}
	writeJSON(w, map[string]any{
		"status":            "ok",
		"source_key":        request.SourceKey,
		"room_id":           request.RoomID,
		"updated":           updated,
		"missing_published": missing,
	}, http.StatusOK)
}

func (d *Dashboard) collectorReplayResolveAPI(w http.ResponseWriter, r *http.Request) {
	if d.collectorReplay == nil {
		http.Error(w, "Collector replay is unavailable", http.StatusServiceUnavailable)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !d.requireAdminWrite(w, r) {
		return
	}
	var request struct {
		SourceKey   string `json:"source_key"`
		RoomID      string `json:"room_id"`
		TargetID    string `json:"target_id"`
		ExternalKey string `json:"external_key"`
		Decision    string `json:"decision"`
		Confirm     bool   `json:"confirm"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16*1024)).Decode(&request); err != nil {
		http.Error(w, "Invalid collector replay resolve request", http.StatusBadRequest)
		return
	}
	request.SourceKey = strings.ToLower(strings.TrimSpace(request.SourceKey))
	request.RoomID = strings.TrimSpace(request.RoomID)
	request.TargetID = strings.TrimSpace(request.TargetID)
	request.ExternalKey = strings.TrimSpace(request.ExternalKey)
	request.Decision = strings.ToLower(strings.TrimSpace(request.Decision))
	if !request.Confirm || request.SourceKey == "" || request.RoomID == "" || request.TargetID == "" || request.ExternalKey == "" || request.Decision == "" {
		http.Error(w, "source_key, room_id, target_id, external_key, decision and confirm are required", http.StatusBadRequest)
		return
	}
	record, err := d.collectorReplay.ResolveUncertain(request.TargetID, request.SourceKey, request.RoomID, request.ExternalKey, request.Decision)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	writeJSON(w, newCollectorReplayView(record), http.StatusOK)
}
