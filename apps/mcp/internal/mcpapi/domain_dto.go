package mcpapi

// Explicit typed wire projections shared with the dedicated GotoBot read API.
type MCPPage[T any] struct {
	Items      []T    `json:"items"`
	NextCursor string `json:"next_cursor,omitempty"`
	Limit      int    `json:"limit"`
	Total      int    `json:"total"`
}
type MCPCookieUsageView struct {
	ScopeAlias    string `json:"scope_alias"`
	Status        string `json:"status"`
	CooldownUntil string `json:"cooldown_until,omitempty"`
	FailureStreak int    `json:"failure_streak"`
	AlertLevel    int    `json:"alert_level"`
	SafeErrorCode string `json:"safe_error_code,omitempty"`
	UpdatedAt     string `json:"updated_at,omitempty"`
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
	UpdatedAt        string               `json:"updated_at,omitempty"`
	HealthState      string               `json:"health_state"`
	SelectedScopes   []string             `json:"selected_scopes"`
	CompatibleScopes []string             `json:"compatible_scopes"`
	Usage            []MCPCookieUsageView `json:"usage"`
}

type MCPCookieScopeView struct {
	ScopeAlias   string `json:"scope_alias"`
	Category     string `json:"category"`
	Platform     string `json:"platform"`
	RuntimeAlias string `json:"runtime_alias,omitempty"`
}

type MCPQQGroupView struct {
	GroupAlias    string          `json:"group_alias"`
	Bound         bool            `json:"bound"`
	Enabled       bool            `json:"enabled"`
	ActiveAllowed *bool           `json:"active_allowed,omitempty"`
	SourceRooms   []MCPQQRoomView `json:"source_rooms"`
	NotBefore     string          `json:"not_before,omitempty"`
	BoundAt       string          `json:"bound_at,omitempty"`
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
	UpdatedAt             string                  `json:"updated_at,omitempty"`
	RuntimeState          string                  `json:"runtime_state"`
	ObservedAt            string                  `json:"observed_at,omitempty"`
	HeartbeatAt           string                  `json:"heartbeat_at,omitempty"`
	ActiveAllowed         *bool                   `json:"active_allowed,omitempty"`
	CollectorSourcesReady bool                    `json:"collector_sources_ready"`
	SafeErrorCode         string                  `json:"safe_error_code,omitempty"`
	Groups                MCPPage[MCPQQGroupView] `json:"groups"`
	LedgerScope           string                  `json:"ledger_scope"`
}

type MCPAccountView struct {
	AccountAlias      string `json:"account_alias"`
	Platform          string `json:"platform"`
	DisplayName       string `json:"display_name,omitempty"`
	Purpose           string `json:"purpose"`
	Enabled           bool   `json:"enabled"`
	Status            string `json:"status"`
	CredentialPresent bool   `json:"credential_present"`
	CooldownUntil     string `json:"cooldown_until,omitempty"`
	SafeErrorCode     string `json:"safe_error_code,omitempty"`
	UpdatedAt         string `json:"updated_at"`
	Y2APresent        *bool  `json:"y2a_present,omitempty"`
	Y2AFormatOK       *bool  `json:"y2a_format_ok,omitempty"`
}

type MCPTargetView struct {
	TargetAlias   string `json:"target_alias"`
	DisplayName   string `json:"display_name,omitempty"`
	Platform      string `json:"platform"`
	Kind          string `json:"kind,omitempty"`
	Enabled       bool   `json:"enabled"`
	Verification  string `json:"verification,omitempty"`
	VerifiedAt    string `json:"verified_at,omitempty"`
	UpdatedAt     string `json:"updated_at,omitempty"`
	AdminAlert    bool   `json:"admin_alert"`
	SafeErrorCode string `json:"safe_error_code,omitempty"`
	Store         string `json:"store"`
}

type MCPFailureView struct {
	FailureAlias       string `json:"failure_alias"`
	SourceAlias        string `json:"source_alias"`
	Platform           string `json:"platform"`
	AccountAlias       string `json:"account_alias"`
	AccountDisplayName string `json:"account_display_name,omitempty"`
	Stage              string `json:"stage"`
	ErrorCode          string `json:"error_code"`
	NotificationStatus string `json:"notification_status"`
	OccurredAt         string `json:"occurred_at"`
	Current            bool   `json:"current"`
	ResolvedAt         string `json:"resolved_at,omitempty"`
}

