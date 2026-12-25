package config

import (
	"gotobot/internal/media"

	"crypto/subtle"
	"fmt"
	"gotobot/internal/server/mcpaction"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	// DefaultTaskLedgerRetention is how long a terminal task record is kept
	// before age-based pruning may remove it. Thirty days keeps short-term
	// producer idempotency intact while still bounding a long-running ledger.
	DefaultTaskLedgerRetention = 720 * time.Hour

	// DefaultTaskLedgerMaxRecords caps the ledger size. The cap only ever drops
	// fully closed bot-owned records, so it cannot break retry or idempotency.
	DefaultTaskLedgerMaxRecords = 50000
)

type Config struct {
	Token        string  `yaml:"token"`
	Proxy        string  `yaml:"proxy"`
	APIID        int     `yaml:"api_id"`
	APIHash      string  `yaml:"api_hash"`
	SessionPhone string  `yaml:"session_phone"`
	AdminIDs     []int64 `yaml:"admin_ids"`
	// DataDir is the unified runtime data root. GOTORELAY_DATA_DIR overrides
	// this value at startup; an empty value keeps the pre-unification layout.
	DataDir                string        `yaml:"data_dir"`
	WorkDir                string        `yaml:"work_dir"`
	DownloadsDir           string        `yaml:"downloads_dir"`
	StateDir               string        `yaml:"state_dir"`
	TempDir                string        `yaml:"temp_dir"`
	GalleryDLPath          string        `yaml:"gallery_dl_path"`
	YTDLPPath              string        `yaml:"yt_dlp_path"`
	YTDLPPluginDirs        []string      `yaml:"yt_dlp_plugin_dirs"`
	GeneralCookies         string        `yaml:"general_cookies"`
	InstagramCookiesDir    string        `yaml:"instagram_cookies_dir"`
	MissAVHelperPath       string        `yaml:"missav_helper_path"`
	MissAVBrowserScript    string        `yaml:"missav_browser_script_path"`
	MissAVBrowserRunner    string        `yaml:"missav_browser_runner"`
	FFmpegPath             string        `yaml:"ffmpeg_path"`
	FFprobePath            string        `yaml:"ffprobe_path"`
	YouTubeCookies         string        `yaml:"youtube_cookies"`
	YouTubeJSRuntime       string        `yaml:"youtube_js_runtime"`
	YouTubeJSRuntimePath   string        `yaml:"youtube_js_runtime_path"`
	TikTokCookies          string        `yaml:"tiktok_cookies"`
	CommandTimeout         time.Duration `yaml:"command_timeout"`
	DeliveryCommandTimeout time.Duration `yaml:"delivery_command_timeout"`
	ShutdownGracePeriod    time.Duration `yaml:"shutdown_grace_period"`
	QueueCapacity          int           `yaml:"queue_capacity"`
	TransferPriorityFile   string        `yaml:"transfer_priority_file"`
	QueueBackend           string        `yaml:"queue_backend"`
	RouteAuthority         string        `yaml:"route_authority"`
	QueueConcurrency       int           `yaml:"queue_concurrency"`
	QueueDispatchInterval  time.Duration `yaml:"queue_dispatch_interval"`
	RedisAddr              string        `yaml:"redis_addr"`
	RedisDB                int           `yaml:"redis_db"`
	RedisUsername          string        `yaml:"redis_username"`
	RedisPasswordEnv       string        `yaml:"redis_password_env"`
	AsynqQueueName         string        `yaml:"asynq_queue_name"`
	AsynqTaskTimeout       time.Duration `yaml:"asynq_task_timeout"`
	AsynqRetention         time.Duration `yaml:"asynq_retention"`
	AsynqMaxRetry          int           `yaml:"asynq_max_retry"`
	AsynqShutdownTimeout   time.Duration `yaml:"asynq_shutdown_timeout"`
	AsynqDelayedCheck      time.Duration `yaml:"asynq_delayed_task_check_interval"`
	MaxRecentTasks         int           `yaml:"max_recent_tasks"`
	MaxTagCount            int           `yaml:"max_tag_count"`
	DefaultTagCount        int           `yaml:"default_tag_count"`
	MaxUploadSizeMB        int64         `yaml:"max_upload_size_mb"`
	ProtectContent         bool          `yaml:"protect_content"`
	MaxDownloadRetries     int           `yaml:"max_download_retries"` // 下载失败最大重试次数（0 不重试）
	RetryDelay             time.Duration `yaml:"retry_delay"`          // 重试间隔基数（默认 5s）
	FloodWaitRetries       int           `yaml:"flood_wait_retries"`   // FLOOD_WAIT 最大重试次数（默认 5）
	FloodWaitMaxDelay      time.Duration `yaml:"flood_wait_max_delay"` // 超过此等待时长则不再等待，直接报错（默认 90s）
	// 失败任务的产物保留时长，到期由 janitor 回收（默认 24h）
	FailedArtifactRetention time.Duration `yaml:"failed_artifact_retention"`
	// 任务账本终态记录保留时长，到期后可由 janitor prune（默认 30 天）。
	// 该窗口同时是 external_key 的幂等窗口，必须显著长于生产者的重试周期。
	TaskLedgerRetention time.Duration `yaml:"task_ledger_retention"`
	// 任务账本记录数上限，超出后只裁剪最老且已完全关闭的终态记录（默认 50000）
	TaskLedgerMaxRecords int `yaml:"task_ledger_max_records"`
	// 同一聊天两条文字通知之间的最小间隔（默认 5s）。通知走后台队列，
	// 不阻塞下载、上传或录制。
	NotificationMinInterval   time.Duration `yaml:"notification_min_interval"`
	NotificationAlertCooldown time.Duration `yaml:"notification_alert_cooldown"`
	// POST /forward 允许的 media_paths 根目录。
	ForwardAllowedRoots []string `yaml:"forward_allowed_roots"`
	BiliupPath          string   `yaml:"biliup_path"`
	BiliupAccountDir    string   `yaml:"biliup_account_dir"`
	BiliupDefaultTID    int      `yaml:"biliup_default_tid"`
	// Enable only after migrating the SHOWROOM room rules and native CLI credentials.
	ShowroomRecordingOwner     string `yaml:"showroom_recording_owner"`
	ShowroomBilibiliViaGotoBot bool   `yaml:"showroom_bilibili_via_gotobot"`
	ShowroomOpenListViaGotoBot bool   `yaml:"showroom_openlist_via_gotobot"`
	AcfunPythonPath            string `yaml:"acfun_python_path"`
	AcfunUploaderPath          string `yaml:"acfun_uploader_path"`
	AcfunAccountDir            string `yaml:"acfun_account_dir"`
	AcfunDefaultChannel        int    `yaml:"acfun_default_channel"`
	// Y2A adapter is opt-in. Existing CLI uploaders remain the defaults.
	Y2ABilibiliEnabled bool   `yaml:"y2a_bilibili_enabled"`
	Y2AAcfunEnabled    bool   `yaml:"y2a_acfun_enabled"`
	Y2APythonPath      string `yaml:"y2a_python_path"`
	Y2ABridgePath      string `yaml:"y2a_bridge_path"`
	Y2ACookieRoot      string `yaml:"y2a_cookie_root"`
	// Showroom 房间 key -> 中文显示名；看板文件里只有 key，面板靠这个显示人名
	ShowroomRoomNames  map[string]string `yaml:"showroom_room_names"`
	ArchiveFile        string            `yaml:"archive_file"`
	SessionFile        string            `yaml:"session_file"`
	SystemdServiceName string            `yaml:"systemd_service_name"`

	// API server (本机外部生产者投递入口)
	APIListen string `yaml:"api_listen"` // 默认 127.0.0.1:8765
	APIToken  string `yaml:"api_token"`  // X-Auth-Token，空则跳过鉴权（仅本机回环时可接受）
	// MCP read-only control plane (独立机器身份，默认关闭)。该 listener 只能在
	// loopback，且与旧 API/面板凭据完全隔离；未配置 token 时不启动。
	// Optional kernel-isolated downloader for X/IG/YT/Bili (Linux only).
	PythonMonitorControlEnabled bool              `yaml:"python_monitor_control_enabled"`
	PythonMonitorControlDir     string            `yaml:"python_monitor_control_dir"`
	PythonMonitorControlKey     string            `yaml:"python_monitor_control_hmac_key"`
	PythonMonitorControlOwner   string            `yaml:"python_monitor_control_owner"`
	PythonMonitorRequestTTL     time.Duration     `yaml:"python_monitor_control_request_ttl"`
	PythonMonitorHeartbeatTTL   time.Duration     `yaml:"python_monitor_control_heartbeat_ttl"`
	PythonMonitorResultWait     time.Duration     `yaml:"python_monitor_control_result_wait"`
	MCPScopedMediaEnabled       bool              `yaml:"mcp_scoped_media_enabled"`
	MCPScopedMediaPython        string            `yaml:"mcp_scoped_media_python"`
	MCPScopedMediaLauncher      string            `yaml:"mcp_scoped_media_launcher"`
	MCPScopedMediaBwrap         string            `yaml:"mcp_scoped_media_bwrap"`
	MCPWriteEnabled             bool              `yaml:"mcp_write_enabled"`
	MCPOwnerDirectMode          bool              `yaml:"mcp_owner_direct_mode"`
	MCPVPSExecSafeEnabled       bool              `yaml:"mcp_vps_exec_safe_enabled"`
	MCPVPSServices              []string          `yaml:"mcp_vps_services"`
	ConfigPath                  string            `yaml:"-"`
	MCPWriteToken               string            `yaml:"mcp_write_token"`
	MCPApprovalToken            string            `yaml:"mcp_approval_token"`
	MCPWriteIdentity            string            `yaml:"mcp_write_identity"`
	MCPWriteScopes              []string          `yaml:"mcp_write_scopes"`
	MCPActionGrants             []mcpaction.Grant `yaml:"mcp_action_grants"`
	MCPEnabled                  bool              `yaml:"mcp_enabled"`
	MCPListen                   string            `yaml:"mcp_listen"`   // 默认 127.0.0.1:8767；仅允许 loopback
	MCPToken                    string            `yaml:"mcp_token"`    // X-MCP-Token 专用凭据，必填且与旧凭据不同
	MCPReadKey                  string            `yaml:"mcp_read_key"` // private signing key; never sent to MCP clients
	MCPScopes                   []string          `yaml:"mcp_scopes"`   // 服务端 scope allowlist，空则拒绝全部
	MCPOwner                    string            `yaml:"mcp_owner"`    // 固定单 owner，客户端不可声明
	MCPNode                     string            `yaml:"mcp_node"`     // 固定单节点，客户端不可声明
	OpsEventToken               string            `yaml:"ops_event_token"`
	OpsUsername                 string            `yaml:"ops_username"`
	OpsUIListen                 string            `yaml:"ops_ui_listen"` // 独立面板监听地址，默认 127.0.0.1:8766
	OpsPasswordSHA256           string            `yaml:"ops_password_sha256"`
	// OpsPasswordHash 是面板密码的慢 hash（Argon2id 或 bcrypt），优先级高于旧的
	// OpsPasswordSHA256。旧字段只为兼容既有部署保留，新配置只应使用本字段。
	OpsPasswordHash string `yaml:"ops_password_hash"`
	// OpsAllowUnauthenticatedNonLoopback 显式豁免“非 loopback 面板必须鉴权”的启动
	// 校验。默认 false。只有面板前面确实存在可信外部认证边界（例如 Nginx 已完成
	// 认证）时才允许开启；否则等于把控制面直接暴露给能访问该端口的所有人。
	OpsAllowUnauthenticatedNonLoopback bool `yaml:"ops_allow_unauthenticated_nonloopback"`
	// OpsTrustedProxyIPs 列出允许其 X-Real-IP 被信任的反向代理地址（IP 或
	// CIDR）。为空时只信任来自 loopback 的 X-Real-IP。
	OpsTrustedProxyIPs       []string      `yaml:"ops_trusted_proxy_ips"`
	OpsEventsFile            string        `yaml:"ops_events_file"`
	OpsMaxEvents             int           `yaml:"ops_max_events"`
	OpsTargetsFile           string        `yaml:"ops_targets_file"`
	OpsRoutesFile            string        `yaml:"ops_routes_file"`
	OpsAuditFile             string        `yaml:"ops_audit_file"`
	OpsAccountsFile          string        `yaml:"ops_accounts_file"`
	OpsCredentialsDir        string        `yaml:"ops_credentials_dir"`
	SourceRegistryFile       string        `yaml:"source_registry_file"`
	SourceApplyPlansFile     string        `yaml:"source_apply_plans_file"`
	SOPSPath                 string        `yaml:"sops_path"`
	CredentialResolveTimeout time.Duration `yaml:"credential_resolve_timeout"`
	CredentialMaxBytes       int64         `yaml:"credential_max_bytes"`
	SourceResolveTimeout     time.Duration `yaml:"source_resolve_timeout"`
	P3Enabled                bool          `yaml:"p3_enabled"`
	IntegrationToken         string        `yaml:"integration_token"`
	P3ConfigFile             string        `yaml:"p3_config_file"`
	ShowroomDashboardFile    string        `yaml:"showroom_dashboard_file"`
	ShowroomDeliveryFile     string        `yaml:"showroom_delivery_file"`
	ShowroomConfigFile       string        `yaml:"showroom_config_file"`
	ShowroomBiliupConfigFile string        `yaml:"showroom_biliup_config_file"`
	ShowroomAcfunRulesFile   string        `yaml:"showroom_acfun_rules_file"`
	// Path to idol-monitor/config.yaml; when set the panel can read/update the
	// X sources block (accounts, fetch limit, cooldown) atomically.
	IdolMonitorConfigFile string `yaml:"idol_monitor_config_file"`
	// Streamlink recorder JSON and status files. Credentials stay in the recorder profile directory.
	StreamlinkRecordingOwner string `yaml:"streamlink_recording_owner"`
	StreamlinkConfigFile     string `yaml:"streamlink_config_file"`
	StreamlinkStatusFile     string `yaml:"streamlink_status_file"`
	StreamlinkPath           string `yaml:"streamlink_path"`

	// Native collector control-plane files. Source credentials are referenced
	// by opaque refs; raw tokens and cookies are not valid configuration data.
	CollectorStateFile                   string                  `yaml:"collector_state_file"`
	CollectorArchiveFile                 string                  `yaml:"collector_archive_file"`
	CollectorReplayFile                  string                  `yaml:"collector_replay_file"`
	CollectorReplayCacheFile             string                  `yaml:"collector_replay_cache_file"`
	CollectorMediaDir                    string                  `yaml:"collector_media_dir"`
	CollectorPollInterval                time.Duration           `yaml:"collector_poll_interval"`
	CollectorRequestMinInterval          time.Duration           `yaml:"collector_request_min_interval"`
	CollectorJitter                      time.Duration           `yaml:"collector_jitter"`
	CollectorMaxMediaBytes               int64                   `yaml:"collector_max_media_bytes"`
	CollectorTranslationProvider         string                  `yaml:"collector_translation_provider"`
	CollectorTranslationAPIKeyRef        string                  `yaml:"collector_translation_api_key_ref"`
	CollectorTranslationAPIKeyHeader     string                  `yaml:"collector_translation_api_key_header"`
	CollectorTranslationEndpoint         string                  `yaml:"collector_translation_endpoint"`
	CollectorTranslationModel            string                  `yaml:"collector_translation_model"`
	CollectorTranslationTargetLanguage   string                  `yaml:"collector_translation_target_language"`
	CollectorTranslationPrompt           string                  `yaml:"collector_translation_prompt"`
	CollectorTranslationMaxResponseBytes int64                   `yaml:"collector_translation_max_response_bytes"`
	CollectorSources                     []CollectorSourceConfig `yaml:"collector_sources"`

	// Shared with idol-monitor so Instagram discovery and TG media download use
	// one serialized login session and one persistent manual-stop state.
	InstagramSessionStateFile string        `yaml:"instagram_session_state_file"`
	InstagramSessionID        string        `yaml:"instagram_session_id"`
	InstagramPoolManifest     string        `yaml:"instagram_pool_manifest"`
	InstagramPoolScript       string        `yaml:"instagram_pool_script"`
	InstagramPoolPython       string        `yaml:"instagram_pool_python"`
	InstagramRequestSleepMin  time.Duration `yaml:"instagram_request_sleep_min"`
	InstagramRequestSleepMax  time.Duration `yaml:"instagram_request_sleep_max"`
}

