package taskqueue

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"gotobot/internal/store"
	"gotobot/internal/scheduler/tasks"
)

type fakeBackend struct {
	mu            sync.Mutex
	jobs          []Job
	options       []EnqueueOptions
	delayed       bool
	enqueueErr    error
	enqueueNotify chan struct{}
	beforeEnqueue func(context.Context, Job)
}

func (b *fakeBackend) Name() string                 { return "fake" }
func (b *fakeBackend) SupportsDelayedEnqueue() bool { return b.delayed }
func (b *fakeBackend) Enqueue(ctx context.Context, job Job, options EnqueueOptions) (Receipt, error) {
	if b.beforeEnqueue != nil {
		b.beforeEnqueue(ctx, job)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.enqueueErr != nil {
		return Receipt{}, b.enqueueErr
	}
	b.jobs = append(b.jobs, job)
	b.options = append(b.options, options)
	if b.enqueueNotify != nil {
		select {
		case b.enqueueNotify <- struct{}{}:
		default:
		}
	}
	return Receipt{ExternalID: "backend:" + job.RecordID, Queue: "fake", EnqueuedAt: time.Now().UTC()}, nil
}
func (b *fakeBackend) Run(context.Context, Handler) error { return nil }
func (b *fakeBackend) Health(context.Context) error       { return nil }
func (b *fakeBackend) Shutdown(context.Context) error     { return nil }

func dispatcherLedger(t *testing.T) *tasks.Ledger {
	t.Helper()
	ledger, err := tasks.NewLedger(filepath.Join(t.TempDir(), "ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	return ledger
}

func dispatcherRecord(id string) tasks.Record {
	now := time.Now().UTC()
	return tasks.RecordForTask(tasks.Task{
		ID: id, Kind: tasks.KindForward, Text: "hello", Status: tasks.StatusPending,
		ProducerID: "test", ExternalKey: id, PayloadClass: tasks.PayloadText,
		SourceOwnership: tasks.SourceOwnedExternal, CreatedAt: now, UpdatedAt: now,
	}, "test", false)
}

func TestDispatcherPersistsThenEnqueuesOutsideLedgerLock(t *testing.T) {
	ledger := dispatcherLedger(t)
	backend := &fakeBackend{enqueueNotify: make(chan struct{}, 1)}
	dispatcher := NewDispatcher(ledger, backend, 10*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	dispatchDone := make(chan struct{})
	go func() {
		defer close(dispatchDone)
		_ = dispatcher.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-dispatchDone
	})
	record, existing, err := dispatcher.Submit(ctx, dispatcherRecord("submit"))
	if err != nil {
		t.Fatal(err)
	}
	if existing {
		t.Fatal("new record reported existing")
	}
	select {
	case <-backend.enqueueNotify:
	case <-time.After(2 * time.Second):
		t.Fatal("record was not enqueued")
	}
	// The fake backend signals from inside Enqueue, before MarkQueueEnqueued
	// has necessarily persisted. Wait for the durable state instead of
	// racing the dispatcher and its atomic ledger-file replacement.
	deadline := time.Now().Add(2 * time.Second)
	for {
		got, ok := ledger.Get(record.ID)
		if !ok {
			t.Fatal("record missing")
		}
		if got.Queue.State == tasks.QueueEnqueued && got.Queue.Backend == "fake" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("record never durably enqueued: queue=%+v", got.Queue)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestDispatcherLeavesRecordPendingWhenBackendFails(t *testing.T) {
	ledger := dispatcherLedger(t)
	backend := &fakeBackend{enqueueErr: errors.New("redis unavailable")}
	dispatcher := NewDispatcher(ledger, backend, time.Hour)
	record, _, err := dispatcher.Submit(context.Background(), dispatcherRecord("failure"))
	if err != nil {
		t.Fatal(err)
	}
	dispatcher.dispatchDue(context.Background())
	got, _ := ledger.Get(record.ID)
	if got.Queue.State != tasks.QueuePending || got.Queue.LastError == "" {
		t.Fatalf("queue=%+v", got.Queue)
	}
}

func TestDispatcherIgnoresFailureAfterEnqueueLosesItsClaim(t *testing.T) {
	for _, state := range []tasks.QueueState{tasks.QueueCompleted, tasks.QueueRunning, tasks.QueueDispatching, tasks.QueueScheduled} {
		t.Run(string(state), func(t *testing.T) {
			ledger := dispatcherLedger(t)
			started := make(chan Job, 1)
			release := make(chan struct{})
			backend := &fakeBackend{enqueueErr: errors.New("backend response lost"), beforeEnqueue: func(ctx context.Context, job Job) {
				started <- job
				select {
				case <-release:
				case <-ctx.Done():
				}
			}}
			dispatcher := NewDispatcher(ledger, backend, time.Hour)
			now := time.Now().UTC()
			record, _, err := dispatcher.Submit(t.Context(), dispatcherRecord("late-failure"))
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() { defer close(done); dispatcher.dispatchDue(ctx) }()
			defer func() { cancel(); <-done }()
			var job Job
			select {
			case job = <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("enqueue did not start")
			}
			switch state {
			case tasks.QueueCompleted:
				_, err = ledger.Cancel(record.ID, now)
			case tasks.QueueRunning:
				var ok bool
				_, ok, err = ledger.MarkQueueRunning(record.ID, job.Generation, backend.Name(), now)
				if !ok {
					t.Fatalf("queue execution was not claimed: %v", err)
				}
			case tasks.QueueDispatching:
				var ok bool
				_, ok, err = ledger.ClaimNextDispatch(now.Add(time.Hour), time.Minute, true)
				if !ok {
					t.Fatalf("expired dispatch lease was not reclaimed: %v", err)
				}
			case tasks.QueueScheduled:
				_, err = ledger.ScheduleQueue(record.ID, now.Add(time.Hour), true)
			}
			if err != nil {
				t.Fatal(err)
			}
			expected, _ := ledger.Get(record.ID)
			close(release)
			<-done
			current, _ := ledger.Get(record.ID)
			if current.Queue != expected.Queue || !current.UpdatedAt.Equal(expected.UpdatedAt) {
				t.Fatalf("late failure changed record: queue=%+v, want %+v", current.Queue, expected.Queue)
			}
			if state == tasks.QueueCompleted {
				if _, ok, err := ledger.ClaimNextDispatch(now.Add(24*time.Hour), time.Minute, false); err != nil || ok {
					t.Fatalf("canceled record was reclaimable: ok=%t err=%v", ok, err)
				}
			}
		})
	}
}

func TestDispatcherPassesFutureScheduleToCapableBackend(t *testing.T) {
	ledger := dispatcherLedger(t)
	backend := &fakeBackend{delayed: true}
	dispatcher := NewDispatcher(ledger, backend, time.Hour)
	record, _, err := ledger.CreateOrGetQueued(dispatcherRecord("future"), time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	future := time.Now().UTC().Add(time.Hour)
	if _, err := ledger.ScheduleQueue(record.ID, future, true); err != nil {
		t.Fatal(err)
	}
	dispatcher.dispatchDue(context.Background())
	backend.mu.Lock()
	defer backend.mu.Unlock()
	if len(backend.options) != 1 || !backend.options[0].ProcessAt.Equal(future) {
		t.Fatalf("options=%+v", backend.options)
	}
}

func TestDispatcherSQLitePersistsPriorityAndClaimsWithoutSnapshotSort(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "gotorelay.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ledger, err := tasks.NewSQLiteLedger(db)
	if err != nil {
		t.Fatal(err)
	}
	backend := &fakeBackend{}
	dispatcher := NewDispatcher(ledger, backend, time.Hour)
	dispatcher.SetSourcePriority(func(task tasks.Task) int {
		if task.Source.ContentID == "high" {
			return 99
		}
		return 1
	})
	low := dispatcherRecord("low")
	low.Task.Source = tasks.RouteSource{Site: "x", Account: "a", ContentID: "low"}
	low.Deliveries = []tasks.Delivery{{TargetID: "telegram:low", Platform: tasks.PlatformTelegram, Required: true, Status: tasks.DeliveryPending}}
	low.Task.Deliveries = append([]tasks.Delivery(nil), low.Deliveries...)
	high := dispatcherRecord("high")
	high.Task.Source = tasks.RouteSource{Site: "x", Account: "a", ContentID: "high"}
	high.Deliveries = []tasks.Delivery{{TargetID: "telegram:high", Platform: tasks.PlatformTelegram, Required: true, Status: tasks.DeliveryPending}}
	high.Task.Deliveries = append([]tasks.Delivery(nil), high.Deliveries...)
	if _, _, err := dispatcher.Submit(ctx, low); err != nil {
		t.Fatal(err)
	}
	if _, _, err := dispatcher.Submit(ctx, high); err != nil {
		t.Fatal(err)
	}
	dispatcher.dispatchDue(ctx)
	backend.mu.Lock()
	defer backend.mu.Unlock()
	if len(backend.jobs) != 2 || backend.jobs[0].RecordID != "high" || backend.jobs[1].RecordID != "low" {
		t.Fatalf("jobs=%+v", backend.jobs)
	}
	if len(backend.options) != 2 || backend.options[0].Priority != 99 || backend.options[1].Priority != 1 {
		t.Fatalf("options=%+v", backend.options)
	}
}

func TestSQLiteRuntimeUsesLocalExecutorOnlyAfterDurableClaim(t *testing.T) {
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "gotorelay.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ledger, err := tasks.NewSQLiteLedger(db)
	if err != nil {
		t.Fatal(err)
	}
	dispatcher, backend := NewSQLiteRuntime(ledger, 4, 1, time.Hour)
	if dispatcher == nil || backend == nil || dispatcher.Backend().Name() != "local" {
		t.Fatalf("invalid sqlite runtime wiring dispatcher=%v backend=%v", dispatcher, backend)
	}
}
