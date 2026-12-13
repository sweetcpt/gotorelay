package bootstrap

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"gotobot/internal/config"
)

func TestConfiguredInstagramStoriesOnlyKeepsSourceEnabledGate(t *testing.T) {
	cases := []struct {
		name           string
		enabled        bool
		manualReplay   bool
		includeStory   bool
		wantConfigured int
		wantPaused     int
	}{
		{"disabled_legacy_false", false, false, false, 0, 0},
		{"disabled_legacy_true", false, false, true, 0, 0},
		{"paused_manual_replay", false, true, false, 1, 1},
		{"enabled_legacy_false", true, false, false, 1, 0},
		{"enabled_legacy_true", true, false, true, 1, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			runtime, _, err := NewConfiguredRuntime(context.Background(), Config{
				Config: config.Config{
					StateDir:             dir,
					CollectorStateFile:   filepath.Join(dir, "collector-state.json"),
					CollectorArchiveFile: filepath.Join(dir, "collector-archive.json"),
					CollectorMediaDir:    filepath.Join(dir, "collector-media"),
					// Construction only: no real command or network request is run.
					GalleryDLPath: "unused-gallery-dl-fixture",
					CollectorSources: []config.CollectorSourceConfig{{
						Platform: "instagram", AccountID: "Creator",
						Enabled: tc.enabled, ManualReplay: tc.manualReplay, IncludeStory: tc.includeStory,
					}},
				},
				Planner: bootstrapPlanner{}, Submitter: bootstrapSubmitter{},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer runtime.Close()
			keys := runtime.SourceKeys()
			if len(keys) != tc.wantConfigured || (len(keys) > 0 && keys[0] != "instagram:creator") {
				t.Fatalf("source scheduling gate changed: %#v", keys)
			}
			paused := runtime.PausedSourceKeys()
			if len(paused) != tc.wantPaused || (len(paused) > 0 && paused[0] != "instagram:creator") {
				t.Fatalf("paused source became active: %#v", paused)
			}
		})
	}
}

func TestInstagramStreamSupervisorPreservesIndependentProductionCycles(t *testing.T) {
	for _, tc := range []struct {
		name     string
		streams  []string
		interval time.Duration
	}{
		{"legacy_story_default", nil, 6 * time.Hour},
		{"feed_reels_only", []string{"feed_reels"}, 12 * time.Hour},
		{"stories_and_feed_reels", []string{"stories", "feed_reels"}, 6 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			schedule := sourceScheduleFor(config.Config{}, config.CollectorSourceConfig{Platform: "instagram", InstagramStreams: tc.streams})
			if schedule.interval != tc.interval || schedule.jitter != tc.interval {
				t.Fatalf("supervisor interval = %s ± %s; want %s ± %s", schedule.interval, schedule.jitter, tc.interval, tc.interval)
			}
		})
	}
}

func TestConfiguredSocialStableNumericIDRequiresExplicitProfileURL(t *testing.T) {
	for _, platform := range []string{"x", "instagram"} {
		for _, tc := range []struct {
			name            string
			enabled, replay bool
			profile         string
			wantError       bool
			wantConfigured  int
		}{
			{"enabled_missing", true, false, "", true, 0},
			{"enabled_blank", true, false, "   ", true, 0},
			{"disabled_not_constructed", false, false, "", false, 0},
			{"manual_replay_missing", false, true, "", true, 0},
			{"explicit_profile", true, false, "profile", false, 1},
		} {
			t.Run(platform+"/"+tc.name, func(t *testing.T) {
				dir := t.TempDir()
				profile := tc.profile
				if profile == "profile" {
					profile = "https://x.com/creator"
					if platform == "instagram" {
						profile = "https://www.instagram.com/creator/"
					}
				}
				runtime, _, err := NewConfiguredRuntime(context.Background(), Config{
					Config: config.Config{
						StateDir: dir, CollectorStateFile: filepath.Join(dir, "state.json"),
						CollectorArchiveFile: filepath.Join(dir, "archive.json"), CollectorMediaDir: filepath.Join(dir, "media"),
						GalleryDLPath: "unused-gallery-dl-fixture",
						CollectorSources: []config.CollectorSourceConfig{{
							Platform: platform, AccountID: "1234567890123456789", TargetURL: profile,
							Enabled: tc.enabled, ManualReplay: tc.replay,
						}},
					}, Planner: bootstrapPlanner{}, Submitter: bootstrapSubmitter{},
				})
				if (err != nil) != tc.wantError {
					t.Fatalf("configuration error=%v wantError=%v", err, tc.wantError)
				}
				if err == nil {
					defer runtime.Close()
					if len(runtime.SourceKeys()) != tc.wantConfigured {
						t.Fatalf("unexpected constructed source count: %#v", runtime.SourceKeys())
					}
				}
			})
		}
	}
}
