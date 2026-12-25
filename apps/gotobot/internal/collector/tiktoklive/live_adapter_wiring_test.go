package tiktoklive

import (
	"context"
	"testing"
	"time"

	"gotobot/internal/collector"
	"gotobot/internal/media"
)

type fakeLiveAdapter struct {
	platform string
	result   media.LiveProbeResult
	err      error
}

func (f fakeLiveAdapter) Platform() string { return f.platform }
func (f fakeLiveAdapter) Probe(_ context.Context, _ string) (media.LiveProbeResult, error) {
	return f.result, f.err
}

type spySessionController struct {
	ensured []StreamInfo
	stopped []string
}

func (s *spySessionController) Ensure(info StreamInfo) error {
	s.ensured = append(s.ensured, info)
	return nil
}

func (s *spySessionController) Stop(_, liveID string) {
	s.stopped = append(s.stopped, liveID)
}

func TestLiveCollectorWithAdapterEndToEndLifecycle(t *testing.T) {
	for _, platform := range []string{"youtubelive", "tiktoklive", "instagramlive"} {
		spy := &spySessionController{}
		adapter := fakeLiveAdapter{
			platform: platform,
			result: media.LiveProbeResult{
				Platform:  platform,
				IsLive:    true,
				LiveID:    "live-101",
				Title:     "Test Broadcast",
				StreamURL: "https://stream.example.invalid/live.m3u8",
				StartedAt: time.Date(2026, 12, 23, 3, 0, 0, 0, time.UTC),
			},
		}
		col, err := NewCollector(CollectorConfig{
			Platform:          platform,
			AccountID:         "demo_user",
			TargetURL:         "https://example.invalid/@demo_user/live",
			LiveAdapter:       adapter,
			SessionController: spy,
		})
		if err != nil {
			t.Fatalf("%s NewCollector: %v", platform, err)
		}
		if got := col.SourceKey(); got != platform+":demo_user" {
			t.Fatalf("%s SourceKey = %q", platform, got)
		}
		res, err := col.Fetch(context.Background(), collectors.CollectorState{})
		if err != nil {
			t.Fatalf("%s Fetch live: %v", platform, err)
		}
		if len(spy.ensured) != 1 || spy.ensured[0].LiveID != "live-101" {
			t.Fatalf("%s expected Ensure(live-101), got %+v", platform, spy.ensured)
		}
		// Now transition offline and verify Stop is invoked.
		col.adapter = fakeLiveAdapter{platform: platform, result: media.LiveProbeResult{Platform: platform, IsLive: false}}
		if _, err := col.Fetch(context.Background(), collectors.CollectorState{Cursor: res.Cursor}); err != nil {
			t.Fatalf("%s Fetch offline: %v", platform, err)
		}
		if len(spy.stopped) != 1 || spy.stopped[0] != "live-101" {
			t.Fatalf("%s expected Stop(live-101), got %+v", platform, spy.stopped)
		}
	}
}
