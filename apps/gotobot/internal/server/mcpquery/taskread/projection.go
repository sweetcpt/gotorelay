// Package taskread provides read-only, safety-filtered projections of the
// GotoBot task ledger for MCP query tools.
//
// Control-plane adapter only: it never downloads media or touches queue
// backends, Redis, cookies or the filesystem. It depends on the exported
// ledger/record contract via a narrow interface and builds DTOs from explicit
// field whitelists. It performs NO authorization; the MCP-004 entry point owns
// authentication, scope and object ownership before any reader method is
// called. Raw tasks.Record values are never returned.
package taskread

import (
	"strings"
	"time"

	"gotobot/internal/server/mcpdiag"
	"gotobot/internal/scheduler/tasks"
)

const (
	DefaultLimit = 20
	MaxLimit     = 100
	// MaxScanBounds caps how many records/detail items any single call may
	// traverse, so a large ledger cannot be processed without bound.
	MaxScanBounds = 10000
)

// canonicalTaskStatus are the task-level statuses MCP may emit. "running" is
// a Go compatibility alias of "downloading" and is NOT canonical.
var canonicalTaskStatus = map[string]struct{}{
	"pending": {}, "downloading": {}, "uploading": {}, "done": {},
	"failed": {}, "cleanup_pending": {}, "cleaned": {}, "canceled": {},
}

// canonicalDeliveryStatus covers every current task.DeliveryStatus value plus
// the MCP-only "unknown" bucket for unrecognized enum values. "unknown" is
// never merged into skipped.
var canonicalDeliveryStatus = map[string]struct{}{
	"pending": {}, "uploading": {}, "done": {}, "failed": {},
	"unselected": {}, "unconfigured": {}, "waiting": {}, "success": {},
	"uncertain": {}, "skipped": {}, "unknown": {},
}

var (
	knownSites     = map[string]struct{}{"instagram": {}, "x": {}, "twitter": {}, "youtube": {}, "bilibili": {}, "acfun": {}, "tiktok": {}, "showroom": {}, "streamlink": {}, "melink": {}, "joylink": {}, "": {}}
	knownPlatforms = map[string]struct{}{"telegram": {}, "bilibili": {}, "acfun": {}, "openlist": {}, "": {}}
	knownCodecLike = map[string]struct{}{"mp4": {}, "webm": {}, "mov": {}, "mkv": {}, "h264": {}, "h265": {}, "av1": {}, "vp9": {}, "aac": {}, "opus": {}, "mp3": {}, "": {}}
)

func inSet(set map[string]struct{}, value string) bool {
	_, ok := set[value]
	return ok
}

// canonicalTaskStatusOf validates and normalizes a task status. Unknown values
// become "unknown" rather than being asserted as a real state.
func canonicalTaskStatusOf(raw string) string {
	s := NormalizeStatus(raw)
	if inSet(canonicalTaskStatus, s) {
		return s
	}
	return "unknown"
}

func canonicalDeliveryStatusOf(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if inSet(canonicalDeliveryStatus, s) {
		return s
	}
	return "unknown"
}

// NormalizeStatus maps the legacy "running" alias to "downloading".
func NormalizeStatus(s string) string {
	if s == "running" {
		return string(tasks.StatusDownloading)
	}
	return s
}

// CanonicalTaskStatus reports whether s is canonical (used by filter validation).
func CanonicalTaskStatus(s string) bool {
	return inSet(canonicalTaskStatus, NormalizeStatus(s))
}

// DeliveryCounts is the per-target breakdown with an explicit unknown bucket.
type DeliveryCounts struct {
	Total     int `json:"total"`
	Pending   int `json:"pending"`
	Done      int `json:"done"`
	Failed    int `json:"failed"`
	Uncertain int `json:"uncertain"`
	Skipped   int `json:"skipped"`
	Unknown   int `json:"unknown"`
}

