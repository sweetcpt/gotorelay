package worker

import (
	"path/filepath"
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
	if got := renderDeliveryTemplate("【{person}】SHOWROOM {title}", task, delivery); got != "【Example】SHOWROOM 20261214 030405" {
		t.Fatal(got)
	}
	if got := renderDeliveryTemplate("{date} {datetime}", task, delivery); got != "2026-12-14 2026-12-14 03:04:05" {
		t.Fatal(got)
	}
	task.MediaPaths = []string{filepath.Join(t.TempDir(), "recording.ts")}
	if got := renderDeliveryTemplate("{title}", task, delivery); got != "20261215 090000" {
		t.Fatal(got)
	}
	task.ProducerID = "showroom-bilibili"
	if got := renderDeliveryTemplate("Existing title 20261214 030405", task, delivery); got != "Existing title 20261214 030405" {
		t.Fatal(got)
	}
}
