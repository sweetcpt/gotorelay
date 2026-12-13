package taskqueue

import (
	"context"
	"errors"
	"log"
	"time"

	"gotobot/internal/scheduler/tasks"
)

// Dispatcher is a durable outbox between the JSON ledger and a queue backend.
// API calls only mutate the ledger and wake this dispatcher; Redis/network I/O
// never occurs while the ledger lock is held.
type Dispatcher struct {
	ledger   *tasks.Ledger
	backend  Backend
	interval time.Duration
	lease    time.Duration
	wake     chan struct{}
	priority func(tasks.Task) int
}

func NewDispatcher(ledger *tasks.Ledger, backend Backend, interval time.Duration) *Dispatcher {
	if interval <= 0 {
		interval = 5 * time.Second
	}
	return &Dispatcher{
		ledger: ledger, backend: backend, interval: interval,
		lease: 30 * time.Second, wake: make(chan struct{}, 1),
	}
}

// SetSourcePriority configures ranking before the dispatcher starts.
func (d *Dispatcher) SetSourcePriority(priority func(tasks.Task) int) {
	d.priority = priority
}

func (d *Dispatcher) Submit(ctx context.Context, record tasks.Record) (tasks.Record, bool, error) {
	if d.ledger == nil || d.backend == nil {
		return tasks.Record{}, false, errors.New("task dispatcher is not configured")
	}
	if err := ctx.Err(); err != nil {
		return tasks.Record{}, false, err
	}
	if d.priority != nil && !record.Queue.PrioritySet {
		record.Queue.Priority = d.priority(record.Task)
		record.Queue.PrioritySet = true
	}
	created, existing, err := d.ledger.CreateOrGetQueued(record, time.Now().UTC())
	if err != nil {
		return tasks.Record{}, false, err
	}
	if !existing {
		d.Wake()
	}
	return created, existing, nil
}

func (d *Dispatcher) Schedule(ctx context.Context, recordID string, processAt time.Time) error {
	if d.ledger == nil {
		return errors.New("task ledger is not configured")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := d.ledger.ScheduleQueue(recordID, processAt, true); err != nil {
		return err
	}
	d.Wake()
	return nil
}

func (d *Dispatcher) Wake() {
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

func (d *Dispatcher) Run(ctx context.Context) error {
	if d.ledger == nil || d.backend == nil {
		return errors.New("task dispatcher is not configured")
	}
	ticker := time.NewTicker(d.interval)
	defer ticker.Stop()
	d.dispatchDue(ctx)
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			d.dispatchDue(ctx)
		case <-d.wake:
			d.dispatchDue(ctx)
		}
	}
}

func (d *Dispatcher) dispatchDue(ctx context.Context) {
	for ctx.Err() == nil {
		record, ok, err := d.ledger.ClaimNextDispatchByPriority(time.Now().UTC(), d.lease, d.backend.SupportsDelayedEnqueue(), d.priority)
		if err != nil {
			log.Printf("task dispatcher: claim failed: %v", err)
			return
		}
		if !ok {
			return
		}
		job := Job{RecordID: record.ID, Generation: record.Queue.Generation}
		options := EnqueueOptions{ProcessAt: record.Queue.ScheduledAt, Priority: record.Queue.Priority}
		receipt, enqueueErr := d.backend.Enqueue(ctx, job, options)
		if enqueueErr != nil {
			_, _ = d.ledger.MarkQueueDispatchFailed(record.ID, job.Generation, record.Queue.LeaseUntil, enqueueErr, time.Now().UTC())
			log.Printf("task dispatcher: enqueue %s failed: %v", record.ID, enqueueErr)
			return
		}
		if receipt.EnqueuedAt.IsZero() {
			receipt.EnqueuedAt = time.Now().UTC()
		}
		if _, err := d.ledger.MarkQueueEnqueued(record.ID, d.backend.Name(), receipt.ExternalID, job.Generation, record.Queue.LeaseUntil, receipt.EnqueuedAt); err != nil {
			log.Printf("task dispatcher: mark enqueued %s failed: %v", record.ID, err)
		}
	}
}

func (d *Dispatcher) Backend() Backend { return d.backend }
