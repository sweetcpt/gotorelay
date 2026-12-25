package ops

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// ---- synthetic fixtures (independent SHOWROOM / Streamlink sources) ----

type fixtureShowroomOverview struct{ overview ShowroomOverview }

func (f fixtureShowroomOverview) Read() ShowroomOverview { return f.overview }

type fixtureShowroomDelivery struct{ overview ShowroomDeliveryOverview }

func (f fixtureShowroomDelivery) Read() ShowroomDeliveryOverview { return f.overview }

type fixtureRecorderRooms struct {
	rooms []string
	err   error
}

func (f fixtureRecorderRooms) ReadRecorderRooms() ([]string, error) { return f.rooms, f.err }

type fixtureShowroomIntegration struct {
	cfg ShowroomBilibiliConfig
	err error
}

func (f fixtureShowroomIntegration) Read() (ShowroomBilibiliConfig, error) { return f.cfg, f.err }

type fixtureStreamlink struct {
	view StreamlinkConfigView
	err  error
}

func (f fixtureStreamlink) Read() (StreamlinkConfigView, error) { return f.view, f.err }

func recordingFixture() RecordingStores {
	now := fixedNow()
	return RecordingStores{
		ShowroomOverview: fixtureShowroomOverview{overview: ShowroomOverview{
			Status:    "ready",
			UpdatedAt: now.Add(-2 * time.Minute),
			Rooms: []ShowroomRoom{
				{RoomKey: "JOY_SECRET_ROOM_1", DisplayName: "成员 A / token=abc", State: "recording", LastResult: "downloaded",
					LastDownloadAt: now.Add(-5 * time.Minute),
					Downloads:      []ShowroomDownload{{FinishedAt: now.Add(-5 * time.Minute), Result: "success"}},
					Events:         []ShowroomEvent{{At: now, Kind: "heartbeat"}}},
			},
		}},
		ShowroomDelivery: fixtureShowroomDelivery{overview: ShowroomDeliveryOverview{
			Status:    "ready",
			UpdatedAt: now.Add(-3 * time.Minute),
			Items: []ShowroomDeliveryItem{
				{FileName: "rec_2026_secret.mp4", RecordedAt: "2026-11-24", CurrentStage: "telegram", BlockedChannel: "openlist",
					Bilibili: ShowroomDeliveryChannel{Status: "success", TotalParts: 3, CompletedParts: 3, Finalized: true},
					Telegram: ShowroomDeliveryChannel{Status: "uploading", TotalParts: 10, CompletedParts: 4, ErrorCode: "timeout"},
					OpenList: ShowroomDeliveryChannel{Status: "blocked", ErrorCode: "credential_missing"}},
			},
		}},
		RecorderRooms: fixtureRecorderRooms{rooms: []string{"JOY_SECRET_ROOM_1", "JOY_SECRET_ROOM_2"}},
		ShowroomIntegration: fixtureShowroomIntegration{cfg: ShowroomBilibiliConfig{
			Enabled: true, RoomCount: 2, UpdatedAt: now.Add(-10 * time.Second),
		}},
		Streamlink: fixtureStreamlink{view: StreamlinkConfigView{
			Enabled: true, PollIntervalSeconds: 30, MaxConcurrent: 2,
			UpdatedAt: now.Add(-1 * time.Minute),
			Targets: []StreamlinkTarget{
				{ID: "sl-secret-1", DisplayName: "SL 目标 A", Enabled: true, URL: "https://secret.example/live?token=leak", AuthProfile: "secret-profile"},
				{ID: "sl-secret-2", DisplayName: "SL 目标 B", Enabled: false},
			},
			Status: StreamlinkStatus{
				Version: 1, UpdatedAt: now.Add(-2 * time.Minute),
				Targets: map[string]StreamlinkTargetStatus{
					"sl-secret-1": {TargetID: "sl-secret-1", State: "waiting_or_recording", PID: 12345, LastCheckedAt: now.Add(-2 * time.Minute),
						LastError: "token=secret", SourceDisposition: "caller_may_delete", CleanupState: "cleanup_pending"},
					"sl-secret-2": {TargetID: "sl-secret-2", State: "stopped", LastFinishedAt: now.Add(-20 * time.Minute)},
				},
			},
		}},
		Now:       fixedNow,
		CursorKey: "fixture-key-not-a-real-secret",
	}
}

// ---- configured rooms ----

