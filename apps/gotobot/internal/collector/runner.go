package collectors

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"gotobot/internal/delivery/notifyfmt"
)

type Collector interface {
	SourceKey() string
	Fetch(context.Context, CollectorState) (FetchResult, error)
}

type FetchResult struct {
	Cursor string
	Posts  []CollectedPost
}

type PostHandler interface {
	Handle(context.Context, CollectedPost, bool) error
}

type duplicatePostHandler interface {
	AlreadySeen(CollectedPost) bool
}

const (
	link403Cooldown         = 35 * time.Minute
	ErrCodeStoryUnconfirmed = "story_unconfirmed"
)

type CollectorError struct {
	Code       string
	StatusCode int
	RetryAfter time.Duration
	Err        error
	// Detail is an optional bounded, sanitized failure summary (stage/status/
	// kind) that adapters may attach. It must never contain secrets or raw
	// external process output.
	Detail string
}

func (e *CollectorError) Error() string {
	if e == nil {
		return "collector error"
	}
	if e.Err == nil {
		return fmt.Sprintf("collector HTTP %d", e.StatusCode)
	}
	return e.Err.Error()
}

func (e *CollectorError) Unwrap() error { return e.Err }

type RunReport struct {
	SourceKey string
	Baseline  int
	Handled   int
	Skipped   bool
	Error     error
}

type Runner struct {
	Store           *StateStore
	Policy          RetryPolicy
	Now             func() time.Time
	Collectors      []Collector
	Handler         PostHandler
	EventDispatcher func(ctx context.Context, eventType, message string) error
	ResolvePerson   func(platform, accountID string) string
}

func NewRunner(store *StateStore, policy RetryPolicy, now func() time.Time, collectors ...Collector) *Runner {
	if now == nil {
		now = time.Now
	}
	return &Runner{Store: store, Policy: policy, Now: now, Collectors: collectors}
}

func (r *Runner) SetHandler(handler PostHandler) { r.Handler = handler }

func (r *Runner) RunOnce(ctx context.Context) []RunReport {
	reports := make([]RunReport, 0, len(r.Collectors))
	for _, collector := range r.Collectors {
		report := r.runCollector(ctx, collector)
		reports = append(reports, report)
	}
	return reports
}

