package download

import (
	"errors"
	"path/filepath"
	"strconv"
	"time"

	"gotobot/internal/config"
	"gotobot/internal/scheduler/tasks"
)

func instagramPoolCommand(cfg config.Config, task tasks.Task, itemIndex int, url string, args []string) (string, []string, error) {
	if !filepath.IsAbs(cfg.InstagramPoolManifest) || !filepath.IsAbs(cfg.InstagramPoolScript) {
		return "", nil, errors.New("instagram pool manifest and adapter path must be absolute")
	}
	source := task.RoutingSource().Account
	if source == "" {
		// Operator-submitted links need a stable default assignment independent
		// of query strings or any failure result.
		source = "manual-download"
	}
	if !isInstagramURL(url) {
		return "", nil, errors.New("instagram pool target must be an HTTPS Instagram URL")
	}
	timeout := 15 * time.Minute
	if cfg.CommandTimeout > 0 && cfg.CommandTimeout < timeout {
		timeout = max(time.Second, cfg.CommandTimeout-5*time.Second)
	}
	return cfg.InstagramPoolPythonExecutable(), append([]string{
		"-I", "-B", cfg.InstagramPoolScript, "--", cfg.InstagramPoolManifest, source,
		"download:" + task.ID + ":" + strconv.Itoa(itemIndex),
		strconv.FormatFloat(cfg.InstagramRequestSleepMin.Seconds(), 'f', -1, 64),
		strconv.FormatFloat(cfg.InstagramRequestSleepMax.Seconds(), 'f', -1, 64),
		strconv.FormatFloat(timeout.Seconds(), 'f', -1, 64), cfg.GalleryDLPath,
	}, args...), nil
}
