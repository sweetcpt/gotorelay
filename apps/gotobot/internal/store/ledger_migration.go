package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"gotobot/internal/scheduler/tasks"
)

// ProjectLegacyTaskLedger maps staged task-ledger records into the normalized
// SQLite ledger. The original JSON record remains in legacy_records and is also
// kept in tasks.payload_json so fields not represented by the new schema are
// not lost. Weak or missing delivery evidence is quarantined as uncertain.
func (s *Store) ProjectLegacyTaskLedger(ctx context.Context) (int, error) {
	tx, err := s.write.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	digest, expected, prior, err := projectionState(ctx, tx, LegacyTaskLedger)
	if err != nil {
		return 0, err
	}
	if prior >= 0 {
		return prior, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT record_key,payload_json FROM legacy_records WHERE source_kind=? ORDER BY record_key`, LegacyTaskLedger)
	if err != nil {
		return 0, err
	}
	count := 0
	for rows.Next() {
		var key, raw string
		if err = rows.Scan(&key, &raw); err != nil {
			_ = rows.Close()
			return 0, err
		}
		if err = projectLegacyTaskRecord(ctx, tx, key, raw); err != nil {
			_ = rows.Close()
			return 0, err
		}
		count++
	}
	if err = rows.Err(); err != nil {
		_ = rows.Close()
		return 0, err
	}
	if err = rows.Close(); err != nil {
		return 0, err
	}
	if count != expected {
		return 0, errors.New("task ledger projection count mismatch")
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO legacy_projections(source_kind,sha256,record_count) VALUES(?,?,?)`, LegacyTaskLedger, digest, count); err != nil {
		return 0, err
	}
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	return count, nil
}

func projectionState(ctx context.Context, tx *sql.Tx, kind LegacyKind) (string, int, int, error) {
	var digest string
	var expected int
	if err := tx.QueryRowContext(ctx, `SELECT sha256,record_count FROM legacy_sources WHERE source_kind=?`, kind).Scan(&digest, &expected); err != nil {
		return "", 0, -1, fmt.Errorf("%s source is not staged: %w", kind, err)
	}
	var priorDigest string
	var priorCount int
	err := tx.QueryRowContext(ctx, `SELECT sha256,record_count FROM legacy_projections WHERE source_kind=?`, kind).Scan(&priorDigest, &priorCount)
	if err == nil {
		if digest != priorDigest || expected != priorCount {
			return "", 0, -1, fmt.Errorf("staged %s changed after projection", kind)
		}
		return digest, expected, priorCount, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", 0, -1, err
	}
	return digest, expected, -1, nil
}

// Older ledgers allowed a new task after cleanup. Preserve each completed
// occurrence and its raw evidence. The first ID in projection order reserves
// the original key, so a retry cannot enqueue a new delivery.
func legacyHistoryKey(ctx context.Context, tx *sql.Tx, record tasks.Record, key string) (string, error) {
	if record.Status != tasks.StatusCleaned || record.Queue.State != tasks.QueueCompleted ||
		record.Task.ProducerID != "" || record.Task.ExternalKey != "" || record.DedupeKey != key ||
		strings.TrimSpace(record.RequestFingerprint) == "" {
		return key, nil
	}
	var raw string
	err := tx.QueryRowContext(ctx, `SELECT payload_json FROM tasks WHERE dedupe_key=?`, key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return key, nil
	}
	if err != nil {
		return "", err
	}
	var previous tasks.Record
	if err = json.Unmarshal([]byte(raw), &previous); err != nil {
		return "", err
	}
	if previous.ID == record.ID || previous.DedupeKey != key || previous.Status != tasks.StatusCleaned ||
		previous.Queue.State != tasks.QueueCompleted || previous.Task.ProducerID != "" || previous.Task.ExternalKey != "" ||
		previous.RequestFingerprint != record.RequestFingerprint || previous.Task.RoutingSource() != record.Task.RoutingSource() ||
		previous.Task.Kind != record.Task.Kind {
		return "", errors.New("incompatible legacy task identities share a dedupe key")
	}
	digest := sha256.Sum256([]byte(record.ID))
	return "legacy-cleaned:" + hex.EncodeToString(digest[:]), nil
}

