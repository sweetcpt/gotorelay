package worker

import (
	"context"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"gotobot/internal/scheduler/tasks"
)

func TestNativeShowroomTitleUsesRecordingTimeNotUploadTime(t *testing.T) {
	task := tasks.Task{
		ProducerID: "native-recording",
		Source:     tasks.RouteSource{Site: "showroom", Account: "room_1"},
		MediaPaths: []string{filepath.Join(t.TempDir(), "room_1_20261214_030405.mp4")},
		CreatedAt:  time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC),
	}
	delivery := tasks.Delivery{SourceDisplayName: "Example"}
	if got := renderDeliveryTemplate("【{person}】SHOWROOM {title}", task, delivery); got != "【Example】SHOWROOM 1214" {
		t.Fatal(got)
	}
	delivery.Description = "{title}-{day_seq}"
	if got := renderDeliveryDescription(task, delivery, "2"); got != "20261214 030405-2" {
		t.Fatal(got)
	}
	if got := renderDeliveryTemplate("{date} {datetime}", task, delivery); got != "2026-12-14 2026-12-14 03:04:05" {
		t.Fatal(got)
	}
	task.MediaPaths = []string{filepath.Join(t.TempDir(), "recording.ts")}
	if got := renderDeliveryTemplate("{title}", task, delivery); got != "1215" {
		t.Fatal(got)
	}
	task.ProducerID = "showroom-bilibili"
	if got := renderDeliveryTemplate("Existing title 20261214 030405", task, delivery); got != "Existing title 20261214 030405" {
		t.Fatal(got)
	}
}

func TestShowroomDaySequenceNumbersStreamsPerMemberPerDay(t *testing.T) {
	ledger, err := tasks.NewLedger(filepath.Join(t.TempDir(), "ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	first := tasks.Task{
		ID:         "rec-1",
		ProducerID: "native-recording",
		Source:     tasks.RouteSource{Site: "showroom", Account: "me_shiori_nagata", ContentID: "1001"},
		MediaPaths: []string{filepath.Join(dir, "ME_SHIORI_NAGATA_20261223_100000.mp4")},
		CreatedAt:  time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC),
	}
	second := tasks.Task{
		ID:         "rec-2",
		ProducerID: "native-recording",
		Source:     tasks.RouteSource{Site: "showroom", Account: "ME_SHIORI_NAGATA", ContentID: "1002"},
		MediaPaths: []string{filepath.Join(dir, "ME_SHIORI_NAGATA_20261223_200000.mp4")},
		CreatedAt:  time.Date(2026, 12, 23, 11, 0, 0, 0, time.UTC),
	}
	otherDay := tasks.Task{
		ID:         "rec-prev",
		ProducerID: "native-recording",
		Source:     tasks.RouteSource{Site: "showroom", Account: "ME_SHIORI_NAGATA", ContentID: "1000"},
		MediaPaths: []string{filepath.Join(dir, "ME_SHIORI_NAGATA_20261222_220000.mp4")},
		CreatedAt:  time.Date(2026, 12, 22, 13, 0, 0, 0, time.UTC),
	}
	for _, tk := range []tasks.Task{otherDay, first, second} {
		if _, _, err := ledger.CreateOrGet(tasks.RecordForTask(tk, "recording", true)); err != nil {
			t.Fatal(err)
		}
	}
	w := &Worker{ledger: ledger}
	delivery := tasks.Delivery{SourceDisplayName: "永田詩央里"}
	if got := renderDeliveryTemplate("【{person}】SHOWROOM {date}-{day_seq}", first, delivery, "{day_seq}", strconv.Itoa(w.showroomDaySequence(context.Background(), first))); got != "【永田詩央里】SHOWROOM 2026-12-23-1" {
		t.Fatalf("first title = %q", got)
	}
	if got := renderDeliveryTemplate("【{person}】SHOWROOM {date}-{day_seq}", second, delivery, "{day_seq}", strconv.Itoa(w.showroomDaySequence(context.Background(), second))); got != "【永田詩央里】SHOWROOM 2026-12-23-2" {
		t.Fatalf("second title = %q", got)
	}
	for _, tc := range []struct {
		task tasks.Task
		want string
	}{
		{otherDay, "【永田詩央里】SHOWROOM 1222-1"},
		{first, "【永田詩央里】SHOWROOM 1223-1"},
		{second, "【永田詩央里】SHOWROOM 1223-2"},
	} {
		seq := strconv.Itoa(w.showroomDaySequence(context.Background(), tc.task))
		if got := renderDeliveryTemplate(showroomTitleTemplate, tc.task, delivery, "{day_seq}", seq); got != tc.want {
			t.Fatalf("got %q, want %q", got, tc.want)
		}
	}
}
