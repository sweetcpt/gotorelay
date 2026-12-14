package media

import (
	"path/filepath"
	"testing"
	"time"
)

func TestShowroomRecordingNamePreservesJapanTime(t *testing.T) {
	at := time.Date(2026, 12, 13, 18, 4, 5, 0, time.UTC)
	stem := ShowroomRecordingStem("room_1", at)
	if stem != "room_1_20261214_030405" {
		t.Fatal(stem)
	}
	for _, ext := range []string{".ts", ".mp4"} {
		got, ok := ShowroomRecordingTime(filepath.Join(t.TempDir(), stem+ext))
		if !ok || !got.Equal(at) {
			t.Fatalf("%s: %v %v", ext, got, ok)
		}
	}
	if got := ShowroomRecordingStem("../unsafe", at); got != "recording_20261214_030405" {
		t.Fatal(got)
	}
	for _, name := range []string{"recording.ts", "room_20261314_030405.ts", "room_20261214_250405.ts"} {
		if _, ok := ShowroomRecordingTime(name); ok {
			t.Fatalf("accepted %s", name)
		}
	}
}