// RetentionEvidence describes ledger-recorded retention/cleanup state. It is
// NOT a claim about actual disk presence (no path is ever probed).
// StorageEvidence is an explicit path-free result of the panel's local inspection.
type StorageEvidence struct {
	Presence              string
	Evidence              string
	CheckedAt             time.Time
	CleanupPolicy         string
	CleanupCompletedAt    time.Time
	CleanupAfter          time.Time
	NextCleanupAt         time.Time
	ExternalCleanupState  string
	CleanupEvidenceSource string
	CleanupAttempts       *int
}
type RetentionEvidence struct {
	StoragePresence       string    `json:"storage_presence,omitempty"`
	PresenceEvidence      string    `json:"presence_evidence,omitempty"`
	PresenceCheckedAt     time.Time `json:"presence_checked_at,omitempty"`
	CleanupPolicy         string    `json:"cleanup_policy,omitempty"`
	CleanupCompletedAt    time.Time `json:"cleanup_completed_at,omitempty"`
	ExternalCleanupState  string    `json:"external_cleanup_state,omitempty"`
	CleanupEvidenceSource string    `json:"cleanup_evidence_source,omitempty"`
	MediaRetained         bool      `json:"media_retained"`
	CleanupAfter          time.Time `json:"cleanup_after,omitempty"`
	NextCleanupAt         time.Time `json:"next_cleanup_at,omitempty"`
	CleanupState          string    `json:"cleanup_state"`
	Presence              string    `json:"presence"` // "ledger_recorded" | "not_observed" | "deleted"
}

// TaskSummary is the list-item projection: no paths, URLs, chat IDs, account
// IDs, media hashes, credentials or raw error/warning text.
type TaskSummary struct {
	TaskID        string            `json:"task_id"`
	Kind          string            `json:"kind"`
	Status        string            `json:"status"`
	QueueState    string            `json:"queue_state,omitempty"`
	Origin        string            `json:"origin"`
	CreatedAt     time.Time         `json:"created_at"`
	UpdatedAt     time.Time         `json:"updated_at"`
	Retryable     bool              `json:"retryable"`
	Terminal      bool              `json:"terminal"`
	Deliveries    DeliveryCounts    `json:"deliveries"`
	Retention     RetentionEvidence `json:"retention"`
	SafetyCode    SafetyCode        `json:"safety_code"`
	SafetyDetail  string            `json:"safety_detail"`
	FailureKinds  []string          `json:"failure_kinds,omitempty"`
	Site          string            `json:"site,omitempty"` // validated public site only
	AccountAlias  string            `json:"account_alias,omitempty"`
	TargetDisplay string            `json:"target_display,omitempty"`
}

// TaskDetail: frozen shallow detail. Receipts and media are NOT embedded; use
// the dedicated paginated tools (ListReceipts/ListMedia).
type TaskDetail struct {
	TaskSummary
	RetryCount                 int         `json:"retry_count"`
	CleanupAttempts            int         `json:"cleanup_attempts"`
	QueueGeneration            uint64      `json:"queue_generation,omitempty"`
	QueueDispatchAttempts      int         `json:"queue_dispatch_attempts"`
	QueueNextDispatchAt        time.Time   `json:"queue_next_dispatch_at,omitempty"`
	QueueLeaseUntil            time.Time   `json:"queue_lease_until,omitempty"`
	QueueLastErrorCode         string      `json:"queue_last_error_code,omitempty"`
	QueueScheduledAt           time.Time   `json:"queue_scheduled_at,omitempty"`
	QueueStartedAt             time.Time   `json:"queue_started_at,omitempty"`
	QueueFinishedAt            time.Time   `json:"queue_finished_at,omitempty"`
	RecordingState             string      `json:"recording_state,omitempty"`
	RecordingSourceState       string      `json:"recording_source_state,omitempty"`
	RecordingRetentionUntil    time.Time   `json:"recording_retention_until,omitempty"`
	RecordingRoomAlias         string      `json:"recording_room_alias,omitempty"`
	RecordingGroupName         string      `json:"recording_group_name,omitempty"`
	RecordingRoomName          string      `json:"recording_room_name,omitempty"`
	RecordingEventCount        int         `json:"recording_event_count,omitempty"`
	RequiredDeliveriesComplete bool        `json:"required_deliveries_complete"`
	FailedDeliveries           int         `json:"failed_deliveries"`
	UncertainDeliveries        int         `json:"uncertain_deliveries"`
	PendingDeliveries          int         `json:"pending_deliveries"`
	DoneDeliveries             int         `json:"done_deliveries"`
	Source                     SourceAlias `json:"source,omitempty"`
	PayloadClass               string      `json:"payload_class,omitempty"`
	SourceOwnership            string      `json:"source_ownership,omitempty"`
	ProgressPercent            *int        `json:"progress_percent"` // always null; no observed percentage
	Priority                   *int        `json:"priority,omitempty"`
	PrioritySource             string      `json:"priority_source,omitempty"`
}

