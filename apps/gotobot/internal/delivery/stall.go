package delivery

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"
)

// DefaultUploadStallTimeout is how long an upload may continue without any
// real progress before it is treated as stalled. It is deliberately an
// idle timeout, never a total-duration timeout: an upload that keeps
// reporting progress may run as long as it needs.
const DefaultUploadStallTimeout = 15 * time.Minute

// ErrUncertain marks an upload failure whose remote publish outcome cannot be
// proven either way. Delivery must record uncertainty instead of failure:
// no automatic retransmission and no media deletion, because a duplicate
// publication or the only evidence copy may be at stake.
var ErrUncertain = errors.New("delivery outcome uncertain")

// IsUncertain reports whether an error carries the uncertain-outcome marker.
func IsUncertain(err error) bool {
	return errors.Is(err, ErrUncertain)
}

// UncertainError wraps a stall or interruption so the worker can record an
// uncertain delivery outcome instead of a retryable failure.
type UncertainError struct {
	Detail string
}

func (e *UncertainError) Error() string { return e.Detail }

func (e *UncertainError) Unwrap() error { return ErrUncertain }

// NewUncertainError builds an uncertain-outcome error with a human-readable
// detail line.
func NewUncertainError(detail string) error {
	return &UncertainError{Detail: detail}
}

// StallWatcher watches a single upload and cancels its derived context when
// no real progress has been reported for the idle window. The parent context
// is never touched: only the upload itself is abandoned.
type StallWatcher struct {
	maxIdle time.Duration
	last    atomic.Int64 // unix nano of the last reported progress
	cancel  context.CancelFunc
	done    chan struct{}
	stalled atomic.Bool
}

// NewStallWatcher derives a context from parent that is canceled as soon as
// no progress has been marked for maxIdle (0 selects the 15 minute default).
// The returned watcher must always be stopped with Stop.
func NewStallWatcher(parent context.Context, maxIdle time.Duration) (*StallWatcher, context.Context) {
	if maxIdle <= 0 {
		maxIdle = DefaultUploadStallTimeout
	}
	inner, cancel := context.WithCancel(parent)
	watcher := &StallWatcher{maxIdle: maxIdle, cancel: cancel, done: make(chan struct{})}
	watcher.last.Store(time.Now().UnixNano())
	go watcher.loop(inner)
	return watcher, inner
}

func (w *StallWatcher) loop(ctx context.Context) {
	defer close(w.done)
	// A check interval one fifth of the idle window bounds the overshoot
	// without busy-looping.
	interval := w.maxIdle / 5
	if interval < time.Second {
		interval = time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			last := time.Unix(0, w.last.Load())
			if time.Since(last) > w.maxIdle {
				w.stalled.Store(true)
				w.cancel()
				return
			}
		}
	}
}

// MarkProgress records a real progress event. Callers must only call it for
// evidence that bytes are actually moving (a part acknowledged, output from
// the uploader process) — never on a timer.
func (w *StallWatcher) MarkProgress() {
	if w == nil {
		return
	}
	w.last.Store(time.Now().UnixNano())
}

// Stalled reports whether the watcher fired because progress went silent.
func (w *StallWatcher) Stalled() bool {
	return w != nil && w.stalled.Load()
}

// Idle returns how long ago the last progress event was seen.
func (w *StallWatcher) Idle() time.Duration {
	if w == nil {
		return 0
	}
	return time.Since(time.Unix(0, w.last.Load()))
}

// Stop releases the watcher. It is safe to call more than once.
func (w *StallWatcher) Stop() {
	if w == nil {
		return
	}
	w.cancel()
	<-w.done
}

// StalledUploadError builds the failure for an upload that was abandoned
// because its progress went silent. provablyUnpublished marks uploads whose
// transport died before the publish step, where a retry is known to be safe.
func StalledUploadError(idle time.Duration, provablyUnpublished bool, detail string) error {
	message := fmt.Sprintf("upload stalled: no real progress for %s", idle.Round(time.Second))
	if detail != "" {
		message += " (" + detail + ")"
	}
	if provablyUnpublished {
		// The transport is known to have died before the publish step, so the
		// remote cannot hold the media and a retry cannot duplicate it.
		return errors.New(message + "; the upload never reached the publish step")
	}
	return NewUncertainError(message + "; the publish outcome cannot be confirmed, so no automatic retransmission is attempted and the media is retained")
}

// UncertainCommandOutcome is the CLI-uploader failure policy: an external
// uploader process that fails, stalls or exits abnormally leaves the publish
// outcome unproven. Percentages, log lines and progress bars in its output
// are NOT evidence about the remote state — they may describe chunks, other
// files, preprocessing or stale status — so every CLI failure is recorded as
// uncertain: media is retained and no automatic retransmission happens.
// Only a platform API that confirms the publish step (like the gotd upload
// progress feed combined with its post-upload Media RPC ordering) may claim
// "not published".
func UncertainCommandOutcome(tool, context string) error {
	detail := tool + " exited without reliable stage evidence; the publish outcome cannot be proven"
	if context != "" {
		detail += " (" + context + ")"
	}
	detail += "; media retained, no automatic retransmission"
	return NewUncertainError(detail)
}