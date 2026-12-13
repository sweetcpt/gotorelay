package worker

import (
	"context"
	"errors"
	"time"

	"gotobot/internal/scheduler/tasks"
)

// errTaskCanceled aborts a delivery loop that is running for a task the
// operator stopped. It is a sentinel so callers can tell it apart from a real
// delivery failure and avoid writing a failure state.
var errTaskCanceled = errors.New("task canceled by operator")

// beginCancelable gives one task its own cancelable context and registers the
// cancel func so an operator request can abort the running download.
//
// The downloader runs yt-dlp/gallery-dl/ffmpeg through processrun, which kills
// the whole process group when this context is canceled, so a canceled task
// leaves no orphaned download behind.
func (w *Worker) beginCancelable(ctx context.Context, id string) (context.Context, func()) {
	taskCtx, cancel := context.WithCancel(ctx)
	w.cancelMu.Lock()
	if w.cancels == nil {
		w.cancels = make(map[string]context.CancelFunc)
	}
	w.cancels[id] = cancel
	w.cancelMu.Unlock()

	return taskCtx, func() {
		w.cancelMu.Lock()
		delete(w.cancels, id)
		w.cancelMu.Unlock()
		cancel()
	}
}

// CancelTask persists the cancellation first, then aborts the running process.
//
// Persisting first means a crash between the two steps still leaves a canceled
// record instead of a task that silently resumes. The ledger refuses the
// request when a delivery is in flight or uncertain, so this never turns an
// unknown delivery into a false "canceled" claim.
func (w *Worker) CancelTask(ctx context.Context, id string) (tasks.Record, error) {
	return w.CancelTaskIf(ctx, id, nil)
}

func (w *Worker) CancelTaskIf(_ context.Context, id string, accept func(tasks.Record) bool) (tasks.Record, error) {
	if w.ledger == nil {
		return tasks.Record{}, errors.New("task ledger is not configured")
	}
	record, err := w.ledger.CancelIf(id, time.Now().UTC(), accept)
	if err != nil {
		return record, err
	}
	w.cancelInflight(id)
	return record, nil
}

func (w *Worker) cancelInflight(id string) {
	w.cancelMu.Lock()
	cancel := w.cancels[id]
	w.cancelMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// taskCanceled reports whether the ledger already recorded a cancellation.
// The worker checks it before writing any failure state so a cancellation can
// never be rewritten into "failed" (which would consume a retry and mislead the
// operator).
func (w *Worker) taskCanceled(id string) bool {
	if w.ledger == nil {
		return false
	}
	record, ok := w.ledger.Get(id)
	return ok && record.Status == tasks.StatusCanceled
}
