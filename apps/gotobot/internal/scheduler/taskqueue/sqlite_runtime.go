package taskqueue

import (
	"time"

	"gotobot/internal/scheduler/tasks"
)

// NewSQLiteRuntime wires the durable SQLite ledger to the bounded in-process
// execution backend. SQLite remains the scheduling and recovery source of
// truth; LocalBackend carries only record ID + generation after an atomic SQL
// claim and can be discarded/rebuilt on restart.
func NewSQLiteRuntime(ledger *tasks.Ledger, capacity, concurrency int, dispatchInterval time.Duration) (*Dispatcher, *LocalBackend) {
	backend := NewLocalBackend(capacity, concurrency)
	return NewDispatcher(ledger, backend, dispatchInterval), backend
}