// SourceAlias exposes only a validated public site and keyed aliases. Account
// and content IDs are low-entropy secrets, so they use HMAC aliases.
type SourceAlias struct {
	Site         string `json:"site,omitempty"`
	AccountAlias string `json:"account_alias,omitempty"`
	ContentAlias string `json:"content_alias,omitempty"`
}

// DeliveryReceipt is one target's normalized projection. Error text is never
// returned: only a fixed safety code and status evidence.
type DeliveryReceipt struct {
	AccountAlias      string     `json:"account_alias,omitempty"`
	DependencyAliases []string   `json:"dependency_aliases,omitempty"`
	Abandoned         bool       `json:"abandoned"`
	AbandonedAt       time.Time  `json:"abandoned_at,omitempty"`
	TargetAlias       string     `json:"target_alias"`
	TargetDisplay     string     `json:"target_display,omitempty"`
	Platform          string     `json:"platform,omitempty"`
	Required          bool       `json:"required"`
	Status            string     `json:"status"`
	StatusEvidence    string     `json:"status_evidence"`
	HasReceiptID      bool       `json:"has_receipt_id"`
	Attempts          int        `json:"attempts"`
	UpdatedAt         time.Time  `json:"updated_at,omitempty"`
	SafetyCode        SafetyCode `json:"safety_code"`
	SafetyDetail      string     `json:"safety_detail"`
}

// MediaArtifact is the path-free projection of one artifact reference, with
// retention/cleanup evidence but no disk-presence claim.
type MediaArtifact struct {
	Owner              string       `json:"owner,omitempty"`
	StoragePresence    string       `json:"storage_presence,omitempty"`
	PresenceEvidence   string       `json:"presence_evidence,omitempty"`
	PresenceCheckedAt  time.Time    `json:"presence_checked_at,omitempty"`
	CleanupCompletedAt time.Time    `json:"cleanup_completed_at,omitempty"`
	HasCleanupError    bool         `json:"has_cleanup_error"`
	ArtifactID         string       `json:"artifact_id"`
	State              string       `json:"state"`
	SizeBytes          int64        `json:"size_bytes,omitempty"`
	Media              MediaDetails `json:"media,omitempty"`
	RetainUntil        time.Time    `json:"retain_until,omitempty"`
	DeletePolicy       string       `json:"delete_policy,omitempty"`
	Presence           string       `json:"presence"` // "ledger_recorded" | "not_observed" | "deleted"
}

type MediaDetails struct {
	Container       string  `json:"container,omitempty"`
	VideoCodec      string  `json:"video_codec,omitempty"`
	AudioCodec      string  `json:"audio_codec,omitempty"`
	DurationSeconds float64 `json:"duration_seconds,omitempty"`
	Width           int     `json:"width,omitempty"`
	Height          int     `json:"height,omitempty"`
}

// TaskOverview is a pure-query aggregate mirroring ops/dashboard.go overview.
// It reports today's figures with an explicit time basis and never claims a
// live progress percentage.
type TaskOverview struct {
	Tasks            map[string]int `json:"tasks"`
	QueueStates      map[string]int `json:"queue_states"`
	Retryable        int            `json:"retryable"`
	MediaRetained    int            `json:"media_retained"`
	CleanupPending   int            `json:"cleanup_pending"`
	TodayDone        int            `json:"today_done"`
	TodayFailed      int            `json:"today_failed"`
	TodayBasis       string         `json:"today_basis"`
	UncertainTargets int            `json:"uncertain_targets"`
	LegacyImported   int            `json:"legacy_imported"`
	DispatchBackoff  int            `json:"dispatch_backoff"`
	ObservedAt       time.Time      `json:"observed_at"`
	ProgressPercent  *int           `json:"progress_percent"` // always null
}