type MCPDeliveryRuleView struct {
	SourceAlias          string   `json:"source_alias"`
	SourcePlatform       string   `json:"source_platform"`
	PersonAlias          string   `json:"person_alias,omitempty"`
	SourceDisplayName    string   `json:"source_display_name,omitempty"`
	TelegramEnabled      bool     `json:"telegram_enabled"`
	TelegramTargets      []string `json:"telegram_targets"`
	BilibiliEnabled      bool     `json:"bilibili_enabled"`
	BilibiliAccountAlias string   `json:"bilibili_account_alias,omitempty"`
	AcfunEnabled         bool     `json:"acfun_enabled"`
	AcfunAccountAlias    string   `json:"acfun_account_alias,omitempty"`
	HasTitleTemplate     bool     `json:"has_title_template"`
	HasDescription       bool     `json:"has_description"`
	Tags                 []string `json:"tags"`
	Version              int      `json:"version"`
	UpdatedAt            string   `json:"updated_at"`
}

type MCPRouteDestination struct {
	TargetAlias string `json:"target_alias"`
	Required    bool   `json:"required"`
}

type MCPRouteView struct {
	RouteAlias   string                `json:"route_alias"`
	Name         string                `json:"name,omitempty"`
	Priority     int                   `json:"priority"`
	Enabled      bool                  `json:"enabled"`
	Site         string                `json:"site,omitempty"`
	AccountAlias string                `json:"account_alias,omitempty"`
	ContentAlias string                `json:"content_alias,omitempty"`
	Destinations []MCPRouteDestination `json:"destinations"`
}

type MCPRoutePreview struct {
	Matched      bool                  `json:"matched"`
	Fallback     bool                  `json:"fallback"`
	RuleAlias    string                `json:"rule_alias,omitempty"`
	RuleName     string                `json:"rule_name,omitempty"`
	Destinations []MCPRouteDestination `json:"destinations"`
}

type MCPNotificationView struct {
	RuleAlias  string   `json:"rule_alias"`
	Name       string   `json:"name,omitempty"`
	Enabled    bool     `json:"enabled"`
	EventTypes []string `json:"event_types"`
	Targets    []string `json:"targets"`
	UpdatedAt  string   `json:"updated_at"`
}

type MCPIntegrationView struct {
	Platform              string `json:"platform"`
	Enabled               bool   `json:"enabled"`
	ConfigurationReadable bool   `json:"configuration_readable"`
	PersistedBy           string `json:"persisted_by"`
	EnforcedBy            string `json:"enforced_by"`
	UpdatedAt             string `json:"updated_at,omitempty"`
}

type MCPP3AccountView struct {
	AccountAlias string `json:"account_alias"`
	DisplayName  string `json:"display_name,omitempty"`
	Enabled      bool   `json:"enabled"`
	Status       string `json:"status"`
	QRExpiresAt  string `json:"qr_expires_at,omitempty"`
	UpdatedAt    string `json:"updated_at"`
}

