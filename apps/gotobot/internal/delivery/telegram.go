package delivery

import (
	"context"
	"log"
	"path/filepath"
	"strings"
	"time"

	"github.com/gotd/td/telegram/uploader"
	"github.com/gotd/td/tg"
	"gotobot/internal/scheduler"
)

// UploadTelegramFile transfers parts only. The caller owns the publish RPC.
// gotd WithPartSize creates a bin.Pool shared by all parts of this upload.
func UploadTelegramFile(ctx context.Context, api uploader.Client, path string) (tg.InputFileClass, error) {
	release, err := scheduler.Shared.Acquire(ctx, scheduler.TransferWeight)
	if err != nil {
		return nil, err
	}
	defer release()
	var lastErr error
	for i := 0; i < 3; i++ {
		// Use a fresh uploader with a standard large part size (512KB).
		//
		// Progress and stall detection: gotd reports every acknowledged part
		// through the Progress callback, which is real transport progress —
		// never a timer. If no part lands for 15 minutes the upload is
		// stalled. Verified ordering: the watcher wraps ONLY
		// uploader.FromPath (the part-transfer phase); the publish step is
		// the separate sender.Media/Album RPC that runs strictly AFTER a
		// successful FromPath return in SendStandardMedia/SendMediaGroup/
		// sendDocument. A stall interrupt therefore always happens before
		// the publish RPC: the remote cannot hold the media and a retry
		// cannot duplicate it, so the failure is an ordinary retryable
		// failure, not uncertainty.
		watcher, watchCtx := NewStallWatcher(ctx, 0)
		up := uploader.NewUploader(api).WithThreads(1).WithPartSize(512 * 1024).WithProgress(progressFunc(watcher))
		f, err := up.FromPath(watchCtx, path)
		watcher.Stop()
		if err == nil {
			return f, nil
		}
		if watcher.Stalled() && ctx.Err() == nil {
			return nil, StalledUploadError(watcher.Idle(), true, "telegram part upload")
		}
		lastErr = err
		if strings.Contains(err.Error(), "FILE_PARTS_INVALID") {
			log.Printf("[Telegram] 上传 %s 失败 (FILE_PARTS_INVALID), 正在重试 %d/3...", filepath.Base(path), i+1)
			time.Sleep(2 * time.Second)
			continue
		}
		break
	}
	return nil, lastErr
}

// progressFunc adapts the gotd progress callback into stall-watcher marks.
// Callbacks run on the uploader's worker goroutines; the watcher is
// atomic-safe by construction.
func progressFunc(watcher *StallWatcher) uploader.Progress {
	return progressWatcher{watcher: watcher}
}

type progressWatcher struct {
	watcher *StallWatcher
}

func (p progressWatcher) Chunk(ctx context.Context, state uploader.ProgressState) error {
	p.watcher.MarkProgress()
	return nil
}
