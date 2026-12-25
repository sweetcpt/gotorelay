package worker

import (
	"context"
	"log"

	"gotobot/internal/media/processrun"
	"gotobot/internal/scheduler/tasks"
)

func (w *Worker) observeExecution(ctx context.Context, task *tasks.Task, phase string, delivery *tasks.Delivery) context.Context {
	if w.ledger == nil || task.ID == "" {
		return ctx
	}
	id := task.ID
	step := tasks.ExecutionStep{Phase: phase, Retry: task.RetryCount}
	if delivery != nil {
		step.Platform = deliveryPlatform(*delivery)
		step.TargetID = delivery.TargetID
		step.TargetTry = delivery.Attempts
	}
	return processrun.WithObserver(ctx, func(evidence processrun.Evidence) {
		observed := step
		observed.Evidence = evidence
		if err := w.ledger.AppendExecutionStep(id, observed); err != nil {
			log.Printf("failed to persist task execution evidence id=%s phase=%s", id, phase)
		}
	})
}
