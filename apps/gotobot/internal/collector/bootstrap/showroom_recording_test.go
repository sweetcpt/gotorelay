package bootstrap

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gotobot/internal/config"
	"gotobot/internal/media"
)

type bootstrapShowroomRecorder struct {
	started chan media.StreamlinkRequest
}

func (r bootstrapShowroomRecorder) Record(_ context.Context, req media.StreamlinkRequest) (media.CompletedRecording, error) {
	r.started <- req
	return media.CompletedRecording{Site: req.Site, Account: req.Account, ContentID: req.ContentID, Path: filepath.Join("fixture", "recording.ts"), Size: 1, SHA256: "fixture"}, nil
}

func TestConfiguredShowroomRecorderIsInjectedWithoutReplacingLegacyPath(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"is_onlive":true,"live_id":"live-7","title":"Live"}`))
	}))
	defer server.Close()
	dir := t.TempDir()
	started := make(chan media.StreamlinkRequest, 1)
	runtime, _, err := NewConfiguredRuntime(context.Background(), Config{
		Config: config.Config{
			CollectorStateFile: filepath.Join(dir, "state.json"), CollectorArchiveFile: filepath.Join(dir, "archive.json"), CollectorMediaDir: filepath.Join(dir, "media"),
			CollectorSources: []config.CollectorSourceConfig{{Platform: "showroom", AccountID: "room-7", RoomID: "room-7", TargetURL: "https://www.showroom-live.com/r/room-7", StatusURL: server.URL, Enabled: true}},
		},
		Planner: bootstrapPlanner{}, Submitter: bootstrapSubmitter{}, ShowroomRecorder: bootstrapShowroomRecorder{started: started},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	report := runtime.RunOneBySource(context.Background(), "showroom:room-7")
	if report.Error != nil {
		t.Fatalf("baseline showroom poll: %v", report.Error)
	}
	select {
	case req := <-started:
		if req.Site != "showroom" || req.Account != "room-7" || req.ContentID != "live-7" || req.URL != "https://www.showroom-live.com/r/room-7" {
			t.Fatalf("recording request = %#v", req)
		}
	case <-time.After(time.Second):
		t.Fatal("configured Showroom recorder was not invoked")
	}
}

func TestConfiguredRuntimeRejectsDuplicateNativeAccountSchedules(t *testing.T) {
	dir := t.TempDir()
	source := config.CollectorSourceConfig{Platform: "showroom", AccountID: "room-7", RoomID: "room-7", TargetURL: "https://www.showroom-live.com/r/room-7", StatusURL: "https://example.test/status", Enabled: true}
	replayOnly := source
	replayOnly.Enabled, replayOnly.ManualReplay = false, true
	runtime, _, err := NewConfiguredRuntime(t.Context(), Config{
		Config: config.Config{
			CollectorStateFile: filepath.Join(dir, "state.json"), CollectorArchiveFile: filepath.Join(dir, "archive.json"), CollectorMediaDir: filepath.Join(dir, "media"),
			CollectorSources: []config.CollectorSourceConfig{source, replayOnly},
		},
		Planner: bootstrapPlanner{}, Submitter: bootstrapSubmitter{},
	})
	if runtime != nil || err == nil || !strings.Contains(err.Error(), "duplicate native collector account") {
		t.Fatalf("duplicate schedules returned runtime=%v, error=%v", runtime != nil, err)
	}
}