// normalizeDeliveryEvidence mirrors tasks.normalizeDeliveryEvidence
// (task.go:268-287): a done/success row with no receipt AND no observed
// attempt/time, or with an error, is downgraded to uncertain. Unknown enum
// values are kept as "unknown" and never counted as success or skipped.
func normalizeDeliveryEvidence(d tasks.Delivery, taskStatus string) tasks.Delivery {
	status := canonicalDeliveryStatusOf(string(d.Status))
	if status == "unknown" {
		d.Status = tasks.DeliveryStatus("unknown")
		return d
	}
	if d.Status == "" {
		switch NormalizeStatus(taskStatus) {
		case "done", "cleaned":
			d.Status = tasks.DeliveryUncertain
		case "failed":
			d.Status = tasks.DeliveryFailed
		case "canceled":
			d.Status = tasks.DeliverySkipped
		case "uploading":
			d.Status = tasks.DeliveryUploading
		default:
			d.Status = tasks.DeliveryPending
		}
		return d
	}
	if status != "done" && status != "success" {
		return d
	}
	if d.ManualDecision == "sent" {
		return d
	}
	hasReceipt := strings.TrimSpace(d.ExternalID) != "" || strings.TrimSpace(d.ExternalURL) != ""
	hasAttempt := d.Attempts > 0 && !d.UpdatedAt.IsZero()
	// Use the same platform-specific proof as the ledger, even for legacy snapshots.
	d.Status = tasks.DeliveryStatus(status)
	verified := (tasks.Record{Deliveries: []tasks.Delivery{d}}).SuccessfulDeliveryCount() == 1
	if verified && strings.TrimSpace(d.Error) == "" && (hasReceipt || hasAttempt) {
		return d
	}
	d.Status = tasks.DeliveryUncertain
	return d
}

// normalizedDeliveries applies the ledger normalization to a copy so fixtures
// and reader output agree with real ledger data loaded through normalizeRecord.
func normalizedDeliveries(record tasks.Record) []tasks.Delivery {
	out := make([]tasks.Delivery, 0, len(record.Deliveries))
	for _, d := range record.Deliveries {
		out = append(out, normalizeDeliveryEvidence(d, string(record.Status)))
	}
	if len(out) == 0 && (record.Status == tasks.StatusDone || record.Status == tasks.StatusCleaned) {
		// Legacy record with lost target identity: preserve an unknown receipt.
		out = append(out, tasks.Delivery{Required: true, Status: tasks.DeliveryUncertain})
	}
	return out
}

func countDeliveries(deliveries []tasks.Delivery) DeliveryCounts {
	var c DeliveryCounts
	for _, d := range deliveries {
		c.Total++
		switch canonicalDeliveryStatusOf(string(d.Status)) {
		case "done", "success":
			c.Done++
		case "failed":
			c.Failed++
		case "uncertain":
			c.Uncertain++
		case "pending", "uploading", "waiting":
			c.Pending++
		case "skipped", "unselected", "unconfigured":
			c.Skipped++
		default:
			c.Unknown++
		}
	}
	return c
}

func requiredDeliveriesComplete(deliveries []tasks.Delivery) bool {
	record := tasks.Record{Deliveries: deliveries}
	return record.RequiredDeliveriesComplete() && record.SuccessfulDeliveryCount() > 0
}

// terminalFrom mirrors tasks.Record.Terminal using normalized deliveries.
func terminalFrom(status string, deliveries []tasks.Delivery) bool {
	for _, d := range deliveries {
		status := canonicalDeliveryStatusOf(string(d.Status))
		if status == "pending" || status == "uploading" || status == "waiting" {
			return false
		}
	}
	switch NormalizeStatus(status) {
	case "done", "failed", "cleaned", "canceled":
		return true
	default:
		return false
	}
}

// failureKinds extends the INDEPENDENT conditions of
// ops/dashboard.go:2956-2981 with explicit uncertain-delivery and
// historical-import evidence classes. Multiple kinds may apply to one task.
// Unknown delivery statuses contribute no inferred cause.
func failureKinds(record tasks.Record, deliveries []tasks.Delivery, retained bool) []string {
	status := NormalizeStatus(string(record.Status))
	failed, telegramFailures, uncertain := 0, 0, 0
	unknown := false
	for _, d := range deliveries {
		switch canonicalDeliveryStatusOf(string(d.Status)) {
		case "failed":
			failed++
			platform := strings.ToLower(strings.TrimSpace(string(d.Platform)))
			if platform == "" || platform == "telegram" {
				telegramFailures++
			}
		case "unknown":
			unknown = true
		case "uncertain":
			uncertain++
		}
	}
	// Imported rows keep an old sender's classification. They are a separate
	// evidence class, never a live download/Telegram failure.
	if record.IsLegacyImport() {
		if uncertain > 0 {
			return []string{"legacy_import_unverified"}
		}
		if status == "failed" {
			return []string{"legacy_import_failed"}
		}
		return nil
	}
	if status != "failed" {
		return nil
	}
	kinds := make([]string, 0, 4)
	// An uncertain target prevents a safe "the download failed" inference:
	// the remote may already hold the media.
	if failed == 0 && !unknown && uncertain == 0 {
		kinds = append(kinds, "download")
	}
	if telegramFailures > 0 {
		kinds = append(kinds, "telegram")
	}
	if !retained {
		kinds = append(kinds, "file_missing")
	}
	if uncertain > 0 {
		kinds = append(kinds, "uncertain")
	}
	return kinds
}

