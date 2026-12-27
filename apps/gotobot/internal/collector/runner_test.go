package collectors

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

type fakeCollector struct {
	key    string
	result FetchResult
	err    error
}

func (f fakeCollector) SourceKey() string { return f.key }

func (f fakeCollector) Fetch(context.Context, CollectorState) (FetchResult, error) {
	return f.result, f.err
}

type recordingHandler struct {
	posts    []CollectedPost
	baseline []bool
	err      error
}

type duplicateRecordingHandler struct {
	recordingHandler
	seen map[string]bool
}

func (h *duplicateRecordingHandler) AlreadySeen(post CollectedPost) bool {
	return h.seen[post.ExternalKey()]
}

type recordedEvent struct{ kind, message string }

func (h *recordingHandler) Handle(_ context.Context, post CollectedPost, baseline bool) error {
	h.posts = append(h.posts, post)
	h.baseline = append(h.baseline, baseline)
	return h.err
}

func TestRunnerCreatesSilentBaselineThenHandlesIncrementalPosts(t *testing.T) {
	now := time.Unix(1000, 0).UTC()
	clock := func() time.Time { return now }
	store, err := NewStateStore(t.TempDir() + "/state.json")
	if err != nil {
		t.Fatalf("NewStateStore: %v", err)
	}
	handler := &recordingHandler{}
	collector := fakeCollector{
		key: "youtube:creator",
		result: FetchResult{
			Cursor: "cursor-1",
			Posts:  []CollectedPost{{Source: SourceIdentity{Platform: "youtube", Account: "creator", ContentID: "old"}}},
		},
	}
	runner := NewRunner(store, RetryPolicy{BaseDelay: time.Second, MaxDelay: time.Minute}, clock, collector)
	runner.SetHandler(handler)
	if reports := runner.RunOnce(context.Background()); len(reports) != 1 || reports[0].Baseline != 1 {
		t.Fatalf("baseline report = %#v", reports)
	}
	if len(handler.posts) != 1 || !handler.baseline[0] {
		t.Fatalf("baseline handler calls = %#v / %#v", handler.posts, handler.baseline)
	}

	collector.result = FetchResult{
		Cursor: "cursor-2",
		Posts:  []CollectedPost{{Source: SourceIdentity{Platform: "youtube", Account: "creator", ContentID: "new"}}},
	}
	runner.Collectors = []Collector{collector}
	now = now.Add(time.Minute)
	if reports := runner.RunOnce(context.Background()); len(reports) != 1 || reports[0].Handled != 1 {
		t.Fatalf("incremental report = %#v", reports)
	}
	if len(handler.posts) != 2 || handler.baseline[1] {
		t.Fatalf("incremental handler calls = %#v / %#v", handler.posts, handler.baseline)
	}
	state, ok, err := store.Load("youtube:creator")
	if err != nil || !ok || state.Cursor != "cursor-2" || !state.BaselineReady {
		t.Fatalf("final state = %#v, found=%v, err=%v", state, ok, err)
	}
}

func TestRunnerDoesNotAdvanceCursorWhenPostHandlingFails(t *testing.T) {
	now := time.Unix(2000, 0).UTC()
	store, err := NewStateStore(t.TempDir() + "/state.json")
	if err != nil {
		t.Fatalf("NewStateStore: %v", err)
	}
	handler := &recordingHandler{err: errors.New("task ledger unavailable")}
	collector := fakeCollector{
		key: "x:creator",
		result: FetchResult{
			Cursor: "cursor-1",
			Posts:  []CollectedPost{{Source: SourceIdentity{Platform: "x", Account: "creator", ContentID: "1"}}},
		},
	}
	runner := NewRunner(store, RetryPolicy{BaseDelay: time.Second, MaxDelay: time.Minute}, func() time.Time { return now }, collector)
	runner.SetHandler(handler)
	report := runner.RunOnce(context.Background())[0]
	if report.Error == nil {
		t.Fatal("failed post handling was reported as success")
	}
	state, ok, err := store.Load("x:creator")
	if err != nil || !ok {
		t.Fatalf("state load: %#v, found=%v, err=%v", state, ok, err)
	}
	if state.Cursor != "" || state.BaselineReady {
		t.Fatalf("failed handling advanced state: %#v", state)
	}
}

type selectiveErrHandler struct {
	posts []CollectedPost
	errBy map[string]error
}

