package socialfeed

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"gotobot/internal/security/cookiepool"
)

// CookiePathLister is implemented by process-backed listers that can run one
// discovery attempt with a caller-provided cookie path. Keeping the path out
// of EntryLister lets a scoped wrapper acquire exactly one lease for a
// primary/fallback discovery request.
type CookiePathLister interface {
	ListWithCookie(context.Context, string, int, string) ([]Entry, error)
}

// CookieScopedLister binds one logical discovery request to one cookie lease.
// A FallbackEntryLister underneath it therefore retries with the same cookie;
// the next request is the one that advances the scope's round-robin cursor.
type CookieScopedLister struct {
	Pool    *cookiepool.Pool
	ScopeID string
	Lister  EntryLister
	// FixedSingle forbids pool rotation. Instagram uses this so a provider
	// auth/risk failure cannot silently retry through another login session.
	FixedSingle bool
}

func (l CookieScopedLister) List(ctx context.Context, targetURL string, limit int) ([]Entry, error) {
	if l.Pool == nil {
		return nil, errors.New("cookie pool is unavailable")
	}
	pathLister, ok := l.Lister.(CookiePathLister)
	if !ok || pathLister == nil {
		return nil, errors.New("cookie-scoped lister does not support cookie paths")
	}
	var lease cookiepool.Lease
	var err error
	if l.FixedSingle {
		lease, err = l.Pool.AcquireSingle(ctx, l.ScopeID)
	} else {
		lease, err = l.Pool.Acquire(ctx, l.ScopeID)
	}
	if err != nil {
		return nil, err
	}
	entries, listErr := pathLister.ListWithCookie(ctx, targetURL, limit, lease.Path)
	if listErr != nil {
		outcome := cookiepool.ClassifyFailure(listErr.Error())
		retryAfter := time.Duration(0)
		var failure *cookieFailure
		if errors.As(listErr, &failure) {
			outcome = failure.outcome
			retryAfter = failure.retryAfter
		}
		_ = l.Pool.Report(ctx, lease, outcome, retryAfter)
		return nil, listErr
	}
	_ = l.Pool.Report(ctx, lease, cookiepool.OutcomeSuccess, 0)
	return entries, nil
}

// cookieFailure keeps classification private and bounded while preserving a
// generic public error message for callers and the WebUI.
type cookieFailure struct {
	outcome    string
	statusCode int
	retryAfter time.Duration
}

func (e *cookieFailure) Error() string { return "source discovery failed" }

// SafeDetail returns a bounded, sanitized failure summary for durable
// diagnostics: stage, classification and HTTP status. It
// never includes Cookie/Token/Secret values or raw external process stderr.
func (e *cookieFailure) SafeDetail() string {
	if e == nil {
		return ""
	}
	parts := []string{"stage=discovery", "kind=" + safeFailureKind(e.outcome)}
	if e.statusCode != 0 {
		parts = append(parts, fmt.Sprintf("status=%d", e.statusCode))
	}
	return strings.Join(parts, " ")
}

func newCookieFailure(raw string) error {
	outcome := cookiepool.ClassifyFailure(raw)
	return &cookieFailure{
		outcome:    outcome,
		statusCode: discoveryHTTPStatus(outcome, raw),
		retryAfter: cookiepool.RetryAfterFromText(raw),
	}
}

// DiscoveryFailureDetail exposes a bounded, sanitized discovery failure summary
// (never raw upstream text) so callers can persist observable diagnostics.
func DiscoveryFailureDetail(err error) string {
	if err == nil {
		return ""
	}
	var failure *cookieFailure
	if errors.As(err, &failure) {
		return failure.SafeDetail()
	}
	return ""
}

func safeFailureKind(outcome string) string {
	outcome = strings.ToLower(strings.TrimSpace(outcome))
	var b strings.Builder
	for _, r := range outcome {
		if (r >= 'a' && r <= 'z') || r == '_' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "unclassified"
	}
	return b.String()
}

func sanitizedDiscoveryFailure(err error) error {
	if err == nil {
		return nil
	}
	var failure *cookieFailure
	if errors.As(err, &failure) {
		return failure
	}
	return newCookieFailure(err.Error())
}

func discoveryHTTPStatus(outcome, raw string) int {
	switch outcome {
	case cookiepool.OutcomeRateLimited:
		return 429
	case cookiepool.OutcomeAuthRequired:
		lowered := strings.ToLower(raw)
		if strings.Contains(lowered, "403") || strings.Contains(lowered, "forbidden") {
			return 403
		}
		return 401
	default:
		return 0
	}
}

// DiscoveryFailureKind exposes only the bounded classification, never process
// stderr, cookie contents or the original error body. Callers can distinguish
// an expired login from rate limiting and ordinary fetch failure.
func DiscoveryFailureKind(err error) string {
	if err == nil {
		return ""
	}
	var failure *cookieFailure
	if errors.As(err, &failure) {
		return failure.outcome
	}
	return cookiepool.ClassifyFailure(err.Error())
}

// DiscoveryFailureStatus returns only a bounded HTTP category inferred from a
// discovery failure. It never exposes the process diagnostics used to classify
// the failure.
func DiscoveryFailureStatus(err error) int {
	if err == nil {
		return 0
	}
	var failure *cookieFailure
	if errors.As(err, &failure) {
		return failure.statusCode
	}
	outcome := cookiepool.ClassifyFailure(err.Error())
	return discoveryHTTPStatus(outcome, err.Error())
}

// DiscoveryRetryAfter preserves only a bounded retry delay parsed from source
// diagnostics so the runtime can honor a provider's rate-limit window.
func DiscoveryRetryAfter(err error) time.Duration {
	if err == nil {
		return 0
	}
	var failure *cookieFailure
	if errors.As(err, &failure) {
		return failure.retryAfter
	}
	return cookiepool.RetryAfterFromText(err.Error())
}