func TestRecordingConfiguredRooms_AliasedAndBounded(t *testing.T) {
	r := NewRecordingReader(recordingFixture())
	env, page, err := r.ListConfiguredShowroomRooms(context.Background(), "", 1)
	if err != nil {
		t.Fatal(err)
	}
	if env.Freshness != MCPFreshUnknown {
		t.Fatalf("config-only read must be unknown freshness, got %s", env.Freshness)
	}
	if page.Total != 2 || len(page.Items.([]string)) != 1 || page.NextCursor == "" {
		t.Fatalf("paging mismatch: %+v", page)
	}
	blob, _ := json.Marshal(page)
	if strings.Contains(string(blob), "JOY_SECRET_ROOM_1") || strings.Contains(string(blob), "JOY_SECRET_ROOM_2") {
		t.Fatalf("raw room key leaked: %s", blob)
	}
}

func TestRecordingConfiguredRooms_ErrorPropagates(t *testing.T) {
	stores := recordingFixture()
	stores.RecorderRooms = fixtureRecorderRooms{err: errors.New("config unavailable")}
	r := NewRecordingReader(stores)
	if _, _, err := r.ListConfiguredShowroomRooms(context.Background(), "", 0); err == nil {
		t.Fatal("expected error when config store fails")
	}
}

// ---- showroom observations: recording != live ----

func TestRecordingShowroomRooms_RecordingIsNotLive(t *testing.T) {
	r := NewRecordingReader(recordingFixture())
	env, page, err := r.ListShowroomRooms(context.Background(), "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if env.Freshness != MCPFreshCurrent {
		t.Fatalf("freshness want current, got %s", env.Freshness)
	}
	items := page.Items.([]ShowroomRoomView)
	if len(items) != 1 {
		t.Fatalf("want 1 room, got %d", len(items))
	}
	if items[0].State != "recording" {
		t.Fatalf("recorder state should be preserved, got %q", items[0].State)
	}
	if items[0].LiveState != "unknown" {
		t.Fatalf("recording must not imply live; got %q", items[0].LiveState)
	}
	blob, _ := json.Marshal(items)
	for _, leak := range []string{"JOY_SECRET_ROOM_1", "token=abc", "secret"} {
		if strings.Contains(string(blob), leak) {
			t.Fatalf("leaked %q: %s", leak, blob)
		}
	}
}

func TestRecordingShowroomRooms_StaleProjection(t *testing.T) {
	stores := recordingFixture()
	old := fixedNow().Add(-mcpStaleAfter - time.Minute)
	ov := stores.ShowroomOverview.(fixtureShowroomOverview)
	ov.overview.Status = "ready"
	ov.overview.UpdatedAt = old
	stores.ShowroomOverview = ov
	r := NewRecordingReader(stores)
	env, _, err := r.ListShowroomRooms(context.Background(), "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if env.Freshness != MCPFreshStale {
		t.Fatalf("old updated_at must be stale, got %s", env.Freshness)
	}
}

// ---- showroom deliveries: no file name / path ----

func TestRecordingShowroomDeliveries_NoFileNameOrPath(t *testing.T) {
	r := NewRecordingReader(recordingFixture())
	env, page, err := r.ListShowroomDeliveries(context.Background(), "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if env.Freshness != MCPFreshCurrent {
		t.Fatalf("freshness want current, got %s", env.Freshness)
	}
	items := page.Items.([]ShowroomDeliveryView)
	if len(items) != 1 {
		t.Fatalf("want 1 delivery, got %d", len(items))
	}
	if len(items[0].Channels) != 3 {
		t.Fatalf("want 3 channels, got %d", len(items[0].Channels))
	}
	if items[0].Channels["telegram"].SafeErrorCode != "timeout" {
		t.Fatalf("safe error code should be preserved: %+v", items[0].Channels["telegram"])
	}
	blob, _ := json.Marshal(items)
	for _, leak := range []string{"rec_2026_secret.mp4", ".mp4", "/", "https://"} {
		if strings.Contains(string(blob), leak) {
			t.Fatalf("leaked %q in delivery view: %s", leak, blob)
		}
	}
}

// ---- streamlink: independent source, no URL/PID/profile ----

