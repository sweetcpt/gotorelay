package worker

import (
	"context"
	"errors"
	"time"

	"gotobot/internal/scheduler/tasks"
)

var errDeliveryDeferred = errors.New("delivery deferred in durable queue")

// Requeue only a running, durable local-media job whose current upload was
// positively rejected before publication. Never make an uncertain target
// runnable or extend artifact cleanup eligibility.
func (w *Worker) deferBilibiliForward(ctx context.Context, task *tasks.Task, index int, previous tasks.Delivery, until time.Time, reason string) bool {
	if w.ledger == nil || w.scheduler == nil || task.Kind != tasks.KindForward || ctx.Err() != nil || !until.After(time.Now()) {
		return false
	}
	for _, d := range task.Deliveries {
		if d.Status == tasks.DeliveryUncertain {
			return false
		}
	}
	deferred := *task
	deferred.Deliveries = append([]tasks.Delivery(nil), task.Deliveries...)
	previous.Status = tasks.DeliveryPending
	previous.Error = reason
	previous.UpdatedAt = time.Now().UTC()
	deferred.Deliveries[index] = previous
	deferred.Status, deferred.Error, deferred.Warning = tasks.StatusPending, "", reason
	changed := false
	_, applied, err := w.ledger.UpdateActive(task.ID, func(record *tasks.Record) {
		if record.Queue.State != tasks.QueueRunning {
			return
		}
		for _, d := range record.Deliveries {
			if d.Status == tasks.DeliveryUncertain {
				return
			}
		}
		found := false
		for _, d := range record.Deliveries {
			if d.TargetID == previous.TargetID && d.Status == tasks.DeliveryUploading && d.Attempts == task.Deliveries[index].Attempts {
				found = true
			}
		}
		if !found {
			return
		}
		record.Status, record.Error, record.Warning = deferred.Status, deferred.Error, deferred.Warning
		record.Deliveries = mergeDeliveriesPreservingCollection(record.Deliveries, deferred.Deliveries)
		record.Queue = tasks.QueueMetadata{
			State: tasks.QueueScheduled, Generation: record.Queue.Generation + 1,
			Priority: record.Queue.Priority, PrioritySet: record.Queue.PrioritySet,
			ScheduledAt: until.UTC(), UpdatedAt: time.Now().UTC(), LastError: reason,
		}
		changed = true
	})
	if err != nil || !applied || !changed {
		return false
	}
	*task = deferred
	if w.recent != nil {
		_ = w.recent.Upsert(deferred)
	}
	w.scheduler.Wake()
	return true
}
