package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"gotobot/internal/scheduler/tasks"
)

type runtimeQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

type runtimeTaskColumns struct {
	id, dedupeKey, fingerprint, site, account, contentID string
	status, recordState, payload, lastError              string
	priority, retryCount, cleanupAttempts                int
	nextAttemptAt, cleanupAfter, nextCleanupAt           int64
	createdAt, updatedAt                                 int64
	queueState, queueBackend, queueExternalID            string
	queueLastError                                       string
	queueGeneration                                      uint64
	queuePrioritySet                                     int
	queueScheduledAt, queueLeaseUntil                    int64
	queueEnqueuedAt, queueStartedAt, queueFinishedAt     int64
	queueDispatchAttempts                                int
	queueNextDispatchAt, queueUpdatedAt                  int64
}

func (s *Store) CreateOrGetRuntimeRecord(record tasks.Record) (tasks.Record, bool, error) {
	ctx := context.Background()
	tx, err := s.write.BeginTx(ctx, nil)
	if err != nil {
		return tasks.Record{}, false, err
	}
	defer tx.Rollback()

	if err := prepareRuntimeIdentity(&record); err != nil {
		return tasks.Record{}, false, err
	}
	existing, found, err := resolveRuntimeDedupe(ctx, tx, record)
	if err != nil || found {
		return existing, found, err
	}
	var fingerprint string
	err = tx.QueryRowContext(ctx, `SELECT request_fingerprint FROM tasks WHERE id=?`, record.ID).Scan(&fingerprint)
	if err == nil {
		return tasks.Record{}, false, tasks.ErrIdempotencyConflict
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return tasks.Record{}, false, err
	}
	if err := persistRuntimeRecord(ctx, tx, record, true); err != nil {
		return tasks.Record{}, false, err
	}
	if err := bindRecording(ctx, tx, record); err != nil {
		return tasks.Record{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return tasks.Record{}, false, err
	}
	return record, false, nil
}

func (s *Store) CreateOrGetAndAcceptRuntimeRecord(record tasks.Record, accept func(tasks.Task) error) (tasks.Record, bool, error) {
	if accept == nil {
		return tasks.Record{}, false, errors.New("task accept callback is required")
	}
	ctx := context.Background()
	tx, err := s.write.BeginTx(ctx, nil)
	if err != nil {
		return tasks.Record{}, false, err
	}
	defer tx.Rollback()
	if err := prepareRuntimeIdentity(&record); err != nil {
		return tasks.Record{}, false, err
	}
	existing, found, err := resolveRuntimeDedupe(ctx, tx, record)
	if err != nil || found {
		return existing, found, err
	}
	if err := persistRuntimeRecord(ctx, tx, record, true); err != nil {
		return tasks.Record{}, false, err
	}
	if err := accept(record.Task); err != nil {
		return tasks.Record{}, false, fmt.Errorf("%w: %v", tasks.ErrTaskAcceptance, err)
	}
	if err := tx.Commit(); err != nil {
		return tasks.Record{}, false, err
	}
	return record, false, nil
}

func (s *Store) GetRuntimeRecord(id string) (tasks.Record, bool, error) {
	return loadRuntimeRecord(context.Background(), s.read, id)
}

func (s *Store) ListRuntimeRecords() ([]tasks.Record, error) {
	ctx := context.Background()
	rows, err := s.read.QueryContext(ctx, `SELECT id FROM tasks ORDER BY created_at ASC,id ASC`)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	out := make([]tasks.Record, 0, len(ids))
	for _, id := range ids {
		record, ok, err := loadRuntimeRecord(ctx, s.read, id)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, record)
		}
	}
	return out, nil
}

func (s *Store) WalkRuntimeRecords(ctx context.Context, visit func(tasks.Record) bool) error {
	return s.walkRuntimeRecords(ctx, false, visit)
}

func (s *Store) WalkRuntimeCollectionRecords(ctx context.Context, visit func(tasks.Record) bool) error {
	return s.walkRuntimeRecords(ctx, true, visit)
}

func (s *Store) walkRuntimeRecords(ctx context.Context, collectionsOnly bool, visit func(tasks.Record) bool) error {
	const pageSize = 128
	afterID := ""
	afterCreated := int64(-1 << 63)
	query := `SELECT id,created_at FROM tasks WHERE (created_at,id)>(?,?)`
	if collectionsOnly {
		query = `SELECT DISTINCT t.id,t.created_at FROM task_deliveries d JOIN tasks t ON t.id=d.task_id
 WHERE d.target_type='bilibili' AND d.status='succeeded' AND (t.created_at,t.id)>(?,?)`
	}
	query += ` ORDER BY 2,1 LIMIT ?`
	for {
		rows, err := s.read.QueryContext(ctx, query, afterCreated, afterID, pageSize)
		if err != nil {
			return err
		}
		ids := make([]string, 0, pageSize)
		for rows.Next() {
			var id string
			if err := rows.Scan(&id, &afterCreated); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, id)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, id := range ids {
			record, ok, err := loadRuntimeRecord(ctx, s.read, id)
			if err != nil {
				return err
			}
			if ok && !visit(record) {
				return ctx.Err()
			}
		}
		if len(ids) < pageSize {
			return ctx.Err()
		}
		afterID = ids[len(ids)-1]
	}
}

func (s *Store) UpdateRuntimeRecord(id string, mutate func(*tasks.Record) error) (tasks.Record, error) {
	return s.updateRuntimeRecord(id, nil, mutate)
}

// FinishRuntimeCleanup is reserved for the janitor holding this exact claim.
func (s *Store) FinishRuntimeCleanup(id string, generation uint64, mutate func(*tasks.Record) error) (tasks.Record, error) {
	return s.updateRuntimeRecord(id, &generation, mutate)
}

func (s *Store) updateRuntimeRecord(id string, cleanupGeneration *uint64, mutate func(*tasks.Record) error) (tasks.Record, error) {
	ctx := context.Background()
	tx, err := s.write.BeginTx(ctx, nil)
	if err != nil {
		return tasks.Record{}, err
	}
	defer tx.Rollback()
	record, ok, err := loadRuntimeRecord(ctx, tx, id)
	if err != nil {
		return tasks.Record{}, err
	}
	if !ok {
		return tasks.Record{}, fmt.Errorf("task ledger record %q not found", id)
	}
	var activeClaim bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM task_artifacts WHERE task_id=? AND cleanup_claimed_at>0 AND cleaned_at=0)`, id).Scan(&activeClaim); err != nil {
		return tasks.Record{}, err
	}
	if activeClaim != (cleanupGeneration != nil) || (cleanupGeneration != nil && record.Queue.Generation != *cleanupGeneration) {
		return tasks.Record{}, tasks.ErrTaskBeingCleaned
	}
	if mutate != nil {
		if err := mutate(&record); err != nil {
			return record, err
		}
	}
	if err := persistRuntimeRecord(ctx, tx, record, false); err != nil {
		return tasks.Record{}, err
	}
	if err := tx.Commit(); err != nil {
		return tasks.Record{}, err
	}
	return record, nil
}

func (s *Store) ClaimNextRuntimeRecord(now time.Time, lease time.Duration, allowFuture bool) (tasks.Record, bool, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if lease <= 0 {
		lease = 30 * time.Second
	}
	ctx := context.Background()
	tx, err := s.write.BeginTx(ctx, nil)
	if err != nil {
		return tasks.Record{}, false, err
	}
	defer tx.Rollback()
	futurePredicate := `AND (t.queue_scheduled_at=0 OR t.queue_scheduled_at<=?)`
	if allowFuture {
		futurePredicate = ""
	}
	query := `UPDATE tasks SET queue_state='dispatching',queue_lease_until=?,queue_priority_set=1,queue_last_error='',queue_updated_at=?,updated_at=?