// CollectorSourceConfig is the non-secret source declaration consumed by the
// native Go collector runtime. CredentialRef/AccessTokenRef/RefreshTokenRef
// are resolved only at startup through internal/security/credentials.
type CollectorSourceConfig struct {
	Platform                 string   `yaml:"platform"`
	AccountID                string   `yaml:"account_id"`
	RoomID                   string   `yaml:"room_id"`
	RoomIDs                  []string `yaml:"room_ids"`
	TargetURL                string   `yaml:"target_url"`
	StatusURL                string   `yaml:"status_url"`
	StatusPath               string   `yaml:"status_path"`
	BaseURL                  string   `yaml:"base_url"`
	ListPath                 string   `yaml:"list_path"`
	RSSURLTemplate           string   `yaml:"rss_url_template"`
	CredentialRef            string   `yaml:"credential_ref"`
	CookieRef                string   `yaml:"cookie_ref"`
	CookieFallback           bool     `yaml:"cookie_fallback"`
	UsernameRef              string   `yaml:"username_ref"`
	PasswordRef              string   `yaml:"password_ref"`
	APIBaseURL               string   `yaml:"api_base_url"`
	UserAgent                string   `yaml:"user_agent"`
	ProtocolVersion          string   `yaml:"protocol_version"`
	SessionStateFile         string   `yaml:"session_state_file"`
	LegacyTikTokStateFile    string   `yaml:"legacy_tiktok_state_file"`
	StartDate                string   `yaml:"start_date"`
	MonitorLive              bool     `yaml:"monitor_live"`
	Proxy                    string   `yaml:"proxy"`
	InheritMELinkCredentials bool     `yaml:"inherit_melink_credentials"`
	Enabled                  bool     `yaml:"enabled"`
	// ManualReplay keeps an otherwise paused source available for an explicit,
	// operator-confirmed historical replay without starting periodic polling.
	ManualReplay              bool          `yaml:"manual_replay"`
	IncludeStory              bool          `yaml:"include_story"`
	InstagramStreams          []string      `yaml:"instagram_streams"`
	InstagramPublicThirdParty bool          `yaml:"instagram_public_third_party"`
	FetchLimit                int           `yaml:"fetch_limit"`
	PollInterval              time.Duration `yaml:"poll_interval"`
	Jitter                    time.Duration `yaml:"jitter"`
}

