package collectors

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestLINKFailureSchedulesOneRecheckAndAlertsOnce(t *testing.T) {
	store, err := NewStateStore(t.TempDir() + "/state.json")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	runtime := NewRuntime(store, RetryPolicy{}, func() time.Time { return now })
	runtime.SetHandler(&recordingHandler{})
	runtime.AddSchedule(RuntimeSchedule{Collector: fakeCollector{key: "youtube:test"}})
	runtime.AddSchedule(RuntimeSchedule{Collector: fakeCollector{key: "joylink:test"}})
	var alerts int
	runtime.SetLINKAlert(func(_ context.Context, event, message string) error {
		alerts++
		if event != "collector.link.failed" || !strings.Contains(message, "joylink:test") || !strings.Contains(message, "HTTP 403") {
			t.Fatalf("unexpected alert: %s %s", event, message)
		}
		return nil
	})
	for _, tc := range []struct {
		key        string
		status     int
		failures   int
		want       time.Duration
		wantAlerts int
	}{
		{"youtube:test", 403, 2, 6 * time.Hour, 0},
		{"joylink:test", 500, 1, 35 * time.Minute, 0},
		{"joylink:test", 403, 1, 35 * time.Minute, 0},
		{"joylink:test", 403, 2, 35 * time.Minute, 1},
		{"joylink:test", 403, 3, 35 * time.Minute, 1},
	} {
		if err := store.Save(CollectorState{SourceKey: tc.key, ConsecutiveFail: tc.failures - 1}); err != nil {
			t.Fatal(err)
		}
		report := runtime.RunOne(context.Background(), fakeCollector{key: tc.key, err: &CollectorError{StatusCode: tc.status}})
		interval := time.Duration(6 * time.Hour)
		if strings.HasPrefix(tc.key, "joylink:") || strings.HasPrefix(tc.key, "melink:") {
			interval = 35 * time.Minute
		}
		if got := runtime.linkFailureInterval(context.Background(), report, interval); got < tc.want || got > tc.want+time.Second || alerts != tc.wantAlerts {
			t.Fatalf("%s failure %d: interval=%v alerts=%d, want %v/%d", tc.key, tc.failures, got, alerts, tc.want, tc.wantAlerts)
		}
	}
}

func TestRuntimeRunsCollectorsIndependently(t *testing.T) {
	store, err := NewStateStore(t.TempDir() + "/state.json")
	if err != nil {
		t.Fatalf("NewStateStore: %v", err)
	}
	var firstRuns atomic.Int32
	var secondRuns atomic.Int32
	first := runtimeCollector{key: "x:a", runs: &firstRuns}
	second := runtimeCollector{key: "youtube:b", runs: &secondRuns}
	handler := &recordingHandler{}
	runtime := NewRuntime(store, RetryPolicy{}, func() time.Time { return time.Now().UTC() }, RuntimeSchedule{Collector: first, Interval: 10 * time.Millisecond}, RuntimeSchedule{Collector: second, Interval: 10 * time.Millisecond})
	runtime.SetHandler(handler)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Millisecond)
	defer cancel()
	if err := runtime.Run(ctx); err != nil {
		t.Fatalf("Runtime.Run: %v", err)
	}
	if firstRuns.Load() < 1 || secondRuns.Load() < 1 {
		t.Fatalf("collector runs = %d/%d", firstRuns.Load(), secondRuns.Load())
	}
}

func TestRuntimeOverlappingPollForSameSourceSkipsImmediately(t *testing.T) {
	store, err := NewStateStore(t.TempDir() + "/state.json")
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	var runs atomic.Int32
	collector := blockingRuntimeCollector{key: "showroom:room-1", runs: &runs, started: started, release: release}
	runtime := NewRuntime(store, RetryPolicy{}, time.Now, RuntimeSchedule{Collector: collector})
	runtime.SetHandler(&recordingHandler{})

	firstDone := make(chan RunReport, 1)
	go func() { firstDone <- runtime.RunOne(context.Background(), collector) }()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("first collector did not start")
	}

	startedAt := time.Now()
	second := runtime.RunOne(context.Background(), collector)
	if elapsed := time.Since(startedAt); elapsed > 100*time.Millisecond {
		t.Fatalf("overlapping poll waited %v instead of skipping", elapsed)
	}
	if !second.Skipped || second.Error != nil || second.SourceKey != collector.key {
		t.Fatalf("overlapping report = %#v", second)
	}
	if runs.Load() != 1 {
		t.Fatalf("overlapping collector executed %d times", runs.Load())
	}

	close(release)
	select {
	case first := <-firstDone:
		if first.Error != nil || first.Skipped {
			t.Fatalf("first report = %#v", first)
		}
	case <-time.After(time.Second):
		t.Fatal("first collector did not finish")
	}
}

