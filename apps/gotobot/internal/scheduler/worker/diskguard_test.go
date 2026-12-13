package worker

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"gotobot/internal/scheduler/tasks"
)

type recordingScheduler struct {
	calls []struct {
		id string
		at time.Time
	}
}

func (s *recordingScheduler) Schedule(_ context.Context, id string, at time.Time) error {
	s.calls = append(s.calls, struct {
		id string
		at time.Time
	}{id, at})
	return nil
}

func (s *recordingScheduler) Wake() {}

func TestDiskGuardThresholds(t *testing.T) {
	const gib = int64(1) << 30
	cases := []struct {
		free   int64
		pause  bool
		reason string
		note   string
	}{
		{-1, false, "", "unknown platform must not block downloads"},
		{0, true, "critical", "no space at all"},
		{gib / 2, true, "critical", "below 1 GiB"},
		{gib - 1, true, "critical", "just below the 1 GiB emergency stop"},
		{gib, false, "", "exactly 1 GiB is allowed to start"},
		{gib + 1, false, "", "just above the emergency stop"},
		{5*gib - 1, false, "", "low disk space no longer blocks a new download"},
		{5 * gib, false, "", "5 GiB still starts"},
		{20 * gib, false, "", "plenty of space"},
		{40 * gib, false, "", "plenty of space"},
	}
	for _, tc := range cases {
		pause, reason := diskGuardDecision(tc.free)
		if pause != tc.pause {
			t.Fatalf("free=%d pause=%v want %v (%s)", tc.free, pause, tc.pause, tc.note)
		}
		if reason != tc.reason {
			t.Fatalf("free=%d reason=%q want %q (%s)", tc.free, reason, tc.reason, tc.note)
		}
	}
}