// LoadOptions supplies the resolved unified data directory. The zero value
// preserves the pre-unification behavior for existing callers and tests.
type LoadOptions struct {
	DataDir    string
	Legacy     bool
	LegacyRoot string
}

func Load(path string) (Config, error) {
	return LoadWithOptions(path, LoadOptions{})
}

func LoadWithOptions(path string, opts LoadOptions) (Config, error) {
	data, err := media.ReadBoundedFile(path, media.MaxMetadataFileBytes)
	if err != nil {
		return Config{}, err
	}
	cfg, err := loadFromBytes(data, path, opts)
	if err != nil {
		return cfg, err
	}
	cfg.ConfigPath = filepath.Clean(path)
	return cfg, nil
}

// LoadFromBytes parses YAML config bytes and applies runtime defaults without
// reading from disk, so vps_config can validate candidate edits in memory.
func LoadFromBytes(data []byte, opts LoadOptions) (Config, error) {
	return loadFromBytes(data, "", opts)
}

func loadFromBytes(data []byte, path string, opts LoadOptions) (Config, error) {
	var cfg Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return cfg, err
	}
	applyDataDirectoryDefaults(&cfg, opts)
	if cfg.QueueCapacity <= 0 {
		cfg.QueueCapacity = 32
	}
	if strings.TrimSpace(cfg.QueueBackend) == "" {
		cfg.QueueBackend = "sqlite"
	}
	if strings.TrimSpace(cfg.RouteAuthority) == "" {
		cfg.RouteAuthority = "legacy_first"
	}
	if cfg.QueueConcurrency <= 0 {
		cfg.QueueConcurrency = 1
	}
	if cfg.QueueDispatchInterval <= 0 {
		cfg.QueueDispatchInterval = 5 * time.Second
	}
	if strings.TrimSpace(cfg.RedisAddr) == "" {
		cfg.RedisAddr = "127.0.0.1:6379"
	}
	if strings.TrimSpace(cfg.AsynqQueueName) == "" {
		cfg.AsynqQueueName = "media"
	}
	if cfg.AsynqTaskTimeout <= 0 {
		cfg.AsynqTaskTimeout = 12 * time.Hour
	}
	if cfg.AsynqRetention <= 0 {
		cfg.AsynqRetention = 24 * time.Hour
	}
	if cfg.AsynqMaxRetry == 0 {
		cfg.AsynqMaxRetry = 5
	} else if cfg.AsynqMaxRetry < 0 {
		cfg.AsynqMaxRetry = 0
	}
	if cfg.AsynqShutdownTimeout <= 0 {
		cfg.AsynqShutdownTimeout = 30 * time.Second
	}
	if cfg.AsynqDelayedCheck <= 0 {
		cfg.AsynqDelayedCheck = 5 * time.Second
	}
	if cfg.MaxRecentTasks <= 0 {
		cfg.MaxRecentTasks = 100
	}
	// 0 表示使用保守默认值；显式负数表示关闭该 bound。
	if cfg.TaskLedgerRetention == 0 {
		cfg.TaskLedgerRetention = DefaultTaskLedgerRetention
	} else if cfg.TaskLedgerRetention < 0 {
		cfg.TaskLedgerRetention = 0
	}
	if cfg.TaskLedgerMaxRecords == 0 {
		cfg.TaskLedgerMaxRecords = DefaultTaskLedgerMaxRecords
	} else if cfg.TaskLedgerMaxRecords < 0 {
		cfg.TaskLedgerMaxRecords = 0
	}
	if cfg.MaxTagCount <= 0 {
		cfg.MaxTagCount = 50
	}
	if cfg.DefaultTagCount <= 0 {
		cfg.DefaultTagCount = 20
	}
	if cfg.MaxUploadSizeMB <= 0 {
		cfg.MaxUploadSizeMB = 2048
	}
	if cfg.MaxDownloadRetries < 0 {
		cfg.MaxDownloadRetries = 0
	}
	if cfg.RetryDelay <= 0 {
		cfg.RetryDelay = 5 * time.Second
	}
	if cfg.NotificationMinInterval <= 0 {
		cfg.NotificationMinInterval = 5 * time.Second
	}
	if cfg.FloodWaitRetries <= 0 {
		cfg.FloodWaitRetries = 5
	}
	if cfg.FloodWaitMaxDelay <= 0 {
		cfg.FloodWaitMaxDelay = 90 * time.Second
	}
	if cfg.CommandTimeout <= 0 {
		cfg.CommandTimeout = 30 * time.Minute
	}
	if cfg.DeliveryCommandTimeout <= 0 {
		cfg.DeliveryCommandTimeout = 2 * time.Hour
	}
	if cfg.ShutdownGracePeriod <= 0 {
		cfg.ShutdownGracePeriod = 30 * time.Second
	}
	if cfg.StateDir != "" {
		if cfg.SessionFile == "" {
			cfg.SessionFile = filepath.Join(cfg.StateDir, "session.json")
		}
		if cfg.OpsEventsFile == "" {
			cfg.OpsEventsFile = filepath.Join(cfg.StateDir, "ops-events.jsonl")
		}
		if cfg.OpsTargetsFile == "" {
			cfg.OpsTargetsFile = filepath.Join(cfg.StateDir, "ops-targets.json")
		}
		if cfg.OpsRoutesFile == "" {
			cfg.OpsRoutesFile = filepath.Join(cfg.StateDir, "ops-routes.json")
		}
		if cfg.OpsAuditFile == "" {
			cfg.OpsAuditFile = filepath.Join(cfg.StateDir, "ops-audit.json")
		}
		if cfg.OpsAccountsFile == "" {
			cfg.OpsAccountsFile = filepath.Join(cfg.StateDir, "ops-accounts.json")
		}
		if cfg.OpsCredentialsDir == "" {
			cfg.OpsCredentialsDir = filepath.Join(cfg.StateDir, "ops-credentials")
		}
		if strings.TrimSpace(cfg.BiliupAccountDir) == "" {
			if legacyCookieRoot := strings.TrimSpace(cfg.Y2ACookieRoot); legacyCookieRoot != "" {
				cfg.BiliupAccountDir = filepath.Join(legacyCookieRoot, "bilibili")
			} else {
				cfg.BiliupAccountDir = filepath.Join(cfg.StateDir, "biliup-accounts")
			}
		}
		if cfg.SourceRegistryFile == "" {
			cfg.SourceRegistryFile = filepath.Join(cfg.StateDir, "source-registry.json")
		}
		if cfg.SourceApplyPlansFile == "" {
			cfg.SourceApplyPlansFile = filepath.Join(cfg.StateDir, "source-apply-plans.json")
		}
		if cfg.P3ConfigFile == "" {
			cfg.P3ConfigFile = filepath.Join(cfg.StateDir, "p3-config.json")
		}
		if cfg.CollectorStateFile == "" {
			cfg.CollectorStateFile = filepath.Join(cfg.StateDir, "collector-state.json")
		}
		if cfg.CollectorArchiveFile == "" {
			cfg.CollectorArchiveFile = filepath.Join(cfg.StateDir, "collector-archive.json")
		}
		if cfg.CollectorReplayFile == "" {
			cfg.CollectorReplayFile = filepath.Join(cfg.StateDir, "collector-replay.json")
		}
		if cfg.CollectorReplayCacheFile == "" {
			cfg.CollectorReplayCacheFile = filepath.Join(cfg.StateDir, "collector-replay-cache.json")
		}
	}
	if cfg.CollectorReplayFile == "" && strings.TrimSpace(cfg.StateDir) != "" {
		cfg.CollectorReplayFile = filepath.Join(cfg.StateDir, "collector-replay.json")
	}
	if cfg.CollectorReplayCacheFile == "" && strings.TrimSpace(cfg.StateDir) != "" {
		cfg.CollectorReplayCacheFile = filepath.Join(cfg.StateDir, "collector-replay-cache.json")
	}
	if cfg.CollectorMediaDir == "" {
		base := cfg.DownloadsDir
		if strings.TrimSpace(base) == "" {
			base = cfg.WorkDir
		}
		if strings.TrimSpace(base) != "" {
			cfg.CollectorMediaDir = filepath.Join(base, "collector-media")
		}
	}
	if cfg.CollectorPollInterval <= 0 {
		cfg.CollectorPollInterval = 5 * time.Minute
	}
	if cfg.CollectorRequestMinInterval <= 0 {
		cfg.CollectorRequestMinInterval = 2 * time.Second
	}
	if cfg.CollectorJitter <= 0 {
		cfg.CollectorJitter = 30 * time.Second
	}
	if cfg.CollectorMaxMediaBytes <= 0 {
		cfg.CollectorMaxMediaBytes = 4 * 1024 * 1024 * 1024
	}
	if cfg.InstagramRequestSleepMin <= 0 {
		cfg.InstagramRequestSleepMin = 30 * time.Second
	}
	if cfg.InstagramRequestSleepMax <= 0 {
		cfg.InstagramRequestSleepMax = 60 * time.Second
	}
	if cfg.InstagramRequestSleepMax < cfg.InstagramRequestSleepMin {
		return cfg, fmt.Errorf("instagram_request_sleep_max must be >= instagram_request_sleep_min")
	}
	if cfg.InstagramPoolManifest != "" {
		if !filepath.IsAbs(cfg.InstagramPoolManifest) || (cfg.InstagramPoolScript != "" && !filepath.IsAbs(cfg.InstagramPoolScript)) {
			return cfg, fmt.Errorf("instagram_pool_manifest and any configured instagram_pool_script must be absolute")
		}
		if cfg.InstagramSessionStateFile != "" || cfg.InstagramSessionID != "" {
			return cfg, fmt.Errorf("Instagram pool and legacy gate cannot be configured together")
		}
	}
	if cfg.CollectorTranslationMaxResponseBytes <= 0 {
		cfg.CollectorTranslationMaxResponseBytes = 512 * 1024
	}
	if cfg.OpsMaxEvents <= 0 {
		cfg.OpsMaxEvents = 2000
	}
	if strings.TrimSpace(cfg.SOPSPath) == "" {
		cfg.SOPSPath = "sops"
	}
	if cfg.CredentialResolveTimeout <= 0 {
		cfg.CredentialResolveTimeout = 30 * time.Second
	}
	if cfg.CredentialMaxBytes <= 0 {
		cfg.CredentialMaxBytes = 1024 * 1024
	}
	if cfg.SourceResolveTimeout <= 0 {
		cfg.SourceResolveTimeout = 30 * time.Second
	}
	if strings.TrimSpace(cfg.ShowroomConfigFile) != "" {
		base := filepath.Dir(cfg.ShowroomConfigFile)
		if strings.TrimSpace(cfg.ShowroomBiliupConfigFile) == "" {
			cfg.ShowroomBiliupConfigFile = filepath.Join(base, "biliup_config.yaml")
		}
		if strings.TrimSpace(cfg.ShowroomAcfunRulesFile) == "" {
			cfg.ShowroomAcfunRulesFile = filepath.Join(base, "acfun", "rules.json")
		}
	}
	if strings.TrimSpace(cfg.ShowroomDeliveryFile) == "" {
		// The uploader writes next to its config, while dashboard.json may live under state/.
		const name = ".showroom-delivery-pipeline-v1.json"
		if strings.TrimSpace(cfg.ShowroomDashboardFile) != "" {
			cfg.ShowroomDeliveryFile = filepath.Join(filepath.Dir(cfg.ShowroomDashboardFile), name)
		}
		if strings.TrimSpace(cfg.ShowroomConfigFile) != "" && !configFileExists(cfg.ShowroomDeliveryFile) {
			candidate := filepath.Join(filepath.Dir(cfg.ShowroomConfigFile), name)
			if configFileExists(candidate) {
				cfg.ShowroomDeliveryFile = candidate
			}
		}
	}
	if cfg.GeneralCookies == "" {
		for _, candidate := range []string{
			filepath.Join(filepath.Dir(path), "all-cookies.txt"),
			filepath.Join(cfg.StateDir, "all-cookies.txt"),
			filepath.Join(filepath.Dir(path), "cookies.txt"),
			filepath.Join(cfg.StateDir, "cookies.txt"),
		} {
			if candidate == "" {
				continue
			}
			if exists(candidate) {
				cfg.GeneralCookies = candidate
				break
			}
		}
	}
	if cfg.YouTubeCookies == "" {
		for _, candidate := range []string{
			filepath.Join(filepath.Dir(path), "youtube-cookies.txt"),
			filepath.Join(cfg.StateDir, "youtube-cookies.txt"),
			filepath.Join(filepath.Dir(path), "cookies.txt"),
		} {
			if candidate == "" {
				continue
			}
			if exists(candidate) {
				cfg.YouTubeCookies = candidate
				break
			}
		}
	}
	if cfg.TikTokCookies == "" {
		for _, candidate := range []string{
			filepath.Join(cfg.StateDir, "tiktok-cookies.txt"),
			filepath.Join(filepath.Dir(path), "tiktok-cookies.txt"),
		} {
			if candidate == "" {
				continue
			}
			if exists(candidate) {
				cfg.TikTokCookies = candidate
				break
			}
		}
	}
	if strings.TrimSpace(cfg.GalleryDLPath) == "" {
		cfg.GalleryDLPath = lookPathOrDefault("gallery-dl")
	}
	if strings.TrimSpace(cfg.YTDLPPath) == "" {
		cfg.YTDLPPath = lookPathOrDefault("yt-dlp")
	}
	if strings.TrimSpace(cfg.FFmpegPath) == "" {
		cfg.FFmpegPath = lookPathOrDefault("ffmpeg")
	}
	if strings.TrimSpace(cfg.FFprobePath) == "" {
		cfg.FFprobePath = resolveFFprobePath(cfg.FFmpegPath)
	}
	if strings.TrimSpace(cfg.StreamlinkPath) == "" {
		cfg.StreamlinkPath = lookPathOrDefault("streamlink")
	}
	if strings.TrimSpace(cfg.BiliupPath) == "" {
		cfg.BiliupPath = lookPathOrDefault("biliup")
	}
	if cfg.BiliupDefaultTID <= 0 {
		cfg.BiliupDefaultTID = 171
	}
	if strings.TrimSpace(cfg.AcfunPythonPath) == "" {
		cfg.AcfunPythonPath = lookPathOrDefault("python3")
	}
	if cfg.AcfunDefaultChannel <= 0 {
		cfg.AcfunDefaultChannel = 110
	}
	if strings.TrimSpace(cfg.StreamlinkConfigFile) != "" && strings.TrimSpace(cfg.StreamlinkStatusFile) == "" {
		cfg.StreamlinkStatusFile = filepath.Join(filepath.Dir(cfg.StreamlinkConfigFile), "state.json")
	}
	if strings.TrimSpace(cfg.YouTubeJSRuntime) == "" {
		switch {
		case executableExists("/usr/bin/node"):
			cfg.YouTubeJSRuntime = "node"
			cfg.YouTubeJSRuntimePath = "/usr/bin/node"
		case executableExists("/usr/local/bin/node"):
			cfg.YouTubeJSRuntime = "node"
			cfg.YouTubeJSRuntimePath = "/usr/local/bin/node"
		case executableExists("node"):
			cfg.YouTubeJSRuntime = "node"
			cfg.YouTubeJSRuntimePath = lookPathOrDefault("node")
		case executableExists("deno"):
			cfg.YouTubeJSRuntime = "deno"
			cfg.YouTubeJSRuntimePath = lookPathOrDefault("deno")
		}
	}
	if strings.TrimSpace(cfg.MissAVHelperPath) == "" {
		cfg.MissAVHelperPath = "missav-helper"
	}
	if strings.TrimSpace(cfg.MissAVBrowserRunner) == "" {
		cfg.MissAVBrowserRunner = "node"
	}
	if strings.TrimSpace(cfg.APIListen) == "" {
		cfg.APIListen = "127.0.0.1:8765"
	}
	if strings.TrimSpace(cfg.OpsUIListen) == "" {
		cfg.OpsUIListen = "127.0.0.1:8766"
	}
	if v := os.Getenv("GOTORELAY_MCP_API_TOKEN"); v != "" {
		cfg.MCPToken = v
	}
	if v := os.Getenv("GOTORELAY_MCP_READ_KEY"); v != "" {
		cfg.MCPReadKey = v
	}
	if v := os.Getenv("GOTORELAY_MCP_WRITE_TOKEN"); v != "" {
		cfg.MCPWriteToken = v
	}
	if v := os.Getenv("GOTORELAY_MCP_APPROVAL_TOKEN"); v != "" {
		cfg.MCPApprovalToken = v
	}
	if v := strings.TrimSpace(os.Getenv("GOTORELAY_MCP_OWNER_DIRECT_MODE")); v != "" {
		cfg.MCPOwnerDirectMode = strings.EqualFold(v, "true") || v == "1"
	}
	if v := strings.TrimSpace(os.Getenv("GOTORELAY_MCP_VPS_EXEC_SAFE_ENABLED")); v != "" {
		cfg.MCPVPSExecSafeEnabled = strings.EqualFold(v, "true") || v == "1"
	}
	if v := os.Getenv("GOTORELAY_PYTHON_MONITOR_KEY"); v != "" {
		cfg.PythonMonitorControlKey = v
	}
	if cfg.PythonMonitorControlOwner == "" {
		cfg.PythonMonitorControlOwner = "idol-monitor"
	}
	if cfg.MCPWriteIdentity == "" {
		cfg.MCPWriteIdentity = "local-action-agent"
	}
	if cfg.MCPOwner == "" {
		cfg.MCPOwner = "local-owner"
	}
	if cfg.MCPNode == "" {
		cfg.MCPNode = "local-node"
	}
	if strings.TrimSpace(cfg.MCPListen) == "" {
		cfg.MCPListen = "127.0.0.1:8767"
	}
	return cfg, nil
}