WHERE id=(SELECT t.id FROM tasks t
 WHERE t.status='queued'
 AND t.queue_state NOT IN ('completed','blocked','running','enqueued')
 AND (t.queue_state<>'dispatching' OR t.queue_lease_until<=?)
 ` + futurePredicate + `
 AND (t.queue_next_dispatch_at=0 OR t.queue_next_dispatch_at<=?)
 AND EXISTS(SELECT 1 FROM task_deliveries d WHERE d.task_id=t.id AND d.status='pending')
 AND NOT EXISTS(SELECT 1 FROM task_deliveries d WHERE d.task_id=t.id AND d.status IN ('running','uncertain'))
 AND NOT EXISTS(SELECT 1 FROM task_artifacts a WHERE a.task_id=t.id AND a.cleanup_claimed_at>0 AND a.cleaned_at=0)
 ORDER BY t.priority DESC,CASE WHEN t.queue_scheduled_at=0 THEN t.created_at ELSE t.queue_scheduled_at END ASC,t.created_at ASC,t.id ASC LIMIT 1)
AND status='queued' RETURNING id`
	// UPDATE arguments precede subquery arguments.
	var fullArgs []any
	fullArgs = append(fullArgs, now.Add(lease).Unix(), now.Unix(), now.Unix(), now.Unix())
	if !allowFuture {
		fullArgs = append(fullArgs, now.Unix())
	}
	fullArgs = append(fullArgs, now.Unix())
	var id string
	if err := tx.QueryRowContext(ctx, query, fullArgs...).Scan(&id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return tasks.Record{}, false, nil
		}
		return tasks.Record{}, false, err
	}
	record, ok, err := loadRuntimeRecord(ctx, tx, id)
	if err != nil || !ok {
		if err == nil {
			err = errors.New("claimed runtime task disappeared")
		}
		return tasks.Record{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return tasks.Record{}, false, err
	}
	return record, true, nil
}

func (s *Store) RecoverRuntimeQueue(now time.Time) (requeued, blocked int, err error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	ctx := context.Background()
	tx, err := s.write.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT id FROM tasks WHERE status IN ('running','partial_uncertain','cleanup_pending')
UNION SELECT id FROM tasks WHERE queue_state IN ('dispatching','enqueued','running')
UNION SELECT task_id FROM task_deliveries WHERE status IN ('running','uncertain')
UNION SELECT task_id FROM task_artifacts WHERE cleanup_claimed_at>0 AND cleaned_at=0`)
	if err != nil {
		return 0, 0, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return 0, 0, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, 0, err
	}
	if err := rows.Close(); err != nil {
		return 0, 0, err
	}
	for _, id := range ids {
		record, ok, err := loadRuntimeRecord(ctx, tx, id)
		if err != nil {
			return 0, 0, err
		}
		if !ok {
			continue
		}
		cleanupActive := record.Status == tasks.StatusCleanupPending
		for _, artifact := range record.Artifacts {
			cleanupActive = cleanupActive || artifact.State == tasks.ArtifactDeleting
		}
		if cleanupActive {
			// The previous process is gone (main holds the runtime instance
			// lock). Never reuse its claim: re-evaluate receipts, ownership and
			// fingerprints before another deletion attempt.
			for _, artifact := range record.Artifacts {
				if artifact.State == tasks.ArtifactDeleting {
					record.TransitionArtifacts([]string{artifact.Path}, tasks.ArtifactRetained, "cleanup_interrupted", "restart_requires_fresh_claim", now)
				}
			}
			record.Status = tasks.StatusCleanupPending
			record.Task.Status = record.Status
			record.Queue.State = tasks.QueueBlocked
			record.Queue.LeaseUntil = time.Time{}
			record.Queue.LastError = "cleanup interrupted by process restart; janitor must resume"
			record.Queue.Generation++
			if record.Queue.Generation == 0 {
				record.Queue.Generation = 1
			}
			record.Queue.UpdatedAt = now
			record.UpdatedAt = now
			if err := persistRuntimeRecord(ctx, tx, record, false); err != nil {
				return 0, 0, err
			}
			blocked++
			continue
		}
		hasUncertain, interrupted := false, false
		for i := range record.Deliveries {
			delivery := &record.Deliveries[i]
			if delivery.Status == tasks.DeliveryUploading {
				interrupted = true
				delivery.Status = tasks.DeliveryUncertain
				delivery.Error = "process restarted while delivery was in progress"
				delivery.UpdatedAt = now
				hasUncertain = true
			} else if delivery.Status == tasks.DeliveryUncertain {
				hasUncertain = true
			}
		}
		if hasUncertain {
			const reason = "delivery outcome is uncertain; manual review is required before any retry"
			// A quarantined task needs no new recovery event. Rewriting it
			// would change audit timestamps and regenerate artifact IDs.
			if !interrupted && record.Status == tasks.StatusFailed && record.Queue.State == tasks.QueueBlocked &&
				record.Queue.LeaseUntil.IsZero() {
				blocked++
				continue
			}
			record.Status = tasks.StatusFailed
			record.Error = reason
			record.Task.Status = record.Status
			record.Task.Error = record.Error
			record.Task.Deliveries = append([]tasks.Delivery(nil), record.Deliveries...)
			record.Queue.State = tasks.QueueBlocked
			record.Queue.LeaseUntil = time.Time{}
			record.Queue.LastError = record.Error
			record.Queue.UpdatedAt = now
			record.UpdatedAt = now
			if !interrupted {
				if err := persistUncertainQuarantineTask(ctx, tx, record); err != nil {
					return 0, 0, err
				}
			} else if err := persistRuntimeRecord(ctx, tx, record, false); err != nil {
				return 0, 0, err
			}
			blocked++
			continue
		}
		if record.Terminal() || record.FailedBeforeDelivery() {
			record.Queue.State = tasks.QueueCompleted
			record.Queue.LeaseUntil = time.Time{}
			record.Queue.FinishedAt = now
			record.Queue.UpdatedAt = now
			record.UpdatedAt = now
			if err := persistRuntimeRecord(ctx, tx, record, false); err != nil {
				return 0, 0, err
			}
			continue
		}
		record.Status = tasks.StatusPending
		record.Error = ""
		record.Task.Status = record.Status
		record.Task.Error = ""
		record.Queue.Generation++
		if record.Queue.Generation == 0 {
			record.Queue.Generation = 1
		}
		record.Queue.State = tasks.QueuePending
		record.Queue.ScheduledAt = now
		record.Queue.LeaseUntil = time.Time{}
		record.Queue.ExternalID = ""
		record.Queue.LastError = ""
		record.Queue.UpdatedAt = now
		record.UpdatedAt = now
		if err := persistRuntimeRecord(ctx, tx, record, false); err != nil {
			return 0, 0, err
		}
		requeued++
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, err
	}
	return requeued, blocked, nil
}

