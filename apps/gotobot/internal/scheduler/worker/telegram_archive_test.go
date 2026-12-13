package worker

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"gotobot/internal/scheduler/tasks"
)

func TestImageArchiveNeverOverwritesProducerFile(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < 6; i++ {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("image-%d.jpg", i)), []byte("image"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	original := filepath.Join(dir, "images_bundle.zip")
	const contents = "producer-owned archive: preserve these exact bytes"
	if err := os.WriteFile(original, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	w := &Worker{notifier: &recordingNotifier{}, maxUploadBytes: 1024 * 1024}
	if err := w.processAndUpload(context.Background(), tasks.Task{}, dir, false); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(original)
	if err != nil || string(data) != contents {
		t.Fatalf("producer archive was changed or deleted: bytes=%q err=%v", data, err)
	}
	leftovers, err := filepath.Glob(filepath.Join(dir, ".tgbot-image-archive-*"))
	if err != nil || len(leftovers) != 0 {
		t.Fatalf("owned archive scratch remains: %v, err=%v", leftovers, err)
	}
}
