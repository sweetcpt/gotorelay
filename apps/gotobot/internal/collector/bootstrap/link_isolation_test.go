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
	"gotobot/internal/security/credentials"
	"gotobot/internal/scheduler/tasks"
)

func TestValidateLINKSourceIsolationRequiresJOYConcreteAppConfig(t *testing.T) {
	cfg := config.Config{StateDir: t.TempDir(), CollectorSources: []config.CollectorSourceConfig{{
		Platform: "joylink", AccountID: "joy-account", Enabled: true,
	}}}
	if err := validateLINKSourceIsolation(cfg); err == nil || !strings.Contains(err.Error(), "api_base_url") {
		t.Fatalf("error = %v", err)
	}
}

func TestValidateLINKSourceIsolationAllowsJOYInheritedMELinkCredentials(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Config{StateDir: dir, CollectorSources: []config.CollectorSourceConfig{
		{
			Platform: "melink", AccountID: "me", Enabled: true,
			AccessTokenRef: "secret/me-access", RefreshTokenRef: "secret/me-refresh",
			UsernameRef: "secret/me-user", PasswordRef: "secret/me-password",
			RequestVerificationKeyRef: "secret/me-verify", ArtistGroupUUID: "me-artist",
			DeviceStateFile: filepath.Join(dir, "me-device.json"), TokenCacheFile: filepath.Join(dir, "me-token.json"),
		},
		{
			Platform: "joylink", AccountID: "joy", Enabled: true, InheritMELinkCredentials: true,
			APIBaseURL: "https://joy.example", AuthBaseURL: "https://joy-auth.example", RefreshPath: "/joy/token/refresh",
			TalkRoomPath: "/joy/rooms", ChatPathTemplate: "/joy/chat/{room_id}", UserAgent: "joy-app/1",
			RequestVerificationKeyRef: "secret/joy-verify", ArtistGroupUUID: "joy-artist",
			DeviceStateFile: filepath.Join(dir, "joy-device.json"), TokenCacheFile: filepath.Join(dir, "joy-token.json"),
		},
	}}
	if err := validateLINKSourceIsolation(cfg); err != nil {
		t.Fatalf("inherited JOY credentials rejected: %v", err)
	}
	effective := effectiveLINKSource(cfg, cfg.CollectorSources[1])
	if effective.AccessTokenRef != "" || effective.RefreshTokenRef != "" || effective.UsernameRef != "secret/me-user" || effective.PasswordRef != "secret/me-password" {
		t.Fatalf("inherited credentials = %#v", effective)
	}
}

func TestEffectiveLINKSourceInheritsOnlyMELinkLoginWhenJOYHasIndependentTokenCache(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "joy-token.json"), []byte(`{"access_token":"cached","refresh_token":"cached"}`), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{StateDir: dir, CollectorSources: []config.CollectorSourceConfig{
		{
			Platform: "melink", AccountID: "me", Enabled: true,
			AccessTokenRef: "secret/me-access", RefreshTokenRef: "secret/me-refresh",
			UsernameRef: "secret/me-user", PasswordRef: "secret/me-password",
			RequestVerificationKeyRef: "secret/me-verify", ArtistGroupUUID: "me-artist",
			DeviceStateFile: filepath.Join(dir, "me-device.json"), TokenCacheFile: filepath.Join(dir, "me-token.json"),
		},
		{
			Platform: "joylink", AccountID: "joy", Enabled: true, InheritMELinkCredentials: true,
			APIBaseURL: "https://joy.example", AuthBaseURL: "https://joy-auth.example", RefreshPath: "/refresh",
			TalkRoomPath: "/joy/rooms", ChatPathTemplate: "/joy/chat/{room_id}", UserAgent: "joy-app/1",
			RequestVerificationKeyRef: "secret/joy-verify", ArtistGroupUUID: "joy-artist",
			DeviceStateFile: filepath.Join(dir, "joy-device.json"), TokenCacheFile: filepath.Join(dir, "joy-token.json"),
		},
	}}
	effective := effectiveLINKSource(cfg, cfg.CollectorSources[1])
	if effective.AccessTokenRef != "" || effective.RefreshTokenRef != "" || effective.UsernameRef != "secret/me-user" || effective.PasswordRef != "secret/me-password" {
		t.Fatalf("JOY independent token cache login/token boundary = %#v", effective)
	}
}

