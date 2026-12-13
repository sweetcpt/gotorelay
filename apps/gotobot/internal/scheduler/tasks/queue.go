package tasks

import "time"

// QueueState describes the durable scheduling state of a ledger record.
// The ledger remains the business source of truth; queue backends only carry
// a record ID and generation.
type QueueState string

const (
	QueuePending     QueueState = "pending"
	QueueDispatching QueueState = "dispatching"
	QueueEnqueued    QueueState = "enqueued"
	QueueRunning     QueueState = "running"
	QueueScheduled   QueueState = "scheduled"
	QueueCompleted   QueueState = "completed"
	QueueBlocked     QueueState = "blocked"
)

// QueueMetadata is persisted with each Record so a dispatcher can recover
// work after a process restart even when the selected queue backend is down.
type QueueMetadata struct {
	Backend     string     `json:"backend,omitempty"`
	State       QueueState `json:"state,omitempty"`
	Generation  uint64     `json:"generation,omitempty"`
	Priority    int        `json:"priority,omitempty"`
	PrioritySet bool       `json:"priority_set,omitempty"`
	ExternalID  string     `json:"external_id,omitempty"`
	ScheduledAt time.Time  `json:"scheduled_at,omitempty"`
	LeaseUntil  time.Time  `json:"lease_until,omitempty"`
	EnqueuedAt  time.Time  `json:"enqueued_at,omitempty"`
	StartedAt   time.Time  `json:"started_at,omitempty"`
	FinishedAt  time.Time  `json:"finished_at,omitempty"`
	// DispatchAttempts counts consecutive backend enqueue failures for this
	// generation. It is deliberately separate from Task.RetryCount: a down
	// queue backend is an infrastructure retry, not a business delivery retry.
	DispatchAttempts int       `json:"dispatch_attempts,omitempty"`
	NextDispatchAt   time.Time `json:"next_dispatch_at,omitempty"`
	LastError        string    `json:"last_error,omitempty"`
	UpdatedAt        time.Time `json:"updated_at,omitempty"`
}

const (
	initialDispatchBackoff = 5 * time.Second
	maxDispatchBackoff     = 5 * time.Minute
)

// dispatchBackoff grows deterministically so tests and operators can reason
// about the scheduled retry. It does not consume the task's retry budget.
func dispatchBackoff(attempts int) time.Duration {
	if attempts < 1 {
		attempts = 1
	}
	delay := initialDispatchBackoff
	for i := 1; i < attempts && delay < maxDispatchBackoff; i++ {
		delay *= 2
	}
	if delay > maxDispatchBackoff {
		delay = maxDispatchBackoff
	}
	return delay
}

func (q QueueMetadata) normalized(now time.Time, terminal bool) QueueMetadata {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if q.Generation == 0 {
		q.Generation = 1
	}
	// Delivery completion can be persisted before the worker releases the
	// input file. Normalization must not invent that release; the queue's
	// explicit completion action owns it while an execution is still active.
	executing := q.State == QueueRunning ||
		((q.State == QueueDispatching || q.State == QueueEnqueued) && !q.LeaseUntil.IsZero() && q.LeaseUntil.After(now))
	if terminal && q.State != QueueBlocked && !executing {
		q.State = QueueCompleted
		if q.FinishedAt.IsZero() {
			q.FinishedAt = now
		}
	} else if q.State == "" {
		q.State = QueuePending
	}
	if q.UpdatedAt.IsZero() {
		q.UpdatedAt = now
	}
	return q
}
