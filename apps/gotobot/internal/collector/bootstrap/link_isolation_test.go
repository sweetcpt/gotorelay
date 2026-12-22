package bootstrap

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	core "gotobot/internal/collector"
	"gotobot/internal/collector/melink"
	"gotobot/internal/config"
	"gotobot/internal/scheduler/tasks"
	"gotobot/internal/security/credentials"
)

func TestEffectiveLINKSourceInheritsMELinkCredentials(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Config{StateDir: dir, CollectorSources: []config.CollectorSourceConfig{
		{
			Platform:         "melink",
			AccountID:        "me",
			Enabled:          true,
			UsernameRef:      "secret/me-user",
			PasswordRef:      "secret/me-password",
			SessionStateFile: filepath.Join(dir, "me-v2-session.json"),
		},
		{
			Platform:                 "joylink",
			AccountID:                "joy",
			Enabled:                  true,
			InheritMELinkCredentials: true,
			SessionStateFile:         filepath.Join(dir, "joy-v2-session.json"),
		},
	}}
	if err := validateLINKSourceIsolation(cfg); err != nil {
		t.Fatalf("inherited JOY credentials rejected: %v", err)
	}
	effective := effectiveLINKSource(cfg, cfg.CollectorSources[1])
	if effective.UsernameRef != "secret/me-user" || effective.PasswordRef != "secret/me-password" {
		t.Fatalf("inherited credentials = %#v", effective)
	}
}

func TestValidateLINKSourceIsolationIncludesPausedManualReplaySource(t *testing.T) {
	cfg := config.Config{StateDir: t.TempDir(), CollectorSources: []config.CollectorSourceConfig{{
		Platform:        "melink",
		AccountID:       "me",
		Enabled:         false,
		ManualReplay:    true,
		ProtocolVersion: "v1",
	}}}
	if err := validateLINKSourceIsolation(cfg); err == nil || !strings.Contains(err.Error(), "unsupported LINK protocol_version") {
		t.Fatalf("error = %v", err)
	}
}

func TestConfiguredRuntimeKeepsPausedManualReplaySource(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TGBOT_TEST_ME_USER", "user@example.com")
	t.Setenv("TGBOT_TEST_ME_PASS", "password")
	resolver, err := credentials.New(credentials.Config{})
	if err != nil {
		t.Fatal(err)
	}
	runtime, _, err := NewConfiguredRuntime(context.Background(), Config{
		Config: config.Config{
			StateDir:             dir,
			CollectorStateFile:   filepath.Join(dir, "collector-state.json"),
			CollectorArchiveFile: filepath.Join(dir, "collector-archive.json"),
			CollectorMediaDir:    filepath.Join(dir, "collector-media"),
			CollectorSources: []config.CollectorSourceConfig{{
				Platform:         "melink",
				AccountID:        "talk-vault",
				RoomIDs:          []string{"b5c13e32-88ed-458c-a127-edcba9f952e6"},
				Enabled:          false,
				ManualReplay:     true,
				UsernameRef:      "env:TGBOT_TEST_ME_USER",
				PasswordRef:      "env:TGBOT_TEST_ME_PASS",
				SessionStateFile: filepath.Join(dir, "me-v2-session.json"),
			}},
		},
		CredentialResolver: resolver,
		Planner:            bootstrapPlanner{},
		Submitter:          bootstrapSubmitter{},
	})
	if err != nil {
		t.Fatalf("NewConfiguredRuntime: %v", err)
	}
	defer runtime.Close()
	if keys := runtime.SourceKeys(); len(keys) != 1 || keys[0] != "melink:talk-vault" {
		t.Fatalf("source keys = %#v", keys)
	}
	if paused := runtime.PausedSourceKeys(); len(paused) != 1 || paused[0] != "melink:talk-vault" {
		t.Fatalf("paused source keys = %#v", paused)
	}
}

