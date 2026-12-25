package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoadDefaultsOpsStateFiles(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	data := "state_dir: " + stateDir + "\n"
	if err := os.WriteFile(configPath, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.OpsTargetsFile != filepath.Join(stateDir, "ops-targets.json") {
		t.Fatalf("ops targets path = %q", cfg.OpsTargetsFile)
	}
	if cfg.OpsRoutesFile != filepath.Join(stateDir, "ops-routes.json") {
		t.Fatalf("ops routes path = %q", cfg.OpsRoutesFile)
	}
	if cfg.OpsAuditFile != filepath.Join(stateDir, "ops-audit.json") {
		t.Fatalf("ops audit path = %q", cfg.OpsAuditFile)
	}
}

func TestLoadP3IntegrationDefaultsDisabledAndTokenIsSeparate(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(configPath, []byte("integration_token: p3-secret\np3_enabled: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.P3Enabled || cfg.IntegrationToken != "p3-secret" {
		t.Fatalf("p3 config = %#v", cfg)
	}
}

func TestCollectorMonitorLiveIsExplicitOptIn(t *testing.T) {
	for _, tc := range []struct {
		name string
		yaml string
		want bool
	}{
		{name: "legacy configuration defaults off", yaml: "collector_sources:\n  - platform: youtube\n    account_id: UCabcdefghijklmnopqrstuv\n"},
		{name: "explicit live opt in", yaml: "collector_sources:\n  - platform: youtube\n    account_id: UCabcdefghijklmnopqrstuv\n    monitor_live: true\n", want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte(tc.yaml), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := Load(path)
			if err != nil {
				t.Fatal(err)
			}
			if len(cfg.CollectorSources) != 1 || cfg.CollectorSources[0].MonitorLive != tc.want {
				t.Fatalf("YouTube monitor_live = %#v, want %t", cfg.CollectorSources, tc.want)
			}
		})
	}
}

func TestLoadShowroomDashboardFileIsExplicitOnly(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	defaultPath := filepath.Join(t.TempDir(), "default.yaml")
	if err := os.WriteFile(defaultPath, []byte("state_dir: "+stateDir+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(defaultPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ShowroomDashboardFile != "" {
		t.Fatalf("default showroom dashboard file = %q, want empty", cfg.ShowroomDashboardFile)
	}

	explicitPath := filepath.Join(t.TempDir(), "explicit.yaml")
	showroomPath := filepath.Join(t.TempDir(), "showroom-dashboard.json")
	if err := os.WriteFile(explicitPath, []byte("showroom_dashboard_file: "+showroomPath+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err = Load(explicitPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ShowroomDashboardFile != showroomPath {
		t.Fatalf("showroom dashboard file = %q, want %q", cfg.ShowroomDashboardFile, showroomPath)
	}
	if cfg.ShowroomDeliveryFile != filepath.Join(filepath.Dir(showroomPath), ".showroom-delivery-pipeline-v1.json") {
		t.Fatalf("showroom delivery file = %q", cfg.ShowroomDeliveryFile)
	}
}

func TestLoadDefaultsAccountSettingsFileInsideStateDir(t *testing.T) {
	stateDir := t.TempDir()
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(configPath, []byte("state_dir: "+stateDir+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.OpsAccountsFile != filepath.Join(stateDir, "ops-accounts.json") {
		t.Fatalf("ops accounts path = %q", cfg.OpsAccountsFile)
	}
	if cfg.OpsCredentialsDir != filepath.Join(stateDir, "ops-credentials") {
		t.Fatalf("ops credential directory = %q", cfg.OpsCredentialsDir)
	}
	if cfg.BiliupAccountDir != filepath.Join(stateDir, "biliup-accounts") {
		t.Fatalf("biliup account directory = %q", cfg.BiliupAccountDir)
	}
}

func TestLoadDefaultsBiliupAccountDirToExistingY2ACookieRoot(t *testing.T) {
	stateDir := t.TempDir()
	legacyCookieRoot := filepath.Join(t.TempDir(), "y2a-private", "cookies")
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	contents := "state_dir: " + stateDir + "\ny2a_cookie_root: " + legacyCookieRoot + "\n"
	if err := os.WriteFile(configPath, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(legacyCookieRoot, "bilibili")
	if cfg.BiliupAccountDir != want {
		t.Fatalf("biliup account directory = %q, want legacy credential path %q", cfg.BiliupAccountDir, want)
	}
}

func TestLoadStreamlinkRuntimePaths(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")
	streamlinkConfig := filepath.Join(dir, "streamlink", "config.json")
	streamlinkStatus := filepath.Join(dir, "streamlink", "state.json")
	data := "streamlink_config_file: " + streamlinkConfig + "\nstreamlink_status_file: " + streamlinkStatus + "\nstreamlink_path: /opt/streamlink/bin/streamlink\n"
	if err := os.WriteFile(configPath, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.StreamlinkConfigFile != streamlinkConfig || cfg.StreamlinkStatusFile != streamlinkStatus || cfg.StreamlinkPath != "/opt/streamlink/bin/streamlink" {
		t.Fatalf("streamlink config = %#v", cfg)
	}
}

func TestValidateStartupRejectsSharedAPIAndUIPort(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	data := "token: t\napi_id: 1\napi_hash: h\napi_listen: 127.0.0.1:8766\nops_ui_listen: 127.0.0.1:8766\n"
	if err := os.WriteFile(configPath, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.sameAPIAndUIPort() {
		t.Fatal("sameAPIAndUIPort() = false for identical listeners")
	}
	if err := cfg.ValidateStartup(); err == nil {
		t.Fatal("ValidateStartup accepted api_listen == ops_ui_listen")
	} else if !strings.Contains(err.Error(), "127.0.0.1:8766") {
		t.Fatalf("conflict error does not name the address: %v", err)
	}
}

func TestValidateStartupAcceptsDistinctAPIAndUIPorts(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	data := "token: t\napi_id: 1\napi_hash: h\napi_listen: 127.0.0.1:8765\nops_ui_listen: 127.0.0.1:8766\n"
	if err := os.WriteFile(configPath, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.sameAPIAndUIPort() {
		t.Fatal("sameAPIAndUIPort() = true for distinct listeners")
	}
}

func TestValidateStartupAllowsMissingLegacyCookieFiles(t *testing.T) {
	tool := filepath.Join(t.TempDir(), "tool")
	if err := os.WriteFile(tool, []byte("tool"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		Token:                "t",
		APIID:                1,
		APIHash:              "h",
		GalleryDLPath:        tool,
		YTDLPPath:            tool,
		FFmpegPath:           tool,
		FFprobePath:          tool,
		YouTubeJSRuntimePath: tool,
		MissAVHelperPath:     tool,
		GeneralCookies:       filepath.Join(t.TempDir(), "missing-all-cookies.txt"),
		YouTubeCookies:       filepath.Join(t.TempDir(), "missing-youtube-cookies.txt"),
		APIListen:            "127.0.0.1:18765",
		OpsUIListen:          "127.0.0.1:18766",
		RouteAuthority:       "legacy_first",
		QueueBackend:         "local",
	}
	if err := cfg.ValidateStartup(); err != nil {
		t.Fatalf("ValidateStartup rejected missing optional legacy cookie files: %v", err)
	}
}

func TestLoadQueueBackendDefaults(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(configPath, []byte("state_dir: "+t.TempDir()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.QueueBackend != "sqlite" || cfg.QueueConcurrency != 1 {
		t.Fatalf("queue defaults backend=%q concurrency=%d", cfg.QueueBackend, cfg.QueueConcurrency)
	}
	if cfg.AsynqTaskTimeout.String() != "12h0m0s" || cfg.AsynqMaxRetry != 5 {
		t.Fatalf("asynq defaults timeout=%s max_retry=%d", cfg.AsynqTaskTimeout, cfg.AsynqMaxRetry)
	}
	if cfg.AsynqDelayedCheck != 5*time.Second {
		t.Fatalf("asynq delayed check interval=%s, want 5s", cfg.AsynqDelayedCheck)
	}
}

func TestNotificationMinIntervalDefaultsToFiveSecondsAndCanBeConfigured(t *testing.T) {
	for _, tc := range []struct {
		name string
		text string
		want time.Duration
	}{
		{name: "default", text: "state_dir: " + filepath.Join(t.TempDir(), "state") + "\n", want: 5 * time.Second},
		{name: "configured", text: "state_dir: " + filepath.Join(t.TempDir(), "state") + "\nnotification_min_interval: 2s\n", want: 2 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte(tc.text), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := Load(path)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.NotificationMinInterval != tc.want {
				t.Fatalf("notification interval=%s, want %s", cfg.NotificationMinInterval, tc.want)
			}
		})
	}
}

func TestLoadTaskLedgerBoundsDefaultsAndDisable(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(configPath, []byte("state_dir: "+t.TempDir()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	// Conservative defaults: a 30 day window keeps short-term idempotency intact.
	if cfg.TaskLedgerRetention != DefaultTaskLedgerRetention {
		t.Fatalf("task ledger retention = %s, want %s", cfg.TaskLedgerRetention, DefaultTaskLedgerRetention)
	}
	if cfg.TaskLedgerMaxRecords != DefaultTaskLedgerMaxRecords {
		t.Fatalf("task ledger max records = %d, want %d", cfg.TaskLedgerMaxRecords, DefaultTaskLedgerMaxRecords)
	}

	// An explicit negative value turns the corresponding bound off.
	disabledPath := filepath.Join(t.TempDir(), "config.yaml")
	disabled := "task_ledger_retention: -1s\ntask_ledger_max_records: -1\n"
	if err := os.WriteFile(disabledPath, []byte(disabled), 0o600); err != nil {
		t.Fatal(err)
	}
	disabledCfg, err := Load(disabledPath)
	if err != nil {
		t.Fatal(err)
	}
	if disabledCfg.TaskLedgerRetention != 0 || disabledCfg.TaskLedgerMaxRecords != 0 {
		t.Fatalf("negative bounds must disable pruning, got retention=%s max=%d", disabledCfg.TaskLedgerRetention, disabledCfg.TaskLedgerMaxRecords)
	}
}

func TestLoadAsynqNegativeMaxRetryDisablesInfrastructureRetry(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(configPath, []byte("queue_backend: asynq\nasynq_max_retry: -1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AsynqMaxRetry != 0 {
		t.Fatalf("asynq_max_retry=%d, want 0", cfg.AsynqMaxRetry)
	}
}

func TestListenAddrIsRemoteCapableClassification(t *testing.T) {
	cases := []struct {
		addr string
		want bool
	}{
		// Loopback-only listeners keep working without credentials.
		{"127.0.0.1:8766", false},
		{"127.0.0.5:8766", false},
		{"[::1]:8766", false},
		{"localhost:8766", false},
		{"LOCALHOST:8766", false},
		// Empty means "use the project default", which is loopback.
		{"", false},
		// Wildcards accept traffic from anywhere.
		{"0.0.0.0:8766", true},
		{"[::]:8766", true},
		// A bare port binds every interface too.
		{":8766", true},
		// Concrete non-loopback addresses are reachable from outside.
		{"192.168.1.10:8766", true},
		{"[2001:db8::1]:8766", true},
		// An IPv6 zone must not defeat the loopback check.
		{"[::1%lo]:8766", false},
		// An unparsable host is treated as remote-capable: fail closed.
		{"panel.example.com:8766", true},
	}
	for _, tc := range cases {
		if got := ListenAddrIsRemoteCapable(tc.addr); got != tc.want {
			t.Errorf("ListenAddrIsRemoteCapable(%q) = %v, want %v", tc.addr, got, tc.want)
		}
	}
}

// panelConfig returns a minimal otherwise-valid config so each case can vary
// only the panel listener and credentials. The required external tools are
// stubbed with an existing file so the panel rule is the only possible error.
func panelConfig(t *testing.T) Config {
	t.Helper()
	tool := filepath.Join(t.TempDir(), "tool")
	if err := os.WriteFile(tool, []byte("tool"), 0o700); err != nil {
		t.Fatal(err)
	}
	return Config{
		Token:          "t",
		APIID:          1,
		APIHash:        "h",
		GalleryDLPath:  tool,
		YTDLPPath:      tool,
		APIListen:      "127.0.0.1:18765",
		RouteAuthority: "legacy_first",
		QueueBackend:   "local",
	}
}

func TestValidateStartupAllowsLoopbackPanelWithoutPassword(t *testing.T) {
	// The default deployment is a loopback panel with no credentials; the
	// external boundary (Nginx/localhost) is responsible for access control.
	cfg := panelConfig(t)
	cfg.OpsUIListen = "127.0.0.1:18766"
	if err := cfg.ValidateStartup(); err != nil {
		t.Fatalf("ValidateStartup rejected a loopback panel without credentials: %v", err)
	}

	ipv6 := panelConfig(t)
	ipv6.OpsUIListen = "[::1]:18766"
	if err := ipv6.ValidateStartup(); err != nil {
		t.Fatalf("ValidateStartup rejected an IPv6 loopback panel without credentials: %v", err)
	}
}

func TestValidateStartupAllowsRemotePanelWithPassword(t *testing.T) {
	// Either the new slow hash or the legacy SHA-256 counts as "configured".
	for name, credentials := range map[string]func(*Config){
		"argon2id hash": func(c *Config) { c.OpsPasswordHash = "$argon2id$v=19$m=65536,t=3,p=4$c2FsdA$aGFzaA" },
		"legacy sha256": func(c *Config) { c.OpsPasswordSHA256 = strings.Repeat("a", 64) },
	} {
		cfg := panelConfig(t)
		cfg.OpsUIListen = "0.0.0.0:18766"
		credentials(&cfg)
		if err := cfg.ValidateStartup(); err != nil {
			t.Fatalf("%s: ValidateStartup rejected a remote panel with credentials: %v", name, err)
		}
	}
}

func TestValidateStartupRejectsRemotePanelWithoutPassword(t *testing.T) {
	for _, addr := range []string{"0.0.0.0:18766", "[::]:18766", ":18766", "192.168.1.10:18766"} {
		cfg := panelConfig(t)
		cfg.OpsUIListen = addr
		err := cfg.ValidateStartup()
		if err == nil {
			t.Fatalf("ValidateStartup accepted an unauthenticated panel on %s", addr)
		}
		if !strings.Contains(err.Error(), "ops_allow_unauthenticated_nonloopback") {
			t.Fatalf("error for %s does not name the override switch: %v", addr, err)
		}
	}
}

func TestValidateStartupRemotePanelOverrideIsExplicitAndOffByDefault(t *testing.T) {
	cfg := panelConfig(t)
	cfg.OpsUIListen = "0.0.0.0:18766"
	if cfg.OpsAllowUnauthenticatedNonLoopback {
		t.Fatal("the unauthenticated non-loopback override must default to false")
	}
	if err := cfg.ValidateStartup(); err == nil {
		t.Fatal("ValidateStartup accepted a wildcard panel before the override was set")
	}

	// A deployment that terminates authentication in Nginx may opt in.
	cfg.OpsAllowUnauthenticatedNonLoopback = true
	if err := cfg.ValidateStartup(); err != nil {
		t.Fatalf("ValidateStartup rejected a wildcard panel with the override set: %v", err)
	}

	// The override must not weaken the loopback-only case either way.
	loopback := panelConfig(t)
	loopback.OpsUIListen = "127.0.0.1:18766"
	if err := loopback.ValidateStartup(); err != nil {
		t.Fatalf("ValidateStartup rejected a loopback panel: %v", err)
	}
}

func TestLoadPanelCredentialFieldsFromYAML(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	data := "ops_password_hash: \"$argon2id$v=19$m=65536,t=3,p=4$c2FsdA$aGFzaA\"\n" +
		"ops_allow_unauthenticated_nonloopback: true\n" +
		"ops_trusted_proxy_ips:\n  - 127.0.0.1\n  - 10.0.0.0/8\n"
	if err := os.WriteFile(configPath, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(cfg.OpsPasswordHash, "$argon2id$") {
		t.Fatalf("ops_password_hash was not loaded: %q", cfg.OpsPasswordHash)
	}
	if !cfg.OpsAllowUnauthenticatedNonLoopback {
		t.Fatal("ops_allow_unauthenticated_nonloopback was not loaded")
	}
	if len(cfg.OpsTrustedProxyIPs) != 2 || cfg.OpsTrustedProxyIPs[1] != "10.0.0.0/8" {
		t.Fatalf("ops_trusted_proxy_ips = %#v", cfg.OpsTrustedProxyIPs)
	}
}

func TestLoadShowroomOpenListDelegationConfig(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(configPath, []byte("showroom_openlist_via_gotobot: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.ShowroomOpenListViaGotoBot {
		t.Fatal("showroom_openlist_via_gotobot was not loaded")
	}
}

func TestShowroomPipelineLocation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bot.yaml")
	body := "showroom_config_file: " + filepath.Join(dir, "config.json") + "\nshowroom_dashboard_file: " + filepath.Join(dir, "state", "dashboard.json") + "\n"
	check := func(extra, want string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body+extra), 0600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.ShowroomDeliveryFile != want {
			t.Errorf("wrong delivery file: got %q want %q", filepath.Base(filepath.Dir(cfg.ShowroomDeliveryFile)), filepath.Base(filepath.Dir(want)))
		}
	}
	const name = ".showroom-delivery-pipeline-v1.json"
	producer := filepath.Join(dir, name)
	if err := os.WriteFile(producer, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	check("", producer)
	check("showroom_delivery_file: explicit.json\n", "explicit.json")
}
