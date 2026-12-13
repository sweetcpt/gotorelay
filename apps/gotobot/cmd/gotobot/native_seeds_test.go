package main

import (
	"context"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"gotobot/internal/collector"
	"gotobot/internal/config"
	"gotobot/internal/server/ops"
)

type stubCollector struct {
	key string
}

func (s stubCollector) SourceKey() string { return s.key }

func (s stubCollector) Fetch(context.Context, collectors.CollectorState) (collectors.FetchResult, error) {
	return collectors.FetchResult{}, nil
}

func TestPublicSourcePreservesStartDateAndUnpausesTikTokRuntime(t *testing.T) {
	dir := t.TempDir()
	registry := ops.NewSourceRegistry(ops.RegistryOptions{Path: filepath.Join(dir, "source-registry.json")})
	if _, err := registry.Create(ops.Source{
		Platform:    "tiktok",
		AccountID:   "demo_creator_1",
		DisplayName: "示例成员13",
		TargetURL:   "https://www.tiktok.com/@demo_creator_1",
		StartDate:   "20260108",
		Enabled:     true,
	}); err != nil {
		t.Fatalf("registry.Create: %v", err)
	}

	store, err := collectors.NewStateStore(filepath.Join(dir, "collector-state.json"))
	if err != nil {
		t.Fatalf("NewStateStore: %v", err)
	}
	runtime := collectors.NewRuntime(store, collectors.RetryPolicy{}, time.Now, collectors.RuntimeSchedule{
		Collector: stubCollector{key: "tiktok:demo_creator_1"},
		Paused:    false,
	})
	d := ops.NewDashboard(nil, "")
	d.SetSourceRegistry(registry)
	d.SetCollectorRuntime(runtime)
	d.SetNativeSourceSeeds([]ops.Source{
		{
			Platform:  "tiktok",
			AccountID: "demo_creator_1",
			TargetURL: "https://www.tiktok.com/@demo_creator_1",
			StartDate: "20260108",
			Enabled:   true,
		},
	})
	d.AttachCollectorSourceControl()

	if paused := runtime.PausedSourceKeys(); len(paused) != 0 {
		t.Fatalf("PausedSourceKeys = %#v, want empty", paused)
	}
}

type nativeSeedsTestCollector struct {
	key  string
	runs *atomic.Int32
}

func (c nativeSeedsTestCollector) SourceKey() string { return c.key }
func (c nativeSeedsTestCollector) Fetch(context.Context, collectors.CollectorState) (collectors.FetchResult, error) {
	c.runs.Add(1)
	return collectors.FetchResult{}, nil
}

type nopPostHandler struct{}

func (nopPostHandler) Handle(context.Context, collectors.CollectedPost, bool) error { return nil }

