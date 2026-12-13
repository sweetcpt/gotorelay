package taskqueue

import (
	"context"
	"sync"
)

type localJob struct {
	job      Job
	priority int
}

// LocalBackend preserves the no-Redis installation. Durability comes from
// the ledger and dispatcher.
type LocalBackend struct {
	jobs        []localJob
	capacity    int
	concurrency int
	wake        chan struct{}
	mu          sync.Mutex
	closed      bool
	wg          sync.WaitGroup
}

func NewLocalBackend(capacity, concurrency int) *LocalBackend {
	if capacity <= 0 {
		capacity = 32
	}
	if concurrency <= 0 {
		concurrency = 1
	}
	return &LocalBackend{capacity: capacity, concurrency: concurrency, wake: make(chan struct{}, 1)}
}

func (b *LocalBackend) Name() string { return "local" }

func (b *LocalBackend) SupportsDelayedEnqueue() bool { return false }

func (b *LocalBackend) Enqueue(ctx context.Context, job Job, options EnqueueOptions) (Receipt, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return Receipt{}, ErrBackendClosed
	}
	if err := ctx.Err(); err != nil {
		return Receipt{}, err
	}
	if len(b.jobs) == b.capacity {
		return Receipt{}, ErrBackendFull
	}
	b.jobs = append(b.jobs, localJob{job: job, priority: options.Priority})
	b.signal()
	return Receipt{ExternalID: job.RecordID, Queue: "local"}, nil
}

func (b *LocalBackend) signal() {
	select {
	case b.wake <- struct{}{}:
	default:
	}
}

func (b *LocalBackend) take() (Job, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.jobs) == 0 {
		return Job{}, false
	}
	best := 0
	for i := 1; i < len(b.jobs); i++ {
		if b.jobs[i].priority > b.jobs[best].priority {
			best = i
		}
	}
	job := b.jobs[best].job
	copy(b.jobs[best:], b.jobs[best+1:])
	b.jobs[len(b.jobs)-1] = localJob{}
	b.jobs = b.jobs[:len(b.jobs)-1]
	if len(b.jobs) > 0 {
		b.signal()
	}
	return job, true
}

func (b *LocalBackend) Run(ctx context.Context, handler Handler) error {
	for i := 0; i < b.concurrency; i++ {
		b.wg.Add(1)
		go func() {
			defer b.wg.Done()
			for {
				select {
				case <-ctx.Done():
					return
				case <-b.wake:
					if job, ok := b.take(); ok && ctx.Err() == nil {
						_ = handler.ProcessQueuedRecord(ctx, job, b.Name())
					}
				}
			}
		}()
	}
	<-ctx.Done()
	return nil
}

func (b *LocalBackend) Health(context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return ErrBackendClosed
	}
	return nil
}

func (b *LocalBackend) Shutdown(context.Context) error {
	b.mu.Lock()
	b.closed = true
	b.mu.Unlock()
	b.wg.Wait()
	return nil
}
