package download

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"time"

	"gotobot/internal/config/site"
	instagrammedia "gotobot/internal/media/instagram"
	"gotobot/internal/scheduler/tasks"
)

func useNativePublicInstagram(task tasks.Task, rawURL string) bool {
	return task.TelegramPublicInstagram && task.Kind == tasks.KindGet && !task.MCPScoped && task.ProducerID != site.MCPMediaProducer && instagrammedia.PublicOptInURL(rawURL) != ""
}

func (d *Downloader) runNativePublicInstagram(ctx context.Context, rawURL string, task tasks.Task) (Result, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if d.cfg.InstagramPoolManifest != "" {
		if d.instagramPoolRuntime == nil {
			return Result{}, errors.New("Instagram shared pool is unavailable")
		}
		current, configured, status, err := d.instagramPoolRuntime.InstagramRecoveryState(ctx)
		if err != nil || current != configured || status != "active" {
			return Result{}, errors.New("Instagram shared pool is not active")
		}
	} else {
		if d.instagramGate == nil {
			return Result{}, errors.New("Instagram session gate is unavailable")
		}
		if err := d.instagramGate.acquire(ctx); err != nil {
			return Result{}, err
		}
		defer func() {
			if err := d.instagramGate.complete(); err != nil {
				log.Printf("[Instagram] session throttle state update failed: %v", err)
			}
			d.instagramGate.release()
		}()
	}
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
	files, expected, err := d.instagramNative.DownloadToDir(ctx, instagrammedia.PublicOptInURL(rawURL), stage)
	if err != nil {
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		return Result{}, errors.New("Instagram public media could not be downloaded completely")
	}
	if expected < 1 || len(files) != expected {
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
	return Result{Files: []FileResult{{Path: output}}}, nil
}