func retentionOf(record tasks.Record) RetentionEvidence {
	retained := len(record.ArtifactPaths) > 0 && NormalizeStatus(string(record.Status)) != "cleaned"
	out := RetentionEvidence{
		MediaRetained: retained,
		CleanupAfter:  record.CleanupAfter.UTC(),
		NextCleanupAt: record.NextCleanupAt.UTC(),
		CleanupState:  "none",
		Presence:      "not_observed",
	}
	switch NormalizeStatus(string(record.Status)) {
	case "cleanup_pending":
		out.CleanupState = "approved_awaiting_cleanup"
	case "cleaned":
		out.CleanupState = "deleted"
		out.Presence = "deleted"
	}
	for _, artifact := range record.Artifacts {
		if artifact.State == tasks.ArtifactQuarantined {
			out.CleanupState = "quarantined"
			out.Presence = "ledger_recorded"
		}
	}
	return out
}

func applyStorage(ret *RetentionEvidence, v StorageEvidence) {
	ret.StoragePresence = v.Presence
	ret.PresenceEvidence = v.Evidence
	ret.PresenceCheckedAt = v.CheckedAt
	ret.CleanupPolicy = safeEnum(v.CleanupPolicy, map[string]struct{}{"never": {}, "after_retention": {}, "external_owner": {}, "mixed": {}, "unknown": {}})
	ret.CleanupCompletedAt = v.CleanupCompletedAt
	ret.ExternalCleanupState = v.ExternalCleanupState
	ret.CleanupEvidenceSource = v.CleanupEvidenceSource
	if !v.CleanupAfter.IsZero() {
		ret.CleanupAfter = v.CleanupAfter
	}
	if !v.NextCleanupAt.IsZero() {
		ret.NextCleanupAt = v.NextCleanupAt
	}
}

func safetyOf(record tasks.Record, deliveries []tasks.Delivery, counts DeliveryCounts) SafetyCode {
	status := NormalizeStatus(string(record.Status))
	if status == "canceled" {
		return SafetyCanceled
	}
	for _, a := range record.Artifacts {
		if a.State == tasks.ArtifactQuarantined {
			return SafetyQuarantined
		}
	}
	if counts.Uncertain > 0 {
		return SafetyDeliveryUnknown
	}
	if counts.Failed > 0 {
		if counts.Done > 0 {
			return SafetyDeliveryPartial
		}
		return SafetyDeliveryFailed
	}
	if record.Queue.State == tasks.QueueBlocked || (status == "failed" && counts.Done > 0) {
		return SafetyAttention
	}
	// A failed task with no target attempt and no artifact is a download failure.
	if status == "failed" && counts.Failed == 0 && len(record.ArtifactPaths) == 0 {
		return SafetyDownloadFailed
	}
	if status == "cleanup_pending" || counts.Pending > 0 || len(record.ArtifactPaths) > 0 {
		return SafetyCleanupBlocked
	}
	// A warning is only a boolean signal; its text is never echoed.
	if strings.TrimSpace(record.Warning) != "" {
		return SafetyAttention
	}
	if status == "unknown" {
		return SafetyUnknown
	}
	return SafetyNone
}

func deliverySafety(status string) SafetyCode {
	switch canonicalDeliveryStatusOf(status) {
	case "uncertain":
		return SafetyDeliveryUnknown
	case "failed":
		return SafetyDeliveryFailed
	case "done", "success":
		return SafetyNone
	case "unknown":
		return SafetyUnknown
	default:
		return SafetyNone
	}
}