func TestPauseForDiskKeepsTaskPendingAndSchedulesRetry(t *testing.T) {
	root := t.TempDir()
	ledger, err := tasks.NewLedger(filepath.Join(root, "ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	task := tasks.Task{
		ID:     "paused",
		Kind:   tasks.KindGet,
		URL:    "https://example.test/video",
		Target: tasks.Target{Kind: tasks.PeerChannel, ID: 1},
	}
	if _, _, err := ledger.CreateOrGet(tasks.RecordForTask(task, "telegram", true)); err != nil {
		t.Fatal(err)
	}

	scheduler := &recordingScheduler{}
	w := &Worker{ledger: ledger, scheduler: scheduler}
	before := time.Now().UTC()
	w.pauseForDisk(context.Background(), task, 2<<30, "low")

	record, found := ledger.Get("paused")
	if !found {
		t.Fatal("record disappeared")
	}
	if record.Status == tasks.StatusFailed {
		t.Fatal("a paused download must not be marked failed")
	}
	if record.Status != tasks.StatusPending {
		t.Fatalf("status = %q, want pending", record.Status)
	}
	if record.RetryCount != 0 {
		t.Fatalf("a disk pause must not consume a retry attempt: %d", record.RetryCount)
	}
	if record.Warning == "" {
		t.Fatal("the pause reason must be visible on the record")
	}
	if len(scheduler.calls) != 1 {
		t.Fatalf("scheduler calls = %d, want 1", len(scheduler.calls))
	}
	if scheduler.calls[0].id != "paused" {
		t.Fatalf("scheduled %q, want paused", scheduler.calls[0].id)
	}
	if !scheduler.calls[0].at.After(before) {
		t.Fatalf("retry must be scheduled in the future, got %s", scheduler.calls[0].at)
	}
}

func TestPauseForDiskWithoutSchedulerDoesNotSpin(t *testing.T) {
	root := t.TempDir()
	ledger, err := tasks.NewLedger(filepath.Join(root, "ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	task := tasks.Task{ID: "no-scheduler", Kind: tasks.KindGet, URL: "https://example.test/x", Target: tasks.Target{Kind: tasks.PeerChannel, ID: 1}}
	if _, _, err := ledger.CreateOrGet(tasks.RecordForTask(task, "telegram", true)); err != nil {
		t.Fatal(err)
	}
	w := &Worker{ledger: ledger}
	w.pauseForDisk(context.Background(), task, 1<<30, "critical")
	record, _ := ledger.Get("no-scheduler")
	if record.Status != tasks.StatusPending {
		t.Fatalf("status = %q, want pending", record.Status)
	}
}

func TestLowDiskWarningIsRateLimited(t *testing.T) {
	task := tasks.Task{ID: "warn", Kind: tasks.KindGet, Target: tasks.Target{Kind: tasks.PeerChannel, ID: 1}}
	w := &Worker{}
	w.maybeWarnLowDisk(context.Background(), task, 10<<30)
	first := w.lastDiskWarn
	if first.IsZero() {
		t.Fatal("a sub-20 GiB measurement should record a warning")
	}
	w.maybeWarnLowDisk(context.Background(), task, 9<<30)
	if !w.lastDiskWarn.Equal(first) {
		t.Fatal("repeated warnings must be rate limited")
	}
	// Plenty of space clears nothing; it simply does not warn.
	w2 := &Worker{}
	w2.maybeWarnLowDisk(context.Background(), task, 30<<30)
	if !w2.lastDiskWarn.IsZero() {
		t.Fatal("no warning above the 20 GiB threshold")
	}
}

func TestResolveDiskProbePathWalksUpToAnExistingAncestor(t *testing.T) {
	root := t.TempDir()
	missing := filepath.Join(root, "task-abc", "item-001")
	probe, ok := resolveDiskProbePath(missing)
	if !ok {
		t.Fatal("a missing task directory must still yield a usable probe path")
	}
	if probe != filepath.Clean(root) {
		t.Fatalf("probe = %q, want %q", probe, filepath.Clean(root))
	}
	if _, ok := resolveDiskProbePath(""); ok {
		t.Fatal("an empty path cannot be probed")
	}
}

// TestDiskGuardStillAppliesWhenTheTaskDirectoryDoesNotExist is the round-5
// regression: the old code called statfs on a directory the downloader had not
// created yet, got -1, and skipped the guard entirely.
func TestDiskGuardStillAppliesWhenTheTaskDirectoryDoesNotExist(t *testing.T) {
	root := t.TempDir()
	ledger, err := tasks.NewLedger(filepath.Join(root, "ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	task := tasks.Task{ID: "fresh", Kind: tasks.KindGet, URL: "https://example.test/x", Target: tasks.Target{Kind: tasks.PeerChannel, ID: 1}}
	if _, _, err := ledger.CreateOrGet(tasks.RecordForTask(task, "telegram", true)); err != nil {
		t.Fatal(err)
	}
	missingTempDir := filepath.Join(root, "task-fresh") // does not exist

	original := freeDiskBytesFn
	freeDiskBytesFn = func(string) int64 { return 512 << 20 } // below 1 GiB critical stop
	defer func() { freeDiskBytesFn = original }()

	w := &Worker{ledger: ledger, scheduler: &recordingScheduler{}}
	if !w.applyDiskGuard(context.Background(), task, missingTempDir) {
		t.Fatal("a low disk must pause the task even when its temp dir does not exist")
	}
	record, _ := ledger.Get("fresh")
	if record.Status != tasks.StatusPending || record.Warning == "" {
		t.Fatalf("task not paused: %#v", record)
	}
}

func TestDiskProbeFailureIsReportedNotSilentlySkipped(t *testing.T) {
	task := tasks.Task{ID: "probe", Kind: tasks.KindGet, Target: tasks.Target{Kind: tasks.PeerChannel, ID: 1}}
	original := freeDiskBytesFn
	freeDiskBytesFn = func(string) int64 { return -1 }
	defer func() { freeDiskBytesFn = original }()

	w := &Worker{}
	if w.applyDiskGuard(context.Background(), task, t.TempDir()) {
		t.Fatal("an unmeasurable disk must not pause on a guess")
	}
	if w.lastDiskProbeWarn.IsZero() {
		t.Fatal("an unmeasurable disk must be reported, never silently skipped")
	}
	w.applyDiskGuard(context.Background(), task, t.TempDir())
}

func TestDiskGuardAllowsAboveThePauseThreshold(t *testing.T) {
	task := tasks.Task{ID: "roomy", Kind: tasks.KindGet, Target: tasks.Target{Kind: tasks.PeerChannel, ID: 1}}
	original := freeDiskBytesFn
	freeDiskBytesFn = func(string) int64 { return 30 << 30 }
	defer func() { freeDiskBytesFn = original }()

	w := &Worker{}
	if w.applyDiskGuard(context.Background(), task, t.TempDir()) {
		t.Fatal("30 GiB free must not pause downloads")
	}
	if !w.lastDiskWarn.IsZero() {
		t.Fatal("no warning above the 20 GiB threshold")
	}
}

func TestStopIfDiskCriticalPausesAndCancels(t *testing.T) {
	w, ledger, task := newCancelTestWorker(t)
	w.downloader = &blockingDownloader{tempDir: t.TempDir()}
	ctx, release := w.beginCancelable(context.Background(), task.ID)
	defer release()

	original := freeDiskBytesFn
	freeDiskBytesFn = func(string) int64 { return 512 << 20 } // below 1 GiB
	defer func() { freeDiskBytesFn = original }()

	if !w.stopIfDiskCritical(ctx, task) {
		t.Fatal("a critical disk must stop the running download")
	}
	select {
	case <-ctx.Done():
	default:
		t.Fatal("the task context must be canceled so the process tree dies")
	}
	record, _ := ledger.Get(task.ID)
	if record.Status != tasks.StatusPending {
		t.Fatalf("status = %q, want pending (paused, not failed)", record.Status)
	}
	if record.Warning == "" {
		t.Fatal("the pause reason must be persisted")
	}
}

func TestStopIfDiskCriticalLeavesHealthyDownloadsAlone(t *testing.T) {
	w, _, task := newCancelTestWorker(t)
	w.downloader = &blockingDownloader{tempDir: t.TempDir()}
	ctx, release := w.beginCancelable(context.Background(), task.ID)
	defer release()

	original := freeDiskBytesFn
	freeDiskBytesFn = func(string) int64 { return 10 << 30 }
	defer func() { freeDiskBytesFn = original }()

	if w.stopIfDiskCritical(ctx, task) {
		t.Fatal("10 GiB free must not stop a download")
	}
	select {
	case <-ctx.Done():
		t.Fatal("a healthy context must not be canceled")
	default:
	}
}

// blockingTextNotifier wedges SendText until released, simulating a Telegram
// call that hangs while the disk is full.
type blockingTextNotifier struct {
	*recordingNotifier
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func newBlockingTextNotifier() *blockingTextNotifier {
	return &blockingTextNotifier{
		recordingNotifier: &recordingNotifier{},
		entered:           make(chan struct{}),
		release:           make(chan struct{}),
	}
}

func (n *blockingTextNotifier) SendText(context.Context, tasks.Target, string) error {
	n.once.Do(func() { close(n.entered) })
	<-n.release
	return nil
}

// TestCriticalDiskStopsDownloadBeforeNotifying is the P0-4 regression: the old
// order was pause -> synchronous Telegram -> cancel, so a blocked notification
// kept the download alive on a full disk.
func TestCriticalDiskStopsDownloadBeforeNotifying(t *testing.T) {
	w, ledger, task := newCancelTestWorker(t)
	w.downloader = &blockingDownloader{tempDir: t.TempDir()}
	notifier := newBlockingTextNotifier()
	w.notifier = notifier

	ctx, release := w.beginCancelable(context.Background(), task.ID)
	defer release()

	original := freeDiskBytesFn
	freeDiskBytesFn = func(string) int64 { return 512 << 20 }
	defer func() { freeDiskBytesFn = original }()

	if !w.stopIfDiskCritical(ctx, task) {
		t.Fatal("critical disk must stop the download")
	}

	// The cancellation must already be in effect even though the notification
	// is still blocked.
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("download context was not canceled while the notification was blocked")
	}

	record, _ := ledger.Get(task.ID)
	if record.Status != tasks.StatusPending || record.Warning == "" {
		t.Fatalf("pause was not persisted before notifying: %#v", record)
	}
	if record.Status == tasks.StatusCanceled {
		t.Fatal("a disk pause must not be recorded as an operator cancel")
	}

	// The notification must still happen, just not on the critical path.
	select {
	case <-notifier.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("pause notification never ran")
	}
	close(notifier.release)
}
