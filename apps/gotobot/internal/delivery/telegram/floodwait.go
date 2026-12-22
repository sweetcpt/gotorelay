package telegram

import (
	"context"
	"log"
	"sync/atomic"
	"time"

	"github.com/gotd/td/bin"
	gotdtelegram "github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

const (
	defaultFloodWaitRetries = 5
	// Telegram answers a burst of channel sends with a few seconds of
	// FLOOD_WAIT. Anything far beyond that is an account-level limit that the
	// single worker must not block on, so it is surfaced as a real error.
	defaultFloodWaitMaxDelay = 90 * time.Second
)

// floodWaitMiddleware retries an RPC after Telegram asks the client to back
// off. Without it a FLOOD_WAIT surfaces as an ordinary RPC error and the
// delivery path treats a few seconds of throttling as a permanent failure.
type floodWaitMiddleware struct {
	maxRetries int
	maxDelay   time.Duration

	// sleep is injectable so tests do not wait in real time.
	sleep func(ctx context.Context, d time.Duration) error
	// now is injectable so tests can control cooldown timestamps.
	now func() time.Time
	// onRetry is injectable so tests can observe backoff decisions.
	onRetry func(attempt int, d time.Duration)
	// cooldownUntil tracks an account-wide FLOOD_WAIT deadline (UnixNano) so
	// concurrent/queued calls wait out the active cooldown instead of hammering
	// Telegram again.
	cooldownUntil atomic.Int64
}

func newFloodWaitMiddleware(maxRetries int, maxDelay time.Duration) *floodWaitMiddleware {
	if maxRetries <= 0 {
		maxRetries = defaultFloodWaitRetries
	}
	if maxDelay <= 0 {
		maxDelay = defaultFloodWaitMaxDelay
	}
	return &floodWaitMiddleware{
		maxRetries: maxRetries,
		maxDelay:   maxDelay,
		sleep:      sleepCtx,
		now:        time.Now,
		onRetry: func(attempt int, d time.Duration) {
			log.Printf("[Telegram] FLOOD_WAIT %s, retrying (attempt %d)", d, attempt)
		},
	}
}

func (m *floodWaitMiddleware) waitCooldown(ctx context.Context) error {
	until := m.cooldownUntil.Load()
	if until <= 0 {
		return nil
	}
	rem := time.Unix(0, until).Sub(m.now())
	if rem <= 0 {
		return nil
	}
	return m.sleep(ctx, rem)
}

func (m *floodWaitMiddleware) extendCooldown(d time.Duration) {
	deadline := m.now().Add(d).UnixNano()
	for {
		cur := m.cooldownUntil.Load()
		if cur >= deadline {
			return
		}
		if m.cooldownUntil.CompareAndSwap(cur, deadline) {
			return
		}
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Handle implements gotdtelegram.Middleware.
func (m *floodWaitMiddleware) Handle(next tg.Invoker) gotdtelegram.InvokeFunc {
	return func(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
		for attempt := 0; ; attempt++ {
			if attempt == 0 {
				if err := m.waitCooldown(ctx); err != nil {
					return err
				}
			}
			err := next.Invoke(ctx, input, output)
			if err == nil {
				return nil
			}
			delay, ok := tgerr.AsFloodWait(err)
			if !ok || attempt >= m.maxRetries {
				return err
			}
			// Telegram's own clients wait one extra second past the hint.
			delay += time.Second
			if delay > m.maxDelay {
				return err
			}
			m.extendCooldown(delay)
			if m.onRetry != nil {
				m.onRetry(attempt+1, delay)
			}
			if sleepErr := m.sleep(ctx, delay); sleepErr != nil {
				return err
			}
		}
	}
}