func TestRuntimeManualRunUsesConfiguredSourceAndReturnsSafeSelection(t *testing.T) {
	store, err := NewStateStore(t.TempDir() + "/state.json")
	if err != nil {
		t.Fatalf("NewStateStore: %v", err)
	}
	var runs atomic.Int32
	collector := runtimeCollector{key: "melink:account-1", runs: &runs}
	runtime := NewRuntime(store, RetryPolicy{}, time.Now, RuntimeSchedule{Collector: collector})
	runtime.SetHandler(&recordingHandler{})
	report := runtime.RunOneBySource(context.Background(), "melink:account-1")
	if report.Error != nil || report.SourceKey != "melink:account-1" || runs.Load() != 1 {
		t.Fatalf("manual run = %#v, runs=%d", report, runs.Load())
	}
	keys := runtime.SourceKeys()
	if len(keys) != 1 || keys[0] != "melink:account-1" {
		t.Fatalf("source keys = %#v", keys)
	}
	unknown := runtime.RunOneBySource(context.Background(), "melink:missing")
	if unknown.Error == nil || unknown.SourceKey != "melink:missing" {
		t.Fatalf("unknown source report = %#v", unknown)
	}
}

func TestRuntimePausedScheduleAllowsReplayButRejectsPolling(t *testing.T) {
	store, err := NewStateStore(t.TempDir() + "/state.json")
	if err != nil {
		t.Fatalf("NewStateStore: %v", err)
	}
	var runs atomic.Int32
	collector := runtimeCollector{key: "melink:talk-vault", runs: &runs}
	runtime := NewRuntime(store, RetryPolicy{}, time.Now, RuntimeSchedule{Collector: collector, Interval: time.Millisecond, Paused: true})
	runtime.SetHandler(&recordingHandler{})

	if err := runtime.Run(context.Background()); err != nil {
		t.Fatalf("Runtime.Run: %v", err)
	}
	if got := runs.Load(); got != 0 {
		t.Fatalf("paused source was polled %d times", got)
	}
	if keys := runtime.SourceKeys(); len(keys) != 1 || keys[0] != "melink:talk-vault" {
		t.Fatalf("source keys = %#v", keys)
	}
	if report := runtime.RunOneBySource(context.Background(), "melink:talk-vault"); report.Error == nil || !strings.Contains(report.Error.Error(), "paused") {
		t.Fatalf("paused manual scan report = %#v", report)
	}
	if err := runtime.ReplayBySource(context.Background(), "melink:talk-vault", func(context.Context, CollectedPost) error { return nil }); err != nil {
		t.Fatalf("ReplayBySource: %v", err)
	}
	if got := runs.Load(); got != 1 {
		t.Fatalf("replay runs = %d, want 1", got)
	}
}

func TestRuntimeRefreshReplayTimestampsReadsHistoricalPostsForOneRoom(t *testing.T) {
	store, err := NewStateStore(t.TempDir() + "/state.json")
	if err != nil {
		t.Fatalf("NewStateStore: %v", err)
	}
	var historyRuns atomic.Int32
	collector := historicalRuntimeCollector{
		key:  "joylink:kainan-joy",
		runs: &historyRuns,
		posts: []CollectedPost{
			{Source: SourceIdentity{Platform: "joylink", Account: "46", ContentID: "one"}},
			{Source: SourceIdentity{Platform: "joylink", Account: "47", ContentID: "other-room"}},
			{Source: SourceIdentity{Platform: "melink", Account: "46", ContentID: "other-platform"}},
		},
	}
	runtime := NewRuntime(store, RetryPolicy{}, time.Now, RuntimeSchedule{Collector: collector, Paused: true})
	var selected []CollectedPost
	updated, missing, err := runtime.RefreshReplayTimestamps(context.Background(), "joylink:kainan-joy", "46", func(posts []CollectedPost) (int, int, error) {
		selected = append(selected, posts...)
		return 1, 0, nil
	})
	if err != nil {
		t.Fatalf("RefreshReplayTimestamps: %v", err)
	}
	if updated != 1 || missing != 0 || historyRuns.Load() != 1 {
		t.Fatalf("refresh result = %d/%d, history runs=%d", updated, missing, historyRuns.Load())
	}
	if len(selected) != 1 || selected[0].ExternalKey() != "joylink:46:one" {
		t.Fatalf("selected historical posts = %#v", selected)
	}
}

func TestRuntimeReplayByRoomScopesHistoryWithoutPollingCursor(t *testing.T) {
	store, err := NewStateStore(t.TempDir() + "/state.json")
	if err != nil {
		t.Fatal(err)
	}
	var historyRuns atomic.Int32
	collector := historicalRuntimeCollector{
		key:  "joylink:joy-account",
		runs: &historyRuns,
		posts: []CollectedPost{
			{Source: SourceIdentity{Platform: "joylink", Account: "46", ContentID: "wanted"}},
			{Source: SourceIdentity{Platform: "joylink", Account: "47", ContentID: "other-room"}},
			{Source: SourceIdentity{Platform: "melink", Account: "46", ContentID: "other-platform"}},
		},
	}
	runtime := NewRuntime(store, RetryPolicy{}, time.Now, RuntimeSchedule{Collector: collector})
	var selected []CollectedPost
	if err := runtime.ReplayByRoom(context.Background(), "joylink", "46", func(_ context.Context, post CollectedPost) error {
		selected = append(selected, post)
		return nil
	}); err != nil {
		t.Fatalf("ReplayByRoom: %v", err)
	}
	if historyRuns.Load() != 1 || len(selected) != 1 || selected[0].ExternalKey() != "joylink:46:wanted" {
		t.Fatalf("history runs=%d selected=%#v", historyRuns.Load(), selected)
	}
	states, err := store.List()
	if err != nil || len(states) != 0 {
		t.Fatalf("historical read changed source cursor state: states=%#v err=%v", states, err)
	}
}