func (r *Runner) runCollector(ctx context.Context, collector Collector) RunReport {
	report := RunReport{}
	if collector == nil {
		report.Error = errors.New("collector is nil")
		return report
	}
	report.SourceKey = strings.TrimSpace(collector.SourceKey())
	if report.SourceKey == "" {
		report.Error = errors.New("collector source key is required")
		return report
	}
	if r.Store == nil || r.Handler == nil {
		report.Error = errors.New("collector runner is not configured")
		return report
	}
	if err := ctx.Err(); err != nil {
		report.Error = err
		return report
	}
	now := r.Now()
	state, _, err := r.Store.Load(report.SourceKey)
	if err != nil {
		report.Error = err
		return report
	}
	if nextAllowed := collectorNextAllowedAt(state); !nextAllowed.IsZero() && now.Before(nextAllowed) {
		report.Skipped = true
		return report
	}
	if r.EventDispatcher != nil {
		_ = r.EventDispatcher(ctx, "fetch.start", collectorEventMessage(report.SourceKey, "开始抓取", "", r.Now(), r.ResolvePerson))
	}
	result, err := collector.Fetch(ctx, state)
	if err != nil {
		report.Error = err
		code := failureCode(err)
		if code == ErrCodeStoryUnconfirmed {
			if r.EventDispatcher != nil {
				_ = r.EventDispatcher(notifyfmt.WithAlertIdentity(ctx, report.SourceKey, code), "story.unconfirmed", collectorEventMessage(report.SourceKey, "状态未确认："+shortCollectorError(err), "", r.Now(), r.ResolvePerson))
			}
			r.recordUnconfirmed(state, report.SourceKey, now, err)
			return report
		}
		if r.EventDispatcher != nil {
			_ = r.EventDispatcher(notifyfmt.WithAlertIdentity(ctx, report.SourceKey, code), "fetch.failed", collectorEventMessage(report.SourceKey, "抓取失败："+shortCollectorError(err), "", r.Now(), r.ResolvePerson))
		}
		r.recordFailure(state, report.SourceKey, now, err)
		return report
	}
	baseline := !state.BaselineReady
	var replayErrs []error
	for _, post := range result.Posts {
		duplicate := false
		if checker, ok := r.Handler.(duplicatePostHandler); ok {
			duplicate = checker.AlreadySeen(post)
		}
		if err := r.Handler.Handle(ctx, post, baseline); err != nil {
			if isReplayDeliveryError(err) {
				replayErrs = append(replayErrs, err)
				if r.EventDispatcher != nil {
					_ = r.EventDispatcher(notifyfmt.WithAlertIdentity(ctx, report.SourceKey, "replay.blocked"), "replay.blocked", collectorEventMessage(report.SourceKey, "回放告警："+shortCollectorError(err), "", r.Now(), r.ResolvePerson))
				}
				continue
			}
			report.Error = err
			if r.EventDispatcher != nil {
				_ = r.EventDispatcher(notifyfmt.WithAlertIdentity(ctx, report.SourceKey, failureCode(err)), "fetch.failed", collectorEventMessage(report.SourceKey, "抓取失败："+shortCollectorError(err), "", r.Now(), r.ResolvePerson))
			}
			r.recordFailure(state, report.SourceKey, now, err)
			return report
		}
		if baseline {
			report.Baseline++
		} else if !duplicate {
			report.Handled++
		}
	}
	if len(replayErrs) > 0 {
		report.Error = errors.Join(replayErrs...)
	}
	state.SourceKey = report.SourceKey
	state.Cursor = strings.TrimSpace(result.Cursor)
	state.BaselineReady = true
	state.LastSuccessAt = now
	if len(replayErrs) > 0 {
		state.LastError = failureCode(report.Error)
		state.LastErrorDetail = failureDetail(report.Error)
	} else {
		state.LastError = ""
		state.LastErrorDetail = ""
	}
	state.NextAllowedAt = time.Time{}
	state.ConsecutiveFail = 0
	if err := r.Store.Save(state); err != nil {
		report.Error = err
		return report
	}
	if r.EventDispatcher != nil {
		eventCtx := ctx
		if report.Error == nil {
			eventCtx = notifyfmt.WithAlertIdentity(ctx, report.SourceKey, "")
		}
		_ = r.EventDispatcher(eventCtx, "fetch.complete", collectorEventMessage(report.SourceKey, fmt.Sprintf("抓到 %d 条新内容", report.Handled), "", r.Now(), r.ResolvePerson))
	}
	return report
}

func collectorEventMessage(sourceKey, action, taskID string, at time.Time, resolve func(platform, accountID string) string) string {
	parts := strings.SplitN(strings.TrimSpace(sourceKey), ":", 2)
	site, account := "来源", strings.TrimSpace(sourceKey)
	if len(parts) == 2 {
		site, account = parts[0], parts[1]
	}
	if strings.EqualFold(site, "joylink") || strings.EqualFold(site, "melink") {
		return notifyfmt.Stage("", strings.ToLower(site), action, taskID, at)
	}
	if resolve != nil {
		if person := strings.TrimSpace(resolve(site, account)); person != "" {
			account = person
		}
	}
	return notifyfmt.Stage(account, site, action, taskID, at)
}

func shortCollectorError(err error) string {
	if err == nil {
		return "未知错误"
	}
	var collectorErr *CollectorError
	if errors.As(err, &collectorErr) {
		if collectorErr.Code == ErrCodeStoryUnconfirmed {
			return "快拍状态未确认（可能暂无快拍或查询源暂不可用）"
		}
		switch collectorErr.StatusCode {
		case 403:
			return "HTTP 403：访问被拒绝（身份、权限或平台策略待核实）"
		case 429:
			return "HTTP 429：请求频率受限"
		}
	}
	message := strings.Join(strings.Fields(err.Error()), " ")
	if len(message) > 120 {
		message = message[:120]
	}
	return message
}

