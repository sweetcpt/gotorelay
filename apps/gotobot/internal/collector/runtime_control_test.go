package collectors

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func TestRuntimePollingGateIsCheckedAfterSourceLock(t *testing.T) {
	store, err := NewStateStore(t.TempDir() + "/state.json")
	if err != nil {
		t.Fatal(err)
	}
	var runs atomic.Int32
	var enabled atomic.Bool
	enabled.Store(true)
	collector := runtimeCollector{key: "x:controlled", runs: &runs}
	runtime := NewRuntime(store, RetryPolicy{}, time.Now, RuntimeSchedule{Collector: collector})
	runtime.SetHandler(&recordingHandler{})
	gateCalls := make(chan struct{}, 2)
	runtime.SetPollingGate(func(string) error {
		gateCalls <- struct{}{}
		if !enabled.Load() {
			return errors.New("registry_disabled")
		}
		return nil
	})

	// Model another admitted poll/replay already owning this source. A queued
	// manual poll must not cache permission before it gets that same lock.
	lock := runtime.lockFor(collector.SourceKey())
	lock.Lock()
	unlocked := false
	defer func() {
		if !unlocked {
			lock.Unlock()
		}
	}()
	started := make(chan struct{})
	finished := make(chan RunReport, 1)
	go func() {
		close(started)
		finished <- runtime.RunOneBySource(context.Background(), collector.SourceKey())
	}()
	<-started
	select {
	case <-gateCalls:
		t.Fatal("polling gate ran before acquiring the source lock")
	case <-time.After(30 * time.Millisecond):
	}
	enabled.Store(false)
	lock.Unlock()
	unlocked = true
	select {
	case report := <-finished:
		if report.Error == nil || !report.Skipped || runs.Load() != 0 {
			t.Fatalf("queued poll ignored persisted disable: %#v runs=%d", report, runs.Load())
		}
	case <-time.After(time.Second):
		t.Fatal("queued poll did not complete")
	}

	enabled.Store(true)
	if report := runtime.RunOneBySource(context.Background(), collector.SourceKey()); report.Error != nil || runs.Load() != 1 {
		t.Fatalf("ordinary polling did not resume: %#v runs=%d", report, runs.Load())
	}
}

type gateEventCollector struct {
	runs   atomic.Int32
	events chan struct{}
}

func (c *gateEventCollector) SourceKey() string { return "tiktok:controlled" }
func (c *gateEventCollector) Fetch(context.Context, CollectorState) (FetchResult, error) {
	c.runs.Add(1)
	select {
	case c.events <- struct{}{}:
	default:
	}
	return FetchResult{}, nil
}

func TestRuntimeAutomaticPollingReadsGateOnEveryIteration(t *testing.T) {
	store, err := NewStateStore(t.TempDir() + "/state.json")
	if err != nil {
		t.Fatal(err)
	}
	collector := &gateEventCollector{events: make(chan struct{}, 16)}
	runtime := NewRuntime(store, RetryPolicy{}, time.Now, RuntimeSchedule{Collector: collector, Interval: 5 * time.Millisecond})
	runtime.SetHandler(&recordingHandler{})
	var enabled atomic.Bool
	blocked := make(chan struct{}, 16)
	runtime.SetPollingGate(func(string) error {
		if !enabled.Load() {
			select {
			case blocked <- struct{}{}:
			default:
			}
			return errors.New("registry_disabled")
		}
		return nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- runtime.Run(ctx) }()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("runtime did not stop")
		}
	}()
	awaitGateEvent(t, blocked, "initial disabled poll")
	if collector.runs.Load() != 0 {
		t.Fatal("disabled source was fetched")
	}
	enabled.Store(true)
	awaitGateEvent(t, collector.events, "resumed automatic poll")
	enabled.Store(false)
	// Ignore prior blocked events, then observe a new iteration that read false.
	for len(blocked) > 0 {
		<-blocked
	}
	awaitGateEvent(t, blocked, "disabled automatic poll")
	atDisable := collector.runs.Load()
	awaitGateEvent(t, blocked, "subsequent disabled poll")
	if collector.runs.Load() != atDisable {
		t.Fatal("automatic polling continued past the disable boundary")
	}
	for len(collector.events) > 0 {
		<-collector.events
	}
	enabled.Store(true)
	awaitGateEvent(t, collector.events, "second automatic resume")
}

func TestRuntimeGateCannotPromoteReplayOnlySchedule(t *testing.T) {
	store, err := NewStateStore(t.TempDir() + "/state.json")
	if err != nil {
		t.Fatal(err)
	}
	var runs atomic.Int32
	collector := runtimeCollector{key: "melink:vault", runs: &runs}
	runtime := NewRuntime(store, RetryPolicy{}, time.Now, RuntimeSchedule{Collector: collector, Paused: true})
	runtime.SetHandler(&recordingHandler{})
	runtime.SetPollingGate(func(string) error { return nil })
	if report := runtime.RunOne(context.Background(), collector); report.Error == nil || runs.Load() != 0 {
		t.Fatal("direct ordinary polling bypassed startup pause")
	}
	runtime.SetPollingGate(func(string) error { return errors.New("registry_disabled") })
	if err := runtime.ReplayBySource(context.Background(), collector.SourceKey(), func(context.Context, CollectedPost) error { return nil }); err != nil {
		t.Fatalf("explicit replay semantics changed: %v", err)
	}
	if runs.Load() != 1 {
		t.Fatalf("explicit replay reads = %d, want 1", runs.Load())
	}
}

func awaitGateEvent(t *testing.T, events <-chan struct{}, name string) {
	t.Helper()
	select {
	case <-events:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for %s", name)
	}
}

func TestReplayRechecksSocialOwnerBeforeDiscovery(t *testing.T) {
	for _, key := range []string{"x:fixture", "instagram:fixture", "youtube:fixture"} {
		t.Run(key, func(t *testing.T) {
			var runs atomic.Int32
			c := runtimeCollector{key: key, runs: &runs}
			r := NewRuntime(nil, RetryPolicy{}, time.Now, RuntimeSchedule{Collector: c})
			r.SetHandler(&recordingHandler{})
			denied := errors.New("legacy_owner_conflict")
			r.SetPollingGate(func(source string) error {
				if source != key {
					t.Fatal("wrong account")
				}
				return denied
			})
			if err := r.ReplayBySource(t.Context(), key, func(context.Context, CollectedPost) error { return nil }); !errors.Is(err, denied) || runs.Load() != 0 {
				t.Fatalf("owner bypassed: runs=%d err=%v", runs.Load(), err)
			}
		})
	}
}
