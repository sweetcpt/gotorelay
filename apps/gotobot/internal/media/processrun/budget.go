package processrun

import (
	"path/filepath"
	"strings"

	"gotobot/internal/scheduler"
)

// All direct processrun calls in this process use the same capacity.
var processBudget = scheduler.Shared

func commandWeight(name string) int64 {
	base := strings.ToLower(filepath.Base(name))
	base = strings.TrimSuffix(base, ".exe")
	switch base {
	case "ffmpeg":
		return 60
	case "biliup", "biliup-rs":
		return 50
	case "yt-dlp", "gallery-dl", "streamlink":
		return 20
	case "ffprobe":
		return 5
	default:
		return 0
	}
}
