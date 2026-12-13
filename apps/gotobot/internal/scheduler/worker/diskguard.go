package worker

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gotobot/internal/scheduler/tasks"
)

// Disk thresholds from the product decisions. They are expressed as absolute
// free space, not as a fraction, because the host disk is fixed at 40 GB.
const (
	diskWarnThreshold     = int64(20) << 30 // 20 GiB: low-space reminder
	diskCriticalThreshold = int64(1) << 30  // 1 GiB: only safe housekeeping
	diskPauseRetryDelay   = 5 * time.Minute
	diskWarnInterval      = 6 * time.Hour
)

// diskGuardDecision is the whole policy in one pure function so the thresholds
// can be tested without a real disk.
//
// It never authorises deleting media: when space is short the worker stops
// starting work and reports, and an operator decides what may be removed. A
// recording or a finished-but-undelivered file is not a cache entry.
func diskGuardDecision(free int64) (pause bool, reason string) {
	if free < 0 {
		// Unknown platform (or statfs failed): do not block downloads on a
		// measurement we cannot take.
		return false, ""
	}
	if free < diskCriticalThreshold {
		return true, "critical"
	}
	return false, ""
}

func diskGuardMessage(free int64, reason string) string {
	gib := float64(free) / float64(int64(1)<<30)
	if reason == "critical" {
		return fmt.Sprintf("磁盘空间严重不足(剩余 %.1f GB)，暂停新下载并保留所有媒体，请人工清理", gib)
	}
	return fmt.Sprintf("磁盘空间不足(剩余 %.1f GB)，暂停新下载，稍后自动重试", gib)
}

// resolveDiskProbePath returns the nearest existing directory at or above path.
//
// A new task's temp directory does not exist yet: the worker only builds the
// path here and the downloader creates it later. statfs on a missing path
// fails, and treating that as "unknown" silently disabled the whole low-disk
// guard for every new task. Walking up to the nearest existing ancestor always
// lands on the same filesystem the task will write to.
func resolveDiskProbePath(path string) (string, bool) {
	cleaned := strings.TrimSpace(path)
	if cleaned == "" {
		return "", false
	}
	current := filepath.Clean(cleaned)
	for {
		info, err := os.Stat(current)
		if err == nil {
			if info.IsDir() {
				return current, true
			}
			current = filepath.Dir(current)
			continue
		}
		if !os.IsNotExist(err) {
			// Permission problems and broken mounts are not "missing"; walking
			// further up would probe an unrelated filesystem.
			return "", false
		}
		parent := filepath.Dir(current)
		if parent == current {
			return "", false
		}
		current = parent
	}
}

// freeDiskBytesFn is a test seam. Production always uses freeDiskBytes; tests
// need to simulate a full or unmeasurable disk on a machine that has neither.
var freeDiskBytesFn = freeDiskBytes

// applyDiskGuard enforces the thresholds before a task starts downloading.
// It returns true when the task must not proceed (it has already been paused).
func (w *Worker) applyDiskGuard(ctx context.Context, task tasks.Task, taskTempDir string) bool {
	probe, ok := resolveDiskProbePath(taskTempDir)
	if !ok {
		probe = "."
	}
	free := freeDiskBytesFn(probe)
	if free < 0 {
		// Never fail silently: an unmeasurable disk must be visible, but it must
		// not block every download forever either.
		w.warnDiskProbeFailure(ctx, task, probe)
		return false
	}
	w.maybeWarnLowDisk(ctx, task, free)
	if pause, reason := diskGuardDecision(free); pause {
		w.pauseForDisk(ctx, task, free, reason)
		return true
	}
	return false
}

// stopIfDiskCritical aborts a running download when free space falls below the
// critical threshold.
//
// It runs from the progress goroutine, so it can react while a large download
// is filling the disk — the pre-start check alone cannot. The task is paused
// (durable, retryable, no retry budget consumed) before the process tree is
// killed, so the cancellation is never mistaken for a failure.
func (w *Worker) stopIfDiskCritical(ctx context.Context, task tasks.Task) bool {
	if w.downloader == nil {
		return false
	}
	probe, ok := resolveDiskProbePath(w.downloader.TaskTempDir(task.ID))
	if !ok {
		return false
	}
	free := freeDiskBytesFn(probe)
	if free < 0 || free >= diskCriticalThreshold {
		return false
	}
	log.Printf("critical disk during download: %.1f GB free, stopping task %s",
		float64(free)/float64(int64(1)<<30), task.ID)
	message := diskGuardMessage(free, "critical")
	// Order matters and is asserted by TestCriticalDiskStopsBeforeNotifying:
	// persist, kill the download, re-queue, and only then notify. A blocked
	// Telegram call must never keep a download alive on a full disk.
	w.persistDiskPause(task, message)
	w.cancelInflight(task.ID)
	w.scheduleDiskResume(ctx, task)
	go w.notifyDiskPause(task, message)
	return true
}

