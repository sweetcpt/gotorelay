package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLoadRuntimeToolDefaults(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(configPath, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.CommandTimeout != 30*time.Minute {
		t.Fatalf("command timeout = %s, want 30m", cfg.CommandTimeout)
	}
	if cfg.DeliveryCommandTimeout != 2*time.Hour {
		t.Fatalf("delivery command timeout = %s, want 2h", cfg.DeliveryCommandTimeout)
	}
	if cfg.FFprobePath == "" {
		t.Fatal("ffprobe path is empty")
	}
	if cfg.SourceResolveTimeout != 30*time.Second {
		t.Fatalf("source resolve timeout = %s, want 30s", cfg.SourceResolveTimeout)
	}
}

func TestLoadExplicitDeliveryTimeoutAndFFprobePath(t *testing.T) {
	dir := t.TempDir()
	ffprobePath := filepath.Join(dir, "custom-ffprobe")
	if err := os.WriteFile(ffprobePath, []byte("test"), 0o700); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, "config.yaml")
	data := "delivery_command_timeout: 3h\nffprobe_path: " + ffprobePath + "\n"
	if err := os.WriteFile(configPath, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DeliveryCommandTimeout != 3*time.Hour {
		t.Fatalf("delivery command timeout = %s, want 3h", cfg.DeliveryCommandTimeout)
	}
	if cfg.FFprobePath != ffprobePath {
		t.Fatalf("ffprobe path = %q, want %q", cfg.FFprobePath, ffprobePath)
	}
}

func TestLoadDerivesFFprobeBesideFFmpeg(t *testing.T) {
	dir := t.TempDir()
	ffmpegName := "ffmpeg"
	ffprobeName := "ffprobe"
	ffmpegPath := filepath.Join(dir, ffmpegName)
	ffprobePath := filepath.Join(dir, ffprobeName)
	for _, path := range []string{ffmpegPath, ffprobePath} {
		if err := os.WriteFile(path, []byte("test"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	configPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(configPath, []byte("ffmpeg_path: "+ffmpegPath+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.FFprobePath != ffprobePath {
		t.Fatalf("derived ffprobe path = %q, want %q", cfg.FFprobePath, ffprobePath)
	}
}

func TestLoadExplicitSourceResolveTimeout(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(configPath, []byte("source_resolve_timeout: 45s\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SourceResolveTimeout != 45*time.Second {
		t.Fatalf("source resolve timeout = %s, want 45s", cfg.SourceResolveTimeout)
	}
}