func (h *selectiveErrHandler) Handle(_ context.Context, post CollectedPost, _ bool) error {
	h.posts = append(h.posts, post)
	return h.errBy[post.Source.ContentID]
}

func TestRunnerRecordsReplayBlockedWithoutSourceBackoff(t *testing.T) {
	now := time.Unix(3000, 0).UTC()
	store, err := NewStateStore(t.TempDir() + "/state.json")
	if err != nil {
		t.Fatalf("NewStateStore: %v", err)
	}
	p1 := CollectedPost{Source: SourceIdentity{Platform: "melink", Account: "43", ContentID: "1"}}
	p2 := CollectedPost{Source: SourceIdentity{Platform: "melink", Account: "43", ContentID: "2"}}
	handler := &selectiveErrHandler{errBy: map[string]error{"1": ErrReplayBlocked}}
	collector := fakeCollector{
		key: "melink:talk-vault",
		result: FetchResult{
			Cursor: "cursor-1",
			Posts:  []CollectedPost{p1, p2},
		},
	}
	runner := NewRunner(store, RetryPolicy{BaseDelay: time.Second, MaxDelay: time.Minute}, func() time.Time { return now }, collector)
	runner.SetHandler(handler)
	var events []recordedEvent
	runner.EventDispatcher = func(_ context.Context, kind, message string) error {
		events = append(events, recordedEvent{kind, message})
		return nil
	}
	for round := 0; round < 3; round++ {
		now = now.Add(time.Minute)
		report := runner.RunOnce(context.Background())[0]
		if report.Skipped {
			t.Fatalf("round %d skipped despite replay-only block", round)
		}
		if !errors.Is(report.Error, ErrReplayBlocked) {
			t.Fatalf("round %d report.Error = %v, want ErrReplayBlocked", round, report.Error)
		}
		state, ok, err := store.Load("melink:talk-vault")
		if err != nil || !ok {
			t.Fatalf("round %d state load: %#v, found=%v, err=%v", round, state, ok, err)
		}
		if state.ConsecutiveFail != 0 {
			t.Fatalf("round %d ConsecutiveFail = %d, want 0", round, state.ConsecutiveFail)
		}
		if !state.NextAllowedAt.IsZero() {
			t.Fatalf("round %d NextAllowedAt = %v, want zero", round, state.NextAllowedAt)
		}
		if state.LastError != "replay_blocked" {
			t.Fatalf("round %d state last error = %q, want replay_blocked", round, state.LastError)
		}
		if state.Cursor != "cursor-1" {
			t.Fatalf("round %d cursor did not advance: %#v", round, state)
		}
	}
	if got := len(handler.posts); got != 6 {
		t.Fatalf("expected all posts [P1, P2] to be handled across 3 rounds, got %d", got)
	}
	sawReplayAlert := false
	for _, ev := range events {
		if ev.kind == "replay.blocked" {
			sawReplayAlert = true
		}
	}
	if !sawReplayAlert {
		t.Fatalf("expected replay.blocked event, got %#v", events)
	}
}

func TestRunnerEmitsSingleOrderedZeroResultAndCountsAfterDedup(t *testing.T) {
	now := time.Unix(4000, 0).UTC()
	store, err := NewStateStore(t.TempDir() + "/state.json")
	if err != nil {
		t.Fatal(err)
	}
	handler := &duplicateRecordingHandler{seen: map[string]bool{}}
	collector := fakeCollector{key: "x:creator", result: FetchResult{}}
	runner := NewRunner(store, RetryPolicy{BaseDelay: time.Second, MaxDelay: time.Minute}, func() time.Time { return now }, collector)
	runner.SetHandler(handler)
	var events []recordedEvent
	runner.EventDispatcher = func(_ context.Context, kind, message string) error {
		events = append(events, recordedEvent{kind, message})
		return nil
	}
	report := runner.RunOnce(context.Background())[0]
	if report.Error != nil || report.Handled != 0 || len(events) != 2 || events[0].kind != "fetch.start" || events[1].kind != "fetch.complete" || !strings.Contains(events[1].message, "0 条新内容") {
		t.Fatalf("zero result report=%#v events=%#v", report, events)
	}
	events = nil
	newPost := CollectedPost{Source: SourceIdentity{Platform: "x", Account: "creator", ContentID: "new"}}
	duplicate := CollectedPost{Source: SourceIdentity{Platform: "x", Account: "creator", ContentID: "old"}}
	handler.seen[duplicate.ExternalKey()] = true
	collector.result = FetchResult{Cursor: "next", Posts: []CollectedPost{duplicate, newPost}}
	runner.Collectors = []Collector{collector}
	report = runner.RunOnce(context.Background())[0]
	if report.Error != nil || report.Handled != 1 || !strings.Contains(events[1].message, "1 条新内容") {
		t.Fatalf("dedup report=%#v events=%#v", report, events)
	}
}