// Both the scan and the final write transaction require normalized evidence.
// A route's display status cannot substitute for a receipt or fingerprint.
const cleanupEvidenceSQL = `EXISTS(SELECT 1 FROM task_deliveries d WHERE d.task_id=t.id)
 AND NOT EXISTS(SELECT 1 FROM task_deliveries d WHERE d.task_id=t.id AND ` + invalidReceiptSQL + `)
 AND EXISTS(SELECT 1 FROM task_artifacts a WHERE a.task_id=t.id AND a.cleaned_at=0)
 AND NOT EXISTS(SELECT 1 FROM task_artifacts a WHERE a.task_id=t.id AND a.cleaned_at=0 AND
 (a.managed_by_bot<>1 OR a.artifact_owner<>'tgbot' OR a.delete_policy<>'after_retention'
 OR a.artifact_state NOT IN ('ready','retained') OR a.cleanup_claimed_at<>0
 OR a.file_size<=0 OR length(a.sha256)<>64 OR a.sha256 GLOB '*[^0-9a-f]*' OR a.retain_until>?))`

func (s *Store) BeginRuntimeCleanup(id string, now time.Time) (tasks.Record, bool, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	ctx := context.Background()
	tx, err := s.write.BeginTx(ctx, nil)
	if err != nil {
		return tasks.Record{}, false, err
	}
	defer tx.Rollback()
	record, ok, err := loadRuntimeRecord(ctx, tx, id)
	if err != nil || !ok {
		if err == nil {
			err = fmt.Errorf("task ledger record %q not found", id)
		}
		return tasks.Record{}, false, err
	}
	var verified bool
	if err := tx.QueryRowContext(ctx, `SELECT `+cleanupEvidenceSQL+` FROM tasks t WHERE t.id=?`, now.Unix(), id).Scan(&verified); err != nil {
		return tasks.Record{}, false, err
	}
	if !verified || !runtimeCleanupEligible(record, now) {
		return record, false, nil
	}
	for _, path := range record.ArtifactPaths {
		if shared, err := runtimeSharedPath(ctx, tx, id, path); err != nil {
			return tasks.Record{}, false, err
		} else if shared != "" {
			return record, false, nil
		}
	}
	record.Status = tasks.StatusCleanupPending
	record.Error = ""
	record.NextCleanupAt = time.Time{}
	record.Queue.State = tasks.QueueBlocked
	record.Queue.Generation++
	if record.Queue.Generation == 0 {
		record.Queue.Generation = 1
	}
	record.Queue.LeaseUntil = time.Time{}
	record.Queue.LastError = "cleanup in progress"
	record.Queue.UpdatedAt = now
	record.TransitionArtifacts(record.ArtifactPaths, tasks.ArtifactDeleting, "cleanup_started", "retention_expired", now)
	record.Task.Status = record.Status
	record.Task.Error = ""
	record.Task.UpdatedAt = now
	record.UpdatedAt = now
	if err := persistRuntimeRecord(ctx, tx, record, false); err != nil {
		return tasks.Record{}, false, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE task_artifacts SET cleanup_claimed_at=? WHERE task_id=? AND cleaned_at=0`, now.Unix(), id); err != nil {
		return tasks.Record{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return tasks.Record{}, false, err
	}
	return record, true, nil
}

func (s *Store) RuntimeArtifactSharedWithLiveRecord(id string, paths []string) (string, bool, error) {
	ctx := context.Background()
	for _, path := range paths {
		shared, err := runtimeSharedPath(ctx, s.read, id, path)
		if err != nil {
			return "", false, err
		}
		if shared != "" {
			return shared, true, nil
		}
	}
	return "", false, nil
}

func (s *Store) ListRuntimeCleanupCandidates(now, after time.Time, afterID string, limit int) ([]tasks.Record, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if limit <= 0 || limit > 512 {
		limit = 128
	}
	ctx := context.Background()
	rows, err := s.read.QueryContext(ctx, `SELECT t.id FROM tasks t
WHERE t.cleanup_after>0 AND t.cleanup_after<=? AND (t.next_cleanup_at=0 OR t.next_cleanup_at<=?)
AND `+cleanupEvidenceSQL+` AND t.status IN ('delivered','failed','cleanup_pending')
AND (t.cleanup_after,t.id)>(?,?)
ORDER BY t.cleanup_after ASC,t.id ASC LIMIT ?`, now.Unix(), now.Unix(), now.Unix(), unixTime(after), afterID, limit)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	out := make([]tasks.Record, 0, len(ids))
	for _, id := range ids {
		record, ok, err := loadRuntimeRecord(ctx, s.read, id)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, record)
		}
	}
	return out, nil
}

func (s *Store) RuntimeRecordCount() (int, error) {
	var count int
	err := s.read.QueryRow(`SELECT count(*) FROM tasks`).Scan(&count)
	return count, err
}

func (s *Store) RecordingPage(after string) ([]string, error) {
	rows, err := s.read.Query(`SELECT id FROM tasks WHERE id>? AND status<>'cleaned' AND json_extract(payload_json,'$.p3.retention_until') IS NOT NULL ORDER BY id LIMIT 128`, after)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// PruneRuntime checks eligibility and removes records in the same write
// transaction. Release the writer between pages so dispatch can progress.
func (s *Store) PruneRuntime(keep int, cutoff time.Time, eligible func(tasks.Record) bool) (int, error) {
	ctx := context.Background()
	var anchor int64
	var last string
	total := 0
	for {
		n, more, err := func() (int, bool, error) {
			tx, err := s.write.BeginTx(ctx, nil)
			if err != nil {
				return 0, false, err
			}
			defer tx.Rollback()
			limit := 128
			if keep > 0 {
				var count int
				if err := tx.QueryRow("SELECT count(*) FROM tasks").Scan(&count); err != nil {
					return 0, false, err
				}
				if count <= keep {
					return 0, false, nil
				}
				limit = min(limit, count-keep)
			}
			query := `SELECT id,coalesce(nullif(updated_at,0),created_at) AS age FROM tasks
 WHERE status IN ('delivered','failed','cleaned') AND (coalesce(nullif(updated_at,0),created_at),id)>(?,?)`
			args := []any{anchor, last}
			if keep > 0 {
				query += ` AND status='cleaned'`
			} else {
				query += ` AND coalesce(nullif(updated_at,0),created_at)<=?`
				args = append(args, cutoff.Unix())
			}
			rows, err := tx.Query(query+` ORDER BY age,id LIMIT 128`, args...)
			if err != nil {
				return 0, false, err
			}
			var ids []string
			for rows.Next() {
				if err := rows.Scan(&last, &anchor); err != nil {
					rows.Close()
					return 0, false, err
				}
				ids = append(ids, last)
			}
			if err := rows.Err(); err != nil {
				return 0, false, err
			}
			if err := rows.Close(); err != nil {
				return 0, false, err
			}
			removed := 0
			for _, id := range ids {
				r, ok, err := loadRuntimeRecord(ctx, tx, id)
				if err != nil {
					return 0, false, err
				}
				if !ok || !eligible(r) {
					continue
				}
				res, err := tx.Exec(`DELETE FROM tasks WHERE id=? AND NOT EXISTS(SELECT 1 FROM task_artifacts WHERE task_id=tasks.id AND cleanup_claimed_at>0 AND cleaned_at=0)`, id)
				if err != nil {
					return 0, false, err
				}
				n, err := res.RowsAffected()
				if err != nil {
					return 0, false, err
				}
				removed += int(n)
				if removed == limit {
					break
				}
			}
			if err := tx.Commit(); err != nil {
				return 0, false, err
			}
			return removed, len(ids) == 128, nil
		}()
		total += n
		if err != nil || !more {
			return total, err
		}
	}
}
func loadRuntimeRecord(ctx context.Context, q runtimeQueryer, id string) (tasks.Record, bool, error) {
	var row runtimeTaskColumns
	err := q.QueryRowContext(ctx, `SELECT id,dedupe_key,request_fingerprint,site,account,content_id,status,record_state,priority,retry_count,next_attempt_at,cleanup_after,cleanup_attempts,next_cleanup_at,payload_json,last_error,created_at,updated_at,
queue_state,queue_generation,queue_priority_set,queue_backend,queue_external_id,queue_scheduled_at,queue_lease_until,queue_enqueued_at,queue_started_at,queue_finished_at,queue_dispatch_attempts,queue_next_dispatch_at,queue_last_error,queue_updated_at
FROM tasks WHERE id=?`, id).Scan(
		&row.id, &row.dedupeKey, &row.fingerprint, &row.site, &row.account, &row.contentID, &row.status, &row.recordState, &row.priority, &row.retryCount, &row.nextAttemptAt, &row.cleanupAfter, &row.cleanupAttempts, &row.nextCleanupAt, &row.payload, &row.lastError, &row.createdAt, &row.updatedAt,
		&row.queueState, &row.queueGeneration, &row.queuePrioritySet, &row.queueBackend, &row.queueExternalID, &row.queueScheduledAt, &row.queueLeaseUntil, &row.queueEnqueuedAt, &row.queueStartedAt, &row.queueFinishedAt, &row.queueDispatchAttempts, &row.queueNextDispatchAt, &row.queueLastError, &row.queueUpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return tasks.Record{}, false, nil
	}
	if err != nil {
		return tasks.Record{}, false, err
	}
	var record tasks.Record
	if strings.TrimSpace(row.payload) != "" {
		if err := json.Unmarshal([]byte(row.payload), &record); err != nil {
			return tasks.Record{}, false, fmt.Errorf("decode task %s compatibility payload: %w", id, err)
		}
	}
	record.ID = row.id
	record.DedupeKey = row.dedupeKey
	record.RequestFingerprint = row.fingerprint
	record.Status = runtimeStatusToTask(row.status, tasks.Status(row.recordState))
	record.Error = row.lastError
	record.RetryCount = row.retryCount
	record.CleanupAttempts = row.cleanupAttempts
	record.CleanupAfter = timeFromUnix(row.cleanupAfter)
	record.NextCleanupAt = timeFromUnix(row.nextCleanupAt)
	record.CreatedAt = timeFromUnix(row.createdAt)
	record.UpdatedAt = timeFromUnix(row.updatedAt)
	record.Task.ID = row.id
	record.Task.Source = tasks.RouteSource{Site: row.site, Account: row.account, ContentID: row.contentID}
	record.Task.Status = record.Status
	record.Task.Error = row.lastError
	record.Task.RetryCount = row.retryCount
	record.Task.CreatedAt = record.CreatedAt
	record.Task.UpdatedAt = record.UpdatedAt
	record.Queue = tasks.QueueMetadata{
		State: tasks.QueueState(row.queueState), Generation: row.queueGeneration, Priority: row.priority,
		PrioritySet: row.queuePrioritySet != 0, Backend: row.queueBackend, ExternalID: row.queueExternalID,
		ScheduledAt: timeFromUnix(row.queueScheduledAt), LeaseUntil: timeFromUnix(row.queueLeaseUntil),
		EnqueuedAt: timeFromUnix(row.queueEnqueuedAt), StartedAt: timeFromUnix(row.queueStartedAt), FinishedAt: timeFromUnix(row.queueFinishedAt),
		DispatchAttempts: row.queueDispatchAttempts, NextDispatchAt: timeFromUnix(row.queueNextDispatchAt), LastError: row.queueLastError,
		UpdatedAt: timeFromUnix(row.queueUpdatedAt),
	}
	if record.Queue.Generation == 0 {
		record.Queue.Generation = 1
	}
	if record.Queue.State == "" {
		record.Queue.State = tasks.QueuePending
	}
	deliveries, err := loadRuntimeDeliveries(ctx, q, record)
	if err != nil {
		return tasks.Record{}, false, err
	}
	record.Deliveries = deliveries
	record.Task.Deliveries = append([]tasks.Delivery(nil), deliveries...)
	artifacts, paths, err := loadRuntimeArtifacts(ctx, q, record)
	if err != nil {
		return tasks.Record{}, false, err
	}
	record.Artifacts = artifacts
	record.ArtifactPaths = paths
	return record, true, nil
}

func loadRuntimeDeliveries(ctx context.Context, q runtimeQueryer, record tasks.Record) ([]tasks.Delivery, error) {
	payload := make(map[string]tasks.Delivery)
	for _, delivery := range append(append([]tasks.Delivery(nil), record.Task.Deliveries...), record.Deliveries...) {
		payload[runtimeDeliveryKey(string(delivery.Platform), delivery.ID(), delivery.AccountID)] = delivery
	}
	rows, err := q.QueryContext(ctx, `SELECT target_type,target_key,account_id,required,route_state,attempts,manual_decision,status,external_id,external_url,remote_state,reconciled_by,error_msg,receipt_at,abandoned_at,abandoned_by,abandon_reason,updated_at,remote_paths_json,openlist_web_url,openlist_files_json,archive_notify,archive_notified FROM task_deliveries WHERE task_id=? ORDER BY ordinal,id`, record.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []tasks.Delivery
	for rows.Next() {
		var platform, targetKey, accountID, routeState, status string
		var externalID, externalURL, remoteState, reconciledBy, errorMsg, manualDecision string
		var required, attempts int
		var receiptAt, abandonedAt, updatedAt int64
		var abandonedBy, abandonReason, remotePaths string
		var openlistWebURL, openlistFilesJSON string
		var archiveNotify, archiveNotified int
		if err := rows.Scan(&platform, &targetKey, &accountID, &required, &routeState, &attempts, &manualDecision, &status, &externalID, &externalURL, &remoteState, &reconciledBy, &errorMsg, &receiptAt, &abandonedAt, &abandonedBy, &abandonReason, &updatedAt, &remotePaths, &openlistWebURL, &openlistFilesJSON, &archiveNotify, &archiveNotified); err != nil {
			return nil, err
		}
		delivery := payload[runtimeDeliveryKey(platform, targetKey, accountID)]
		if remotePaths != "" {
			if err := json.Unmarshal([]byte(remotePaths), &delivery.RemotePaths); err != nil {
				return nil, fmt.Errorf("decode remote paths for %s: %w", targetKey, err)
			}
		}
		if openlistFilesJSON != "" {
			if err := json.Unmarshal([]byte(openlistFilesJSON), &delivery.OpenListFiles); err != nil {
				return nil, fmt.Errorf("decode openlist files for %s: %w", targetKey, err)
			}
		}
		delivery.OpenListWebURL = openlistWebURL
		delivery.ArchiveNotify = archiveNotify != 0
		delivery.ArchiveNotified = archiveNotified != 0
		if delivery.TargetID == "" {
			delivery.TargetID = targetKey
		}
		delivery.Platform = tasks.Platform(platform)
		delivery.AccountID = accountID
		delivery.Required = required != 0
		delivery.Attempts = attempts
		delivery.ManualDecision = manualDecision
		delivery.Status = runtimeStatusToDelivery(status, routeState)
		delivery.ExternalID = externalID
		delivery.ExternalURL = externalURL
		delivery.RemoteState = remoteState
		delivery.Error = errorMsg
		delivery.ReceiptVerifiedAt = timeFromUnix(receiptAt)
		delivery.UpdatedAt = timeFromUnix(updatedAt)
		if abandonedAt > 0 {
			delivery.Abandon = &tasks.DeliveryAbandon{At: timeFromUnix(abandonedAt), By: abandonedBy, Reason: abandonReason}
		}
		if reconciledBy != "" && delivery.ManualDecision == "" {
			delivery.ManualDecision = "reconciled:" + reconciledBy
		}
		out = append(out, delivery)
	}
	return out, rows.Err()
}

func loadRuntimeArtifacts(ctx context.Context, q runtimeQueryer, record tasks.Record) ([]tasks.ArtifactRef, []string, error) {
	payload := make(map[string]tasks.ArtifactRef)
	for _, artifact := range record.Artifacts {
		payload[filepath.Clean(strings.TrimSpace(artifact.Path))] = artifact
	}
	rows, err := q.QueryContext(ctx, `SELECT file_path,file_size,sha256,managed_by_bot,cleanup_claimed_at,cleaned_at,artifact_owner,artifact_state,delete_policy,retain_until,metadata_json FROM task_artifacts WHERE task_id=? ORDER BY id`, record.ID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var artifacts []tasks.ArtifactRef
	var paths []string
	for rows.Next() {
		var path, sha, owner, state, policy, metadata string
		var size, cleanupClaimedAt, cleanedAt, retainUntil int64
		var managed int
		if err := rows.Scan(&path, &size, &sha, &managed, &cleanupClaimedAt, &cleanedAt, &owner, &state, &policy, &retainUntil, &metadata); err != nil {
			return nil, nil, err
		}
		clean := filepath.Clean(path)
		artifact := payload[clean]
		if metadata != "" {
			if err := json.Unmarshal([]byte(metadata), &artifact); err != nil {
				return nil, nil, fmt.Errorf("decode artifact metadata: %w", err)
			}
		}
		artifact.Path = clean
		artifact.SizeBytes = size
		artifact.SHA256 = sha
		if owner != "" {
			artifact.Owner = tasks.SourceOwnership(owner)
		} else if artifact.Owner == "" {
			if managed != 0 {
				artifact.Owner = tasks.SourceOwnedByTGBot
			} else {
				artifact.Owner = tasks.SourceOwnedExternal
			}
		}
		if policy != "" {
			artifact.DeletePolicy = tasks.DeletePolicy(policy)
		} else if artifact.DeletePolicy == "" {
			// A pre-upgrade row without an explicit policy cannot prove that
			// the original artifact was eligible for automatic deletion.
			artifact.DeletePolicy = tasks.DeleteNever
		}
		if state != "" {
			artifact.State = tasks.ArtifactState(state)
		}
		if retainUntil != 0 {
			artifact.RetainUntil = timeFromUnix(retainUntil)
		}
		switch {
		case cleanedAt > 0:
			artifact.State = tasks.ArtifactDeleted
		case cleanupClaimedAt > 0:
			artifact.State = tasks.ArtifactDeleting
		case artifact.State == "" || artifact.State == tasks.ArtifactDeleted || artifact.State == tasks.ArtifactDeleting:
			artifact.State = tasks.ArtifactRetained
		}
		artifacts = append(artifacts, artifact)
		if cleanedAt == 0 {
			paths = append(paths, clean)
		}
	}
	return artifacts, paths, rows.Err()
}

func marshalRuntimePayload(record tasks.Record) ([]byte, error) {
	payloadRecord := record
	payloadRecord.Status = ""
	payloadRecord.Error = ""
	payloadRecord.RetryCount = 0
	payloadRecord.DedupeKey = ""
	payloadRecord.RequestFingerprint = ""
	payloadRecord.Queue = tasks.QueueMetadata{}
	payloadRecord.Deliveries = sanitizeRuntimeDeliveryEnvelope(payloadRecord.Deliveries)
	payloadRecord.ArtifactPaths = nil
	payloadRecord.Artifacts = nil
	payloadRecord.CleanupAfter = time.Time{}
	payloadRecord.CleanupAttempts = 0
	payloadRecord.NextCleanupAt = time.Time{}
	payloadRecord.Task.Status = ""
	payloadRecord.Task.Error = ""
	payloadRecord.Task.RetryCount = 0
	payloadRecord.Task.Deliveries = sanitizeRuntimeDeliveryEnvelope(payloadRecord.Task.Deliveries)
	return json.Marshal(payloadRecord)
}

func persistUncertainQuarantineTask(ctx context.Context, tx *sql.Tx, record tasks.Record) error {
	payload, err := marshalRuntimePayload(record)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE tasks SET status=?, record_state=?, payload_json=?, last_error=?, queue_state=?, queue_lease_until=0, queue_last_error=?, queue_updated_at=?, updated_at=? WHERE id=?`,
		runtimeTaskStatus(record), string(record.Status), string(payload), record.Error, string(record.Queue.State), record.Queue.LastError, unixTime(record.Queue.UpdatedAt), unixTime(record.UpdatedAt), record.ID)
	return err
}

