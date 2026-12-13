// Package mcpapi defines the frozen machine-API wire contract (COMMON.md
// 2026-11-24 "冻结第一批集成接口") as TYPED DTOs.
//
// The adapter decodes upstream responses into these structs and re-emits them
// as MCP structuredContent. There is deliberately no map[string]any, json.RawMessage,
// or generic JSON pass-through: any upstream field not listed here is dropped
// at decode time, so raw error strings, paths, account ids and URLs can never
// reach a tool caller. Field sets mirror MCP-002 taskread projections and the
// nine original MCP-001 get_task fields are preserved.
package mcpapi

const APIVersion = "mcp-v1"

// Freshness values allowed in a success envelope.
const (
	FreshnessCurrent = "current"
	FreshnessStale   = "stale"
	FreshnessUnknown = "unknown"
)

// Envelope is the typed success envelope. Data is a concrete DTO (never a raw
// JSON value) at every call site; this generic type is only used to decode the
// envelope shell.
type Envelope[T any] struct {
	APIVersion string `json:"api_version"`
	Data       T      `json:"data"`
	ObservedAt string `json:"observed_at"`
	Freshness  string `json:"freshness"`
}

// ErrorEnvelope is the typed error envelope. Only code/retriable are read; the
// upstream message is intentionally ignored and replaced by a fixed safe text.
type ErrorEnvelope struct {
	APIVersion string `json:"api_version"`
	Error      struct {
		Code      string `json:"code"`
		Message   string `json:"message"`
		Retriable bool   `json:"retriable"`
	} `json:"error"`
}

// HealthData is GET /api/mcp/v1/health data. Ok is a pointer so a MISSING ok
// field is distinguishable from an explicit false (GPT review: "health 的缺失
// 字段默认为 false" is unsafe; absence must surface as unknown, not false).
type HealthData struct {
	Ok *bool `json:"ok,omitempty" jsonschema:"explicit upstream liveness value; absent means unknown"`
}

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
type RetentionEvidence struct {
	StoragePresence       string `json:"storage_presence,omitempty"`
	PresenceEvidence      string `json:"presence_evidence,omitempty"`
	PresenceCheckedAt     string `json:"presence_checked_at,omitempty"`
	CleanupPolicy         string `json:"cleanup_policy,omitempty"`
	CleanupCompletedAt    string `json:"cleanup_completed_at,omitempty"`
	ExternalCleanupState  string `json:"external_cleanup_state,omitempty"`
	CleanupEvidenceSource string `json:"cleanup_evidence_source,omitempty"`
	MediaRetained         bool   `json:"media_retained"`
	CleanupAfter          string `json:"cleanup_after,omitempty"`
	NextCleanupAt         string `json:"next_cleanup_at,omitempty"`
	CleanupState          string `json:"cleanup_state"`
	Presence              string `json:"presence"` // "ledger_recorded" | "not_observed" | "deleted"
}

// TaskSummary is the list-item projection: no paths, URLs, chat IDs, account
// IDs, media hashes, credentials or raw error/warning text.
type TaskSummary struct {
	TaskID        string            `json:"task_id"`
	Kind          string            `json:"kind"`
	Status        string            `json:"status"`
	QueueState    string            `json:"queue_state,omitempty"`
	Origin        string            `json:"origin"`
	CreatedAt     string            `json:"created_at"`
	UpdatedAt     string            `json:"updated_at"`
	Retryable     bool              `json:"retryable"`
	Terminal      bool              `json:"terminal"`
	Deliveries    DeliveryCounts    `json:"deliveries"`
	Retention     RetentionEvidence `json:"retention"`
	SafetyCode    string            `json:"safety_code"`
	SafetyDetail  string            `json:"safety_detail"`
	FailureKinds  []string          `json:"failure_kinds,omitempty"`
	Site          string            `json:"site,omitempty"` // validated public site only
	AccountAlias  string            `json:"account_alias,omitempty"`
	TargetDisplay string            `json:"target_display,omitempty"`
}

