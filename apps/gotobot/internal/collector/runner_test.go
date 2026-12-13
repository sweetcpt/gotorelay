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

func TestRunnerRecordsReplayBlockedAsDistinctSourceFailure(t *testing.T) {
	now := time.Unix(3000, 0).UTC()
	store, err := NewStateStore(t.TempDir() + "/state.json")
	if err != nil {
		t.Fatalf("NewStateStore: %v", err)
	}
	handler := &recordingHandler{err: ErrReplayBlocked}
	collector := fakeCollector{
		key: "melink:talk-vault",
		result: FetchResult{
			Cursor: "cursor-1",
			Posts:  []CollectedPost{{Source: SourceIdentity{Platform: "melink", Account: "43", ContentID: "1"}}},
		},
	}
	runner := NewRunner(store, RetryPolicy{BaseDelay: time.Second, MaxDelay: time.Minute}, func() time.Time { return now }, collector)
	runner.SetHandler(handler)
	if report := runner.RunOnce(context.Background())[0]; report.Error == nil {
		t.Fatal("replay-blocked handling was reported as success")
	}
	state, ok, err := store.Load("melink:talk-vault")
	if err != nil || !ok {
		t.Fatalf("state load: %#v, found=%v, err=%v", state, ok, err)
	}
	if state.LastError != "replay_blocked" {
		t.Fatalf("state last error = %q, want replay_blocked", state.LastError)
	}
	if state.Cursor != "" {
		t.Fatalf("replay-blocked handling advanced cursor: %#v", state)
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
