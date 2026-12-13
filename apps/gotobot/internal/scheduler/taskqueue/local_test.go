package taskqueue

import (
	"context"
	"sync"
	"testing"
	"time"
)

type collectingHandler struct {
	mu   sync.Mutex
	jobs []Job
	ch   chan Job
}

func (h *collectingHandler) ProcessQueuedRecord(_ context.Context, job Job, _ string) error {
	h.mu.Lock()
	h.jobs = append(h.jobs, job)
	h.mu.Unlock()
	if h.ch != nil {
		h.ch <- job
	}
	return nil
}

func TestLocalBackendRunsJob(t *testing.T) {
	backend := NewLocalBackend(2, 1)
	ctx, cancel := context.WithCancel(context.Background())
	handler := &collectingHandler{ch: make(chan Job, 1)}
	done := make(chan error, 1)
	go func() { done <- backend.Run(ctx, handler) }()
	job := Job{RecordID: "record-1", Generation: 1}
	if _, err := backend.Enqueue(ctx, job, EnqueueOptions{}); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-handler.ch:
		if got != job {
			t.Fatalf("job=%+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("job was not processed")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := backend.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := backend.Enqueue(context.Background(), job, EnqueueOptions{}); err != ErrBackendClosed {
		t.Fatalf("enqueue after shutdown error=%v", err)
	}
}

func TestLocalBackendReportsFull(t *testing.T) {
	backend := NewLocalBackend(1, 1)
	if _, err := backend.Enqueue(context.Background(), Job{RecordID: "one", Generation: 1}, EnqueueOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := backend.Enqueue(context.Background(), Job{RecordID: "two", Generation: 1}, EnqueueOptions{}); err != ErrBackendFull {
		t.Fatalf("error=%v", err)
	}
}

func TestLocalBackendSelectsHighestWaitingPriorityAndKeepsFIFOWithinPriority(t *testing.T) {
	backend := NewLocalBackend(4, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for _, entry := range []struct {
		id       string
		priority int
	}{{"normal", 0}, {"urgent-first", 5}, {"urgent-second", 5}} {
		if _, err := backend.Enqueue(ctx, Job{RecordID: entry.id, Generation: 1}, EnqueueOptions{Priority: entry.priority}); err != nil {
			t.Fatal(err)
		}
	}
	handler := &collectingHandler{ch: make(chan Job, 3)}
	done := make(chan error, 1)
	go func() { done <- backend.Run(ctx, handler) }()
	for _, want := range []string{"urgent-first", "urgent-second", "normal"} {
		select {
		case got := <-handler.ch:
			if got.RecordID != want {
				t.Fatalf("record=%s want %s", got.RecordID, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("waiting job was not processed")
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := backend.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
}