func TestRecordingStreamlink_IndependentAndRedacted(t *testing.T) {
	r := NewRecordingReader(recordingFixture())
	env, page, err := r.ListStreamlinkTargets(context.Background(), "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if env.Freshness != MCPFreshCurrent {
		t.Fatalf("freshness want current, got %s", env.Freshness)
	}
	items := page.Items.([]StreamlinkTargetView)
	if len(items) != 2 {
		t.Fatalf("want 2 streamlink targets, got %d", len(items))
	}
	var first StreamlinkTargetView
	for _, v := range items {
		if v.State == "waiting_or_recording" {
			first = v
		}
	}
	if first.TargetAlias == "" || first.LiveState != "unknown" || !first.HasPID {
		t.Fatalf("unexpected streamlink projection: %+v", first)
	}
	blob, _ := json.Marshal(items)
	for _, leak := range []string{"secret.example", "token=leak", "secret-profile", "sl-secret-1", "12345", "token=secret"} {
		if strings.Contains(string(blob), leak) {
			t.Fatalf("leaked %q in streamlink view: %s", leak, blob)
		}
	}
}

func TestRecordingStreamlink_DoesNotUseShowroomData(t *testing.T) {
	// Remove every SHOWROOM source. Streamlink must still return its own data.
	stores := recordingFixture()
	stores.ShowroomOverview = nil
	stores.ShowroomDelivery = nil
	stores.RecorderRooms = nil
	stores.ShowroomIntegration = nil
	r := NewRecordingReader(stores)
	_, page, err := r.ListStreamlinkTargets(context.Background(), "", 0)
	if err != nil {
		t.Fatalf("streamlink should be independent from SHOWROOM stores: %v", err)
	}
	if len(page.Items.([]StreamlinkTargetView)) != 2 {
		t.Fatalf("streamlink lost its own targets: %+v", page)
	}
}

// ---- integration summary ----

func TestRecordingIntegrationSummary_Safe(t *testing.T) {
	r := NewRecordingReader(recordingFixture())
	env, view, err := r.ShowroomIntegrationSummary(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !view.Enabled || view.RoomCount != 2 || env.Freshness != MCPFreshCurrent {
		t.Fatalf("unexpected integration summary: env=%+v view=%+v", env, view)
	}
}

// ---- invalid limit / cursor ----

func TestRecordingReaders_RejectInvalidPaging(t *testing.T) {
	r := NewRecordingReader(recordingFixture())
	if _, _, err := r.ListShowroomRooms(context.Background(), "", MCPMaxLimit+1); !errors.Is(err, ErrMCPInvalidArgument) {
		t.Fatalf("over-limit should be rejected, got %v", err)
	}
	if _, _, err := r.ListStreamlinkTargets(context.Background(), "bad-cursor", 1); !errors.Is(err, ErrMCPInvalidArgument) {
		t.Fatalf("bad cursor should be rejected, got %v", err)
	}
}

func TestMCPChannelProof(t *testing.T) {
	for _, ch := range []ShowroomDeliveryChannel{{Status: "success", TotalParts: 2, CompletedParts: 1}, {Status: "done", ErrorCode: "upload_failed"}} {
		if mcpDeliveryChannel(ch).Status != "uncertain" {
			t.Error("contradictory channel success")
		}
	}
}

func TestMCPChannelStages(t *testing.T) {
	for _, status := range []string{"disabled", "queued", "uploading", "blocked", "failed", "success"} {
		ch := ShowroomDeliveryChannel{Status: status, TotalParts: 2, CompletedParts: 2}
		if got := mcpDeliveryChannel(ch).Status; got != status {
			t.Errorf("%s became %s", status, got)
		}
	}
}

func TestShowroomPipelineMCP(t *testing.T) {
	for _, stamp := range []string{"1797045004", `"2026-12-12T00:00:00Z"`} {
		path := writeShowroomFixture(t, `{"version":1,"updated_at":`+stamp+`,"items":[{"file_name":"a.mp4","current_stage":"bilibili","telegram":{"status":"disabled"}},{"file_name":"b.mp4","current_stage":"required_complete","telegram":{"status":"disabled"}}]}`)
		stores := recordingFixture()
		stores.ShowroomDelivery = NewShowroomDeliveryReader(path, time.Now)
		_, page, err := NewRecordingReader(stores).ListShowroomDeliveries(context.Background(), "", 0)
		if err != nil {
			t.Fatal(err)
		}
		rows := page.Items.([]ShowroomDeliveryView)
		if len(rows) != 2 {
			t.Errorf("timestamp %s: got %d records", stamp, len(rows))
			continue
		}
		stages := map[string]bool{}
		for _, row := range rows {
			stages[row.CurrentStage] = true
			if row.Channels["telegram"].Status != "disabled" {
				t.Error("disabled channel lost")
			}
		}
		if !stages["bilibili"] || !stages["required_complete"] {
			t.Error("pipeline stage lost")
		}
	}
}
