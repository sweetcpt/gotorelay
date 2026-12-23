package download

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"gotobot/internal/config/site"
	instagrammedia "gotobot/internal/media/instagram"
	"gotobot/internal/scheduler/tasks"
)

func useNativePublicInstagram(task tasks.Task, rawURL string) bool {
	if task.Kind != tasks.KindGet || task.MCPScoped || task.ProducerID == site.MCPMediaProducer {
		return false
	}
	if instagrammedia.ThirdPartyDownloadURL(rawURL) == "" {
		return false
	}
	// Any publicly, cookie-free resolvable Instagram URL must use the native
	// public resolver. The authenticated Telegram /get handler sets
	// TelegramPublicInstagram explicitly, but API/forward entry points used to
	// leave it false and fell through to the fixed single-cookie scope, which
	// aborts with "select exactly one" when more than one session is assigned.
	return true
}

func (d *Downloader) runNativePublicInstagram(ctx context.Context, rawURL string, task tasks.Task) (Result, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if d.instagramNative == nil {
		return Result{}, errors.New("Instagram public downloader is unavailable")
	}
	output := taskOutputDir(d.cfg.TempDir, task.ID, 0)
	if err := os.MkdirAll(filepath.Dir(output), 0700); err != nil {
		return Result{}, err
	}
	if _, err := os.Lstat(output); !errors.Is(err, os.ErrNotExist) {
		return Result{}, errors.New("Instagram download destination already exists or is unavailable")
	}
	stage, err := os.MkdirTemp(filepath.Dir(output), ".instagram-stage-")
	if err != nil {
		return Result{}, err
	}
	defer os.RemoveAll(stage)
	canonicalURL := instagrammedia.ThirdPartyDownloadURL(rawURL)
	downloaded, err := d.instagramNative.DownloadWithMetadata(ctx, canonicalURL, stage)
	if err != nil {
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		return Result{}, errors.New("Instagram public media could not be downloaded completely")
	}
	if downloaded.Expected < 1 || len(downloaded.Files) != downloaded.Expected {
		return Result{}, errors.New("Instagram public media is incomplete")
	}
	if err := validateInstagramDownloadOutput(stage); err != nil {
		return Result{}, err
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if err := os.Rename(stage, output); err != nil {
		return Result{}, err
	}
	return Result{
		Files: []FileResult{{Path: output}},
		Instagram: &InstagramMetadata{
			URL:        canonicalURL,
			Kind:       string(downloaded.Info.Kind),
			Username:   downloaded.Username,
			IsStory:    downloaded.IsStory,
			Caption:    downloaded.Caption,
			TakenAt:    downloaded.TakenAt,
			TimeSource: downloaded.TimeSource,
		},
	}, nil
}
