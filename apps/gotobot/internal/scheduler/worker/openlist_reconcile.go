package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	deliveryruntime "gotobot/internal/delivery"
	"gotobot/internal/scheduler/tasks"
)

// OpenListDeliveryReconciler is the read-only remote verification capability
// required to settle an uncertain OpenList delivery. It never uploads.
type OpenListDeliveryReconciler interface {
	ReconcileOpenListFiles(context.Context, string, []deliveryruntime.OpenListReconcileFile) (deliveryruntime.Result, error)
}

// ReconcileOpenListTaskDelivery resolves uncertain OpenList deliveries by
// verifying each persisted remote path against the retained local media with a
// driver-provided content hash. It never uploads, overwrites, retries or
// deletes anything. Failed verification keeps the delivery frozen, and a
// successful verification is persisted before the task can be treated as done.
func (w *Worker) ReconcileOpenListTaskDelivery(ctx context.Context, taskID, targetID string) (tasks.Record, error) {
	if w == nil || w.ledger == nil {
		return tasks.Record{}, errors.New("task ledger is not configured")
	}
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return tasks.Record{}, errors.New("task id is required")
	}
	w.reconcileMu.Lock()
	defer w.reconcileMu.Unlock()

	record, found := w.ledger.Get(taskID)
	if !found {
		return tasks.Record{}, fmt.Errorf("task %q not found", taskID)
	}
	selected := make(map[string]bool)
	for _, d := range record.Deliveries {
		if d.Platform != tasks.PlatformOpenList || d.Status != tasks.DeliveryUncertain {
			continue
		}
		if strings.TrimSpace(targetID) != "" && d.TargetID != strings.TrimSpace(targetID) {
			continue
		}
		selected[d.TargetID] = true
	}
	if len(selected) == 0 {
		return record, errors.New("no uncertain OpenList delivery to reconcile")
	}

	uploader := w.uploaders.Get(tasks.PlatformOpenList)
	reconciler, ok := uploader.(OpenListDeliveryReconciler)
	if !ok {
		return record, errors.New("OpenList reconciliation is unavailable")
	}

	now := time.Now().UTC()
	final := record
	for id := range selected {
		latest, found := w.ledger.Get(taskID)
		if !found {
			return final, fmt.Errorf("task %q disappeared during reconciliation", taskID)
		}
		idx := openListUncertainIndex(latest.Deliveries, id)
		if idx < 0 {
			// Settled by a concurrent operator or worker: leave it untouched.
			continue
		}
		delivery := latest.Deliveries[idx]
		pairs, err := openListReconcilePairs(latest.Task.MediaPaths, delivery.RemotePaths, delivery.ExternalID)
		if err != nil {
			final = w.persistOpenListReconcileFailure(taskID, id, err, now)
			return final, err
		}
		result, err := reconciler.ReconcileOpenListFiles(ctx, delivery.AccountID, pairs)
		if err != nil {
			wrapped := fmt.Errorf("OpenList target %s reconciliation failed: %w", id, err)
			final = w.persistOpenListReconcileFailure(taskID, id, wrapped, now)
			return final, wrapped
		}
		updated, err := w.ledger.Update(taskID, func(r *tasks.Record) {
			i := openListUncertainIndex(r.Deliveries, id)
			if i < 0 {
				return
			}
			current := &r.Deliveries[i]
			// Compare the exact frozen snapshot: a concurrent receipt or
			// operator decision must never be overwritten by reconciliation.
			if current.Status != tasks.DeliveryUncertain || !current.UpdatedAt.Equal(delivery.UpdatedAt) {
				return
			}
			current.Status = tasks.DeliveryDone
			current.Error = ""
			current.ExternalID = result.ExternalID
			current.ExternalURL = result.ExternalURL
			current.RemotePaths = append([]string(nil), result.RemotePaths...)
			current.RemoteState = result.RemoteState
			current.ReceiptVerifiedAt = result.ReceiptVerifiedAt
			current.UpdatedAt = now
			r.Status, r.Warning = tasks.DeliveryOutcome(r.Deliveries)
			r.Error = ""
			if r.Status == tasks.StatusDone {
				applyManagedCleanupDeadline(r, now)
			}
		})
		if err != nil {
			return latest, fmt.Errorf("persist OpenList reconciliation: %w", err)
		}
		final = updated
		w.dispatchEvent(ctx, "delivery."+string(tasks.PlatformOpenList)+".reconciled",
			w.taskEventMessage(latest.Task, fmt.Sprintf("OpenList 目标 %s 已完成逐文件对账", id)))
	}
	return final, nil
}

func openListUncertainIndex(deliveries []tasks.Delivery, targetID string) int {
	for i := range deliveries {
		if deliveries[i].Platform == tasks.PlatformOpenList &&
			deliveries[i].TargetID == targetID &&
			deliveries[i].Status == tasks.DeliveryUncertain {
			return i
		}
	}
	return -1
}

func openListReconcilePairs(localPaths, remotePaths []string, externalID string) ([]deliveryruntime.OpenListReconcileFile, error) {
	if len(remotePaths) > 0 {
		if len(localPaths) != len(remotePaths) {
			return nil, fmt.Errorf("persisted media count %d does not match %d remote path slots", len(localPaths), len(remotePaths))
		}
		pairs := make([]deliveryruntime.OpenListReconcileFile, 0, len(remotePaths))
		for i, remote := range remotePaths {
			local := strings.TrimSpace(localPaths[i])
			if local == "" {
				return nil, fmt.Errorf("retained local media slot %d is empty; cannot prove complete OpenList delivery", i)
			}
			info, err := os.Stat(local)
			if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 {
				return nil, fmt.Errorf("retained local media slot %d is unavailable; cannot prove complete OpenList delivery", i)
			}
			remote = strings.TrimSpace(remote)
			if remote == "" {
				return nil, fmt.Errorf("remote path slot %d was not persisted; cannot prove complete OpenList delivery", i)
			}
			pairs = append(pairs, deliveryruntime.OpenListReconcileFile{RemotePath: remote, LocalPath: local})
		}
		return pairs, nil
	}

	locals := make([]string, 0, len(localPaths))
	for _, raw := range localPaths {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		info, err := os.Stat(raw)
		if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 {
			continue
		}
		locals = append(locals, raw)
	}
	if len(locals) == 0 {
		return nil, errors.New("retained local media is unavailable; cannot prove remote content")
	}
	// Pre-RemotePaths records only persisted a single path in ExternalID.
	single := strings.TrimSpace(externalID)
	if len(locals) != 1 || single == "" || strings.Contains(single, " (") || !strings.HasPrefix(single, "/") {
		return nil, errors.New("per-file remote paths were not persisted; cannot reconcile safely")
	}
	return []deliveryruntime.OpenListReconcileFile{{RemotePath: single, LocalPath: locals[0]}}, nil
}

func (w *Worker) persistOpenListReconcileFailure(taskID, targetID string, reason error, now time.Time) tasks.Record {
	updated, err := w.ledger.Update(taskID, func(r *tasks.Record) {
		i := openListUncertainIndex(r.Deliveries, targetID)
		if i < 0 {
			return
		}
		current := &r.Deliveries[i]
		current.Error = reason.Error()
		current.RemoteState = ""
		current.ReceiptVerifiedAt = time.Time{}
		current.UpdatedAt = now
	})
	if err != nil {
		return tasks.Record{}
	}
	return updated
}
