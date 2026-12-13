package worker

import (
	"context"
	"errors"
	"log"
	"strings"
	"time"

	deliveryruntime "gotobot/internal/delivery"
	"gotobot/internal/scheduler/tasks"
)

var collectionBackoffDelays = []time.Duration{
	300 * time.Second,
	1800 * time.Second,
	7200 * time.Second,
	21600 * time.Second,
	21600 * time.Second,
}

const (
	maxCollectionAttempts   = 6
	collectionLoginCooldown = 30 * time.Minute
	collectionCallTimeout   = 30 * time.Second
)

// BilibiliCollectionAdder adds an already-uploaded submission to a Bilibili
// season/collection without touching or re-uploading media.
type BilibiliCollectionAdder interface {
	AddToSeason(ctx context.Context, accountID, externalID, seasonID string) deliveryruntime.CollectionResult
}

// RunCollectionReconciler runs startup recovery and periodic collection
// reconciliation until ctx is canceled.
func (w *Worker) RunCollectionReconciler(ctx context.Context, adder BilibiliCollectionAdder, interval time.Duration) {
	if w == nil || w.ledger == nil || adder == nil {
		return
	}
	if interval <= 0 {
		interval = 30 * time.Second
	}
	if _, err := w.ProcessPendingCollectionsWithError(ctx, adder, time.Now().UTC(), 3); err != nil && ctx.Err() == nil {
		log.Printf("collection reconciler startup pass error: %v", err)
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			if _, err := w.ProcessPendingCollectionsWithError(ctx, adder, now.UTC(), 3); err != nil && ctx.Err() == nil {
				log.Printf("collection reconciler pass error: %v", err)
			}
		}
	}
}

// ProcessPendingCollections processes due Bilibili collection-only tasks from
// the persisted ledger, logging any persistence errors.
func (w *Worker) ProcessPendingCollections(ctx context.Context, adder BilibiliCollectionAdder, now time.Time, maxTasks int) int {
	processed, err := w.ProcessPendingCollectionsWithError(ctx, adder, now, maxTasks)
	if err != nil {
		log.Printf("collection reconciler error: %v", err)
	}
	return processed
}

// ProcessPendingCollectionsWithError processes due Bilibili collection-only tasks
// from the persisted ledger. It never re-uploads media, serializes concurrent
// reconcilers, enforces per-call timeouts, sets a cooldown on LOGIN_INVALID
// without consuming normal retry attempts, and performs conditional field-level
// ledger updates so concurrent delivery receipts are never overwritten.
func (w *Worker) ProcessPendingCollectionsWithError(ctx context.Context, adder BilibiliCollectionAdder, now time.Time, maxTasks int) (int, error) {
	if w == nil || w.ledger == nil || adder == nil {
		return 0, nil
	}
	if maxTasks <= 0 {
		maxTasks = 3
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}

	w.collectionMu.Lock()
	defer w.collectionMu.Unlock()

	seenCombo := make(map[string]bool)
	walkErr := w.ledger.WalkCollectionRecords(ctx, func(rec tasks.Record) bool {
		for _, d := range rec.Deliveries {
			if d.Platform == tasks.PlatformBilibili && (d.Status == tasks.DeliveryDone || d.Status == tasks.DeliverySuccess) {
				st := strings.ToUpper(strings.TrimSpace(d.CollectionStatus))
				if st == "ADDED" || st == "EXISTS" {
					seenCombo[collectionComboKey(d.AccountID, d.ExternalID, d.SeasonID)] = true
				}
			}
		}
		return true
	})
	if walkErr != nil {
		return 0, walkErr
	}

	processed := 0
	var errs []error
	walkErr = w.ledger.WalkCollectionRecords(ctx, func(rec tasks.Record) bool {
		if processed >= maxTasks || ctx.Err() != nil {
			return false
		}
		stopBatch := false
		for idx := range rec.Deliveries {
			d := rec.Deliveries[idx]
			if !eligibleForCollectionReconcile(d, now) {
				continue
			}
			comboKey := collectionComboKey(d.AccountID, d.ExternalID, d.SeasonID)
			if seenCombo[comboKey] {
				continue
			}
			resStatus, err := w.reconcileLedgerDeliveryLocked(ctx, adder, rec.ID, d.TargetID, d.AccountID, d.ExternalID, d.SeasonID, now)
			if err != nil {
				errs = append(errs, err)
			}
			if resStatus != "" {
				seenCombo[comboKey] = true
				processed++
			}
			if strings.EqualFold(strings.TrimSpace(resStatus), "LOGIN_INVALID") {
				stopBatch = true
			}
			if stopBatch || processed >= maxTasks {
				break
			}
		}
		return !stopBatch && processed < maxTasks
	})
	return processed, errors.Join(append(errs, walkErr)...)
}

func collectionComboKey(accountID, externalID, seasonID string) string {
	return strings.TrimSpace(accountID) + "\x00" + strings.TrimSpace(externalID) + "\x00" + strings.TrimSpace(seasonID)
}

