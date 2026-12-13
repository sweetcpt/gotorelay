package worker

import (
	"context"
	"errors"
	"time"

	"gotobot/internal/media"
	"gotobot/internal/scheduler/tasks"
)

func (w *Worker) verifyRecordingTarget(ctx context.Context, task *tasks.Task) error {
	if w.ledger == nil {
		return errors.New("recording ledger unavailable")
	}
	record, ok := w.ledger.Get(task.ID)
	if !ok || record.Entry != "native-recording" {
		return errors.New("recording evidence unavailable")
	}
	if len(task.MediaPaths) == 1 {
		for _, a := range record.Artifacts {
			if a.Path != task.MediaPaths[0] || a.Owner != tasks.SourceOwnedByTGBot || a.State == tasks.ArtifactQuarantined {
				continue
			}
			err := media.VerifyRecordingFile(ctx, a.Path, a.SizeBytes, a.SHA256)
			if err == nil || ctx.Err() != nil {
				return err
			}
			break
		}
	}
	now := time.Now().UTC()
	for i := range task.Deliveries {
		d := &task.Deliveries[i]
		if d.Status == tasks.DeliveryPending || d.Status == tasks.DeliveryWaiting {
			d.Status = tasks.DeliveryFailed
			d.Error = media.ErrInvalidMedia.Error()
			d.UpdatedAt = now
		}
	}
	_, _, err := w.ledger.UpdateActive(task.ID, func(row *tasks.Record) {
		row.TransitionArtifacts(nil, tasks.ArtifactQuarantined, "recording_verification", "capture fingerprint mismatch", now)
		row.Status = tasks.StatusFailed
		row.Error = media.ErrInvalidMedia.Error()
		row.Deliveries = mergeDeliveriesPreservingCollection(row.Deliveries, task.Deliveries)
	})
	return errors.Join(media.ErrInvalidMedia, err)
}
