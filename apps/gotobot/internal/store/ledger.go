package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

var ErrIdempotencyConflict = errors.New("idempotency key conflicts with existing request")

type Task struct {
	ID, DedupeKey, Fingerprint  string
	Site, Account, ContentID    string
	PayloadJSON                 string
	Priority                    int
	Status                      string
	CreatedAt, UpdatedAt        int64
	RetryCount, CleanupAttempts int
	NextAttemptAt, CleanupAfter int64
	LastError                   string
}

type Delivery struct{ ID, TargetType, TargetKey, AccountID string }

// CreateTask atomically inserts a task and its complete initial target set.
// Existing matching keys return their original task without changing targets.
func (s *Store) CreateTask(ctx context.Context, task Task, deliveries []Delivery) (Task, bool, error) {
	if task.ID == "" || task.DedupeKey == "" || task.Fingerprint == "" || len(deliveries) == 0 {
		return Task{}, false, errors.New("task id, dedupe key, fingerprint and at least one target are required")
	}
	tx, err := s.write.BeginTx(ctx, nil)
	if err != nil {
		return Task{}, false, err
	}
	defer tx.Rollback()
	var existing Task
	err = tx.QueryRowContext(ctx, `SELECT id,dedupe_key,request_fingerprint,site,account,content_id,payload_json,priority,status,created_at,updated_at,retry_count,cleanup_attempts,next_attempt_at,cleanup_after,last_error FROM tasks WHERE dedupe_key=?`, task.DedupeKey).Scan(&existing.ID, &existing.DedupeKey, &existing.Fingerprint, &existing.Site, &existing.Account, &existing.ContentID, &existing.PayloadJSON, &existing.Priority, &existing.Status, &existing.CreatedAt, &existing.UpdatedAt, &existing.RetryCount, &existing.CleanupAttempts, &existing.NextAttemptAt, &existing.CleanupAfter, &existing.LastError)
	if err == nil {
		if existing.Fingerprint != task.Fingerprint {
			return Task{}, false, ErrIdempotencyConflict
		}
		return existing, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Task{}, false, err
	}
	now := time.Now().UTC().Unix()
	_, err = tx.ExecContext(ctx, `INSERT INTO tasks(id,dedupe_key,request_fingerprint,site,account,content_id,status,priority,payload_json,created_at,updated_at) VALUES(?,?,?,?,?,?,'queued',?,?,?,?)`, task.ID, task.DedupeKey, task.Fingerprint, task.Site, task.Account, task.ContentID, task.Priority, task.PayloadJSON, now, now)
	if err != nil {
		return Task{}, false, fmt.Errorf("insert task: %w", err)
	}
	for _, delivery := range deliveries {
		if delivery.ID == "" || delivery.TargetType == "" || delivery.TargetKey == "" {
			return Task{}, false, errors.New("delivery id, type and target key are required")
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO task_deliveries(id,task_id,target_type,target_key,account_id,status,updated_at) VALUES(?,?,?,?,?,'pending',?)`, delivery.ID, task.ID, delivery.TargetType, delivery.TargetKey, delivery.AccountID, now)
		if err != nil {
			return Task{}, false, fmt.Errorf("insert delivery: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return Task{}, false, err
	}
	task.Status, task.CreatedAt, task.UpdatedAt = "queued", now, now
	task.RetryCount, task.CleanupAttempts, task.NextAttemptAt, task.CleanupAfter, task.LastError = 0, 0, 0, 0, ""
	return task, true, nil
}

// TransitionDelivery applies only automatic transitions. In particular an
// uncertain outcome cannot be retried or marked successful without a
// separate reconciliation operation carrying verified evidence.
func (s *Store) TransitionDelivery(ctx context.Context, id, from, to string) error {
	if !((from == "pending" && to == "running") || (from == "running" && (to == "uncertain" || to == "failed"))) {
		return fmt.Errorf("unsupported delivery transition %s -> %s", from, to)
	}
	tx, err := s.write.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UTC().Unix()
	result, err := tx.ExecContext(ctx, `UPDATE task_deliveries SET status=?,updated_at=? WHERE id=? AND status=?`, to, now, id, from)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("delivery missing or status changed")
	}
	var taskID string
	if err := tx.QueryRowContext(ctx, `SELECT task_id FROM task_deliveries WHERE id=?`, id).Scan(&taskID); err != nil {
		return err
	}
	if err := aggregateDeliveryState(ctx, tx, taskID, now); err != nil {
		return err
	}
	return tx.Commit()
}

func aggregateDeliveryState(ctx context.Context, tx *sql.Tx, taskID string, now int64) error {
	var nextStatus string
	if err := tx.QueryRowContext(ctx, `SELECT CASE
 WHEN EXISTS(SELECT 1 FROM task_deliveries d WHERE d.task_id=? AND (d.status='uncertain' OR (d.status='succeeded' AND `+invalidReceiptSQL+`))) THEN 'partial_uncertain'
 WHEN EXISTS(SELECT 1 FROM task_deliveries WHERE task_id=? AND status='failed') THEN 'failed'
 WHEN EXISTS(SELECT 1 FROM task_deliveries WHERE task_id=? AND status='running') THEN 'running'
 WHEN EXISTS(SELECT 1 FROM task_deliveries WHERE task_id=?) AND NOT EXISTS(SELECT 1 FROM task_deliveries d WHERE d.task_id=? AND `+invalidReceiptSQL+`) THEN 'delivered'
 ELSE 'queued' END`, taskID, taskID, taskID, taskID, taskID).Scan(&nextStatus); err != nil {
		return err
	}
	if nextStatus == "delivered" {
		_, err := tx.ExecContext(ctx, `UPDATE tasks SET status='delivered',last_error='',queue_state='completed',queue_last_error='',queue_lease_until=0,queue_updated_at=?,updated_at=? WHERE id=?`, now, now, taskID)
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE tasks SET status=?,updated_at=? WHERE id=?`, nextStatus, now, taskID)
	return err
}