func (c Config) ArchiveEnabled() bool {
	return strings.TrimSpace(c.ArchiveFile) != ""
}

// sameAPIAndUIPort reports whether the API and panel listeners would fight for
// the same address; both are independent servers in main().
func (c Config) sameAPIAndUIPort() bool {
	return strings.TrimSpace(c.APIListen) != "" && strings.TrimSpace(c.APIListen) == strings.TrimSpace(c.OpsUIListen)
}

// OpsLoginConfigured reports whether the panel has any usable login credential.
// Either the new slow hash or the legacy SHA-256 counts as configured; the
// password itself is never stored.
func (c Config) OpsLoginConfigured() bool {
	return c.OpsPasswordCredential() != ""
}

// OpsPasswordCredential returns the effective panel credential. The new
// ops_password_hash wins when set; ops_password_sha256 is only a compatibility
// fallback for deployments that have not migrated yet.
func (c Config) OpsPasswordCredential() string {
	if hash := strings.TrimSpace(c.OpsPasswordHash); hash != "" {
		return hash
	}
	return strings.TrimSpace(c.OpsPasswordSHA256)
}

// OpsUIListenIsRemoteCapable reports whether the panel listener accepts
// connections that did not originate from the local host.
func (c Config) OpsUIListenIsRemoteCapable() bool {
	return ListenAddrIsRemoteCapable(c.OpsUIListen)
}

