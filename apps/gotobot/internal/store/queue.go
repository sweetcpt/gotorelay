package store

import "context"

// ClaimNext atomically claims one due task. Uncertain or interrupted external
// deliveries are deliberately excluded until they have been reconciled.
func (s *Store) ClaimNext(ctx context.Context, now int64) (Task, error) {
	var task Task
	err := s.write.QueryRowContext(ctx, `UPDATE tasks SET status='running',updated_at=?
 WHERE id=(SELECT t.id FROM tasks t WHERE t.status='queued' AND t.next_attempt_at<=?
 AND EXISTS(SELECT 1 FROM task_deliveries d WHERE d.task_id=t.id AND d.status='pending')
 AND NOT EXISTS(SELECT 1 FROM task_deliveries d WHERE d.task_id=t.id AND d.status NOT IN ('pending','succeeded'))
 AND NOT EXISTS(SELECT 1 FROM task_deliveries d WHERE d.task_id=t.id AND d.status='succeeded' AND `+invalidReceiptSQL+`)
 ORDER BY t.priority DESC,t.created_at ASC,t.id ASC LIMIT 1)
 AND status='queued'
 RETURNING id,dedupe_key,request_fingerprint,site,account,content_id,payload_json,priority,status,created_at,updated_at,retry_count,cleanup_attempts,next_attempt_at,cleanup_after,last_error`, now, now).Scan(
		&task.ID, &task.DedupeKey, &task.Fingerprint, &task.Site, &task.Account, &task.ContentID, &task.PayloadJSON, &task.Priority, &task.Status, &task.CreatedAt, &task.UpdatedAt, &task.RetryCount, &task.CleanupAttempts, &task.NextAttemptAt, &task.CleanupAfter, &task.LastError)
	return task, err
}

// RecoverRunning must run once at startup while this process is the sole
// scheduler owner. A previously running delivery might already have reached
// its destination, so it is never automatically replayed.
func (s *Store) RecoverRunning(ctx context.Context, now int64) error {
	tx, err := s.write.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `UPDATE task_deliveries SET status='uncertain',updated_at=?
 WHERE status='running' AND task_id IN (SELECT id FROM tasks WHERE status IN ('running','queued','partial_uncertain'))`, now)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE tasks SET status=CASE
 WHEN EXISTS(SELECT 1 FROM task_deliveries d WHERE d.task_id=tasks.id AND (d.status='uncertain' OR (d.status='succeeded' AND `+invalidReceiptSQL+`))) THEN 'partial_uncertain'
 WHEN EXISTS(SELECT 1 FROM task_deliveries d WHERE d.task_id=tasks.id AND d.status='failed') THEN 'failed'
 WHEN EXISTS(SELECT 1 FROM task_deliveries d WHERE d.task_id=tasks.id) AND NOT EXISTS(SELECT 1 FROM task_deliveries d WHERE d.task_id=tasks.id AND `+invalidReceiptSQL+`) THEN 'delivered'
 WHEN status='running' THEN 'queued' ELSE status END,updated_at=?
 WHERE status IN ('running','queued','partial_uncertain')`, now)
	if err != nil {
		return err
	}
	return tx.Commit()
}