func receiptEvidence(d tasks.Delivery) (string, bool) {
	if d.ManualDecision == "sent" {
		return "manual_confirmation", false
	}
	if d.ManualDecision == "not_sent" && d.Status == tasks.DeliveryFailed {
		return "manual_not_sent", false
	}
	status := canonicalDeliveryStatusOf(string(d.Status))
	hasReceipt := strings.TrimSpace(d.ExternalID) != "" || strings.TrimSpace(d.ExternalURL) != ""
	if status == "unknown" {
		return "unknown", hasReceipt
	}
	if status == "uncertain" {
		if hasReceipt {
			return "uncertain_with_receipt", true
		}
		if d.Attempts > 0 && !d.UpdatedAt.IsZero() {
			return "uncertain_with_attempt", false
		}
		return "frozen_uncertain", false
	}
	if status == "done" || status == "success" {
		if hasReceipt {
			return "receipt", true
		}
		if d.Attempts > 0 && !d.UpdatedAt.IsZero() {
			return "attempt", false
		}
		return "none", false
	}
	return "none", hasReceipt
}

func sourceAlias(record tasks.Record, secret []byte) SourceAlias {
	source := record.Task.RoutingSource()
	site := strings.ToLower(strings.TrimSpace(source.Site))
	if !inSet(knownSites, site) {
		site = "unknown"
	}
	return SourceAlias{
		Site:         site,
		AccountAlias: keyedAlias(secret, "acct_", source.Account),
		ContentAlias: keyedAlias(secret, "content_", source.ContentID),
	}
}

func safeEnum(raw string, set map[string]struct{}) string {
	v := strings.ToLower(strings.TrimSpace(raw))
	if v == "" || !inSet(set, v) {
		return "unknown"
	}
	return v
}

func summarize(record tasks.Record, now time.Time, deliveries []tasks.Delivery, secret []byte, ret RetentionEvidence) TaskSummary {
	counts := countDeliveries(deliveries)
	status := canonicalTaskStatusOf(string(record.Status))
	queueState := strings.ToLower(strings.TrimSpace(string(record.Queue.State)))
	if queueState == "" || !inSet(map[string]struct{}{
		"pending": {}, "dispatching": {}, "enqueued": {}, "running": {},
		"scheduled": {}, "completed": {}, "blocked": {},
	}, queueState) {
		queueState = "unknown"
	}
	kind := strings.ToLower(strings.TrimSpace(string(record.Task.Kind)))
	if !inSet(map[string]struct{}{"get": {}, "tag": {}, "forward": {}, "recording": {}}, kind) {
		kind = "unknown"
	}
	safety := safetyOf(record, deliveries, counts)
	out := TaskSummary{
		TaskID:       record.ID,
		Kind:         kind,
		Status:       status,
		QueueState:   queueState,
		Origin:       string(record.Origin()),
		Site:         sourceAlias(record, secret).Site,
		AccountAlias: sourceAlias(record, secret).AccountAlias,
		CreatedAt:    record.CreatedAt.UTC(),
		UpdatedAt:    record.UpdatedAt.UTC(),
		Retryable:    record.Retryable(now),
		Terminal:     terminalFrom(string(record.Status), deliveries),
		Deliveries:   counts,
		Retention:    ret,
		SafetyCode:   safety,
		SafetyDetail: safetyDescription(safety),
		FailureKinds: failureKinds(record, deliveries, ret.MediaRetained),
	}
	// A safe target display name is useful; hidden IDs become keyed aliases.
	for _, d := range record.Deliveries {
		if name := safeDisplay(strings.TrimSpace(d.DisplayName), 64); name != "" {
			out.TargetDisplay = name
			break
		}
	}
	return out
}