// TaskDetail: frozen shallow detail. Receipts and media are NOT embedded; use
// the dedicated paginated tools (ListReceipts/ListMedia).
type TaskDetail struct {
	Freshness  string `json:"freshness"`
	ObservedAt string `json:"observed_at"`
	TaskSummary
	RetryCount                 int         `json:"retry_count"`
	CleanupAttempts            int         `json:"cleanup_attempts"`
	QueueGeneration            uint64      `json:"queue_generation,omitempty"`
	QueueDispatchAttempts      int         `json:"queue_dispatch_attempts"`
	QueueNextDispatchAt        string      `json:"queue_next_dispatch_at,omitempty"`
	QueueLeaseUntil            string      `json:"queue_lease_until,omitempty"`
	QueueLastErrorCode         string      `json:"queue_last_error_code,omitempty"`
	QueueScheduledAt           string      `json:"queue_scheduled_at,omitempty"`
	QueueStartedAt             string      `json:"queue_started_at,omitempty"`
	QueueFinishedAt            string      `json:"queue_finished_at,omitempty"`
	RecordingState             string      `json:"recording_state,omitempty"`
	RecordingSourceState       string      `json:"recording_source_state,omitempty"`
	RecordingRetentionUntil    string      `json:"recording_retention_until,omitempty"`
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
	AccountAlias      string   `json:"account_alias,omitempty"`
	DependencyAliases []string `json:"dependency_aliases,omitempty"`
	Abandoned         bool     `json:"abandoned"`
	AbandonedAt       string   `json:"abandoned_at,omitempty"`
	TargetAlias       string   `json:"target_alias"`
	TargetDisplay     string   `json:"target_display,omitempty"`
	Platform          string   `json:"platform,omitempty"`
	Required          bool     `json:"required"`
	Status            string   `json:"status"`
	StatusEvidence    string   `json:"status_evidence"`
	HasReceiptID      bool     `json:"has_receipt_id"`
	Attempts          int      `json:"attempts"`
	UpdatedAt         string   `json:"updated_at,omitempty"`
	SafetyCode        string   `json:"safety_code"`
	SafetyDetail      string   `json:"safety_detail"`
}

// MediaArtifact is the path-free projection of one artifact reference, with
// retention/cleanup evidence but no disk-presence claim.
type MediaArtifact struct {
	Owner              string       `json:"owner,omitempty"`
	StoragePresence    string       `json:"storage_presence,omitempty"`
	PresenceEvidence   string       `json:"presence_evidence,omitempty"`
	PresenceCheckedAt  string       `json:"presence_checked_at,omitempty"`
	CleanupCompletedAt string       `json:"cleanup_completed_at,omitempty"`
	HasCleanupError    bool         `json:"has_cleanup_error"`
	ArtifactID         string       `json:"artifact_id"`
	State              string       `json:"state"`
	SizeBytes          int64        `json:"size_bytes,omitempty"`
	Media              MediaDetails `json:"media,omitempty"`
	RetainUntil        string       `json:"retain_until,omitempty"`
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
	ObservedAt       string         `json:"observed_at"`
	ProgressPercent  *int           `json:"progress_percent"`
	Freshness        string         `json:"freshness"`
}

type TaskListData struct {
	Freshness  string        `json:"freshness"`
	ObservedAt string        `json:"observed_at"`
	Items      []TaskSummary `json:"items"`
	NextCursor string        `json:"next_cursor,omitempty"`
	Total      int           `json:"total,omitempty"`
	Limit      int           `json:"limit"`
	AsOf       string        `json:"as_of"`
}

// ReceiptPage / MediaPage paginate the detail sub-resources independently.
type ReceiptListData struct {
	Freshness  string            `json:"freshness"`
	ObservedAt string            `json:"observed_at"`
	Items      []DeliveryReceipt `json:"items"`
	NextCursor string            `json:"next_cursor,omitempty"`
	Limit      int               `json:"limit"`
}

type MediaListData struct {
	Freshness  string          `json:"freshness"`
	ObservedAt string          `json:"observed_at"`
	Items      []MediaArtifact `json:"items"`
	NextCursor string          `json:"next_cursor,omitempty"`
	Limit      int             `json:"limit"`
}
