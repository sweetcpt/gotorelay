package telegram

import (
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func writeTestJPEG(t *testing.T, path string) {
	t.Helper()
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for y := 0; y < 64; y++ {
		for x := 0; x < 64; x++ {
			img.SetRGBA(x, y, color.RGBA{R: 200, G: uint8(x * 3), B: uint8(y * 3), A: 255})
		}
	}
	if err := jpeg.Encode(file, img, &jpeg.Options{Quality: 80}); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestPrepareReplayMediaBypassesVideoOverTenMiB(t *testing.T) {
	video := filepath.Join(t.TempDir(), "large-video.mp4")
	file, err := os.Create(video)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(11 * 1024 * 1024); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	mediaPath, cleanup, previewed, err := prepareReplayMedia(context.Background(), "definitely-missing-ffmpeg", video)
	if err != nil {
		t.Fatalf("large video must not enter photo preview: %v", err)
	}
	defer cleanup()
	if previewed || mediaPath != video {
		t.Fatalf("large video path=%q previewed=%t, want original path without preview", mediaPath, previewed)
	}
}

func TestPrepareReplayMediaKeepsLargeImagePreview(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not available")
	}
	imagePath := filepath.Join(t.TempDir(), "large-photo.jpg")
	writeTestJPEG(t, imagePath)
	const targetSize = 10*1024*1024 + 1
	if err := os.Truncate(imagePath, targetSize); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(imagePath)
	if err != nil || info.Size() <= 10*1024*1024 {
		t.Fatalf("large image fixture size=%v err=%v", info, err)
	}
	mediaPath, cleanup, previewed, err := prepareReplayMedia(context.Background(), ffmpeg, imagePath)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if !previewed || mediaPath == imagePath {
		t.Fatalf("large image must be scaled preview: path=%q previewed=%t", mediaPath, previewed)
	}
	previewInfo, err := os.Stat(mediaPath)
	if err != nil {
		t.Fatal(err)
	}
	if previewInfo.Size() > 10*1024*1024 {
		t.Fatalf("preview size = %d, want <= 10 MiB", previewInfo.Size())
	}
}

func TestPrepareReplayMediaKeepsSmallImageOriginal(t *testing.T) {
	imagePath := filepath.Join(t.TempDir(), "small-photo.jpg")
	writeTestJPEG(t, imagePath)
	mediaPath, cleanup, previewed, err := prepareReplayMedia(context.Background(), "definitely-missing-ffmpeg", imagePath)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if previewed || mediaPath != imagePath {
		t.Fatalf("small image path=%q previewed=%t", mediaPath, previewed)
	}
}