// ListenAddrIsRemoteCapable classifies a listen address as loopback-only or
// remote-capable.
//
// Loopback: 127.0.0.0/8, ::1, "localhost", and an empty address (this project
// defaults to loopback). Remote-capable: an empty host (":8766") and the
// unspecified addresses ("0.0.0.0", "::") bind every interface, and any
// concrete non-loopback IP is reachable from outside the host. A hostname that
// cannot be parsed as an IP is treated as remote-capable, which is the safe
// direction for a security decision.
func ListenAddrIsRemoteCapable(addr string) bool {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return false
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		// Not in host:port form; treat the whole value as the host.
		host = addr
	}
	host = strings.TrimSpace(host)
	if host == "" {
		// ":8766" binds every interface.
		return true
	}
	// Strip an IPv6 zone such as "fe80::1%eth0" before parsing.
	if idx := strings.Index(host, "%"); idx >= 0 {
		host = host[:idx]
	}
	if strings.EqualFold(host, "localhost") {
		return false
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return true
	}
	if ip.IsUnspecified() {
		return true
	}
	return !ip.IsLoopback()
}

func (c Config) InstagramPoolPythonExecutable() string {
	if value := strings.TrimSpace(c.InstagramPoolPython); value != "" {
		return value
	}
	return "python3"
}

