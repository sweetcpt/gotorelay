package taskqueue

import (
	"context"
	"errors"
	"time"

	"gotobot/internal/scheduler/tasks"
)

var (
	ErrBackendClosed = errors.New("task queue backend is closed")
	ErrBackendFull   = errors.New("task queue backend is full")
)

// Job is the only payload queue backends are allowed to carry. Business data
// remains in the durable task ledger and is reloaded immediately before work.
type Job struct {
	RecordID   string `json:"record_id"`
	Generation uint64 `json:"generation"`
}

// EnqueueOptions describes backend execution policy without copying business
// state into Redis or an in-memory channel.
type EnqueueOptions struct {
	Priority  int
	ProcessAt time.Time
	Timeout   time.Duration
	Retention time.Duration
	MaxRetry  int
}

// Receipt identifies the backend task created for a durable ledger record.
type Receipt struct {
	ExternalID string
	Queue      string
	EnqueuedAt time.Time
}

// Handler processes a durable record by ID. Implementations must reload the
// record from the ledger and reject stale generations.
type Handler interface {
	ProcessQueuedRecord(context.Context, Job, string) error
}

// Backend supplies execution only; it is never the business source of truth.
type Backend interface {
	Name() string
	SupportsDelayedEnqueue() bool
	Enqueue(context.Context, Job, EnqueueOptions) (Receipt, error)
	Run(context.Context, Handler) error
	Health(context.Context) error
	Shutdown(context.Context) error
}

// Submitter is used by API and Telegram ingress.
type Submitter interface {
	Submit(context.Context, tasks.Record) (tasks.Record, bool, error)
}

// Scheduler is used by retries and operators to durably schedule a record.
type Scheduler interface {
	Schedule(context.Context, string, time.Time) error
	// Wake asks the dispatcher to inspect its durable ledger outbox without
	// changing the record or generation.
	Wake()
}
