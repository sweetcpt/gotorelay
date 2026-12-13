package tiktoklive

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"gotobot/internal/collector"
)

type fakeSessionController struct {
	ensured []StreamInfo
	stopped []string
}

func (f *fakeSessionController) Ensure(info StreamInfo) error {
	f.ensured = append(f.ensured, info)
	return nil
}
func (f *fakeSessionController) Stop(accountID, liveID string) {
	f.stopped = append(f.stopped, accountID+":"+liveID)
}

func TestLiveCollectorStartsRecordingWithoutCreatingLiveStartTask(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"is_live": true, "live_id": "live-1", "stream_url": "https://stream.invalid/live.m3u8", "title": "Live",
		})
	}))
	defer server.Close()
	controller := &fakeSessionController{}
	collector, err := NewCollector(CollectorConfig{AccountID: "Creator", RoomID: "room", StatusURL: server.URL, HTTPClient: server.Client(), SessionController: controller})
	if err != nil {
		t.Fatalf("NewCollector: %v", err)
	}
	result, err := collector.Fetch(context.Background(), collectors.CollectorState{})
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if len(result.Posts) != 0 || len(controller.ensured) != 1 || controller.ensured[0].LiveID != "live-1" {
		t.Fatalf("result=%#v controller=%#v", result, controller)
	}
}

func TestLiveCollectorStopsActiveRecordingWhenSourceGoesOffline(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"is_live": false})
	}))
	defer server.Close()
	controller := &fakeSessionController{}
	collector, err := NewCollector(CollectorConfig{AccountID: "creator", RoomID: "room", StatusURL: server.URL, HTTPClient: server.Client(), SessionController: controller})
	if err != nil {
		t.Fatalf("NewCollector: %v", err)
	}
	cursor := encodeLiveCursor(liveCursor{LiveID: "live-1", WasLive: true})
	if _, err := collector.Fetch(context.Background(), collectors.CollectorState{Cursor: cursor, BaselineReady: true}); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if len(controller.stopped) != 1 || controller.stopped[0] != "creator:live-1" {
		t.Fatalf("stopped=%#v", controller.stopped)
	}
}

func TestCollectorStopsPreviousSessionWhenLiveIDChanges(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"is_live":true,"live_id":"live-new","stream_url":"https://media.invalid/new.m3u8"}`))
	}))
	defer server.Close()
	controller := &fakeSessionController{}
	collector, err := NewCollector(CollectorConfig{AccountID: "creator", RoomID: "room", StatusURL: server.URL, HTTPClient: server.Client(), SessionController: controller})
	if err != nil {
		t.Fatalf("NewCollector: %v", err)
	}
	previous := encodeLiveCursor(liveCursor{LiveID: "live-old", WasLive: true, Reminded: true})
	if _, err := collector.Fetch(context.Background(), collectors.CollectorState{Cursor: previous, BaselineReady: true}); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if len(controller.stopped) != 1 || controller.stopped[0] != "creator:live-old" {
		t.Fatalf("stopped = %#v", controller.stopped)
	}
	if len(controller.ensured) != 1 || controller.ensured[0].LiveID != "live-new" {
		t.Fatalf("ensured = %#v", controller.ensured)
	}
}
