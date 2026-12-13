package collectors

import "time"

type RetryEvent struct {
	StatusCode int
	RetryAfter time.Duration
	Temporary  bool
}

type RetryPolicy struct {
	BaseDelay time.Duration
	MaxDelay  time.Duration
}

func (p RetryPolicy) ShouldRetry(event RetryEvent) bool {
	if event.StatusCode == 401 || event.StatusCode == 403 {
		return false
	}
	if event.StatusCode == 429 || event.StatusCode >= 500 && event.StatusCode <= 599 {
		return true
	}
	return event.StatusCode == 0 && event.Temporary
}

func (p RetryPolicy) Delay(attempt int, event RetryEvent) time.Duration {
	if !p.ShouldRetry(event) {
		return 0
	}
	if p.MaxDelay <= 0 {
		p.MaxDelay = 15 * time.Minute
	}
	if event.RetryAfter > 0 {
		if event.RetryAfter > p.MaxDelay {
			return p.MaxDelay
		}
		return event.RetryAfter
	}
	if p.BaseDelay <= 0 {
		p.BaseDelay = time.Second
	}
	if attempt < 1 {
		attempt = 1
	}
	delay := p.BaseDelay
	for i := 1; i < attempt && delay < p.MaxDelay; i++ {
		if delay > p.MaxDelay/2 {
			delay = p.MaxDelay
			break
		}
		delay *= 2
	}
	if delay > p.MaxDelay {
		return p.MaxDelay
	}
	return delay
}
