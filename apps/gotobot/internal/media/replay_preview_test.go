package media

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestPrepareReplayPhotoCreatesBoundedPreviewWithoutChangingOriginal(t *testing.T) {
	dir := t.TempDir()
	original := filepath.Join(dir, "original.jpeg")
	file, err := os.Create(original)
	if err != nil {
		t.Fatal(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, 200, 100))
	for y := 0; y < img.Bounds().Dy(); y++ {
		for x := 0; x < img.Bounds().Dx(); x++ {
			img.SetRGBA(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: uint8(x ^ y), A: 255})
		}
	}
	if err := jpeg.Encode(file, img, &jpeg.Options{Quality: 95}); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	originalBytes, err := os.ReadFile(original)
	if err != nil {
		t.Fatal(err)
	}
	originalHash := sha256.Sum256(originalBytes)

	preview, cleanup, err := PrepareReplayPhoto(context.Background(), "ffmpeg", original, 1024, 32)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if preview == original {
		t.Fatal("oversized replay photo reused the original path")
	}
	previewFile, err := os.Open(preview)
	if err != nil {
		t.Fatal(err)
	}
	previewImage, err := jpeg.Decode(previewFile)
	if closeErr := previewFile.Close(); err == nil && closeErr != nil {
		err = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}
	if got := previewImage.Bounds().Dx(); got > 32 {
		t.Fatalf("preview width = %d, want <= 32", got)
	}
	if got := previewImage.Bounds().Dy(); got > 32 {
		t.Fatalf("preview height = %d, want <= 32", got)
	}
	if _, err := os.Stat(preview); err != nil {
		t.Fatalf("preview missing before cleanup: %v", err)
	}
	if got := sha256.Sum256(mustReadFile(t, original)); got != originalHash {
		t.Fatalf("original replay photo changed: %s -> %s", hex.EncodeToString(originalHash[:]), hex.EncodeToString(got[:]))
	}
	cleanup()
	if _, err := os.Stat(preview); !os.IsNotExist(err) {
		t.Fatalf("preview still exists after cleanup: %v", err)
	}
}

func TestPrepareReplayPhotoDoesNotDecodeOversizedImageOnGoHeap(t *testing.T) {
	dir := t.TempDir()
	original := filepath.Join(dir, "large.jpeg")
	writeLargeReplayJPEG(t, original, 4096, 4096)
	info, err := os.Stat(original)
	if err != nil {
		t.Fatal(err)
	}
	const maxBytes int64 = 64 * 1024
	if info.Size() <= maxBytes {
		t.Fatalf("large fixture = %d bytes, want > %d", info.Size(), maxBytes)
	}

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	preview, cleanup, err := PrepareReplayPhoto(context.Background(), "ffmpeg", original, maxBytes, 256)
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if preview == original {
		t.Fatal("oversized replay photo reused the original path")
	}
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 16<<20 {
		t.Fatalf("Go heap allocated %d bytes while preparing preview, want <= %d", allocated, 16<<20)
	}
}

func writeLargeReplayJPEG(t *testing.T, path string, width, height int) {
	t.Helper()
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	if err := jpeg.Encode(file, img, &jpeg.Options{Quality: 90}); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
