package ops

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeShowroomFixture(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dashboard.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestShowroomReaderReturnsSafeReadyOverview(t *testing.T) {
	path := writeShowroomFixture(t, `{"schema_version":1,"updated_at":"2026-07-19T20:00:00+08:00","date":"2026-07-19","timezone":"+08","coverage":{"total":2,"active":2,"recording":1,"mode":"complete"},"downloads":2,"failures":1,"rooms":{"room_demo_28":{"status":"recording","last_heartbeat":"2026-07-19T19:59:00+08:00","downloads":[{"finished_at":"2026-07-19T19:55:00+08:00","result":"success"}],"events":[{"at":"2026-07-19T19:54:00+08:00","kind":"recording_started"}]},"rt_yuki":{"status":"idle","last_heartbeat":"2026-07-19T19:58:00+08:00","downloads":[{"finished_at":"2026-07-19T19:50:00+08:00","result":"success"}],"events":[{"at":"2026-07-19T19:49:00+08:00","kind":"idle"}]}},"recent_records":[{"room":"room_demo_28","status":"downloaded","at":"2026-07-19T19:55:00+08:00"},{"room":"rt_yuki","status":"idle","at":"2026-07-19T19:58:00+08:00"}]}`)
	now := time.Date(2026, 7, 19, 20, 5, 0, 0, time.FixedZone("+08", 8*60*60))
	got := NewShowroomReader(path, func() time.Time { return now }).Read()
	if got.Status != "ready" || len(got.Rooms) != 2 {
		t.Fatalf("unexpected overview: %#v", got)
	}
	if got.Rooms[0].RoomKey != "room_demo_28" || got.Rooms[0].State != "recording" || got.Rooms[1].RoomKey != "rt_yuki" || got.Rooms[1].State != "idle" {
		t.Fatalf("room states not mapped: %#v", got.Rooms)
	}
	if len(got.Rooms[0].Downloads) != 1 || got.Rooms[0].Downloads[0].FinishedAt.IsZero() || len(got.Rooms[1].Downloads) != 1 {
		t.Fatalf("room downloads not mapped: %#v", got.Rooms)
	}
	if len(got.Rooms[0].Events) != 1 || got.Rooms[0].Events[0].At.IsZero() || len(got.Rooms[1].Events) != 1 || got.Rooms[1].Events[0].Kind != "idle" {
		t.Fatalf("room events not mapped: %#v", got.Rooms)
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, needle := range []string{"path", "filename", "url", "token", "cookie", "raw_error"} {
		if strings.Contains(string(encoded), needle) {
			t.Fatalf("sensitive field leaked in Read result: %q", needle)
		}
	}
}

func TestShowroomDeliveryReaderReturnsThreeRedactedChannels(t *testing.T) {
	path := writeShowroomFixture(t, `{"version":1,"updated_at":"2026-07-19T20:00:00Z","items":[{"file_name":"room_demo_28_20260719_195500.mp4","recorded_at":"2026-07-19T19:55:00Z","current_stage":"openlist","blocked_channel":"","bilibili":{"status":"success"},"telegram":{"status":"success","completed_parts":20,"total_parts":20},"openlist":{"status":"uploading","completed_parts":2,"total_parts":3,"finalized":false,"error_code":"secret-error"}}]}`)
	now := time.Date(2026, 7, 19, 20, 5, 0, 0, time.UTC)
	got := NewShowroomDeliveryReader(path, func() time.Time { return now }).Read()
	if got.Status != "ready" || len(got.Items) != 1 {
		t.Fatalf("delivery projection = %#v", got)
	}
	item := got.Items[0]
	if item.Bilibili.Status != "success" || item.Telegram.CompletedParts != 20 || item.OpenList.TotalParts != 3 {
		t.Fatalf("delivery channels = %#v", item)
	}
	if item.OpenList.ErrorCode != "unknown" {
		t.Fatalf("unsafe error code was not redacted: %#v", item.OpenList)
	}
}

func TestShowroomReaderLimitsPerRoomDownloadsAndEvents(t *testing.T) {
	var body strings.Builder
	body.WriteString(`{"schema_version":1,"updated_at":"2026-07-19T12:00:00Z","rooms":[{"room_key":"room_demo_28","downloads":[`)
	for i := 0; i < 21; i++ {
		if i > 0 {
			body.WriteByte(',')
		}
		body.WriteString(`{"finished_at":"2026-07-19T`)
		body.WriteString(time.Date(2026, 7, 19, 12, 0-i, 0, 0, time.UTC).Format("15:04:00Z"))
		body.WriteString(`","result":"downloaded","filename":"secret-name.mp4"}`)
	}
	body.WriteString(`],"events":[`)
	kinds := []string{"heartbeat", "recording_started", "downloaded", "failed", "idle"}
	for i := 0; i < 31; i++ {
		if i > 0 {
			body.WriteByte(',')
		}
		body.WriteString(`{"at":"2026-07-19T12:00:00Z","kind":"`)
		body.WriteString(kinds[i%len(kinds)])
		body.WriteString(`","raw_error":"secret-error"}`)
	}
	body.WriteString(`]}]}`)
	path := writeShowroomFixture(t, body.String())
	now := func() time.Time { return time.Date(2026, 7, 19, 12, 5, 0, 0, time.UTC) }
	got := NewShowroomReader(path, now).Read()
	if got.Status != "ready" {
		t.Fatalf("status = %q", got.Status)
	}
	if len(got.Rooms) != 1 || len(got.Rooms[0].Downloads) != 20 || len(got.Rooms[0].Events) != 30 {
		t.Fatalf("per-room lengths = downloads %d/events %d, want 20/30", len(got.Rooms[0].Downloads), len(got.Rooms[0].Events))
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, needle := range []string{"filename", "raw_error", "secret-name.mp4", "secret-error"} {
		if strings.Contains(string(encoded), needle) {
			t.Fatalf("sensitive nested field leaked: %q", needle)
		}
	}
}

func TestShowroomReaderUnavailableForEmptyMissingInvalidAndUnsupported(t *testing.T) {
	now := func() time.Time { return time.Date(2026, 7, 19, 12, 0, 0, 0, time.UTC) }
	cases := []struct {
		name string
		path string
		body string
	}{
		{"empty", "", ""},
		{"empty_file", writeShowroomFixture(t, ""), ""},
		{"missing", filepath.Join(t.TempDir(), "missing.json"), ""},
		{"invalid", writeShowroomFixture(t, "{"), ""},
		{"unsupported", writeShowroomFixture(t, `{"schema_version":2,"updated_at":"2026-07-19T12:00:00Z"}`), ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := NewShowroomReader(tc.path, now).Read(); got.Status != "unavailable" {
				t.Fatalf("status = %q", got.Status)
			}
		})
	}
}

func TestShowroomReaderLimitsRecentToTwentyNewest(t *testing.T) {
	var recent strings.Builder
	recent.WriteString(`{"schema_version":1,"updated_at":"2026-07-19T12:00:00Z","recent_downloads":[`)
	base := time.Date(2026, 7, 19, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 21; i++ {
		if i > 0 {
			recent.WriteByte(',')
		}
		// The wire format is newest-first; the 21st record is the oldest.
		recent.WriteString(`{"room_key":"room-`)
		finished := base.Add(-time.Duration(i) * time.Minute)
		recent.WriteString(finished.Format("15:04"))
		recent.WriteString(`","finished_at":"2026-07-19T`)
		recent.WriteString(finished.Format("15:04:00Z"))
		recent.WriteString(`","result":"downloaded"}`)
	}
	recent.WriteString(`]}`)
	path := writeShowroomFixture(t, recent.String())
	now := func() time.Time { return time.Date(2026, 7, 19, 12, 5, 0, 0, time.UTC) }
	got := NewShowroomReader(path, now).Read()
	if got.Status != "ready" {
		t.Fatalf("status = %q", got.Status)
	}
	if len(got.Recent) != 20 || len(got.RecentDownloads) != 20 {
		t.Fatalf("recent lengths = %d/%d, want 20/20", len(got.Recent), len(got.RecentDownloads))
	}
	if got.Recent[0].RoomKey != "room-12:00" || got.Recent[19].RoomKey != "room-11:41" {
		t.Fatalf("unexpected retained recent window: first=%q last=%q", got.Recent[0].RoomKey, got.Recent[19].RoomKey)
	}
}

func TestShowroomReaderTenMinuteBoundary(t *testing.T) {
	now := func() time.Time { return time.Date(2026, 7, 19, 12, 0, 0, 0, time.UTC) }
	for _, tc := range []struct {
		name, updated, want string
	}{
		{"exactly_ten_minutes", "2026-07-19T11:50:00Z", "ready"},
		{"more_than_ten_minutes", "2026-07-19T11:49:59Z", "stale"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeShowroomFixture(t, `{"schema_version":1,"updated_at":"`+tc.updated+`"}`)
			if got := NewShowroomReader(path, now).Read(); got.Status != tc.want {
				t.Fatalf("status = %q, want %q", got.Status, tc.want)
			}
		})
	}
}

func TestShowroomReaderMarksOldSummaryStale(t *testing.T) {
	path := writeShowroomFixture(t, `{"schema_version":1,"updated_at":"2026-07-19T11:49:59Z","today":{"downloaded":1}}`)
	now := func() time.Time { return time.Date(2026, 7, 19, 12, 0, 0, 0, time.UTC) }
	if got := NewShowroomReader(path, now).Read(); got.Status != "stale" {
		t.Fatalf("status = %q", got.Status)
	}
}

func TestShowroomReaderRejectsMalformedRoomsObject(t *testing.T) {
	path := writeShowroomFixture(t, `{"schema_version":1,"updated_at":"2026-07-19T12:00:00Z","rooms":{"rt_bad":"not-a-room"}}`)
	now := func() time.Time { return time.Date(2026, 7, 19, 12, 0, 0, 0, time.UTC) }
	got := NewShowroomReader(path, now).Read()
	if got.Status != "unavailable" {
		t.Fatalf("status = %q, want unavailable for malformed rooms object", got.Status)
	}
}

func TestShowroomRoomNamesFillDisplayName(t *testing.T) {
	// The recorder's dashboard file only carries the raw room key, so the panel
	// showed ROOM_DEMO_18 instead of a readable name.
	dir := t.TempDir()
	path := filepath.Join(dir, "dashboard.json")
	payload := `{"schema_version":1,"updated_at":"2026-07-27T00:00:00Z",
	  "rooms":{"ROOM_DEMO_18":{"status":"idle","last_heartbeat":"2026-07-27T00:00:00Z"},
	           "ROOM_DEMO_01":{"status":"idle","last_heartbeat":"2026-07-27T00:00:00Z"},
	           "UNMAPPED_ROOM":{"status":"idle","last_heartbeat":"2026-07-27T00:00:00Z"}}}`
	if err := os.WriteFile(path, []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
	now := func() time.Time { return time.Date(2026, 7, 27, 0, 0, 30, 0, time.UTC) }
	reader := NewShowroomReader(path, now)
	reader.SetRoomNames(map[string]string{
		"ROOM_DEMO_18": "示例 成员18",
		"ROOM_DEMO_01":    "示例 成员01",
	})

	overview := reader.Read()
	got := map[string]string{}
	for _, room := range overview.Rooms {
		got[room.RoomKey] = room.DisplayName
	}
	if got["ROOM_DEMO_18"] != "示例 成员18" {
		t.Fatalf("display name = %q, want 示例 成员18", got["ROOM_DEMO_18"])
	}
	if got["ROOM_DEMO_01"] != "示例 成员01" {
		t.Fatalf("display name = %q, want 示例 成员01", got["ROOM_DEMO_01"])
	}
	// An unmapped room must keep working, just without a friendly name.
	if got["UNMAPPED_ROOM"] != "" {
		t.Fatalf("unmapped room display name = %q, want empty", got["UNMAPPED_ROOM"])
	}
}

func TestShowroomDashboardNameWinsOverConfig(t *testing.T) {
	// If the recorder later publishes its own names, they must take priority.
	dir := t.TempDir()
	path := filepath.Join(dir, "dashboard.json")
	payload := `{"schema_version":1,"updated_at":"2026-07-27T00:00:00Z",
	  "rooms":{"ROOM_DEMO_18":{"status":"idle","display_name":"录制器给的名字","last_heartbeat":"2026-07-27T00:00:00Z"}}}`
	if err := os.WriteFile(path, []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
	now := func() time.Time { return time.Date(2026, 7, 27, 0, 0, 30, 0, time.UTC) }
	reader := NewShowroomReader(path, now)
	reader.SetRoomNames(map[string]string{"ROOM_DEMO_18": "配置给的名字"})

	for _, room := range reader.Read().Rooms {
		if room.RoomKey == "ROOM_DEMO_18" && room.DisplayName != "录制器给的名字" {
			t.Fatalf("display name = %q, dashboard value must win", room.DisplayName)
		}
	}
}