func TestEffectiveLINKSourceUsesDefaultJOYTokenCacheBeforeMELinkInheritance(t *testing.T) {
	dir := t.TempDir()
	tokenPath := filepath.Join(dir, "joylink-joy-token.json")
	if err := os.WriteFile(tokenPath, []byte(`{"access_token":"cached","refresh_token":"cached"}`), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{StateDir: dir, CollectorSources: []config.CollectorSourceConfig{
		{
			Platform: "melink", AccountID: "me", Enabled: true,
			AccessTokenRef: "secret/me-access", RefreshTokenRef: "secret/me-refresh",
			UsernameRef: "secret/me-user", PasswordRef: "secret/me-password",
			RequestVerificationKeyRef: "secret/me-verify", ArtistGroupUUID: "me-artist",
			DeviceStateFile: filepath.Join(dir, "me-device.json"), TokenCacheFile: filepath.Join(dir, "me-token.json"),
		},
		{
			Platform: "joylink", AccountID: "joy", Enabled: true, InheritMELinkCredentials: true,
			APIBaseURL: "https://joy.example", AuthBaseURL: "https://joy-auth.example", RefreshPath: "/refresh",
			TalkRoomPath: "/joy/rooms", ChatPathTemplate: "/joy/chat/{room_id}", UserAgent: "joy-app/1",
			RequestVerificationKeyRef: "secret/joy-verify", ArtistGroupUUID: "joy-artist",
			DeviceStateFile: filepath.Join(dir, "joy-device.json"),
		},
	}}
	effective := effectiveLINKSource(cfg, cfg.CollectorSources[1])
	if effective.TokenCacheFile != tokenPath || effective.AccessTokenRef != "" || effective.RefreshTokenRef != "" || effective.UsernameRef != "secret/me-user" || effective.PasswordRef != "secret/me-password" {
		t.Fatalf("default JOY token cache was not isolated: %#v", effective)
	}
}

func TestValidateLINKSourceIsolationRejectsSharedMELinkSessionRefsWhenLoginIsShared(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Config{StateDir: dir, CollectorSources: []config.CollectorSourceConfig{
		{
			Platform: "melink", AccountID: "me", Enabled: true,
			AccessTokenRef: "secret/shared-access", RefreshTokenRef: "secret/shared-refresh",
			UsernameRef: "secret/me-user", PasswordRef: "secret/me-password",
			RequestVerificationKeyRef: "secret/me-verify", ArtistGroupUUID: "me-artist",
			DeviceStateFile: filepath.Join(dir, "me-device.json"), TokenCacheFile: filepath.Join(dir, "me-token.json"),
		},
		{
			Platform: "joylink", AccountID: "joy", Enabled: true, InheritMELinkCredentials: true,
			APIBaseURL: "https://joy.example", AuthBaseURL: "https://joy-auth.example", RefreshPath: "/refresh",
			TalkRoomPath: "/joy/rooms", ChatPathTemplate: "/joy/chat/{room_id}", UserAgent: "joy-app/1",
			AccessTokenRef: "secret/shared-access", RefreshTokenRef: "secret/shared-refresh",
			RequestVerificationKeyRef: "secret/joy-verify", ArtistGroupUUID: "joy-artist",
			DeviceStateFile: filepath.Join(dir, "joy-device.json"), TokenCacheFile: filepath.Join(dir, "joy-token.json"),
		},
	}}
	if err := validateLINKSourceIsolation(cfg); err == nil || !strings.Contains(err.Error(), "access token") {
		t.Fatalf("error = %v", err)
	}
}

func TestValidateLINKSourceIsolationAllowsJOYTokenCacheWithoutCredentialRefs(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Config{StateDir: dir, CollectorSources: []config.CollectorSourceConfig{{
		Platform: "joylink", AccountID: "joy", Enabled: true,
		APIBaseURL: "https://joy.example", AuthBaseURL: "https://joy-auth.example", RefreshPath: "/refresh",
		TalkRoomPath: "/joy/rooms", ChatPathTemplate: "/joy/chat/{room_id}", UserAgent: "joy-app/1",
		TokenCacheFile:            filepath.Join(dir, "joy-token.json"),
		RequestVerificationKeyRef: "secret/joy-verify", ArtistGroupUUID: "joy-artist",
	}}}
	if err := validateLINKSourceIsolation(cfg); err != nil {
		t.Fatalf("JOY token-cache-only source rejected: %v", err)
	}
}

func TestValidateLINKSourceIsolationRejectsCrossAppSharedIdentityState(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Config{StateDir: dir, CollectorSources: []config.CollectorSourceConfig{
		{
			Platform: "melink", AccountID: "me", Enabled: true,
			AccessTokenRef: "secret/access", RefreshTokenRef: "secret/me-refresh",
			RequestVerificationKeyRef: "secret/me-verify", ArtistGroupUUID: "me-artist",
			DeviceStateFile: filepath.Join(dir, "me-device.json"), TokenCacheFile: filepath.Join(dir, "me-token.json"),
		},
		{
			Platform: "joylink", AccountID: "joy", Enabled: true,
			APIBaseURL: "https://joy.example", AuthBaseURL: "https://joy-auth.example", RefreshPath: "/joy/token/refresh",
			TalkRoomPath: "/joy/rooms", ChatPathTemplate: "/joy/chat/{room_id}", UserAgent: "joy-app/1",
			AccessTokenRef: "secret/access", RefreshTokenRef: "secret/joy-refresh",
			RequestVerificationKeyRef: "secret/joy-verify", ArtistGroupUUID: "joy-artist",
			DeviceStateFile: filepath.Join(dir, "joy-device.json"), TokenCacheFile: filepath.Join(dir, "joy-token.json"),
		},
	}}
	if err := validateLINKSourceIsolation(cfg); err == nil || !strings.Contains(err.Error(), "access token") {
		t.Fatalf("error = %v", err)
	}
}

func TestValidateLINKSourceIsolationAcceptsSharedImplementationWithSeparateValues(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Config{StateDir: dir, CollectorSources: []config.CollectorSourceConfig{
		{
			Platform: "melink", AccountID: "me", Enabled: true,
			AccessTokenRef: "secret/me-access", RefreshTokenRef: "secret/me-refresh",
			RequestVerificationKeyRef: "secret/me-verify", ArtistGroupUUID: "me-artist",
			DeviceStateFile: filepath.Join(dir, "me-device.json"), TokenCacheFile: filepath.Join(dir, "me-token.json"),
		},
		{
			Platform: "joylink", AccountID: "joy", Enabled: true,
			APIBaseURL: "https://joy.example", AuthBaseURL: "https://joy-auth.example", RefreshPath: "/joy/token/refresh",
			TalkRoomPath: "/joy/rooms", ChatPathTemplate: "/joy/chat/{room_id}", UserAgent: "joy-app/1",
			AccessTokenRef: "secret/joy-access", RefreshTokenRef: "secret/joy-refresh",
			RequestVerificationKeyRef: "secret/joy-verify", ArtistGroupUUID: "joy-artist",
			DeviceStateFile: filepath.Join(dir, "joy-device.json"), TokenCacheFile: filepath.Join(dir, "joy-token.json"),
		},
	}}
	if err := validateLINKSourceIsolation(cfg); err != nil {
		t.Fatalf("validateLINKSourceIsolation: %v", err)
	}
}

func TestValidateLINKSourceIsolationAllowsSameAppSharedSessionRefs(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Config{StateDir: dir, CollectorSources: []config.CollectorSourceConfig{
		{
			Platform: "melink", AccountID: "me-one", Enabled: true,
			AccessTokenRef: "secret/me-access", RefreshTokenRef: "secret/me-refresh",
			RequestVerificationKeyRef: "secret/me-verify", ArtistGroupUUID: "me-artist-one",
			DeviceStateFile: filepath.Join(dir, "me-device.json"), TokenCacheFile: filepath.Join(dir, "me-token.json"),
		},
		{
			Platform: "melink", AccountID: "me-two", Enabled: true,
			AccessTokenRef: "secret/me-access", RefreshTokenRef: "secret/me-refresh",
			RequestVerificationKeyRef: "secret/me-verify", ArtistGroupUUID: "me-artist-two",
			DeviceStateFile: filepath.Join(dir, "me-device.json"), TokenCacheFile: filepath.Join(dir, "me-token.json"),
		},
	}}
	if err := validateLINKSourceIsolation(cfg); err != nil {
		t.Fatalf("same-app shared authenticated session should be allowed: %v", err)
	}
}

func TestValidateLINKSourceIsolationRequiresJOYRefreshPath(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Config{StateDir: dir, CollectorSources: []config.CollectorSourceConfig{{
		Platform: "joylink", AccountID: "joy", Enabled: true,
		APIBaseURL: "https://joy.example", AuthBaseURL: "https://joy-auth.example",
		TalkRoomPath: "/joy/rooms", ChatPathTemplate: "/joy/chat/{room_id}", UserAgent: "joy-app/1",
		AccessTokenRef: "secret/joy-access", RefreshTokenRef: "secret/joy-refresh",
		RequestVerificationKeyRef: "secret/joy-verify", ArtistGroupUUID: "joy-artist",
		DeviceStateFile: filepath.Join(dir, "joy-device.json"), TokenCacheFile: filepath.Join(dir, "joy-token.json"),
	}}}
	if err := validateLINKSourceIsolation(cfg); err == nil || !strings.Contains(err.Error(), "refresh_path") {
		t.Fatalf("error = %v", err)
	}
}

func TestValidateLINKSourceIsolationIncludesPausedManualReplaySource(t *testing.T) {
	cfg := config.Config{StateDir: t.TempDir(), CollectorSources: []config.CollectorSourceConfig{{
		Platform: "melink", AccountID: "me", Enabled: false, ManualReplay: true,
	}}}
	if err := validateLINKSourceIsolation(cfg); err == nil || !strings.Contains(err.Error(), "access token") {
		t.Fatalf("error = %v", err)
	}
}

func TestConfiguredRuntimeKeepsPausedManualReplaySource(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TGBOT_TEST_ME_ACCESS", "access")
	t.Setenv("TGBOT_TEST_ME_REFRESH", "refresh")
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
				Platform:        "melink",
				AccountID:       "talk-vault",
				RoomIDs:         []string{"43"},
				Enabled:         false,
				ManualReplay:    true,
				AccessTokenRef:  "env:TGBOT_TEST_ME_ACCESS",
				RefreshTokenRef: "env:TGBOT_TEST_ME_REFRESH",
				ArtistGroupUUID: "artist",
				DeviceStateFile: filepath.Join(dir, "device.json"),
				TokenCacheFile:  filepath.Join(dir, "tokens.json"),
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

func TestCachedLINKTokensOverrideConfiguredStaleRefs(t *testing.T) {
	access, refresh := mergeCachedLINKTokens("stale-access", "stale-refresh", melink.TokenPair{
		AccessToken:  "fresh-access",
		RefreshToken: "fresh-refresh",
	}, true)
	if access != "fresh-access" || refresh != "fresh-refresh" {
		t.Fatalf("merged tokens = %q/%q, want fresh cache values", access, refresh)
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
	if !strings.Contains(buildLINK, "Jitter: 0") {
		t.Fatal("LINK request limiter must not receive the multi-hour polling jitter")
	}
}

type bootstrapPlanner struct{}

func (bootstrapPlanner) Plan(task tasks.Task) (tasks.Task, error) { return task, nil }

type bootstrapSubmitter struct{}

func (bootstrapSubmitter) Submit(context.Context, tasks.Record) (tasks.Record, bool, error) {
	return tasks.Record{}, false, nil
}

var _ core.RecordSubmitter = bootstrapSubmitter{}
