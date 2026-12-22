package worker

import (
	"archive/zip"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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
	notifier := &recordingNotifier{}
	w := &Worker{notifier: notifier, maxUploadBytes: 1024 * 1024}
	task := tasks.Task{
		Source:     tasks.RouteSource{Site: "x", Account: "suzuki_hitomi_"},
		Deliveries: []tasks.Delivery{{SourceDisplayName: "鈴木瞳美"}},
	}
	if err := w.processAndUpload(context.Background(), task, dir, false); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(original)
	if err != nil || string(data) != contents {
		t.Fatalf("producer archive was changed or deleted: bytes=%q err=%v", data, err)
	}
	if len(notifier.replayDocs) != 1 {
		t.Fatalf("expected 1 replay zip document, got %#v", notifier.replayDocs)
	}
	doc := notifier.replayDocs[0]
	if !strings.HasPrefix(doc.path, "鈴木瞳美-x-") || !strings.HasSuffix(doc.path, "-06p.zip") {
		t.Fatalf("unexpected zip filename: %q", doc.path)
	}
	if !strings.Contains(doc.caption, "鈴木瞳美 · X") || !strings.Contains(doc.caption, "共 6 张") {
		t.Fatalf("unexpected zip caption: %q", doc.caption)
	}
	leftovers, err := filepath.Glob(filepath.Join(dir, ".tgbot-image-archive-*"))
	if err != nil || len(leftovers) != 0 {
		t.Fatalf("owned archive scratch remains: %v, err=%v", leftovers, err)
	}
}

func TestZipFilesNamedIncludesAllImagesWithRenamedEntries(t *testing.T) {
	dir := t.TempDir()
	files := make([]string, 6)
	names := make([]string, 6)
	for i := range files {
		files[i] = filepath.Join(dir, fmt.Sprintf("None_None_%d.jpg", i+1))
		names[i] = fmt.Sprintf("鈴木瞳美-x-20261223_040000-%02d.jpg", i+1)
		if err := os.WriteFile(files[i], []byte("img"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	zipPath := filepath.Join(dir, "out.zip")
	w := &Worker{}
	if err := w.zipFilesNamed(files, names, zipPath); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	if len(zr.File) != 6 {
		t.Fatalf("zip entry count = %d, want 6", len(zr.File))
	}
	for i, f := range zr.File {
		if f.Name != names[i] {
			t.Fatalf("entry[%d] = %q, want %q", i, f.Name, names[i])
		}
	}
}
