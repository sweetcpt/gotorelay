package media

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"gotobot/internal/media/processrun"
)

const (
	// Telegram's photo path has a much smaller payload limit than document
	// uploads. Keep the original cached file intact and send a bounded JPEG
	// preview when the source image is too large for that path.
	replayPhotoMaxBytes     int64 = 10 * 1024 * 1024
	replayPhotoMaxDimension       = 4096
)

func PrepareReplayPhoto(ctx context.Context, ffmpegPath, path string, maxBytes int64, maxDimension int) (string, func(), error) {
	if maxBytes <= 0 {
		maxBytes = replayPhotoMaxBytes
	}
	if maxDimension <= 0 {
		maxDimension = replayPhotoMaxDimension
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", func() {}, err
	}
	if info.Size() <= maxBytes {
		return path, func() {}, nil
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".jpg", ".jpeg":
	case ".png":
	default:
		return "", func() {}, fmt.Errorf("oversized replay preview does not support %s", filepath.Ext(path))
	}
	ffmpegPath = strings.TrimSpace(ffmpegPath)
	if ffmpegPath == "" {
		ffmpegPath = "ffmpeg"
	}

	for dimension := maxDimension; dimension >= 32; dimension /= 2 {
		for _, quality := range []int{3, 6, 10, 15, 22} {
			preview, cleanup, err := reserveReplayPreview()
			if err != nil {
				return "", func() {}, err
			}
			filter := fmt.Sprintf("scale=w='min(iw,%d)':h='min(ih,%d)':force_original_aspect_ratio=decrease", dimension, dimension)
			_, runErr := processrun.RunWithOptions(ctx, processrun.Options{
				MaxStdoutBytes: 4096,
				MaxStderrBytes: 4096,
				ResourceWeight: 60,
			}, ffmpegPath,
				"-v", "error", "-nostdin", "-y", "-threads", "1",
				"-protocol_whitelist", "file,pipe", "-i", path,
				"-frames:v", "1", "-vf", filter, "-q:v", strconv.Itoa(quality), preview,
			)
			if runErr != nil {
				cleanup()
				return "", func() {}, fmt.Errorf("encode oversized replay photo preview: %w", runErr)
			}
			previewInfo, statErr := os.Stat(preview)
			if statErr != nil {
				cleanup()
				return "", func() {}, fmt.Errorf("stat replay photo preview: %w", statErr)
			}
			if previewInfo.Size() > 0 && previewInfo.Size() <= maxBytes {
				return preview, cleanup, nil
			}
			cleanup()
		}
	}
	return "", func() {}, fmt.Errorf("replay photo preview remains larger than %d bytes", maxBytes)
}

func reserveReplayPreview() (string, func(), error) {
	file, err := os.CreateTemp("", "tgbot-replay-preview-*.jpg")
	if err != nil {
		return "", func() {}, fmt.Errorf("create replay photo preview: %w", err)
	}
	path := file.Name()
	cleanup := func() { _ = os.Remove(path) }
	if err := file.Close(); err != nil {
		cleanup()
		return "", func() {}, fmt.Errorf("close replay photo preview: %w", err)
	}
	return path, cleanup, nil
}