func (r *Runner) recordUnconfirmed(previous CollectorState, sourceKey string, now time.Time, cause error) {
	previous.SourceKey = sourceKey
	previous.LastError = ErrCodeStoryUnconfirmed
	previous.LastErrorDetail = failureDetail(cause)
	delay := r.Policy.Delay(1, RetryEvent{StatusCode: 0, Temporary: true})
	previous.NextAllowedAt = now.Add(delay)
	_ = r.Store.Save(previous)
}

func (r *Runner) recordFailure(previous CollectorState, sourceKey string, now time.Time, cause error) {
	previous.SourceKey = sourceKey
	previous.ConsecutiveFail++
	previous.LastError = failureCode(cause)
	previous.LastErrorDetail = failureDetail(cause)
	event := RetryEvent{StatusCode: 0, Temporary: true}
	var collectorErr *CollectorError
	if errors.As(cause, &collectorErr) {
		event.StatusCode = collectorErr.StatusCode
		event.RetryAfter = collectorErr.RetryAfter
	}
	delay := r.Policy.Delay(previous.ConsecutiveFail, event)
	if event.StatusCode == 403 && delay < link403Cooldown {
		delay = link403Cooldown
	}
	previous.NextAllowedAt = now.Add(delay)
	_ = r.Store.Save(previous)
}

func collectorNextAllowedAt(state CollectorState) time.Time {
	next := state.NextAllowedAt
	if state.LastError == "http_403" && state.ConsecutiveFail > 0 {
		cooldownAt := state.UpdatedAt.Add(link403Cooldown)
		if cooldownAt.After(next) {
			next = cooldownAt
		}
	}
	return next
}

func failureCode(cause error) string {
	if cause == nil {
		return "source_failure"
	}
	if errors.Is(cause, ErrReplayBlocked) {
		return "replay_blocked"
	}
	if errors.Is(cause, ErrReplayDeliveryFailed) {
		return "replay_delivery_failed"
	}
	var collectorErr *CollectorError
	if errors.As(cause, &collectorErr) {
		if code := strings.TrimSpace(collectorErr.Code); code != "" {
			return code
		}
		switch {
		case collectorErr.StatusCode == 401:
			return "http_401"
		case collectorErr.StatusCode == 403:
			return "http_403"
		case collectorErr.StatusCode == 429:
			return "http_429"
		case collectorErr.StatusCode >= 500 && collectorErr.StatusCode <= 599:
			return "http_5xx"
		case collectorErr.StatusCode == 0:
			return "transport_failure"
		}
	}
	if errors.Is(cause, context.Canceled) || errors.Is(cause, context.DeadlineExceeded) {
		return "cancelled"
	}
	return "source_failure"
}

// failureDetail returns a bounded, sanitized failure summary for durable
// diagnostics. It prefers an adapter-provided SafeDetail() and otherwise emits
// only the bounded failure code plus HTTP status — never raw upstream text.
func failureDetail(cause error) string {
	if cause == nil {
		return ""
	}
	type safeDetailer interface{ SafeDetail() string }
	if d, ok := cause.(safeDetailer); ok {
		if s := strings.TrimSpace(d.SafeDetail()); s != "" {
			return s
		}
	}
	var collectorErr *CollectorError
	if errors.As(cause, &collectorErr) {
		if s := strings.TrimSpace(collectorErr.Detail); s != "" {
			return s
		}
		return fmt.Sprintf("stage=poll code=%s status=%d", failureCode(cause), collectorErr.StatusCode)
	}
	return "stage=poll code=" + failureCode(cause)
}

// NextAllowedAt exposes the runner's actual cooldown gate for safe observation.
func NextAllowedAt(state CollectorState) time.Time { return collectorNextAllowedAt(state) }
