package bootstrap

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"gotobot/internal/config"
)

func TestConfiguredTikTokCookieMissingFailsPollOnly(t *testing.T) {
	t.Run("global", func(t *testing.T) { checkConfiguredTikTokCookieMissingFailsPollOnly(t, false) })
	t.Run("source", func(t *testing.T) { checkConfiguredTikTokCookieMissingFailsPollOnly(t, true) })
}

func checkConfiguredTikTokCookieMissingFailsPollOnly(t *testing.T, sourceOverride bool) {
	t.Helper()
	dir := t.TempDir()
	cfg := Config{
		Config: config.Config{
			CollectorStateFile:   filepath.Join(dir, "collector-state.json"),
			CollectorArchiveFile: filepath.Join(dir, "collector-archive.json"),
			CollectorMediaDir:    filepath.Join(dir, "media"),
			TikTokCookies:        filepath.Join(dir, "missing-cookie.txt"),
			YTDLPPath:            filepath.Join(dir, "must-not-run"),
			CollectorSources: []config.CollectorSourceConfig{
				{Platform: "tiktok", AccountID: "creator", Enabled: true},
				{Platform: "youtube", AccountID: "other", Enabled: true},
			},
		},
		Planner: bootstrapPlanner{}, Submitter: bootstrapSubmitter{},
	}
	if sourceOverride {
		cfg.Config.CollectorSources[0].CookieRef = cfg.Config.TikTokCookies
		cfg.Config.TikTokCookies = ""
	}
	runtime, _, err := NewConfiguredRuntime(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	if keys := runtime.SourceKeys(); len(keys) != 2 {
		t.Fatalf("expected both sources to initialize, got %v", keys)
	}
	report := runtime.RunOneBySource(context.Background(), "tiktok:creator")
	if report.Error == nil || !strings.Contains(report.Error.Error(), "TikTok cookie file is unavailable") {
		t.Fatalf("expected a cookie error before invoking yt-dlp, got %v", report.Error)
	}
}