// warnDiskProbeFailure reports a measurement failure once per interval instead
// of pretending the disk is fine.
func (w *Worker) warnDiskProbeFailure(ctx context.Context, task tasks.Task, probe string) {
	now := time.Now().UTC()
	if !w.lastDiskProbeWarn.IsZero() && now.Sub(w.lastDiskProbeWarn) < diskWarnInterval {
		return
	}
	w.lastDiskProbeWarn = now
	message := fmt.Sprintf("磁盘空间检测失败（探测路径 %s），本次未执行低磁盘准入检查，请人工确认磁盘状态", probe)
	log.Printf("disk guard probe failed: %s", message)
	if w.notifier != nil {
		w.sendTextToActiveDeliveries(ctx, task, message)
	}
}

// pauseForDisk returns the task to the queue instead of failing it.
//
// Failing would consume a retry attempt and, worse, mark a download that never
// started as a failed task. The durable schedule is what lets the same record
// resume once space is available, without touching any artifact.
// diskPausePrefix marks a pause the disk guard persisted. The download loop
// uses it to tell "paused by disk" apart from a real failure.
const diskPausePrefix = "磁盘空间"

// persistDiskPause writes the pause state before anything else happens.
// It is the only step that must complete for the task to survive a crash.
func (w *Worker) persistDiskPause(task tasks.Task, message string) bool {
	if w.ledger == nil {
		return false
	}
	_, applied, err := w.ledger.UpdateActive(task.ID, func(record *tasks.Record) {
		record.Status = tasks.StatusPending
		record.Error = ""
		record.Warning = message
		record.Task.Status = tasks.StatusPending
		record.Task.Error = ""
		record.Task.Warning = message
		record.Task.UpdatedAt = time.Now().UTC()
	})
	if err != nil {
		log.Printf("pause task %s: ledger update failed: %v", task.ID, err)
		return false
	}
	return applied
}

// scheduleDiskResume re-queues the paused task after a delay.
func (w *Worker) scheduleDiskResume(ctx context.Context, task tasks.Task) {
	if w.scheduler == nil {
		// Without a durable scheduler there is no safe delayed re-dispatch. The
		// task stays pending in the ledger and a restart or the next manual
		// submission picks it up; pushing it back now would spin the worker.
		log.Printf("task %s left pending: no scheduler available for a delayed retry", task.ID)
		return
	}
	if err := w.scheduler.Schedule(ctx, task.ID, time.Now().UTC().Add(diskPauseRetryDelay)); err != nil {
		log.Printf("pause task %s: schedule retry failed: %v", task.ID, err)
	}
}

// notifyDiskPause reports the pause without ever holding up the caller.
//
// A blocked Telegram send must not delay stopping a download that is filling
// the disk: the state is already persisted and the process tree is already
// killed by the time this runs.
func (w *Worker) notifyDiskPause(task tasks.Task, message string) {
	if w.notifier == nil {
		return
	}
	notifyCtx, cancel := context.WithTimeout(context.WithoutCancel(context.Background()), 20*time.Second)
	defer cancel()
	w.sendTextToActiveDeliveries(notifyCtx, task, message)
}

// pauseForDisk is the pre-start path: nothing is running, so the notification
// can be sent synchronously.
func (w *Worker) pauseForDisk(ctx context.Context, task tasks.Task, free int64, reason string) {
	message := diskGuardMessage(free, reason)
	log.Printf("task %s paused: %s", task.ID, message)
	w.persistDiskPause(task, message)
	w.sendTextToActiveDeliveries(ctx, task, message)
	w.scheduleDiskResume(ctx, task)
}

// diskPauseMessage returns the persisted pause reason, or "" when the task is
// not paused by the disk guard.
func (w *Worker) diskPauseMessage(id string) string {
	if w.ledger == nil {
		return ""
	}
	record, ok := w.ledger.Get(id)
	if !ok || record.Status != tasks.StatusPending {
		return ""
	}
	if !strings.HasPrefix(record.Warning, diskPausePrefix) {
		return ""
	}
	return record.Warning
}

// maybeWarnLowDisk emits a rate-limited reminder when space is getting short.
// It deliberately does not touch any file: the only safe response to low space
// is to stop starting work and tell the operator.
func (w *Worker) maybeWarnLowDisk(ctx context.Context, task tasks.Task, free int64) {
	if free < 0 || free >= diskWarnThreshold || silentSocialTask(task) {
		return
	}
	now := time.Now().UTC()
	if !w.lastDiskWarn.IsZero() && now.Sub(w.lastDiskWarn) < diskWarnInterval {
		return
	}
	w.lastDiskWarn = now
	message := fmt.Sprintf("磁盘空间偏低(剩余 %.1f GB)，低于 %d GiB 提醒阈值，请安排清理",
		float64(free)/float64(int64(1)<<30), diskWarnThreshold>>30)
	log.Printf("low disk warning: %s", message)
	if w.notifier != nil {
		w.sendTextToActiveDeliveries(ctx, task, message)
	}
}