func projectLegacyTaskRecord(ctx context.Context, tx *sql.Tx, key, raw string) error {
	var record tasks.Record
	if err := json.Unmarshal([]byte(raw), &record); err != nil {
		return errors.New("invalid legacy task record")
	}
	if strings.TrimSpace(record.ID) == "" || record.ID != key || (record.Task.ID != "" && record.Task.ID != record.ID) {
		return errors.New("legacy task record has conflicting identity")
	}
	if record.Task.ID == "" {
		record.Task.ID = record.ID
	}
	dedupe := strings.TrimSpace(record.DedupeKey)
	if dedupe == "" {
		dedupe = strings.TrimSpace(tasks.DedupeKey(record.Task))
	}
	if dedupe == "" {
		dedupe = "legacy-id:" + record.ID
	}
	fingerprint := strings.TrimSpace(record.RequestFingerprint)
	if fingerprint == "" {
		sum := sha256.Sum256([]byte(raw))
		fingerprint = "legacy-sha256:" + hex.EncodeToString(sum[:])
	}
	source := record.Task.RoutingSource()
	createdAt := unixOrZero(record.CreatedAt)
	updatedAt := unixOrZero(record.UpdatedAt)
	if updatedAt == 0 {
		updatedAt = createdAt
	}
	priority := record.Queue.Priority
	nextAttempt := unixOrZero(record.Queue.NextDispatchAt)
	cleanupAfter := unixOrZero(record.CleanupAfter)
	deliveries := record.Deliveries
	if len(deliveries) == 0 {
		deliveries = record.Task.Deliveries
	}
	legacyTarget := record.Target
	if legacyTarget.Empty() {
		legacyTarget = record.Task.Target
	}
	if len(deliveries) == 0 && !legacyTarget.Empty() {
		deliveries = []tasks.Delivery{{TargetID: "legacy:" + legacyTarget.Key(), Target: legacyTarget, Platform: tasks.PlatformTelegram, Required: true}}
	}
	if len(deliveries) == 0 {
		deliveries = []tasks.Delivery{{TargetID: "legacy:missing-receipt", Required: true}}
	}
	mapped := make([]legacyDelivery, 0, len(deliveries))
	for index, delivery := range deliveries {
		mapped = append(mapped, mapLegacyDelivery(record.ID, index, delivery))
	}
	// Only a durable local pending/scheduled queue state with zero per-target
	// publish evidence is safe to recover. Once the old runtime reached
	// dispatching/enqueued/running (or any delivery has an attempt/receipt), a
	// restart cannot prove whether the platform accepted the request, so keep
	// that target uncertain rather than risk a duplicate publication.
	if !legacyQueueProvablyNotExternalized(record, deliveries) {
		for i := range mapped {
			if mapped[i].status == "pending" {
				mapped[i].status = "uncertain"
			}
		}
	}
	status := aggregateLegacyTaskStatus(mapped)
	if status == "delivered" && record.Status == tasks.StatusCleaned {
		status = "cleaned"
	}
	var keyErr error
	dedupe, keyErr = legacyHistoryKey(ctx, tx, record, dedupe)
	if keyErr != nil {
		return keyErr
	}
	queueState := record.Queue.State
	if queueState == "" {
		queueState = tasks.QueuePending
	}
	if status == "partial_uncertain" {
		queueState = tasks.QueueBlocked
	}
	queueGeneration := record.Queue.Generation
	if queueGeneration == 0 {
		queueGeneration = 1
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO tasks(id,dedupe_key,request_fingerprint,site,account,content_id,status,record_state,priority,retry_count,next_attempt_at,cleanup_after,cleanup_attempts,next_cleanup_at,payload_json,last_error,queue_state,queue_generation,queue_priority_set,queue_backend,queue_external_id,queue_scheduled_at,queue_lease_until,queue_enqueued_at,queue_started_at,queue_finished_at,queue_dispatch_attempts,queue_next_dispatch_at,queue_last_error,queue_updated_at,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		record.ID, dedupe, fingerprint, source.Site, source.Account, source.ContentID, status, string(record.Status), priority, record.RetryCount, nextAttempt, cleanupAfter, record.CleanupAttempts, unixOrZero(record.NextCleanupAt), raw, record.Error,
		string(queueState), queueGeneration, boolInt(record.Queue.PrioritySet), record.Queue.Backend, record.Queue.ExternalID, unixOrZero(record.Queue.ScheduledAt), unixOrZero(record.Queue.LeaseUntil), unixOrZero(record.Queue.EnqueuedAt), unixOrZero(record.Queue.StartedAt), unixOrZero(record.Queue.FinishedAt), record.Queue.DispatchAttempts, unixOrZero(record.Queue.NextDispatchAt), record.Queue.LastError, unixOrZero(record.Queue.UpdatedAt), createdAt, updatedAt)
	if err != nil {
		return fmt.Errorf("insert legacy task %s: %w", record.ID, err)
	}
	for index, delivery := range mapped {
		remotePaths, err := json.Marshal(deliveries[index].RemotePaths)
		if err != nil {
			return err
		}
		abandonedAt, abandonedBy, abandonReason := int64(0), "", ""
		if abandon := deliveries[index].Abandon; abandon != nil {
			abandonedAt, abandonedBy, abandonReason = unixOrZero(abandon.At), abandon.By, abandon.Reason
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO task_deliveries(id,task_id,target_type,target_key,account_id,required,route_state,attempts,manual_decision,status,external_id,external_url,remote_state,error_msg,receipt_at,updated_at,remote_paths_json,ordinal,abandoned_at,abandoned_by,abandon_reason) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			delivery.id, record.ID, delivery.platform, delivery.targetKey, delivery.accountID, boolInt(delivery.required), string(delivery.routeState), delivery.attempts, delivery.manualDecision, delivery.status, delivery.externalID, delivery.externalURL, delivery.remoteState, delivery.errorMsg, delivery.receiptAt, delivery.updatedAt, string(remotePaths), index, abandonedAt, abandonedBy, abandonReason)
		if err != nil {
			return fmt.Errorf("insert legacy delivery for %s: %w", record.ID, err)
		}
	}
	artifacts := append([]tasks.ArtifactRef(nil), record.Artifacts...)
	knownArtifactPaths := make(map[string]struct{}, len(artifacts))
	for _, artifact := range artifacts {
		if path := strings.TrimSpace(artifact.Path); path != "" {
			knownArtifactPaths[path] = struct{}{}
		}
	}
	paths := append([]string(nil), record.ArtifactPaths...)
	paths = append(paths, record.Task.MediaPaths...)
	for _, path := range paths {
		path = strings.TrimSpace(path)
		if path == "" {
			continue
		}
		if _, exists := knownArtifactPaths[path]; exists {
			continue
		}
		knownArtifactPaths[path] = struct{}{}
		artifacts = append(artifacts, tasks.ArtifactRef{Path: path})
	}
	for _, artifact := range artifacts {
		path := strings.TrimSpace(artifact.Path)
		if path == "" {
			continue
		}
		if artifact.Owner == "" {
			artifact.Owner = record.EffectiveSourceOwnership()
		}
		managed := boolInt(artifact.Owner == tasks.SourceOwnedByTGBot)
		if artifact.DeletePolicy == "" {
			// Legacy paths without explicit metadata retain their historical
			// ownership, but cannot authorize deletion without a known policy.
			artifact.DeletePolicy = tasks.DeleteNever
		}
		cleanedAt := int64(0)
		if artifact.State == tasks.ArtifactDeleted && status == "delivered" {
			cleanedAt = unixOrZero(artifact.UpdatedAt)
			if cleanedAt == 0 {
				cleanedAt = updatedAt
			}
		}
		metadata := artifact
		metadata.Path, metadata.SHA256, metadata.Owner, metadata.State, metadata.DeletePolicy = "", "", "", "", ""
		metadata.SizeBytes, metadata.RetainUntil = 0, time.Time{}
		rawMetadata, err := json.Marshal(metadata)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO task_artifacts(task_id,file_path,file_size,sha256,managed_by_bot,cleaned_at,artifact_owner,artifact_state,delete_policy,retain_until,metadata_json) VALUES(?,?,?,?,?,?,?,?,?,?,?)`, record.ID, filepath.ToSlash(filepath.Clean(path)), artifact.SizeBytes, strings.ToLower(strings.TrimSpace(artifact.SHA256)), managed, cleanedAt, string(artifact.Owner), string(artifact.State), string(artifact.DeletePolicy), unixOrZero(artifact.RetainUntil), string(rawMetadata))
		if err != nil {
			return fmt.Errorf("insert legacy artifact for %s: %w", record.ID, err)
		}
	}
	return nil
}

type legacyDelivery struct {
	id, platform, targetKey, accountID, status, externalID, externalURL, remoteState, errorMsg string
	receiptAt, updatedAt                                                                       int64
	required                                                                                   bool
	routeState                                                                                 tasks.DeliveryStatus
	attempts                                                                                   int
	manualDecision                                                                             string
}

func mapLegacyDelivery(taskID string, index int, delivery tasks.Delivery) legacyDelivery {
	platform := strings.ToLower(strings.TrimSpace(string(delivery.Platform)))
	if platform == "" && !delivery.Target.Empty() {
		platform = string(tasks.PlatformTelegram)
	}
	targetKey := strings.TrimSpace(delivery.ID())
	if targetKey == "" {
		targetKey = fmt.Sprintf("legacy-target-%d", index)
	}
	sum := sha256.Sum256([]byte(taskID + "\x00" + targetKey + "\x00" + fmt.Sprint(index)))
	status := "pending"
	switch delivery.Status {
	case tasks.DeliveryFailed:
		status = "failed"
	case tasks.DeliveryUncertain, tasks.DeliveryUploading:
		status = "uncertain"
	case tasks.DeliveryDone, tasks.DeliverySuccess:
		if legacyDeliveryHasStrongReceipt(platform, delivery) {
			status = "succeeded"
		} else {
			status = "uncertain"
		}
	case tasks.DeliveryUnselected, tasks.DeliveryUnconfigured:
		// The normalized schema has no non-delivery terminal state. Preserve it as
		// failed so cleanup can never mistake an unselected target for success.
		status = "failed"
	case tasks.DeliverySkipped:
		status = "failed"
	}
	return legacyDelivery{id: "legacy-delivery-" + hex.EncodeToString(sum[:12]), platform: platformOrUnknown(platform), targetKey: targetKey, accountID: delivery.AccountID, status: status, externalID: delivery.ExternalID, externalURL: delivery.ExternalURL, remoteState: delivery.RemoteState, errorMsg: delivery.Error, receiptAt: unixOrZero(delivery.ReceiptVerifiedAt), updatedAt: unixOrZero(delivery.UpdatedAt), required: delivery.Required, routeState: delivery.Status, attempts: delivery.Attempts, manualDecision: delivery.ManualDecision}
}

func legacyQueueProvablyNotExternalized(record tasks.Record, deliveries []tasks.Delivery) bool {
	switch record.Status {
	case "", tasks.StatusPending, tasks.StatusDownloading:
	default:
		return false
	}
	switch record.Queue.State {
	case "", tasks.QueuePending, tasks.QueueScheduled:
	default:
		return false
	}
	for _, delivery := range deliveries {
		switch delivery.Status {
		case "", tasks.DeliveryPending, tasks.DeliveryWaiting:
		default:
			return false
		}
		if delivery.Attempts > 0 || strings.TrimSpace(delivery.ExternalID) != "" || len(delivery.RemotePaths) != 0 ||
			strings.TrimSpace(delivery.ExternalURL) != "" || !delivery.ReceiptVerifiedAt.IsZero() {
			return false
		}
	}
	return true
}

func platformOrUnknown(value string) string {
	if value == "" {
		return "telegram"
	}
	return value
}

func legacyDeliveryHasStrongReceipt(platform string, d tasks.Delivery) bool {
	if strings.TrimSpace(d.ExternalID) == "" || d.ReceiptVerifiedAt.IsZero() {
		return false
	}
	switch tasks.Platform(platform) {
	case tasks.PlatformBilibili:
		return d.VerifiedBilibiliReceipt()
	case tasks.PlatformOpenList:
		return d.VerifiedOpenListReceipt()
	case tasks.PlatformAcfun:
		id := strings.TrimSpace(d.ExternalID)
		if len(id) <= 2 || !strings.HasPrefix(id, "AC") {
			return false
		}
		for _, ch := range id[2:] {
			if ch < '0' || ch > '9' {
				return false
			}
		}
		return true
	case tasks.PlatformTelegram:
		return true
	default:
		return false
	}
}

func aggregateLegacyTaskStatus(deliveries []legacyDelivery) string {
	if len(deliveries) == 0 {
		return "partial_uncertain"
	}
	allSucceeded := true
	for _, d := range deliveries {
		if d.status == "uncertain" {
			return "partial_uncertain"
		}
		if d.status == "failed" {
			allSucceeded = false
		}
		if d.status != "succeeded" {
			allSucceeded = false
		}
	}
	if allSucceeded {
		return "delivered"
	}
	for _, d := range deliveries {
		if d.status == "failed" {
			return "failed"
		}
	}
	return "queued"
}

func unixOrZero(value time.Time) int64 {
	if value.IsZero() {
		return 0
	}
	return value.UTC().Unix()
}
