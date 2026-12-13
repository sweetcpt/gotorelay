package mcpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"sync"
	"time"
)

// rateLimiter is a small token-bucket limiter scoped to this server instance.
// It is intentionally simple and dependency-free; correctness under the
// default single-process deployment is enough, and a shared limiter can be
// swapped in later without changing handler code.
type rateLimiter struct {
	mu     sync.Mutex
	rate   float64
	burst  float64
	tokens float64
	last   time.Time
}

func newRateLimiter(rate, burst float64) *rateLimiter {
	if rate <= 0 {
		rate = DefaultRatePerSecond
	}
	if burst <= 0 {
		burst = DefaultBurst
	}
	return &rateLimiter{rate: rate, burst: burst, tokens: burst, last: time.Now()}
}

func (l *rateLimiter) allow(now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.After(l.last) {
		l.tokens += now.Sub(l.last).Seconds() * l.rate
		if l.tokens > l.burst {
			l.tokens = l.burst
		}
		l.last = now
	}
	if l.tokens < 1 {
		return false
	}
	l.tokens--
	return true
}

// marshalBounded serialises a value and refuses payloads larger than the cap.
// It is used before writing any body so oversized responses never stream a
// partial document to the client.
func marshalBounded(value interface{}, maxBytes int64) ([]byte, error) {
	buf := &bytes.Buffer{}
	enc := json.NewEncoder(buf)
	if err := enc.Encode(value); err != nil {
		return nil, err
	}
	if int64(buf.Len()) > maxBytes {
		return nil, errors.New("response exceeds configured limit")
	}
	return buf.Bytes(), nil
}