func TestLINKScheduleJitterIsNotAppliedToEveryAPIRequest(t *testing.T) {
	source, err := os.ReadFile("bootstrap.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(source)
	buildSource := text[strings.Index(text, "func buildSource"):strings.Index(text, "func buildLINK")]
	if strings.Contains(buildSource, "buildLINK(ctx, cfg, source, httpClient, platform, jitter)") {
		t.Fatal("source polling jitter is still passed to the LINK request limiter")
	}
	buildLINK := text[strings.Index(text, "func buildLINK"):strings.Index(text, "func validateLINKSourceIsolation")]
	if !strings.Contains(buildLINK, "Jitter:       0") && !strings.Contains(buildLINK, "Jitter: 0") {
		t.Fatal("LINK request limiter must not receive the multi-hour polling jitter")
	}
}

func TestBuildLINKV2AndIsolationViaBootstrap(t *testing.T) {
	dir := t.TempDir()
	resolver, err := credentials.New(credentials.Config{})
	if err != nil {
		t.Fatal(err)
	}
	baseCfg := config.Config{
		StateDir:             dir,
		CollectorStateFile:   filepath.Join(dir, "collector-state.json"),
		CollectorArchiveFile: filepath.Join(dir, "collector-archive.json"),
		CollectorMediaDir:    filepath.Join(dir, "collector-media"),
	}
	cfg := Config{
		Config:             baseCfg,
		CredentialResolver: resolver,
	}

	joyV2 := config.CollectorSourceConfig{
		Platform:         "joylink",
		AccountID:        "joy-acc",
		ProtocolVersion:  melink.V2ProtocolVersion,
		Enabled:          true,
		SessionStateFile: filepath.Join(dir, "joy-v2-session.json"),
	}
	loveV2 := config.CollectorSourceConfig{
		Platform:         "lovelink",
		AccountID:        "love-acc",
		ProtocolVersion:  melink.V2ProtocolVersion,
		Enabled:          true,
		SessionStateFile: filepath.Join(dir, "love-v2-session.json"),
	}
	meDefault := config.CollectorSourceConfig{
		Platform:         "melink",
		AccountID:        "me-default",
		Enabled:          true,
		SessionStateFile: filepath.Join(dir, "me-v2-session.json"),
	}

	// 1. Explicit v2 and empty protocol_version both build V2SourceCollector with isolated tenant SourceKeys.
	joyCol, err := buildLINK(context.Background(), cfg, joyV2, nil, "joylink")
	if err != nil {
		t.Fatalf("buildLINK(joylink v2): %v", err)
	}
	if _, ok := joyCol.(*melink.V2SourceCollector); !ok {
		t.Fatalf("joylink v2 collector type = %T, want *melink.V2SourceCollector", joyCol)
	}
	if joyCol.SourceKey() != "joylink:joy-acc" {
		t.Fatalf("joylink v2 SourceKey = %q", joyCol.SourceKey())
	}

	loveCol, err := buildLINK(context.Background(), cfg, loveV2, nil, "lovelink")
	if err != nil {
		t.Fatalf("buildLINK(lovelink v2): %v", err)
	}
	if _, ok := loveCol.(*melink.V2SourceCollector); !ok {
		t.Fatalf("lovelink v2 collector type = %T, want *melink.V2SourceCollector", loveCol)
	}
	if loveCol.SourceKey() != "lovelink:love-acc" {
		t.Fatalf("lovelink v2 SourceKey = %q", loveCol.SourceKey())
	}

	meCol, err := buildLINK(context.Background(), cfg, meDefault, nil, "melink")
	if err != nil {
		t.Fatalf("buildLINK(melink default): %v", err)
	}
	if _, ok := meCol.(*melink.V2SourceCollector); !ok {
		t.Fatalf("melink default collector type = %T, want *melink.V2SourceCollector", meCol)
	}
	if meCol.SourceKey() != "melink:me-default" {
		t.Fatalf("melink default SourceKey = %q", meCol.SourceKey())
	}

	// 2. Separate v2 session_state_file passes; shared path across sources is rejected.
	okCfg := baseCfg
	okCfg.CollectorSources = []config.CollectorSourceConfig{joyV2, loveV2, meDefault}
	if err := validateLINKSourceIsolation(okCfg); err != nil {
		t.Fatalf("distinct v2 session_state_file rejected: %v", err)
	}
	shared := loveV2
	shared.SessionStateFile = joyV2.SessionStateFile
	badCfg := baseCfg
	badCfg.CollectorSources = []config.CollectorSourceConfig{joyV2, shared}
	if err := validateLINKSourceIsolation(badCfg); err == nil || !strings.Contains(err.Error(), "session_state_file") {
		t.Fatalf("shared v2 session_state_file error = %v, want session_state_file error", err)
	}
	samePlatA := config.CollectorSourceConfig{
		Platform: "melink", AccountID: "me-a", ProtocolVersion: melink.V2ProtocolVersion, Enabled: true,
		SessionStateFile: filepath.Join(dir, "shared-me-v2.json"),
	}
	samePlatB := config.CollectorSourceConfig{
		Platform: "melink", AccountID: "me-b", ProtocolVersion: melink.V2ProtocolVersion, Enabled: true,
		SessionStateFile: filepath.Join(dir, "shared-me-v2.json"),
	}
	samePlatCfg := baseCfg
	samePlatCfg.CollectorSources = []config.CollectorSourceConfig{samePlatA, samePlatB}
	if err := validateLINKSourceIsolation(samePlatCfg); err == nil || !strings.Contains(err.Error(), "session_state_file") {
		t.Fatalf("same-platform shared v2 session_state_file error = %v, want session_state_file error", err)
	}

	// 3. Legacy v1 api_base_url is ignored when building a v2 collector.
	if !isLegacyLINKV1URL("https://v3.api.me.link.cosm.jp") || !isLegacyLINKV1URL("https://v3.api.joy.link.cosm.jp") {
		t.Fatal("expected legacy v1 LINK URLs to be detected")
	}
	if isLegacyLINKV1URL(melink.DefaultV2GatewayURL) {
		t.Fatal("default v2 gateway URL must not be treated as legacy v1")
	}
	if sched := sourceScheduleFor(baseCfg, loveV2); sched.interval != 35*1e9*60 {
		t.Fatalf("lovelink schedule interval = %v, want 35m", sched.interval)
	}
	legacyJoyV2 := joyV2
	legacyJoyV2.APIBaseURL = "https://v3.api.joy.link.cosm.jp"
	if _, err := buildLINK(context.Background(), cfg, legacyJoyV2, nil, "joylink"); err != nil {
		t.Fatalf("buildLINK(joylink v2 with legacy api_base_url): %v", err)
	}

	// 4. Retired v1 protocol_version is rejected.
	meV1 := meDefault
	meV1.ProtocolVersion = "v1"
	if _, err := buildLINK(context.Background(), cfg, meV1, nil, "melink"); err == nil {
		t.Fatal("expected buildLINK to reject retired protocol_version=v1")
	}
}

type bootstrapPlanner struct{}

func (bootstrapPlanner) Plan(task tasks.Task) (tasks.Task, error) { return task, nil }

type bootstrapSubmitter struct{}

func (bootstrapSubmitter) Submit(context.Context, tasks.Record) (tasks.Record, bool, error) {
	return tasks.Record{}, false, nil
}

var _ core.RecordSubmitter = bootstrapSubmitter{}