type historicalSinceRuntimeCollector struct {
	historicalRuntimeCollector
	cutoff *time.Time
}

func (c historicalSinceRuntimeCollector) FetchHistorySince(_ context.Context, cutoff time.Time) (FetchResult, error) {
	*c.cutoff = cutoff
	c.runs.Add(1)
	return FetchResult{Posts: append([]CollectedPost(nil), c.posts...)}, nil
}

func TestRuntimeReplayByRoomSinceUsesBoundedHistoryWithoutCursorMutation(t *testing.T) {
	store, err := NewStateStore(t.TempDir() + "/state.json")
	if err != nil {
		t.Fatal(err)
	}
	var runs atomic.Int32
	var gotCutoff time.Time
	collector := historicalSinceRuntimeCollector{historicalRuntimeCollector: historicalRuntimeCollector{
		key: "joylink:joy-account", runs: &runs,
		posts: []CollectedPost{{Source: SourceIdentity{Platform: "joylink", Account: "46", ContentID: "one"}}},
	}, cutoff: &gotCutoff}
	runtime := NewRuntime(store, RetryPolicy{}, time.Now, RuntimeSchedule{Collector: collector})
	wantCutoff := time.Date(2026, 10, 26, 15, 0, 0, 0, time.UTC)
	if err := runtime.ReplayByRoomSince(context.Background(), "joylink", "46", wantCutoff, func(context.Context, CollectedPost) error { return nil }); err != nil {
		t.Fatalf("ReplayByRoomSince: %v", err)
	}
	if runs.Load() != 1 || !gotCutoff.Equal(wantCutoff) {
		t.Fatalf("history runs=%d cutoff=%s, want one run at %s", runs.Load(), gotCutoff, wantCutoff)
	}
	states, err := store.List()
	if err != nil || len(states) != 0 {
		t.Fatalf("cutoff history changed live cursor: states=%#v err=%v", states, err)
	}
}

func TestRuntimeRefreshReplayTimestampsKeepsCacheGateClosedWhenHistoryHasNoRoomPosts(t *testing.T) {
	store, err := NewStateStore(t.TempDir() + "/state.json")
	if err != nil {
		t.Fatalf("NewStateStore: %v", err)
	}
	var historyRuns atomic.Int32
	collector := historicalRuntimeCollector{key: "joylink:kainan-joy", runs: &historyRuns, posts: nil}
	runtime := NewRuntime(store, RetryPolicy{}, time.Now, RuntimeSchedule{Collector: collector})
	var selected []CollectedPost
	_, _, err = runtime.RefreshReplayTimestamps(context.Background(), "joylink:kainan-joy", "46", func(posts []CollectedPost) (int, int, error) {
		selected = append(selected, posts...)
		return 0, 1, nil
	})
	if err != nil {
		t.Fatalf("RefreshReplayTimestamps: %v", err)
	}
	if len(selected) != 1 || selected[0].Source.Platform != "joylink" || selected[0].Source.Account != "46" || selected[0].Source.ContentID != "" {
		t.Fatalf("empty-history scope marker = %#v", selected)
	}
}

type runtimeCollector struct {
	key  string
	runs *atomic.Int32
}

type blockingRuntimeCollector struct {
	key     string
	runs    *atomic.Int32
	started chan struct{}
	release chan struct{}
}

type historicalRuntimeCollector struct {
	key   string
	runs  *atomic.Int32
	posts []CollectedPost
}

func (c historicalRuntimeCollector) SourceKey() string { return c.key }

func (c historicalRuntimeCollector) Fetch(context.Context, CollectorState) (FetchResult, error) {
	return FetchResult{}, nil
}

func (c historicalRuntimeCollector) FetchHistory(context.Context) (FetchResult, error) {
	c.runs.Add(1)
	return FetchResult{Posts: append([]CollectedPost(nil), c.posts...)}, nil
}

func (c runtimeCollector) SourceKey() string { return c.key }

func (c runtimeCollector) Fetch(context.Context, CollectorState) (FetchResult, error) {
	c.runs.Add(1)
	return FetchResult{Cursor: time.Now().UTC().Format(time.RFC3339Nano)}, nil
}

func (c blockingRuntimeCollector) SourceKey() string { return c.key }

func (c blockingRuntimeCollector) Fetch(ctx context.Context, _ CollectorState) (FetchResult, error) {
	c.runs.Add(1)
	c.started <- struct{}{}
	select {
	case <-ctx.Done():
		return FetchResult{}, ctx.Err()
	case <-c.release:
		return FetchResult{Cursor: time.Now().UTC().Format(time.RFC3339Nano)}, nil
	}
}