func (c Config) ValidateStartup() error {
	var missing []string
	if strings.TrimSpace(c.Token) == "" {
		missing = append(missing, "token")
	}
	if c.APIID <= 0 {
		missing = append(missing, "api_id")
	}
	if strings.TrimSpace(c.APIHash) == "" {
		missing = append(missing, "api_hash")
	}
	if len(missing) > 0 {
		return fmt.Errorf("missing required config: %s", strings.Join(missing, ", "))
	}

	var problems []string
	if c.Y2ABilibiliEnabled {
		problems = append(problems, "Y2A Bilibili cannot provide native archive verification; migrate to biliup CLI before starting")
	}
	if c.ShowroomBilibiliViaGotoBot && strings.TrimSpace(c.APIToken) == "" {
		problems = append(problems, "showroom_bilibili_via_gotobot requires api_token")
	}
	if c.ShowroomOpenListViaGotoBot && strings.TrimSpace(c.APIToken) == "" {
		problems = append(problems, "showroom_openlist_via_gotobot requires api_token")
	}
	checkExecutable := func(label, value string) {
		value = strings.TrimSpace(value)
		if value == "" {
			problems = append(problems, label+" is empty")
			return
		}
		if !executableExists(value) {
			problems = append(problems, label+" not found: "+value)
		}
	}
	checkFile := func(label, value string) {
		value = strings.TrimSpace(value)
		if value == "" {
			return
		}
		if !exists(value) {
			problems = append(problems, label+" not found: "+value)
		}
	}

	checkExecutable("gallery_dl_path", c.GalleryDLPath)
	if c.InstagramPoolManifest != "" {
		checkFile("instagram_pool_manifest", c.InstagramPoolManifest)
		// Optional one-shot credential administration. Discovery and
		// downloads run through the native SQLite session owner.
		if c.InstagramPoolScript != "" {
			checkFile("instagram_pool_script", c.InstagramPoolScript)
			checkExecutable("instagram_pool_python", c.InstagramPoolPythonExecutable())
		}
	}
	checkExecutable("yt_dlp_path", c.YTDLPPath)
	if strings.TrimSpace(c.FFmpegPath) != "" {
		checkExecutable("ffmpeg_path", c.FFmpegPath)
	}
	if strings.TrimSpace(c.FFprobePath) != "" {
		checkExecutable("ffprobe_path", c.FFprobePath)
	}
	if strings.TrimSpace(c.YouTubeJSRuntimePath) != "" {
		checkExecutable("youtube_js_runtime_path", c.YouTubeJSRuntimePath)
	}
	if strings.TrimSpace(c.MissAVHelperPath) != "" {
		checkExecutable("missav_helper_path", c.MissAVHelperPath)
	}
	if strings.TrimSpace(c.MissAVBrowserScript) != "" {
		checkFile("missav_browser_script_path", c.MissAVBrowserScript)
		checkExecutable("missav_browser_runner", c.MissAVBrowserRunner)
	}
	for _, dir := range c.YTDLPPluginDirs {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			continue
		}
		if !exists(dir) {
			problems = append(problems, "yt_dlp_plugin_dirs not found: "+dir)
		}
	}
	// Legacy cookie files are runtime inputs, not startup prerequisites. The
	// cookie manager may use named files under state_dir, or the user may have
	// explicitly left a usage unbound. Missing legacy files must not take down
	// the API and WebUI; the relevant operation will report no usable Cookie.

	// The API and panel run as two independent loopback servers; sharing one
	// address would silently kill the second listener on startup.
	if c.sameAPIAndUIPort() {
		problems = append(problems, "api_listen and ops_ui_listen resolve to the same address: "+c.APIListen)
	}
	// MCP read-only plane: disabled by default. When enabled it must be
	// loopback-only, carry a dedicated token distinct from every legacy
	// credential, and have a non-empty server-side scope allowlist.
	if c.PythonMonitorControlEnabled {
		if !c.MCPEnabled || !c.MCPWriteEnabled || !filepath.IsAbs(c.PythonMonitorControlDir) ||
			!mcpaction.SafeID(c.PythonMonitorControlOwner) || len(c.PythonMonitorControlKey) < 32 ||
			strings.TrimSpace(c.PythonMonitorControlKey) != c.PythonMonitorControlKey {
			problems = append(problems, "Python monitor control requires MCP write mode, absolute directory, owner and independent private key")
		}
		for _, other := range []string{c.MCPToken, c.MCPReadKey, c.MCPWriteToken, c.MCPApprovalToken, c.APIToken, c.IntegrationToken, c.OpsEventToken, c.Token} {
			if other != "" && subtle.ConstantTimeCompare([]byte(other), []byte(c.PythonMonitorControlKey)) == 1 {
				problems = append(problems, "Python monitor control key must differ from other credentials")
				break
			}
		}
	}
	if c.MCPScopedMediaEnabled {
		if !c.MCPWriteEnabled || runtime.GOOS != "linux" {
			problems = append(problems, "mcp_scoped_media_enabled requires Linux and MCP write mode")
		}
		for _, path := range []string{c.MCPScopedMediaPython, c.MCPScopedMediaLauncher, c.MCPScopedMediaBwrap} {
			if !filepath.IsAbs(path) {
				problems = append(problems, "scoped media runtime paths must be absolute")
			}
		}
	}
	if c.MCPOwnerDirectMode && !c.MCPWriteEnabled {
		problems = append(problems, "mcp_owner_direct_mode requires mcp_write_enabled")
	}
	if c.MCPWriteEnabled {
		if !c.MCPEnabled {
			problems = append(problems, "mcp_write_enabled requires mcp_enabled")
		}
		if !mcpaction.SafeID(c.MCPWriteIdentity) || !mcpaction.SafeID(c.MCPOwner) || !mcpaction.SafeID(c.MCPNode) {
			problems = append(problems, "MCP action identity, owner and node are required")
		}
		if strings.TrimSpace(c.StateDir) == "" {
			problems = append(problems, "MCP action store requires a configured state_dir")
		}
		secrets := []string{c.MCPToken, c.MCPReadKey, c.MCPWriteToken}
		if !c.MCPOwnerDirectMode || c.MCPApprovalToken != "" {
			secrets = append(secrets, c.MCPApprovalToken)
		}
		for i := 2; i < len(secrets); i++ {
			if len(secrets[i]) < 32 || strings.TrimSpace(secrets[i]) != secrets[i] {
				problems = append(problems, "MCP write and approval tokens must each contain at least 32 characters")
			}
			for j := 0; j < i; j++ {
				if subtle.ConstantTimeCompare([]byte(secrets[i]), []byte(secrets[j])) == 1 {
					problems = append(problems, "MCP action credentials must be distinct")
				}
			}
			for _, old := range []string{c.APIToken, c.IntegrationToken, c.OpsEventToken, c.Token, c.OpsPasswordHash, c.OpsPasswordSHA256} {
				if old != "" && subtle.ConstantTimeCompare([]byte(secrets[i]), []byte(old)) == 1 {
					problems = append(problems, "MCP action credentials must differ from legacy credentials")
				}
			}
		}
		if mcpaction.ValidatePolicyWithMode(c.MCPWriteScopes, c.MCPActionGrants, c.MCPOwnerDirectMode) != nil {
			problems = append(problems, "invalid MCP action scope/object grants or direct policy")
		}
	}
	if c.MCPEnabled {
		if len(c.MCPToken) < 32 || strings.TrimSpace(c.MCPToken) != c.MCPToken {
			problems = append(problems, "mcp_token must contain at least 32 characters without surrounding whitespace")
		}
		if len(c.MCPReadKey) < 32 || strings.TrimSpace(c.MCPReadKey) != c.MCPReadKey || subtle.ConstantTimeCompare([]byte(c.MCPReadKey), []byte(c.MCPToken)) == 1 {
			problems = append(problems, "mcp_read_key must be a separate private key of at least 32 characters")
		}
		for _, old := range []string{c.APIToken, c.IntegrationToken, c.OpsEventToken, c.Token} {
			if old != "" && subtle.ConstantTimeCompare([]byte(c.MCPReadKey), []byte(old)) == 1 {
				problems = append(problems, "mcp_read_key must differ from legacy credentials")
				break
			}
		}
		if strings.TrimSpace(c.MCPToken) == "" {
			problems = append(problems, "mcp_token is required when mcp_enabled=true")
		} else {
			for label, other := range map[string]string{
				"api_token":         c.APIToken,
				"integration_token": c.IntegrationToken,
				"ops_event_token":   c.OpsEventToken,
				"token":             c.Token,
			} {
				if strings.TrimSpace(other) != "" && subtle.ConstantTimeCompare([]byte(strings.TrimSpace(c.MCPToken)), []byte(strings.TrimSpace(other))) == 1 {
					problems = append(problems, "mcp_token must differ from "+label)
				}
			}
		}
		if len(c.MCPScopes) == 0 {
			problems = append(problems, "mcp_scopes must contain at least one scope when mcp_enabled=true")
		}
		for _, sc := range c.MCPScopes {
			switch strings.TrimSpace(sc) {
			case "read:status", "read:tasks", "read:monitor", "read:recording", "read:monitor:sensitive", "read:config", "read:audit", "read:diagnostics", "read:release":
			default:
				problems = append(problems, "unknown mcp scope: "+strings.TrimSpace(sc))
			}
		}
		if host, _, err := net.SplitHostPort(c.MCPListen); err != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() {
			problems = append(problems, "mcp_listen must be loopback-only; remote MCP access requires separate approval")
		}
		if strings.TrimSpace(c.MCPListen) != "" && (strings.TrimSpace(c.MCPListen) == strings.TrimSpace(c.APIListen) || strings.TrimSpace(c.MCPListen) == strings.TrimSpace(c.OpsUIListen)) {
			problems = append(problems, "mcp_listen must not share an address with api_listen or ops_ui_listen: "+c.MCPListen)
		}
	}
	// requireSession() lets every request through while login is disabled, so a
	// panel bound to a non-loopback address without credentials would expose the
	// whole control plane to anyone who can reach the port. Only an explicit,
	// risk-naming override may allow that, and only behind a trusted external
	// authentication boundary.
	if c.OpsUIListenIsRemoteCapable() && !c.OpsLoginConfigured() && !c.OpsAllowUnauthenticatedNonLoopback {
		problems = append(problems, "ops_ui_listen "+strings.TrimSpace(c.OpsUIListen)+
			" is reachable from outside this host but no ops_username/ops_password_hash is configured;"+
			" set ops_password_hash or bind the panel to 127.0.0.1, or set"+
			" ops_allow_unauthenticated_nonloopback=true only if a trusted external proxy already authenticates requests")
	}
	if c.SourceResolveTimeout > 0 && (c.SourceResolveTimeout < 5*time.Second || c.SourceResolveTimeout > 2*time.Minute) {
		problems = append(problems, "source_resolve_timeout must be between 5s and 2m")
	}
	switch strings.ToLower(strings.TrimSpace(c.RouteAuthority)) {
	case "legacy_first", "account_store_first", "account_store_only":
	default:
		problems = append(problems, "route_authority must be legacy_first, account_store_first, or account_store_only")
	}
	switch strings.ToLower(strings.TrimSpace(c.QueueBackend)) {
	case "local", "sqlite":
	case "asynq":
		if strings.TrimSpace(c.RedisAddr) == "" {
			problems = append(problems, "redis_addr is required when queue_backend=asynq")
		}
		if c.RedisDB < 0 {
			problems = append(problems, "redis_db must be non-negative")
		}
		if strings.TrimSpace(c.AsynqQueueName) == "" || strings.ContainsAny(c.AsynqQueueName, " \t\r\n") {
			problems = append(problems, "asynq_queue_name must be non-empty and contain no whitespace")
		}
		if c.QueueConcurrency <= 0 {
			problems = append(problems, "queue_concurrency must be positive")
		}
	default:
		problems = append(problems, "queue_backend must be sqlite, local (legacy alias), or asynq (offline cutover required)")
	}

	if len(problems) > 0 {
		return fmt.Errorf("startup config validation failed: %s", strings.Join(problems, "; "))
	}
	return nil
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func executableExists(path string) bool {
	if strings.Contains(path, string(os.PathSeparator)) {
		return exists(path)
	}
	_, err := exec.LookPath(path)
	return err == nil
}

func resolveFFprobePath(ffmpegPath string) string {
	ffmpegPath = strings.TrimSpace(ffmpegPath)
	if ffmpegPath != "" && (filepath.IsAbs(ffmpegPath) || filepath.Dir(ffmpegPath) != ".") {
		name := "ffprobe"
		if strings.EqualFold(filepath.Ext(ffmpegPath), ".exe") {
			name += ".exe"
		}
		candidate := filepath.Join(filepath.Dir(ffmpegPath), name)
		if executableExists(candidate) {
			return candidate
		}
	}
	return lookPathOrDefault("ffprobe")
}

func lookPathOrDefault(name string) string {
	if resolved, err := exec.LookPath(name); err == nil {
		return resolved
	}
	return name
}