func (w *Worker) applyCollectionToDelivery(ctx context.Context, taskID string, d *tasks.Delivery, adder BilibiliCollectionAdder, now time.Time) error {
	if w == nil || w.ledger == nil || d == nil || adder == nil {
		return nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	w.collectionMu.Lock()
	defer w.collectionMu.Unlock()

	_, err := w.reconcileLedgerDeliveryLocked(ctx, adder, taskID, d.TargetID, d.AccountID, d.ExternalID, d.SeasonID, now)
	if latest, ok := w.ledger.Get(taskID); ok {
		for _, cur := range latest.Deliveries {
			if cur.Platform == tasks.PlatformBilibili && cur.TargetID == d.TargetID && cur.AccountID == d.AccountID && cur.ExternalID == d.ExternalID && cur.SeasonID == d.SeasonID {
				*d = cur
				break
			}
		}
	}
	return err
}

func (w *Worker) reconcileLedgerDeliveryLocked(ctx context.Context, adder BilibiliCollectionAdder, taskID, targetID, accountID, externalID, seasonID string, now time.Time) (string, error) {
	latest, found := w.ledger.Get(taskID)
	if !found {
		return "", nil
	}
	var current *tasks.Delivery
	for i := range latest.Deliveries {
		cand := &latest.Deliveries[i]
		if cand.Platform == tasks.PlatformBilibili &&
			cand.TargetID == targetID &&
			cand.AccountID == accountID &&
			cand.ExternalID == externalID &&
			cand.SeasonID == seasonID {
			current = cand
			break
		}
	}
	if current == nil || !eligibleForCollectionReconcile(*current, now) {
		return "", nil
	}
	snapshot := *current
	updated := *current
	res := callCollectionAdder(ctx, adder, snapshot.AccountID, snapshot.ExternalID, snapshot.SeasonID)
	applyCollectionResult(&updated, res, now)
	err := w.persistCollectionOutcome(taskID, snapshot, updated, now)
	return res.Status, err
}

func eligibleForCollectionReconcile(d tasks.Delivery, now time.Time) bool {
	if d.Platform != tasks.PlatformBilibili || (d.Status != tasks.DeliveryDone && d.Status != tasks.DeliverySuccess) {
		return false
	}
	if !d.VerifiedBilibiliReceipt() || strings.TrimSpace(d.AccountID) == "" || strings.TrimSpace(d.SeasonID) == "" {
		return false
	}
	status := strings.ToUpper(strings.TrimSpace(d.CollectionStatus))
	if status != "" && status != "PENDING" && status != "RETRY" {
		return false
	}
	if !d.CollectionNextRetryAt.IsZero() && d.CollectionNextRetryAt.After(now) {
		return false
	}
	return true
}

func callCollectionAdder(ctx context.Context, adder BilibiliCollectionAdder, accountID, externalID, seasonID string) deliveryruntime.CollectionResult {
	callCtx, cancel := context.WithTimeout(ctx, collectionCallTimeout)
	defer cancel()
	return adder.AddToSeason(callCtx, accountID, externalID, seasonID)
}

func applyCollectionResult(d *tasks.Delivery, res deliveryruntime.CollectionResult, now time.Time) {
	switch strings.ToUpper(strings.TrimSpace(res.Status)) {
	case "ADDED", "EXISTS":
		d.CollectionStatus = strings.ToUpper(strings.TrimSpace(res.Status))
		d.CollectionError = ""
		d.CollectionNextRetryAt = time.Time{}
	case "LOGIN_INVALID":
		// Pause without burning normal failure attempts when Bilibili login expired.
		d.CollectionStatus = "RETRY"
		d.CollectionError = res.Error
		d.CollectionNextRetryAt = now.Add(collectionLoginCooldown)
	default:
		d.CollectionAttempts++
		d.CollectionError = res.Error
		if d.CollectionAttempts >= maxCollectionAttempts {
			d.CollectionStatus = "MANUAL"
			d.CollectionNextRetryAt = time.Time{}
		} else {
			delayIdx := d.CollectionAttempts - 1
			if delayIdx >= len(collectionBackoffDelays) {
				delayIdx = len(collectionBackoffDelays) - 1
			}
			d.CollectionStatus = "RETRY"
			d.CollectionNextRetryAt = now.Add(collectionBackoffDelays[delayIdx])
		}
	}
}

func (w *Worker) persistCollectionOutcome(taskID string, expected tasks.Delivery, updated tasks.Delivery, now time.Time) error {
	_, err := w.ledger.Update(taskID, func(r *tasks.Record) {
		changed := false
		for i := range r.Deliveries {
			cur := &r.Deliveries[i]
			if !matchesCollectionDelivery(*cur, expected) {
				continue
			}
			cur.CollectionStatus = updated.CollectionStatus
			cur.CollectionError = updated.CollectionError
			cur.CollectionAttempts = updated.CollectionAttempts
			cur.CollectionNextRetryAt = updated.CollectionNextRetryAt
			cur.UpdatedAt = now
			changed = true
		}
		for i := range r.Task.Deliveries {
			cur := &r.Task.Deliveries[i]
			if !matchesCollectionDelivery(*cur, expected) {
				continue
			}
			cur.CollectionStatus = updated.CollectionStatus
			cur.CollectionError = updated.CollectionError
			cur.CollectionAttempts = updated.CollectionAttempts
			cur.CollectionNextRetryAt = updated.CollectionNextRetryAt
			cur.UpdatedAt = now
		}
		if changed {
			r.UpdatedAt = now
			r.Task.UpdatedAt = now
		}
	})
	return err
}

func matchesCollectionDelivery(cur, expected tasks.Delivery) bool {
	if cur.Platform != tasks.PlatformBilibili || (cur.Status != tasks.DeliveryDone && cur.Status != tasks.DeliverySuccess) {
		return false
	}
	if strings.TrimSpace(expected.TargetID) != "" && cur.TargetID != expected.TargetID {
		return false
	}
	if cur.AccountID != expected.AccountID || cur.ExternalID != expected.ExternalID || cur.SeasonID != expected.SeasonID {
		return false
	}
	if !strings.EqualFold(strings.TrimSpace(cur.CollectionStatus), strings.TrimSpace(expected.CollectionStatus)) {
		return false
	}
	if cur.CollectionAttempts != expected.CollectionAttempts {
		return false
	}
	if !cur.UpdatedAt.Equal(expected.UpdatedAt) {
		return false
	}
	return true
}
