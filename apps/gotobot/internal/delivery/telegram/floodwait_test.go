package telegram

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

type stubInvoker struct {
	errs  []error
	calls int
}

func (s *stubInvoker) Invoke(_ context.Context, _ bin.Encoder, _ bin.Decoder) error {
	var err error
	if s.calls < len(s.errs) {
		err = s.errs[s.calls]
	}
	s.calls++
	return err
}

func floodWaitErr(seconds int) error {
	e := tgerr.New(420, tgerr.ErrFloodWait)
	e.Argument = seconds
	return e
}

// newTestMiddleware records slept durations instead of blocking.
func newTestMiddleware(maxRetries int, maxDelay time.Duration) (*floodWaitMiddleware, *[]time.Duration) {
	slept := &[]time.Duration{}
	m := newFloodWaitMiddleware(maxRetries, maxDelay)
	m.sleep = func(_ context.Context, d time.Duration) error {
		*slept = append(*slept, d)
		return nil
	}
	m.onRetry = nil
	return m, slept
}

func TestFloodWaitMiddlewareRetriesAndSucceeds(t *testing.T) {
	// The production failure: a 3 second FLOOD_WAIT killed the whole delivery.
	inv := &stubInvoker{errs: []error{floodWaitErr(3)}}
	m, slept := newTestMiddleware(5, time.Minute)

	if err := m.Handle(inv)(context.Background(), nil, nil); err != nil {
		t.Fatalf("expected retry to succeed, got %v", err)
	}
	if inv.calls != 2 {
		t.Fatalf("invoker calls = %d, want 2", inv.calls)
	}
	if len(*slept) != 1 || (*slept)[0] != 4*time.Second {
		t.Fatalf("slept = %v, want one 4s wait (hint + 1s)", *slept)
	}
}

func TestFloodWaitMiddlewareGivesUpAfterMaxRetries(t *testing.T) {
	inv := &stubInvoker{errs: []error{
		floodWaitErr(1), floodWaitErr(1), floodWaitErr(1), floodWaitErr(1),
	}}
	m, slept := newTestMiddleware(2, time.Minute)

	err := m.Handle(inv)(context.Background(), nil, nil)
	if _, ok := tgerr.AsFloodWait(err); !ok {
		t.Fatalf("expected the flood wait error to surface, got %v", err)
	}
	if inv.calls != 3 {
		t.Fatalf("invoker calls = %d, want 3 (initial + 2 retries)", inv.calls)
	}
	if len(*slept) != 2 {
		t.Fatalf("slept %d times, want 2", len(*slept))
	}
}

func TestFloodWaitMiddlewareRejectsOverlongWait(t *testing.T) {
	// An hour-long account limit must not block the single upload worker.
	inv := &stubInvoker{errs: []error{floodWaitErr(3600)}}
	m, slept := newTestMiddleware(5, 90*time.Second)

	if err := m.Handle(inv)(context.Background(), nil, nil); err == nil {
		t.Fatal("expected overlong flood wait to be returned as an error")
	}
	if inv.calls != 1 {
		t.Fatalf("invoker calls = %d, want 1 (no retry)", inv.calls)
	}
	if len(*slept) != 0 {
		t.Fatalf("slept = %v, want no wait", *slept)
	}
}

func TestFloodWaitMiddlewarePassesThroughOtherErrors(t *testing.T) {
	other := errors.New("CHANNEL_INVALID")
	inv := &stubInvoker{errs: []error{other}}
	m, slept := newTestMiddleware(5, time.Minute)

	if err := m.Handle(inv)(context.Background(), nil, nil); !errors.Is(err, other) {
		t.Fatalf("expected the original error, got %v", err)
	}
	if inv.calls != 1 {
		t.Fatalf("invoker calls = %d, want 1", inv.calls)
	}
	if len(*slept) != 0 {
		t.Fatalf("slept = %v, want no wait", *slept)
	}
}

func TestFloodWaitMiddlewareStopsOnContextCancel(t *testing.T) {
	inv := &stubInvoker{errs: []error{floodWaitErr(3), floodWaitErr(3)}}
	m := newFloodWaitMiddleware(5, time.Minute)
	m.onRetry = nil
	m.sleep = func(_ context.Context, _ time.Duration) error { return context.Canceled }

	if err := m.Handle(inv)(context.Background(), nil, nil); err == nil {
		t.Fatal("expected the flood wait error when the wait is interrupted")
	}
	if inv.calls != 1 {
		t.Fatalf("invoker calls = %d, want 1", inv.calls)
	}
}

var _ tg.Invoker = (*stubInvoker)(nil)
