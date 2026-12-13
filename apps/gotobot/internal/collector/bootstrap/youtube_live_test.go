package bootstrap

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"gotobot/internal/config"
)

func TestYouTubeLiveSourceRequiresExplicitTargetAndYTDLP(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<feed xmlns="http://www.w3.org/2005/Atom"/>`))
	}))
	defer server.Close()
	base := Config{Config: config.Config{YTDLPPath: "yt-dlp", CollectorPollInterval: 5 * time.Minute}, HTTPClient: server.Client()}
	build := func(source config.CollectorSourceConfig, cfg Config) error {
		_, _, cleanup, err := buildSource(context.Background(), cfg, source, nil, nil, nil, nil, "")
		if cleanup != nil {
			cleanup()
		}
		return err
	}

	if err := build(config.CollectorSourceConfig{Platform: "youtube", AccountID: "creator", MonitorLive: true}, base); err == nil || err.Error() != "monitor_live requires an explicit YouTube channel target_url" {
		t.Fatalf("live opt-in without target_url error = %v", err)
	}

	withTarget := config.CollectorSourceConfig{Platform: "youtube", AccountID: "creator", TargetURL: "https://www.youtube.com/@creator", MonitorLive: true}
	withoutYTDLP := base
	withoutYTDLP.Config.YTDLPPath = ""
	if err := build(withTarget, withoutYTDLP); err == nil || err.Error() != "monitor_live requires yt_dlp_path" {
		t.Fatalf("live opt-in without yt_dlp_path error = %v", err)
	}

	collector, schedule, cleanup, err := buildSource(context.Background(), base, withTarget, nil, nil, nil, nil, "")
	if err != nil {
		t.Fatalf("valid explicit live source did not build: %v", err)
	}
	if cleanup != nil {
		cleanup()
	}
	if collector == nil || schedule.interval != 10*time.Minute {
		t.Fatalf("live source/schedule = %T / %#v", collector, schedule)
	}
}
