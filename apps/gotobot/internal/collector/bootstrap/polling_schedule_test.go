package bootstrap

import (
	"testing"
	"time"

	"gotobot/internal/config"
)

func TestLINKSourcesDefaultToThirtyFiveMinutesWithoutJitter(t *testing.T) {
	for _, platform := range []string{"joylink", "melink"} {
		schedule := sourceScheduleFor(config.Config{CollectorPollInterval: 5 * time.Minute, CollectorJitter: time.Minute}, config.CollectorSourceConfig{Platform: platform})
		if schedule.interval != 35*time.Minute || schedule.jitter != 0 {
			t.Fatalf("%s schedule = %#v", platform, schedule)
		}
	}
}

func TestLINKSourceKeepsExplicitInterval(t *testing.T) {
	schedule := sourceScheduleFor(config.Config{CollectorPollInterval: 5 * time.Minute, CollectorJitter: time.Minute}, config.CollectorSourceConfig{
		Platform: "melink", PollInterval: 35 * time.Minute,
	})
	if schedule.interval != 35*time.Minute || schedule.jitter != 0 {
		t.Fatalf("explicit LINK schedule = %#v", schedule)
	}
}

func TestYouTubeLiveOptInUsesTenMinuteScheduleButLegacyYouTubeDefaultsStayUnchanged(t *testing.T) {
	global := config.Config{CollectorPollInterval: 5 * time.Minute, CollectorJitter: time.Minute}
	legacy := sourceScheduleFor(global, config.CollectorSourceConfig{Platform: "youtube"})
	if legacy.interval != 5*time.Minute || legacy.jitter != time.Minute {
		t.Fatalf("legacy YouTube schedule changed: %#v", legacy)
	}
	live := sourceScheduleFor(global, config.CollectorSourceConfig{Platform: "youtube", MonitorLive: true})
	if live.interval != 10*time.Minute || live.jitter != time.Minute {
		t.Fatalf("YouTube live schedule = %#v", live)
	}
}
