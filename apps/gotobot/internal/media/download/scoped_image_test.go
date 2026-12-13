package download

import (
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"gotobot/internal/config"
)

func TestScopedImageValidatesWithExternalTools(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg unavailable")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe unavailable")
	}
	d := &Downloader{cfg: config.Config{FFmpegPath: ffmpeg, FFprobePath: ffprobe}}
	path := filepath.Join(t.TempDir(), "image.png")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	img.Set(0, 0, color.White)
	if err = png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	if err = d.validateScopedImage(context.Background(), path, ".png"); err != nil {
		t.Fatalf("valid png rejected: %v", err)
	}
	if err = d.validateScopedImage(context.Background(), path, ".jpg"); err == nil {
		t.Fatal("PNG accepted as JPEG")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, data[:len(data)/2], 0600); err != nil {
		t.Fatal(err)
	}
	if err = d.validateScopedImage(context.Background(), path, ".png"); err == nil {
		t.Fatal("truncated PNG accepted")
	}
	jpegPath := filepath.Join(t.TempDir(), "image.jpg")
	jf, err := os.Create(jpegPath)
	if err != nil {
		t.Fatal(err)
	}
	if err = jpeg.Encode(jf, img, nil); err != nil {
		t.Fatal(err)
	}
	if err = jf.Close(); err != nil {
		t.Fatal(err)
	}
	if err = d.validateScopedImage(context.Background(), jpegPath, ".jpg"); err != nil {
		t.Fatalf("valid jpeg rejected: %v", err)
	}
}