func persistRuntimeRecord(ctx context.Context, tx *sql.Tx, record tasks.Record, insert bool) error {
	if record.ID == "" || record.DedupeKey == "" || record.RequestFingerprint == "" {
		return errors.New("runtime record identity is incomplete")
	}
	if record.Queue.Generation == 0 {
		record.Queue.Generation = 1
	}
	if record.Queue.State == "" {
		record.Queue.State = tasks.QueuePending
	}
	for _, artifact := range runtimeArtifacts(record) {
		path := strings.TrimSpace(artifact.Path)
		if path == "" {
			continue
		}
		if err := rejectClaimOverlap(ctx, tx, record.ID, path); err != nil {
			return err
		}
	}
	payload, err := marshalRuntimePayload(record)
	if err != nil {
		return err
	}
	source := record.Task.RoutingSource()
	status := runtimeTaskStatus(record)
	args := []any{
		record.ID, record.DedupeKey, record.RequestFingerprint, source.Site, source.Account, source.ContentID,
		status, string(record.Status), record.Queue.Priority, record.RetryCount, unixTime(record.Queue.NextDispatchAt), unixTime(record.CleanupAfter), record.CleanupAttempts, unixTime(record.NextCleanupAt),
		string(payload), record.Error, string(record.Queue.State), record.Queue.Generation, boolInt(record.Queue.PrioritySet), record.Queue.Backend, record.Queue.ExternalID,
		unixTime(record.Queue.ScheduledAt), unixTime(record.Queue.LeaseUntil), unixTime(record.Queue.EnqueuedAt), unixTime(record.Queue.StartedAt), unixTime(record.Queue.FinishedAt),
		record.Queue.DispatchAttempts, unixTime(record.Queue.NextDispatchAt), record.Queue.LastError, unixTime(record.Queue.UpdatedAt), unixTime(record.CreatedAt), unixTime(record.UpdatedAt),
	}
	if insert {
		_, err = tx.ExecContext(ctx, `INSERT INTO tasks(id,dedupe_key,request_fingerprint,site,account,content_id,status,record_state,priority,retry_count,next_attempt_at,cleanup_after,cleanup_attempts,next_cleanup_at,payload_json,last_error,queue_state,queue_generation,queue_priority_set,queue_backend,queue_external_id,queue_scheduled_at,queue_lease_until,queue_enqueued_at,queue_started_at,queue_finished_at,queue_dispatch_attempts,queue_next_dispatch_at,queue_last_error,queue_updated_at,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, args...)
	} else {
		updateArgs := append(args[1:], record.ID)
		_, err = tx.ExecContext(ctx, `UPDATE tasks SET dedupe_key=?,request_fingerprint=?,site=?,account=?,content_id=?,status=?,record_state=?,priority=?,retry_count=?,next_attempt_at=?,cleanup_after=?,cleanup_attempts=?,next_cleanup_at=?,payload_json=?,last_error=?,queue_state=?,queue_generation=?,queue_priority_set=?,queue_backend=?,queue_external_id=?,queue_scheduled_at=?,queue_lease_until=?,queue_enqueued_at=?,queue_started_at=?,queue_finished_at=?,queue_dispatch_attempts=?,queue_next_dispatch_at=?,queue_last_error=?,queue_updated_at=?,created_at=?,updated_at=? WHERE id=?`, updateArgs...)
	}
	if err != nil {
		return err
	}

	claimByPath := map[string]int64{}
	if !insert {
		rows, err := tx.QueryContext(ctx, `SELECT file_path,cleanup_claimed_at FROM task_artifacts WHERE task_id=? AND cleanup_claimed_at>0`, record.ID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var path string
			var claimed int64
			if err := rows.Scan(&path, &claimed); err != nil {
				_ = rows.Close()
				return err
			}
			claimByPath[filepath.Clean(path)] = claimed
		}
		if err := rows.Close(); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM task_deliveries WHERE task_id=?`, record.ID); err != nil {
		return err
	}
	for index, delivery := range record.Deliveries {
		platform := strings.ToLower(strings.TrimSpace(string(delivery.Platform)))
		if platform == "" && !delivery.Target.Empty() {
			platform = string(tasks.PlatformTelegram)
		}
		targetKey := strings.TrimSpace(delivery.ID())
		if targetKey == "" {
			targetKey = fmt.Sprintf("legacy-target-%d", index)
		}
		status, receiptAt := runtimeDeliveryStatus(delivery)
		rowID := runtimeDeliveryRowID(record.ID, targetKey, delivery.AccountID, index)
		abandonedAt, abandonedBy, abandonReason := int64(0), "", ""
		if delivery.Abandon != nil {
			abandonedAt, abandonedBy, abandonReason = unixTime(delivery.Abandon.At), delivery.Abandon.By, delivery.Abandon.Reason
		}
		reconciledBy := ""
		if strings.HasPrefix(delivery.ManualDecision, "reconciled:") {
			reconciledBy = strings.TrimPrefix(delivery.ManualDecision, "reconciled:")
		}
		remotePaths, err := json.Marshal(delivery.RemotePaths)
		if err != nil {
			return err
		}
		openlistFiles, err := json.Marshal(delivery.OpenListFiles)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO task_deliveries(id,task_id,target_type,target_key,account_id,required,route_state,attempts,manual_decision,status,external_id,external_url,remote_state,reconciled_by,error_msg,receipt_at,abandoned_at,abandoned_by,abandon_reason,updated_at,remote_paths_json,openlist_web_url,openlist_files_json,archive_notify,archive_notified,ordinal) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			rowID, record.ID, platform, targetKey, delivery.AccountID, boolInt(delivery.Required), string(delivery.Status), delivery.Attempts, delivery.ManualDecision, status, delivery.ExternalID, delivery.ExternalURL, delivery.RemoteState, reconciledBy, delivery.Error, receiptAt, abandonedAt, abandonedBy, abandonReason, unixTime(delivery.UpdatedAt), string(remotePaths), delivery.OpenListWebURL, string(openlistFiles), boolInt(delivery.ArchiveNotify), boolInt(delivery.ArchiveNotified), index); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM task_artifacts WHERE task_id=?`, record.ID); err != nil {
		return err
	}
	for _, artifact := range runtimeArtifacts(record) {
		path := filepath.Clean(strings.TrimSpace(artifact.Path))
		if path == "." || path == "" {
			continue
		}
		if artifact.Owner == "" {
			artifact.Owner = record.EffectiveSourceOwnership()
		}
		if artifact.DeletePolicy == "" {
			if artifact.Owner == tasks.SourceOwnedByTGBot {
				artifact.DeletePolicy = tasks.DeleteAfterRetention
			} else {
				artifact.DeletePolicy = tasks.DeleteByExternalOwner
			}
		}
		managed := artifact.Owner == tasks.SourceOwnedByTGBot
		cleanedAt, claimedAt := int64(0), int64(0)
		if artifact.State == tasks.ArtifactDeleted {
			cleanedAt = unixTime(artifact.UpdatedAt)
			if cleanedAt == 0 {
				cleanedAt = unixTime(record.UpdatedAt)
			}
		} else if artifact.State == tasks.ArtifactDeleting {
			claimedAt = claimByPath[path]
			if claimedAt == 0 {
				claimedAt = unixTime(record.UpdatedAt)
			}
		}
		metadata := artifact
		metadata.Path, metadata.SHA256, metadata.Owner, metadata.State, metadata.DeletePolicy = "", "", "", "", ""
		metadata.SizeBytes, metadata.RetainUntil = 0, time.Time{}
		raw, err := json.Marshal(metadata)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO task_artifacts(task_id,file_path,file_size,sha256,managed_by_bot,cleanup_claimed_at,cleaned_at,artifact_owner,artifact_state,delete_policy,retain_until,metadata_json) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, record.ID, path, artifact.SizeBytes, strings.ToLower(strings.TrimSpace(artifact.SHA256)), boolInt(managed), claimedAt, cleanedAt, string(artifact.Owner), string(artifact.State), string(artifact.DeletePolicy), unixTime(artifact.RetainUntil), string(raw)); err != nil {
			return err
		}
	}
	return nil
}

func sanitizeRuntimeDeliveryEnvelope(values []tasks.Delivery) []tasks.Delivery {
	out := append([]tasks.Delivery(nil), values...)
	for i := range out {
		out[i].Status = ""
		out[i].Attempts = 0
		out[i].ManualDecision = ""
		out[i].Error = ""
		out[i].ExternalID = ""
		out[i].ExternalURL = ""
		out[i].RemotePaths = nil
		out[i].RemoteState = ""
		out[i].OpenListWebURL = ""
		out[i].OpenListFiles = nil
		out[i].ArchiveNotified = false
		out[i].ReceiptVerifiedAt = time.Time{}
		out[i].Abandon = nil
		out[i].UpdatedAt = time.Time{}
	}
	return out
}

func runtimeArtifacts(record tasks.Record) []tasks.ArtifactRef {
	artifacts := append([]tasks.ArtifactRef(nil), record.Artifacts...)
	seen := make(map[string]struct{}, len(artifacts))
	for _, artifact := range artifacts {
		if path := filepath.Clean(strings.TrimSpace(artifact.Path)); path != "." && path != "" {
			seen[path] = struct{}{}
		}
	}
	for _, raw := range append(append([]string(nil), record.ArtifactPaths...), record.Task.MediaPaths...) {
		path := filepath.Clean(strings.TrimSpace(raw))
		if path == "." || path == "" {
			continue
		}
		if _, ok := seen[path]; ok {
			continue
		}
		seen[path] = struct{}{}
		owner := record.EffectiveSourceOwnership()
		state := tasks.ArtifactRetained
		if record.Status == tasks.StatusDownloading {
			state = tasks.ArtifactCreating
		}
		artifacts = append(artifacts, tasks.ArtifactRef{Path: path, Owner: owner, State: state, UpdatedAt: record.UpdatedAt})
	}
	return artifacts
}

func runtimeTaskStatus(record tasks.Record) string {
	for _, delivery := range record.Deliveries {
		if delivery.Status == tasks.DeliveryUncertain || delivery.Status == tasks.DeliveryUploading && record.Queue.State != tasks.QueueRunning {
			return "partial_uncertain"
		}
	}
	switch record.Status {
	case tasks.StatusCleaned:
		return "cleaned"
	case tasks.StatusCleanupPending:
		return "cleanup_pending"
	case tasks.StatusCanceled:
		return "canceled"
	case tasks.StatusDone:
		return "delivered"
	case tasks.StatusFailed:
		return "failed"
	case tasks.StatusDownloading, tasks.StatusUploading:
		return "running"
	default:
		if record.Queue.State == tasks.QueueRunning {
			return "running"
		}
		return "queued"
	}
}

func runtimeStatusToTask(status string, payload tasks.Status) tasks.Status {
	switch status {
	case "queued":
		return tasks.StatusPending
	case "running":
		if payload == tasks.StatusDownloading || payload == tasks.StatusUploading {
			return payload
		}
		return tasks.StatusPending
	case "partial_uncertain":
		return tasks.StatusFailed
	case "delivered":
		return tasks.StatusDone
	case "failed":
		return tasks.StatusFailed
	case "cleanup_pending":
		return tasks.StatusCleanupPending
	case "cleaned":
		return tasks.StatusCleaned
	case "canceled":
		return tasks.StatusCanceled
	default:
		return tasks.StatusPending
	}
}

func runtimeDeliveryStatus(delivery tasks.Delivery) (string, int64) {
	switch delivery.Status {
	case tasks.DeliveryUploading:
		return "running", 0
	case tasks.DeliveryUncertain:
		return "uncertain", 0
	case tasks.DeliveryFailed, tasks.DeliverySkipped, tasks.DeliveryUnselected, tasks.DeliveryUnconfigured:
		return "failed", 0
	case tasks.DeliveryDone, tasks.DeliverySuccess:
		if !runtimeDeliveryVerified(delivery) {
			return "uncertain", 0
		}
		receiptAt := unixTime(delivery.ReceiptVerifiedAt)
		if receiptAt == 0 {
			receiptAt = unixTime(delivery.UpdatedAt)
		}
		return "succeeded", receiptAt
	default:
		return "pending", 0
	}
}

func runtimeDeliveryVerified(delivery tasks.Delivery) bool {
	if delivery.ManualDecision == "sent" {
		return false
	}
	switch delivery.Platform {
	case tasks.PlatformBilibili:
		return delivery.VerifiedBilibiliReceipt()
	case tasks.PlatformOpenList:
		return delivery.VerifiedOpenListReceipt()
	case tasks.PlatformAcfun:
		id := strings.TrimSpace(delivery.ExternalID)
		if len(id) <= 2 || !strings.HasPrefix(id, "AC") || delivery.ReceiptVerifiedAt.IsZero() {
			return false
		}
		for _, ch := range id[2:] {
			if ch < '0' || ch > '9' {
				return false
			}
		}
		return true
	case tasks.PlatformTelegram, "qq", "":
		return (!delivery.UpdatedAt.IsZero() && delivery.Attempts > 0) ||
			(!delivery.ReceiptVerifiedAt.IsZero() && (strings.TrimSpace(delivery.ExternalID) != "" || strings.TrimSpace(delivery.ExternalURL) != ""))
	default:
		return false
	}
}

func runtimeStatusToDelivery(status, routeState string) tasks.DeliveryStatus {
	switch status {
	case "running":
		return tasks.DeliveryUploading
	case "succeeded":
		return tasks.DeliveryDone
	case "uncertain":
		return tasks.DeliveryUncertain
	case "failed":
		switch tasks.DeliveryStatus(routeState) {
		case tasks.DeliverySkipped, tasks.DeliveryUnselected, tasks.DeliveryUnconfigured:
			return tasks.DeliveryStatus(routeState)
		default:
			return tasks.DeliveryFailed
		}
	default:
		if tasks.DeliveryStatus(routeState) == tasks.DeliveryWaiting {
			return tasks.DeliveryWaiting
		}
		return tasks.DeliveryPending
	}
}

func runtimeCleanupEligible(record tasks.Record, now time.Time) bool {
	if !record.ManagedByTGBot || record.CleanupAfter.IsZero() || record.CleanupAfter.After(now) {
		return false
	}
	if record.Queue.State == tasks.QueueRunning || ((record.Queue.State == tasks.QueueDispatching || record.Queue.State == tasks.QueueEnqueued) && record.Queue.LeaseUntil.After(now)) {
		return false
	}
	for _, artifact := range record.Artifacts {
		if artifact.State == tasks.ArtifactDeleted {
			continue
		}
		if artifact.State == tasks.ArtifactQuarantined || artifact.State == tasks.ArtifactDeleting || artifact.Owner != tasks.SourceOwnedByTGBot || artifact.DeletePolicy != tasks.DeleteAfterRetention || artifact.RetainUntil.After(now) {
			return false
		}
	}
	if record.UncertainDeliveryCount() > 0 || record.FailedDeliveryCount() > 0 || record.PendingDeliveryCount() > 0 {
		return false
	}
	if record.SuccessfulDeliveryCount() == 0 || !record.RequiredDeliveriesSettled() || !record.AllDeliveriesSettledForCleanup() {
		return false
	}
	switch record.Status {
	case tasks.StatusDone, tasks.StatusFailed, tasks.StatusCleanupPending:
	default:
		return false
	}
	return record.NextCleanupAt.IsZero() || !record.NextCleanupAt.After(now)
}

func runtimeSharedPath(ctx context.Context, q runtimeQueryer, selfID, path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	key := artifactPathKey(path)
	rows, err := q.QueryContext(ctx, `SELECT a.file_path FROM task_artifacts a JOIN tasks t ON t.id=a.task_id
 WHERE a.task_id<>? AND a.cleaned_at=0 AND t.status<>'cleaned'`, selfID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	for rows.Next() {
		var other string
		if err := rows.Scan(&other); err != nil {
			return "", err
		}
		otherKey := artifactPathKey(other)
		if strings.HasPrefix(key, otherKey) || strings.HasPrefix(otherKey, key) {
			return other, nil
		}
		if info != nil {
			otherInfo, err := os.Stat(other)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return "", err
			}
			if os.SameFile(info, otherInfo) {
				return other, nil
			}
		}
	}
	return "", rows.Err()
}

func artifactPathKey(path string) string {
	path = filepath.ToSlash(filepath.Clean(path))
	if runtime.GOOS == "windows" {
		path = strings.ToLower(path)
	}
	return strings.TrimSuffix(path, "/") + "/"
}

func runtimeDeliveryKey(platform, targetKey, accountID string) string {
	return strings.ToLower(strings.TrimSpace(platform)) + "\x00" + strings.TrimSpace(targetKey) + "\x00" + strings.TrimSpace(accountID)
}

func runtimeDeliveryRowID(taskID, targetKey, accountID string, index int) string {
	sum := sha256.Sum256([]byte(taskID + "\x00" + targetKey + "\x00" + accountID + fmt.Sprintf("\x00%d", index)))
	return "delivery-" + hex.EncodeToString(sum[:12])
}

func unixTime(value time.Time) int64 {
	if value.IsZero() {
		return 0
	}
	return value.UTC().Unix()
}

func timeFromUnix(value int64) time.Time {
	if value <= 0 {
		return time.Time{}
	}
	return time.Unix(value, 0).UTC()
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func resolveRuntimeDedupe(ctx context.Context, tx *sql.Tx, record tasks.Record) (tasks.Record, bool, error) {
	var existingID, fingerprint string
	err := tx.QueryRowContext(ctx, `SELECT id,request_fingerprint FROM tasks WHERE dedupe_key=?`, record.DedupeKey).Scan(&existingID, &fingerprint)
	if errors.Is(err, sql.ErrNoRows) {
		return tasks.Record{}, false, nil
	}
	if err != nil {
		return tasks.Record{}, false, err
	}
	existing, ok, loadErr := loadRuntimeRecord(ctx, tx, existingID)
	if loadErr != nil || !ok {
		return existing, ok, loadErr
	}
	if tasks.AllowsManualRedownload(existing, record, time.Now().UTC()) {
		if _, err := tx.ExecContext(ctx, `UPDATE tasks SET dedupe_key=? WHERE id=?`, "history:"+existing.ID+":"+record.DedupeKey, existing.ID); err != nil {
			return tasks.Record{}, false, err
		}
		return tasks.Record{}, false, nil
	}
	if fingerprint != record.RequestFingerprint {
		return tasks.Record{}, false, tasks.ErrIdempotencyConflict
	}
	return existing, true, nil
}

func prepareRuntimeIdentity(record *tasks.Record) error {
	if record == nil || strings.TrimSpace(record.ID) == "" {
		return errors.New("runtime task id is required")
	}
	if strings.TrimSpace(record.DedupeKey) == "" {
		record.DedupeKey = strings.TrimSpace(tasks.DedupeKey(record.Task))
	}
	if strings.TrimSpace(record.DedupeKey) == "" {
		record.DedupeKey = "runtime-id:" + record.ID
	}
	if strings.TrimSpace(record.RequestFingerprint) == "" {
		record.RequestFingerprint = "dedupe:" + record.DedupeKey
	}
	return nil
}

// Check only outstanding claims under the same writer transaction as the
// new reference. SQL path equality alone misses directory and inode aliases.
func rejectClaimOverlap(ctx context.Context, tx *sql.Tx, id, path string) error {
	rows, err := tx.QueryContext(ctx, `SELECT file_path FROM task_artifacts WHERE cleanup_claimed_at>0 AND cleaned_at=0 AND task_id<>?`, id)
	if err != nil {
		return err
	}
	defer rows.Close()
	normalize := func(p string) string {
		p = filepath.ToSlash(filepath.Clean(p))
		if runtime.GOOS == "windows" {
			p = strings.ToLower(p)
		}
		return strings.TrimSuffix(p, "/") + "/"
	}
	key := normalize(path)
	for rows.Next() {
		var claimed string
		if err := rows.Scan(&claimed); err != nil {
			return err
		}
		other := normalize(claimed)
		if strings.HasPrefix(key, other) || strings.HasPrefix(other, key) {
			return tasks.ErrTaskBeingCleaned
		}
		a, err := os.Stat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		b, err := os.Stat(claimed)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if os.SameFile(a, b) {
			return tasks.ErrTaskBeingCleaned
		}
	}
	return rows.Err()
}