type MCPP3RouteView struct {
	Level            string   `json:"level"`
	ScopeAlias       string   `json:"scope_alias,omitempty"`
	Mode             string   `json:"mode,omitempty"`
	HasTitleTemplate bool     `json:"has_title_template"`
	HasDescription   bool     `json:"has_description"`
	Tags             []string `json:"tags"`
	Partition        int      `json:"partition"`
	Copyright        int      `json:"copyright"`
	BilibiliAccounts []string `json:"bilibili_accounts"`
	TelegramRequired bool     `json:"telegram_required"`
	BilibiliEnabled  bool     `json:"bilibili_enabled"`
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

type MCPResourceView struct {
	FreeBytes       *int64 `json:"free_bytes"`
	WarnBytes       int64  `json:"warn_bytes"`
	PauseBytes      int64  `json:"pause_bytes"`
	CriticalBytes   int64  `json:"critical_bytes"`
	State           string `json:"state"`
	PausedTasks     int    `json:"paused_tasks"`
	RetainedRecords int    `json:"retained_records"`
}

type MCPEventView struct {
	At           string `json:"at"`
	Source       string `json:"source"`
	SubjectAlias string `json:"subject_alias"`
	Stage        string `json:"stage"`
	Status       string `json:"status"`
	Platform     string `json:"platform,omitempty"`
	HasMedia     bool   `json:"has_media"`
	HasMessage   bool   `json:"has_message"`
}

type MCPAuditView struct {
	At           string `json:"at"`
	Action       string `json:"action"`
	SubjectAlias string `json:"subject_alias"`
	HasDetail    bool   `json:"has_detail"`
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

type MCPMonitorConfigView struct {
	Platform          string `json:"platform"`
	Enabled           bool   `json:"enabled"`
	FetchLimit        int    `json:"fetch_limit"`
	CooldownMinutes   int    `json:"cooldown_minutes"`
	UsingLegacyCookie bool   `json:"using_legacy_cookie"`
	AccountCount      int    `json:"account_count"`
	UpdatedAt         string `json:"updated_at"`
}

type MCPCollectorRuntimeView struct {
	RuntimeAlias string `json:"runtime_alias"`
	Platform     string `json:"platform"`
	Configured   bool   `json:"configured"`
	Paused       bool   `json:"paused"`
}

type MCPReplayView struct {
	RuntimeAlias  string `json:"runtime_alias"`
	RoomAlias     string `json:"room_alias"`
	TargetAlias   string `json:"target_alias"`
	Status        string `json:"status"`
	TotalSeen     int    `json:"total_seen"`
	Completed     int    `json:"completed"`
	SafeErrorCode string `json:"safe_error_code,omitempty"`
	UpdatedAt     string `json:"updated_at"`
	CompletedAt   string `json:"completed_at,omitempty"`
}

type MCPReplayCacheView struct {
	Platform         string `json:"platform"`
	RoomAlias        string `json:"room_alias"`
	Count            int    `json:"count"`
	MissingPublished int    `json:"missing_published"`
}

type PersonView struct {
	Aliases     []string      `json:"aliases,omitempty"`
	PersonAlias string        `json:"person_alias"`
	DisplayName string        `json:"display_name,omitempty"`
	Enabled     bool          `json:"enabled"`
	UpdatedAt   string        `json:"updated_at,omitempty"`
	Bindings    []BindingView `json:"bindings"`
}

type BindingView struct {
	BindingAlias string `json:"binding_alias"`
	SourceAlias  string `json:"source_alias,omitempty"`
	Platform     string `json:"platform,omitempty"`
	AccountAlias string `json:"account_alias,omitempty"`
	Enabled      bool   `json:"enabled"`
	// HasHandle is a boolean only; the handle value itself is not emitted.
	HasHandle    bool   `json:"has_handle"`
	PublicHandle string `json:"public_handle,omitempty"`
	DisplayName  string `json:"display_name,omitempty"`
}

type SourceAccountView struct {
	AccountAlias string `json:"account_alias,omitempty"`
	RuntimeAlias string `json:"runtime_alias,omitempty"`
	DisplayName  string `json:"display_name,omitempty"`
	SourceAlias  string `json:"source_alias"`
	Platform     string `json:"platform,omitempty"`
	Enabled      bool   `json:"enabled"`
	State        string `json:"state,omitempty"`
	Revision     uint64 `json:"revision,omitempty"`
	CreatedAt    string `json:"created_at,omitempty"`
	UpdatedAt    string `json:"updated_at,omitempty"`
}

type CollectorStateView struct {
	SourceAlias         string `json:"source_alias"`
	BaselineReady       bool   `json:"baseline_ready"`
	LastSuccessAt       string `json:"last_success_at,omitempty"`
	NextAllowedAt       string `json:"next_allowed_at,omitempty"`
	ConsecutiveFailures int    `json:"consecutive_failures,omitempty"`
	UpdatedAt           string `json:"updated_at,omitempty"`
	SafeErrorCode       string `json:"safe_error_code,omitempty"`
}

type UpdateView struct {
	UpdateAlias  string `json:"update_alias"`
	Platform     string `json:"platform,omitempty"`
	AccountAlias string `json:"account_alias,omitempty"`
	ContentAlias string `json:"content_alias,omitempty"`
	Kind         string `json:"kind,omitempty"`
	Status       string `json:"status,omitempty"`
	PublishedAt  string `json:"published_at,omitempty"`
	TaskID       string `json:"task_id,omitempty"`
	UpdatedAt    string `json:"updated_at,omitempty"`
}

type AuthHealthView struct {
	SlotAlias       string   `json:"slot_alias"`
	SizeBytes       int64    `json:"size_bytes,omitempty"`
	UpdatedAt       string   `json:"updated_at,omitempty"`
	HealthState     string   `json:"health_state"` // always "unknown" here
	MissingEvidence []string `json:"missing_evidence"`
}

type ShowroomRoomView struct {
	RoomAlias      string `json:"room_alias"`
	DisplayName    string `json:"display_name,omitempty"`
	State          string `json:"state,omitempty"` // recorder observation only
	LiveState      string `json:"live_state"`      // always "unknown" here
	LastResult     string `json:"last_result,omitempty"`
	LastDownloadAt string `json:"last_download_at,omitempty"`
	DownloadCount  int    `json:"download_count"`
	EventCount     int    `json:"event_count"`
}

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

type StreamlinkTargetView struct {
	DisplayName         string `json:"display_name,omitempty"`
	Quality             string `json:"quality,omitempty"`
	RecordOnce          bool   `json:"record_once"`
	RemuxToMP4          bool   `json:"remux_to_mp4"`
	DeleteAfterDelivery bool   `json:"delete_after_delivery"`
	RetryStreamsSeconds int    `json:"retry_streams_seconds"`
	RetryOpenAttempts   int    `json:"retry_open_attempts"`
	StartedAt           string `json:"started_at,omitempty"`
	CleanupAttempts     int    `json:"cleanup_attempts,omitempty"`
	SafeErrorCode       string `json:"safe_error_code,omitempty"`
	TargetAlias         string `json:"target_alias"`
	Enabled             bool   `json:"enabled"`
	State               string `json:"state,omitempty"` // recorder run state
	LiveState           string `json:"live_state"`      // unknown: no live evidence in config view
	LastCheckedAt       string `json:"last_checked_at,omitempty"`
	LastFinishedAt      string `json:"last_finished_at,omitempty"`
	SourceDisposition   string `json:"source_disposition,omitempty"`
	CleanupState        string `json:"cleanup_state,omitempty"`
	HasPID              bool   `json:"has_pid"` // no raw PID
}

type RecordingIntegrationView struct {
	Enabled   bool   `json:"enabled"`
	RoomCount int    `json:"room_count"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

type MCPShowroomOverview struct {
	Status     string `json:"status"`
	UpdatedAt  string `json:"updated_at"`
	RoomCount  int    `json:"room_count"`
	Date       string `json:"date,omitempty"`
	Timezone   string `json:"timezone,omitempty"`
	Coverage   string `json:"coverage,omitempty"`
	Downloaded int    `json:"downloaded"`
	Failed     int    `json:"failed"`
	LiveState  string `json:"live_state"`
}

type MCPShowroomHistoryItem struct {
	RoomAlias string `json:"room_alias"`
	At        string `json:"at"`
	Kind      string `json:"kind"`
	Result    string `json:"result,omitempty"`
}

type MCPStreamlinkOverview struct {
	Enabled             bool   `json:"enabled"`
	PollIntervalSeconds int    `json:"poll_interval_seconds"`
	MaxConcurrent       int    `json:"max_concurrent"`
	TargetCount         int    `json:"target_count"`
	ConfigUpdatedAt     string `json:"config_updated_at"`
	StatusUpdatedAt     string `json:"status_updated_at"`
}

type MCPPriorityView struct {
	UploadPlatforms []string `json:"upload_platforms"`
	RouteAuthority  string   `json:"route_authority"`
}