func TestFailureCodeTypedStoryUnconfirmed(t *testing.T) {
	unconfirmed := &CollectorError{Code: ErrCodeStoryUnconfirmed, StatusCode: 0, Detail: "Instagram Story status unconfirmed: snapinsta=unavailable"}
	if got := failureCode(unconfirmed); got != ErrCodeStoryUnconfirmed {
		t.Fatalf("failureCode(unconfirmed) = %q, want %q", got, ErrCodeStoryUnconfirmed)
	}
	if got := failureCode(&CollectorError{StatusCode: 0, Err: errors.New("dial timeout")}); got != "transport_failure" {
		t.Fatalf("failureCode(transport) = %q, want transport_failure", got)
	}
	if got := failureCode(&CollectorError{StatusCode: 429, Err: errors.New("rate limit")}); got != "http_429" {
		t.Fatalf("failureCode(429) = %q, want http_429", got)
	}
	if got := failureCode(&CollectorError{StatusCode: 401, Err: errors.New("auth")}); got != "http_401" {
		t.Fatalf("failureCode(401) = %q, want http_401", got)
	}
	if got := shortCollectorError(unconfirmed); !strings.Contains(got, "快拍状态未确认") {
		t.Fatalf("shortCollectorError(unconfirmed) = %q, want story unconfirmed summary", got)
	}
}

func TestSafeCollectorStateErrorPreservesStoryUnconfirmed(t *testing.T) {
	for _, code := range []string{ErrCodeStoryUnconfirmed, "transport_failure", "http_429", "http_401", "http_403"} {
		if got := safeCollectorStateError(code); got != code {
			t.Fatalf("safeCollectorStateError(%q) = %q", code, got)
		}
	}
	if got := safeCollectorStateError("unexpected raw error"); got != "source_failure" {
		t.Fatalf("got %q, want source_failure", got)
	}
}

func TestRunnerStoryUnconfirmedPreservesFailureCountAndCursor(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	lastOK := now.Add(-48 * time.Hour)
	store, err := NewStateStore(t.TempDir() + "/state.json")
	if err != nil {
		t.Fatalf("NewStateStore: %v", err)
	}
	_ = store.Save(CollectorState{
		SourceKey:       "instagram:test_user",
		Cursor:          "cur-123",
		BaselineReady:   true,
		ConsecutiveFail: 300,
		LastSuccessAt:   lastOK,
	})
	var events []string
	col := fakeCollector{
		key: "instagram:test_user",
		err: &CollectorError{Code: ErrCodeStoryUnconfirmed, Detail: "providers=timeout"},
	}
	runner := NewRunner(store, RetryPolicy{BaseDelay: 5 * time.Minute, MaxDelay: time.Hour}, func() time.Time { return now }, col)
	runner.SetHandler(&recordingHandler{})
	runner.EventDispatcher = func(_ context.Context, eventType, _ string) error {
		events = append(events, eventType)
		return nil
	}
	_ = runner.RunOnce(context.Background())
	st, _, err := store.Load("instagram:test_user")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if st.ConsecutiveFail != 300 {
		t.Fatalf("ConsecutiveFail = %d, want 300", st.ConsecutiveFail)
	}
	if !st.LastSuccessAt.Equal(lastOK) {
		t.Fatalf("LastSuccessAt changed: %v", st.LastSuccessAt)
	}
	if st.Cursor != "cur-123" {
		t.Fatalf("Cursor changed: %q", st.Cursor)
	}
	if st.LastError != ErrCodeStoryUnconfirmed {
		t.Fatalf("LastError = %q, want %q", st.LastError, ErrCodeStoryUnconfirmed)
	}
	if len(events) != 2 || events[1] != "story.unconfirmed" {
		t.Fatalf("events = %v, want [fetch.start story.unconfirmed]", events)
	}
}