func detail(record tasks.Record, now time.Time, deliveries []tasks.Delivery, secret []byte) TaskDetail {
	ret := retentionOf(record)
	counts := countDeliveries(deliveries)
	out := TaskDetail{
		TaskSummary:                summarize(record, now, deliveries, secret, ret),
		RetryCount:                 record.RetryCount,
		CleanupAttempts:            record.CleanupAttempts,
		QueueGeneration:            record.Queue.Generation,
		QueueDispatchAttempts:      record.Queue.DispatchAttempts,
		QueueNextDispatchAt:        record.Queue.NextDispatchAt.UTC(),
		QueueLeaseUntil:            record.Queue.LeaseUntil.UTC(),
		QueueLastErrorCode:         mcpdiag.ClassifyError(record.Queue.LastError),
		QueueScheduledAt:           record.Queue.ScheduledAt.UTC(),
		QueueStartedAt:             record.Queue.StartedAt.UTC(),
		QueueFinishedAt:            record.Queue.FinishedAt.UTC(),
		RequiredDeliveriesComplete: requiredDeliveriesComplete(deliveries),
		FailedDeliveries:           counts.Failed,
		UncertainDeliveries:        counts.Uncertain,
		PendingDeliveries:          counts.Pending,
		DoneDeliveries:             counts.Done,
		Source:                     sourceAlias(record, secret),
		PayloadClass:               safeEnum(string(record.Task.PayloadClass), map[string]struct{}{"url": {}, "text": {}, "media": {}}),
		SourceOwnership:            safeEnum(string(record.EffectiveSourceOwnership()), map[string]struct{}{"tgbot": {}, "external": {}}),
		ProgressPercent:            nil, // no observed percentage in the ledger
	}
	if record.P3 != nil {
		states := map[string]struct{}{"detected": {}, "recording": {}, "file_ready": {}, "waiting": {}, "uploading": {}, "success": {}, "failed": {}, "uncertain": {}, "retention": {}, "cleaned": {}}
		out.RecordingState = safeEnum(string(record.P3.State), states)
		out.RecordingSourceState = safeEnum(string(record.P3.SourceState), states)
		out.RecordingRetentionUntil = record.P3.RetentionUntil.UTC()
		out.RecordingRoomAlias = keyedAlias(secret, "room_", record.P3.RoomKey)
		out.RecordingRoomName = safeDisplay(record.P3.RoomName, 64)
		out.RecordingGroupName = safeDisplay(record.P3.GroupName, 64)
		out.RecordingEventCount = len(record.P3.Events)
	}
	if record.Queue.PrioritySet {
		priority := record.Queue.Priority
		out.Priority = &priority
		out.PrioritySource = "ledger_queue_priority"
	}
	return out
}

func receiptProjection(d tasks.Delivery, secret []byte) DeliveryReceipt {
	status := canonicalDeliveryStatusOf(string(d.Status))
	evidence, hasReceipt := receiptEvidence(d)
	safety := deliverySafety(status)
	out := DeliveryReceipt{
		TargetAlias:    keyedAlias(secret, "tgt_", d.TargetID),
		Platform:       safeEnum(string(d.Platform), knownPlatforms),
		Required:       d.Required,
		Status:         status,
		StatusEvidence: evidence,
		HasReceiptID:   hasReceipt,
		Attempts:       d.Attempts,
		UpdatedAt:      d.UpdatedAt.UTC(),
		SafetyCode:     safety,
		SafetyDetail:   safetyDescription(safety),
	}
	if d.Abandon != nil {
		out.Abandoned = true
		out.AbandonedAt = d.Abandon.At.UTC()
	}
	if name := safeDisplay(strings.TrimSpace(d.DisplayName), 64); name != "" {
		out.TargetDisplay = name
	} else {
		out.TargetDisplay = out.TargetAlias
	}
	return out
}

func mediaProjection(a tasks.ArtifactRef, secret []byte) MediaArtifact {
	state := strings.ToLower(strings.TrimSpace(string(a.State)))
	if !inSet(map[string]struct{}{
		"creating": {}, "verifying": {}, "ready": {}, "quarantined": {},
		"retained": {}, "deleting": {}, "deleted": {},
	}, state) {
		state = "unknown"
	}
	presence := "not_observed"
	if state == "deleted" {
		presence = "deleted"
	} else if state == "ready" || state == "retained" || state == "quarantined" {
		presence = "ledger_recorded"
	}
	container := strings.ToLower(strings.TrimSpace(a.Media.Container))
	if !inSet(knownCodecLike, container) {
		container = ""
	}
	videoCodec := strings.ToLower(strings.TrimSpace(a.Media.VideoCodec))
	if !inSet(knownCodecLike, videoCodec) {
		videoCodec = ""
	}
	audioCodec := strings.ToLower(strings.TrimSpace(a.Media.AudioCodec))
	if !inSet(knownCodecLike, audioCodec) {
		audioCodec = ""
	}
	return MediaArtifact{
		ArtifactID:   keyedAlias(secret, "art_", a.ID),
		State:        state,
		SizeBytes:    a.SizeBytes,
		RetainUntil:  a.RetainUntil.UTC(),
		DeletePolicy: safeEnum(string(a.DeletePolicy), map[string]struct{}{"never": {}, "after_retention": {}, "external_owner": {}}),
		Presence:     presence,
		Media: MediaDetails{
			Container:       container,
			VideoCodec:      videoCodec,
			AudioCodec:      audioCodec,
			DurationSeconds: a.Media.Duration,
			Width:           a.Media.Width,
			Height:          a.Media.Height,
		},
	}
}