func TestBuildNativeSourceSeedsPreservesStartDateAndOperationalFields(t *testing.T) {
	cfg := []config.CollectorSourceConfig{
		{
			Platform:  "tiktok",
			AccountID: " demo_creator_1 ",
			TargetURL: " https://www.tiktok.com/@demo_creator_1 ",
			StartDate: " 20260108 ",
			Enabled:   true,
		},
		{
			Platform:  "x",
			AccountID: "123456789012",
			TargetURL: "https://x.com/alice",
			StartDate: " 2026-11-25T12:00:00Z ",
			Enabled:   true,
		},
		{
			Platform:         "instagram",
			AccountID:        " @Alice ",
			InstagramStreams: []string{"stories", "feed_reels"},
			Enabled:          true,
		},
		{
			Platform:    "youtube",
			AccountID:   "UC1234567890123456789012",
			TargetURL:   "https://www.youtube.com/channel/UC1234567890123456789012",
			MonitorLive: true,
			Enabled:     true,
		},
		{
			Platform:  "melink",
			AccountID: "talk-vault",
			RoomIDs:   []string{" 43 ", "", "44"},
			Enabled:   true,
		},
		{
			Platform:   "showroom",
			RoomID:     "myroom",
			StatusURL:  " https://showroom.example/api ",
			StatusPath: " /status ",
			Enabled:    false,
		},
		{
			Platform:   "tiktoklive",
			AccountID:  "liveacct",
			RoomID:     "999",
			StatusURL:  "https://live.example/status",
			StatusPath: "/check",
			Enabled:    true,
		},
	}

	seeds, ytLive, igStreams := buildNativeSourceSeeds(cfg)

	if len(seeds) != 8 {
		t.Fatalf("len(seeds) = %d, want 8: %#v", len(seeds), seeds)
	}
	if seeds[0].Platform != "tiktok" || seeds[0].AccountID != "demo_creator_1" ||
		seeds[0].TargetURL != "https://www.tiktok.com/@demo_creator_1" ||
		seeds[0].StartDate != "20260108" || !seeds[0].Enabled {
		t.Fatalf("tiktok seed mismatch: %#v", seeds[0])
	}
	if seeds[1].Platform != "x" || seeds[1].AccountID != "123456789012" ||
		seeds[1].TargetURL != "https://x.com/alice" ||
		seeds[1].StartDate != "2026-11-25T12:00:00Z" || !seeds[1].Enabled {
		t.Fatalf("x seed mismatch: %#v", seeds[1])
	}
	if seeds[4].Platform != "melink" || seeds[4].AccountID != "43" || seeds[4].RoomID != "43" ||
		seeds[5].AccountID != "44" || seeds[5].RoomID != "44" {
		t.Fatalf("melink room seeds mismatch: %#v %#v", seeds[4], seeds[5])
	}
	if seeds[6].Platform != "showroom" || seeds[6].AccountID != "myroom" || seeds[6].RoomID != "myroom" ||
		seeds[6].StatusURL != "https://showroom.example/api" || seeds[6].StatusPath != "/status" || seeds[6].Enabled {
		t.Fatalf("showroom seed mismatch: %#v", seeds[6])
	}
	if seeds[7].Platform != "tiktoklive" || seeds[7].AccountID != "liveacct" || seeds[7].RoomID != "999" ||
		seeds[7].StatusURL != "https://live.example/status" || seeds[7].StatusPath != "/check" {
		t.Fatalf("tiktoklive seed mismatch: %#v", seeds[7])
	}
	if len(ytLive) != 1 || ytLive[0].AccountID != "UC1234567890123456789012" {
		t.Fatalf("ytLive = %#v", ytLive)
	}
	if !reflect.DeepEqual(igStreams["Alice"], []string{"stories", "feed_reels"}) {
		t.Fatalf("igStreams = %#v", igStreams)
	}
}

func TestBuildNativeSourceSeedsPropagatesTikTokStartDateIntoRegistryAndRuntime(t *testing.T) {
	dir := t.TempDir()
	registry, err := ops.OpenSourceRegistry(filepath.Join(dir, "sources.json"), ops.RegistryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	state, err := collectors.NewStateStore(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	runs := &atomic.Int32{}
	runtime := collectors.NewRuntime(state, collectors.RetryPolicy{}, time.Now,
		collectors.RuntimeSchedule{Collector: nativeSeedsTestCollector{key: "tiktok:demo_creator_1", runs: runs}})
	runtime.SetHandler(nopPostHandler{})

	dashboard := ops.NewDashboard(nil, "")
	dashboard.SetSourceRegistry(registry)
	dashboard.SetCollectorRuntime(runtime)

	seeds, ytLive, igStreams := buildNativeSourceSeeds([]config.CollectorSourceConfig{{
		Platform:  "tiktok",
		AccountID: "demo_creator_1",
		TargetURL: "https://www.tiktok.com/@demo_creator_1",
		StartDate: "20260108",
		Enabled:   true,
	}})
	report := dashboard.SetNativeSourceSeeds(seeds)
	dashboard.SetNativeYouTubeLiveSources(ytLive)
	dashboard.SetNativeInstagramStreams(igStreams)
	dashboard.AttachCollectorSourceControl()

	if report.Imported != 1 || report.Skipped != 0 || len(report.Errors) != 0 {
		t.Fatalf("SetNativeSourceSeeds report = %#v", report)
	}
	registered := registry.List()
	if len(registered) != 1 || registered[0].StartDate != "20260108" {
		t.Fatalf("registered TikTok source lost StartDate: %#v", registered)
	}
	if res := runtime.RunOneBySource(context.Background(), "tiktok:demo_creator_1"); res.Error != nil || runs.Load() != 1 {
		t.Fatalf("TikTok collector blocked by config mismatch: report=%#v err=%v runs=%d", res, res.Error, runs.Load())
	}
}
