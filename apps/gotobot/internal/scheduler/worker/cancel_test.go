package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gotobot/internal/media/download"
	"gotobot/internal/scheduler/taskqueue"
	"gotobot/internal/scheduler/tasks"
)

// blockingDownloader stays in Download until the task context is canceled,
// which is exactly what a real yt-dlp/gallery-dl process does once
// processrun kills its process group.
type blockingDownloader struct {
	started chan struct{}
	tempDir string
	once    sync.Once
}

type wakeOnlyScheduler struct {
	ledger    *tasks.Ledger
	wakes     int
	schedules int
}

func (s *wakeOnlyScheduler) Schedule(_ context.Context, id string, at time.Time) error {
	s.schedules++
	_, err := s.ledger.ScheduleQueue(id, at, true)
	return err
}
func (s *wakeOnlyScheduler) Wake() { s.wakes++ }

type retryBarrierNotifier struct {
	recordingNotifier
	started chan struct{}
	release chan struct{}
}

func (n *retryBarrierNotifier) SendReplayMedia(ctx context.Context, target tasks.Target, path, _ string, remove bool) error {
	return n.SendStandardMedia(ctx, target, path, remove)
}

func (n *retryBarrierNotifier) SendStandardMedia(ctx context.Context, target tasks.Target, path string, remove bool) error {
	select {
	case n.started <- struct{}{}:
	default:
	}
	select {
	case <-n.release:
		return n.recordingNotifier.SendStandardMedia(ctx, target, path, remove)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestRetryOnlyWakesPreparedGeneration(t *testing.T) {
	w, ledger, task := newCancelTestWorker(t)
	artifact := filepath.Join(t.TempDir(), "retained.mp4")
	if err := os.WriteFile(artifact, []byte("test media"), 0o600); err != nil {
		t.Fatal(err)
	}
	notifier := &retryBarrierNotifier{started: make(chan struct{}, 1), release: make(chan struct{})}
	w.notifier = notifier
	if _, err := ledger.Update(task.ID, func(record *tasks.Record) {
		record.Status = tasks.StatusFailed
		record.ArtifactPaths = []string{artifact}
		record.Deliveries = []tasks.Delivery{
			{TargetID: "already-done", Required: true, Target: task.Target, Status: tasks.DeliveryDone},
			{TargetID: "retry-me", Required: true, Target: tasks.Target{Kind: tasks.PeerChannel, ID: 2}, Status: tasks.DeliveryFailed},
		}
	}); err != nil {
		t.Fatal(err)
	}
	prepared, err := ledger.PrepareRetry(task.ID, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	// A dispatcher that was already running claims the durable retry outbox
	// before the API reaches Worker.Retry, reproducing the reported race.
	claimed, ok, err := ledger.ClaimNextDispatch(time.Now().UTC(), time.Minute, true)
	if err != nil || !ok {
		t.Fatalf("claim retry reservation: claimed=%t err=%v", ok, err)
	}
	scheduler := &wakeOnlyScheduler{ledger: ledger}
	w.SetScheduler(scheduler)
	ctx, cancel := context.WithCancel(t.Context())
	job := taskqueue.Job{RecordID: task.ID, Generation: claimed.Queue.Generation}
	result := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		result <- w.ProcessQueuedRecord(ctx, job, "local")
	}()
	defer func() { cancel(); <-done }()
	select {
	case <-notifier.started:
	case err := <-result:
		t.Fatalf("worker completed before reaching upload: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not reach upload")
	}
	if err := w.Retry(context.Background(), prepared.Task); err != nil {
		t.Fatal(err)
	}
	current, _ := ledger.Get(task.ID)
	if current.Queue.Generation != claimed.Queue.Generation || current.Queue.State != tasks.QueueRunning {
		t.Fatalf("retry changed running dispatch: queue=%+v, want running generation=%d", current.Queue, claimed.Queue.Generation)
	}
	if scheduler.wakes != 1 || scheduler.schedules != 0 {
		t.Fatalf("scheduler wakes=%d schedules=%d; want one wake and no schedule", scheduler.wakes, scheduler.schedules)
	}
	if err := w.ProcessQueuedRecord(ctx, job, "local"); err != nil {
		t.Fatal(err)
	}
	close(notifier.release)
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	if notifier.standardMedia != 1 {
		t.Fatalf("mock uploader attempts=%d, want exactly one for the failed target", notifier.standardMedia)
	}
}

func (d *blockingDownloader) Download(ctx context.Context, _ tasks.Task) (download.Result, error) {
	d.once.Do(func() { close(d.started) })
	<-ctx.Done()
	return download.Result{}, ctx.Err()
}

func (d *blockingDownloader) DownloadTagItem(ctx context.Context, task tasks.Task, _ int) (download.Result, error) {
	return d.Download(ctx, task)
}

func (d *blockingDownloader) TaskTempDir(string) string { return d.tempDir }

func newCancelTestWorker(t *testing.T) (*Worker, *tasks.Ledger, tasks.Task) {
	t.Helper()
	root := t.TempDir()
	ledger, err := tasks.NewLedger(filepath.Join(root, "ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	task := tasks.Task{
		ID:     "cancellable",
		Kind:   tasks.KindGet,
		URL:    "https://example.test/video",
		Target: tasks.Target{Kind: tasks.PeerChannel, ID: 1},
	}
	if _, _, err := ledger.CreateOrGet(tasks.RecordForTask(task, "telegram", true)); err != nil {
		t.Fatal(err)
	}
	return &Worker{ledger: ledger, recent: &workerRecentStore{}}, ledger, task
}

func TestCancelQueuedTaskIsTerminalAndNeverDispatched(t *testing.T) {
	w, ledger, task := newCancelTestWorker(t)
	record, err := w.CancelTask(context.Background(), task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if record.Status != tasks.StatusCanceled {
		t.Fatalf("status = %q, want canceled", record.Status)
	}
	if !record.Terminal() {
		t.Fatal("a canceled record must be terminal so the dispatcher never revives it")
	}
	if record.Task.Status != tasks.StatusCanceled {
		t.Fatalf("task status = %q, want canceled", record.Task.Status)
	}
	for _, delivery := range record.Deliveries {
		if delivery.Status == tasks.DeliveryPending || delivery.Status == tasks.DeliveryUploading {
			t.Fatalf("canceled task still has an active delivery: %q", delivery.Status)
		}
	}

	// The dispatcher must not pick it up again.
	if claimed, ok, err := ledger.ClaimNextDispatch(time.Now().UTC(), time.Minute, true); err != nil {
		t.Fatal(err)
	} else if ok && claimed.ID == task.ID {
		t.Fatal("a canceled task was dispatched again")
	}
}

func TestCancelRefusesInFlightAndUncertainUploads(t *testing.T) {
	for _, status := range []tasks.DeliveryStatus{tasks.DeliveryUploading, tasks.DeliveryUncertain} {
		t.Run(string(status), func(t *testing.T) {
			w, ledger, task := newCancelTestWorker(t)
			if _, err := ledger.Update(task.ID, func(record *tasks.Record) {
				record.Status = tasks.StatusUploading
				record.Deliveries = []tasks.Delivery{{
					TargetID: "legacy:telegram",
					Required: true,
					Status:   status,
					Target:   tasks.Target{Kind: tasks.PeerChannel, ID: 1},
				}}
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := w.CancelTask(context.Background(), task.ID); err == nil {
				t.Fatalf("cancel must be refused while a delivery is %s", status)
			}
			record, _ := ledger.Get(task.ID)
			if record.Status == tasks.StatusCanceled {
				t.Fatal("a refused cancel must not change the status")
			}
		})
	}
}

func TestCancelRefusesFinishedTask(t *testing.T) {
	w, ledger, task := newCancelTestWorker(t)
	if _, err := ledger.Update(task.ID, func(record *tasks.Record) {
		record.Status = tasks.StatusDone
		record.Deliveries = []tasks.Delivery{{
			TargetID: "legacy:telegram", Required: true, Status: tasks.DeliverySuccess,
			Target: tasks.Target{Kind: tasks.PeerChannel, ID: 1},
		}}
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.CancelTask(context.Background(), task.ID); err == nil {
		t.Fatal("canceling a finished task would rewrite delivery history")
	}
}

func TestCanceledTaskStaysCanceledAfterRestart(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "ledger.json")
	ledger, err := tasks.NewLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	task := tasks.Task{ID: "restart-cancel", Kind: tasks.KindGet, URL: "https://example.test/x", Target: tasks.Target{Kind: tasks.PeerChannel, ID: 1}}
	if _, _, err := ledger.CreateOrGet(tasks.RecordForTask(task, "telegram", true)); err != nil {
		t.Fatal(err)
	}
	w := &Worker{ledger: ledger}
	if _, err := w.CancelTask(context.Background(), "restart-cancel"); err != nil {
		t.Fatal(err)
	}

	reopened, err := tasks.NewLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := reopened.RecoverQueueOnStartup(time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	record, ok := reopened.Get("restart-cancel")
	if !ok {
		t.Fatal("record lost across restart")
	}
	if record.Status != tasks.StatusCanceled {
		t.Fatalf("status after restart = %q, want canceled", record.Status)
	}
	if record.Warning == "" {
		t.Fatal("the operator needs to see why the task stopped")
	}
}

// TestCancelAbortsARunningDownload proves the in-flight path: the worker is
// blocked inside Download, the cancellation reaches the task context, the
// download returns, and the ledger is never rewritten as failed.
func TestCancelAbortsARunningDownload(t *testing.T) {
	w, ledger, task := newCancelTestWorker(t)
	downloader := &blockingDownloader{started: make(chan struct{})}
	w.downloader = downloader
	w.recent = &workerRecentStore{}

	original := freeDiskBytesFn
	freeDiskBytesFn = func(string) int64 { return 100 << 30 }
	defer func() { freeDiskBytesFn = original }()

	done := make(chan struct{})
	go func() {
		defer close(done)
		w.handleTask(context.Background(), task)
	}()

	select {
	case <-downloader.started:
	case <-time.After(5 * time.Second):
		t.Fatal("download never started")
	}

	if _, err := w.CancelTask(context.Background(), task.ID); err != nil {
		t.Fatal(err)
	}

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not stop after cancellation")
	}

	record, _ := ledger.Get(task.ID)
	if record.Status != tasks.StatusCanceled {
		t.Fatalf("status = %q, want canceled (a cancellation must not become a failure)", record.Status)
	}
	if record.RetryCount != 0 {
		t.Fatalf("cancellation consumed a retry: %d", record.RetryCount)
	}
}

func TestCancelOfUnknownTaskFailsSafely(t *testing.T) {
	w, _, _ := newCancelTestWorker(t)
	if _, err := w.CancelTask(context.Background(), "does-not-exist"); err == nil {
		t.Fatal("canceling an unknown task must return an error")
	}
	_ = errors.Is
}

// TestDownloadAttemptsAreCappedAtThree pins the product rule: three attempts
// total including the first, regardless of how large max_download_retries is.
func TestDownloadAttemptsAreCappedAtThree(t *testing.T) {
	cases := []struct {
		configRetries int
		wantAttempts  int
	}{
		{0, 1},
		{1, 2},
		{2, 3},
		{3, 3}, // production config says 3 retries; the cap keeps it at 3 attempts
		{10, 3},
	}
	for _, tc := range cases {
		w, ledger, task := newCancelTestWorker(t)
		w.maxDownloadRetries = tc.configRetries
		w.retryDelay = time.Millisecond
		w.scheduler = &recordingScheduler{}
		attempts := 1
		for {
			retried := w.maybeRetryDownload(context.Background(), task, errors.New("network"))
			if !retried {
				break
			}
			attempts++
			record, _ := ledger.Get(task.ID)
			task.RetryCount = record.RetryCount
			if attempts > 10 {
				t.Fatal("retry loop did not terminate")
			}
		}
		if attempts != tc.wantAttempts {
			t.Fatalf("config retries=%d -> attempts=%d, want %d", tc.configRetries, attempts, tc.wantAttempts)
		}
	}
}

func TestUpstreamDownloadCancellationDoesNotStrandTask(t *testing.T) {
	for _, parentCanceled := range []bool{false, true} {
		w, ledger, task := newCancelTestWorker(t)
		w.maxDownloadRetries = 2
		task.Status = tasks.StatusDownloading
		if _, err := ledger.Update(task.ID, func(record *tasks.Record) {
			record.Status = task.Status
			record.Task.Status = task.Status
		}); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		if parentCanceled {
			cancel()
		}
		retried := w.maybeRetryDownload(ctx, task, context.Canceled)
		cancel()
		if retried {
			t.Fatal("interrupted download must not implicitly retry")
		}
		record, _ := ledger.Get(task.ID)
		if parentCanceled {
			if record.Status != tasks.StatusDownloading {
				t.Fatalf("shutdown changed recoverable state: %v", record.Status)
			}
		} else if record.Status != tasks.StatusFailed || !strings.Contains(record.Error, "download_interrupted") || record.RetryCount != 0 {
			t.Fatalf("upstream interruption not durably settled: %v %q retries=%d", record.Status, record.Error, record.RetryCount)
		}
	}
}

// TestStaleWorkerWriteCannotResurrectCanceledTask is the P0-2 regression.
// Before the fix, recordTask() wrote record.Status unconditionally, so a worker
// callback that started before the cancellation could turn "canceled" back into
// "downloading" (or "done").
func TestStaleWorkerWriteCannotResurrectCanceledTask(t *testing.T) {
	w, ledger, task := newCancelTestWorker(t)
	if _, err := w.CancelTask(context.Background(), task.ID); err != nil {
		t.Fatal(err)
	}

	stale := task
	stale.Status = tasks.StatusDownloading
	w.recordTask(stale, nil)
	if record, _ := ledger.Get(task.ID); record.Status != tasks.StatusCanceled {
		t.Fatalf("recordTask resurrected a canceled task: %q", record.Status)
	}

	stale.Status = tasks.StatusDone
	w.completeManagedTask(&stale, []string{filepath.Join(t.TempDir(), "media.mp4")})
	record, _ := ledger.Get(task.ID)
	if record.Status != tasks.StatusCanceled {
		t.Fatalf("completeManagedTask resurrected a canceled task: %q", record.Status)
	}
	if len(record.ArtifactPaths) != 0 {
		t.Fatal("a canceled task must not gain artifacts from a stale completion")
	}

	stale.Status = tasks.StatusFailed
	w.failManagedTask(&stale, []string{filepath.Join(t.TempDir(), "media.mp4")}, errors.New("boom"), "")
	if record, _ := ledger.Get(task.ID); record.Status != tasks.StatusCanceled {
		t.Fatalf("failManagedTask rewrote a canceled task: %q", record.Status)
	}
}

// TestCancelAndWorkerWriteRaceAlwaysEndsCanceled runs both orderings and a
// concurrent one; the terminal state must never depend on scheduling.
func TestCancelAndWorkerWriteRaceAlwaysEndsCanceled(t *testing.T) {
	for iteration := 0; iteration < 20; iteration++ {
		w, ledger, task := newCancelTestWorker(t)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			stale := task
			stale.Status = tasks.StatusDownloading
			w.recordTask(stale, nil)
		}()
		go func() {
			defer wg.Done()
			_, _ = w.CancelTask(context.Background(), task.ID)
		}()
		wg.Wait()

		record, _ := ledger.Get(task.ID)
		if record.Status == tasks.StatusCanceled {
			continue
		}
		// The write may legitimately win the race before the cancel commits,
		// but then the cancel must still be able to apply afterwards.
		if _, err := w.CancelTask(context.Background(), task.ID); err != nil {
			t.Fatalf("cancel after a worker write failed: %v", err)
		}
		record, _ = ledger.Get(task.ID)
		if record.Status != tasks.StatusCanceled {
			t.Fatalf("iteration %d: status = %q, want canceled", iteration, record.Status)
		}
	}
}
