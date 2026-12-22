package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"gotobot/internal/media"
	"gotobot/internal/store/state"
)

var (
	ErrIdempotencyConflict = errors.New("idempotency key reused with different request payload")
	ErrTaskAcceptance      = errors.New("task acceptance failed")
)

// ResourceSnapshot records the resource state immediately before an artifact cleanup attempt.
type ResourceSnapshot struct {
	CapturedAt           time.Time `json:"captured_at"`
	FreeDiskBytes        int64     `json:"free_disk_bytes,omitempty"`
	AvailableMemoryBytes int64     `json:"available_memory_bytes,omitempty"`
	SwapFreeBytes        int64     `json:"swap_free_bytes,omitempty"`
}

// Record is the durable P0 task ledger entry. Task remains for retry compatibility.
type Record struct {
	AlertAcknowledged bool          `json:"alert_acknowledged,omitempty"`
	ID                string        `json:"id"`
	Entry             string        `json:"entry"`
	Source            string        `json:"source,omitempty"`
	Target            Target        `json:"target"`
	Status            Status        `json:"status"`
	Error             string        `json:"error,omitempty"`
	Warning           string        `json:"warning,omitempty"`
	RetryCount        int           `json:"retry_count,omitempty"`
	Deliveries        []Delivery    `json:"deliveries,omitempty"`
	ArtifactPaths     []string      `json:"artifact_paths,omitempty"`
	Artifacts         []ArtifactRef `json:"artifacts,omitempty"`
	ManagedByTGBot    bool          `json:"managed_by_tgbot"`
	CleanupAfter      time.Time     `json:"cleanup_after,omitempty"`
	// CleanupAttempts counts failed artifact removal attempts so the janitor
	// can back off instead of retrying a broken artifact on every tick.
	CleanupAttempts int `json:"cleanup_attempts,omitempty"`
	// NextCleanupAt is the earliest time the next cleanup attempt is allowed.
	// It is only set after a failed attempt; a zero value means "due now".
	NextCleanupAt      time.Time        `json:"next_cleanup_at,omitempty"`
	ResourceSnapshot   ResourceSnapshot `json:"resource_snapshot,omitempty"`
	DedupeKey          string           `json:"dedupe_key,omitempty"`
	RequestFingerprint string           `json:"request_fingerprint,omitempty"`
	Queue              QueueMetadata    `json:"queue,omitempty"`
	CreatedAt          time.Time        `json:"created_at"`
	UpdatedAt          time.Time        `json:"updated_at"`
	Task               Task             `json:"task"`
	P3                 *P3Record        `json:"p3,omitempty"`

	ExecutionSteps        []ExecutionStep `json:"execution_steps,omitempty"`
	ExecutionStepsDropped int             `json:"execution_steps_dropped,omitempty"`
}

type Ledger struct {
	path    string
	mu      sync.RWMutex
	records map[string]Record
	runtime RuntimeStore
	// liveIDs indexes record IDs whose status is not StatusCleaned so
	// cross-record artifact reference checks skip terminal cleaned history.
	liveIDs map[string]struct{}
	// saveHook, when set, short-circuits saveLocked with an error before any
	// bytes are written. It exists solely for fault-injection tests that pin
	// the transaction rule: persistence failure must roll the in-memory
	// state back, never leave it ahead of the disk.
	saveHook func() error
}

func NewLedger(path string) (*Ledger, error) {
	l := &Ledger{
		path:    path,
		records: make(map[string]Record),
		liveIDs: make(map[string]struct{}),
	}
	if err := l.load(); err != nil {
		return nil, err
	}
	return l, nil
}

func RecordForTask(task Task, entry string, managedByTGBot bool) Record {
	task = normalizeTaskContract(task, managedByTGBot).FreezeDeliveries()
	now := time.Now().UTC()
	if task.CreatedAt.IsZero() {
		task.CreatedAt = now
	}
	if task.UpdatedAt.IsZero() {
		task.UpdatedAt = task.CreatedAt
	}
	if task.Status == "" {
		task.Status = StatusPending
	}
	return Record{
		ID:                 task.ID,
		Entry:              entry,
		Source:             sourceForTask(task),
		Target:             task.Target,
		Status:             task.Status,
		Error:              task.Error,
		Warning:            task.Warning,
		Deliveries:         cloneDeliveries(task.Deliveries),
		RetryCount:         task.RetryCount,
		ManagedByTGBot:     managedByTGBot,
		DedupeKey:          DedupeKey(task),
		RequestFingerprint: requestFingerprint(task),
		CreatedAt:          task.CreatedAt,
		UpdatedAt:          task.UpdatedAt,
		Task:               task,
	}
}

func (l *Ledger) CreateOrGet(record Record) (Record, bool, error) {
	if strings.TrimSpace(record.ID) == "" {
		return Record{}, false, errors.New("task ledger record id is required")
	}
	if record.Status == "" {
		record.Status = StatusPending
	}
	now := time.Now().UTC()
	if record.CreatedAt.IsZero() {
		record.CreatedAt = now
	}
	if record.UpdatedAt.IsZero() {
		record.UpdatedAt = record.CreatedAt
	}
	record = normalizeRecord(record)
	if runtime := l.sqliteRuntime(); runtime != nil {
		created, existing, err := runtime.CreateOrGetRuntimeRecord(record)
		return cloneRecord(created), existing, err
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	if existing, found, err := l.findExistingLocked(record, now); err != nil || found {
		return existing, found, err
	}
	if err := l.guardReferencesDuringCleanup(record); err != nil {
		return Record{}, false, err
	}
	l.setRecordLocked(record.ID, cloneRecord(record))
	if err := l.saveLocked(); err != nil {
		l.deleteRecordLocked(record.ID)
		return Record{}, false, err
	}
	return cloneRecord(record), false, nil
}

// findExistingLocked runs under the creation lock so a source match and a new
// reservation cannot race. Historical random IDs remain authoritative handles.
func (l *Ledger) findExistingLocked(record Record, now time.Time) (Record, bool, error) {
	// An explicit ID cannot be redirected to another source by the alias scan.
	if existing, ok := l.records[record.ID]; ok {
		if existing.Task.Kind != record.Task.Kind || (record.RequestFingerprint != "" && existing.RequestFingerprint == "") || fingerprintsConflict(existing, record) {
			return Record{}, false, ErrIdempotencyConflict
		}
	}
	if identity := legacyForwardIdentity(record.Task); identity != "" {
		var matched Record
		found := false
		for _, candidate := range l.records {
			if legacyForwardIdentity(candidate.Task) != identity {
				continue
			}
			if found {
				return Record{}, false, fmt.Errorf("%w: multiple legacy source records require reconciliation", ErrIdempotencyConflict)
			}
			matched = normalizeRecord(candidate)
			found = true
		}
		if found {
			if matched.RequestFingerprint == "" || record.RequestFingerprint == "" || fingerprintsConflict(matched, record) {
				return Record{}, false, ErrIdempotencyConflict
			}
			return cloneRecord(matched), true, nil
		}
	}
	if existing, ok := l.records[record.ID]; ok {
		if fingerprintsConflict(existing, record) {
			return Record{}, false, ErrIdempotencyConflict
		}
		return cloneRecord(existing), true, nil
	}
	if record.DedupeKey != "" {
		for _, existing := range l.records {
			if existing.DedupeKey != record.DedupeKey {
				continue
			}
			var blocked bool
			if strings.TrimSpace(record.Entry) == "telegram" || strings.TrimSpace(existing.Entry) == "telegram" {
				blocked = !AllowsManualRedownload(existing, record, now)
			} else {
				blocked = blocksNewDedupe(existing, now)
			}
			if blocked {
				if fingerprintsConflict(existing, record) {
					return Record{}, false, ErrIdempotencyConflict
				}
				return cloneRecord(existing), true, nil
			}
		}
	}
	return Record{}, false, nil
}

// blocksNewDedupe keeps active, successful, and artifact-retaining failures
// idempotent, while allowing a fresh user submission after a failed download
// that left no artifact to retry from the source.
func blocksNewDedupe(record Record, now time.Time) bool {
	// Unknown historical completion or a live queue execution still reserves
	// its identity, even if an old task-level flag said cleaned or failed.
	if record.UncertainDeliveryCount() > 0 || record.queueExecutionActive(now) {
		return true
	}
	// A producer's explicit idempotency key remains reserved for the lifetime
	// of its ledger record, including after cleanup or a pre-upload failure.
	if strings.TrimSpace(record.Task.ProducerID) != "" || strings.TrimSpace(record.Task.ExternalKey) != "" {
		return true
	}
	if record.Status == StatusCleaned {
		return false
	}
	if record.Status == StatusFailed && !record.Retryable(now) && record.SuccessfulDeliveryCount() == 0 {
		return false
	}
	return true
}

// AllowsManualRedownload reports whether a fresh manual Telegram single-link
// download request (KindGet) may bypass dedupe against an existing record.
// It keeps active executions, uncertain/partial-success/retryable failures,
// canceled tasks, non-KindGet entries (e.g. KindTag), and any task carrying
// ProducerID or ExternalKey strictly deduplicated.
func AllowsManualRedownload(existing, incoming Record, now time.Time) bool {
	if strings.TrimSpace(incoming.Entry) != "telegram" || strings.TrimSpace(existing.Entry) != "telegram" {
		return false
	}
	if existing.Task.Kind != KindGet || incoming.Task.Kind != KindGet {
		return false
	}
	if strings.TrimSpace(incoming.Task.ProducerID) != "" || strings.TrimSpace(incoming.Task.ExternalKey) != "" {
		return false
	}
	if strings.TrimSpace(existing.Task.ProducerID) != "" || strings.TrimSpace(existing.Task.ExternalKey) != "" {
		return false
	}
	if existing.UncertainDeliveryCount() > 0 || existing.queueExecutionActive(now) {
		return false
	}
	switch existing.Status {
	case StatusDone, StatusCleaned:
		return existing.Terminal() && existing.FailedDeliveryCount() == 0
	case StatusCleanupPending:
		return existing.PendingDeliveryCount() == 0 && existing.FailedDeliveryCount() == 0
	case StatusFailed:
		return existing.FailedBeforeDelivery()
	default:
		return false
	}
}

// CreateOrGetAndAccept persists a new record and invokes accept while the
// ledger lock is held. This closes the gap where a duplicate request could see
// a durable record before the task was actually accepted by the queue. If
// acceptance fails, the new record is removed again so the same idempotency key
// can be retried safely.
func (l *Ledger) CreateOrGetAndAccept(record Record, accept func(Task) error) (Record, bool, error) {
	if accept == nil {
		return Record{}, false, errors.New("task accept callback is required")
	}
	if strings.TrimSpace(record.ID) == "" {
		return Record{}, false, errors.New("task ledger record id is required")
	}
	if record.Status == "" {
		record.Status = StatusPending
	}
	now := time.Now().UTC()
	if record.CreatedAt.IsZero() {
		record.CreatedAt = now
	}
	if record.UpdatedAt.IsZero() {
		record.UpdatedAt = record.CreatedAt
	}
	record = normalizeRecord(record)
	if runtime := l.sqliteRuntime(); runtime != nil {
		created, existing, err := runtime.CreateOrGetAndAcceptRuntimeRecord(record, accept)
		return cloneRecord(created), existing, err
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	if existing, found, err := l.findExistingLocked(record, now); err != nil || found {
		return existing, found, err
	}
	if err := l.guardReferencesDuringCleanup(record); err != nil {
		return Record{}, false, err
	}
	l.setRecordLocked(record.ID, cloneRecord(record))
	if err := l.saveLocked(); err != nil {
		l.deleteRecordLocked(record.ID)
		return Record{}, false, err
	}
	if err := accept(record.Task); err != nil {
		l.deleteRecordLocked(record.ID)
		if rollbackErr := l.saveLocked(); rollbackErr != nil {
			l.setRecordLocked(record.ID, cloneRecord(record))
			return Record{}, false, errors.Join(fmt.Errorf("%w: %v", ErrTaskAcceptance, err), fmt.Errorf("rollback task ledger: %w", rollbackErr))
		}
		return Record{}, false, fmt.Errorf("%w: %v", ErrTaskAcceptance, err)
	}
	return cloneRecord(record), false, nil
}

func (l *Ledger) Get(id string) (Record, bool) {
	if runtime := l.sqliteRuntime(); runtime != nil {
		record, ok, err := runtime.GetRuntimeRecord(id)
		if err != nil {
			log.Printf("sqlite task ledger: get %s failed: %v", id, err)
			return Record{}, false
		}
		if !ok {
			return Record{}, false
		}
		return cloneRecord(normalizeRecord(record)), true
	}
	l.mu.RLock()
	defer l.mu.RUnlock()
	record, ok := l.records[id]
	return cloneRecord(record), ok
}

func (l *Ledger) Records() []Record {
	if runtime := l.sqliteRuntime(); runtime != nil {
		records, err := runtime.ListRuntimeRecords()
		if err != nil {
			log.Printf("sqlite task ledger: list records failed: %v", err)
			return nil
		}
		out := make([]Record, 0, len(records))
		for _, record := range records {
			out = append(out, cloneRecord(normalizeRecord(record)))
		}
		sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
		return out
	}
	l.mu.RLock()
	defer l.mu.RUnlock()
	out := make([]Record, 0, len(l.records))
	for _, record := range l.records {
		out = append(out, cloneRecord(record))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}

// WalkRecords visits task records in bounded batches on the SQLite runtime.
// Returning false stops traversal early.
func (l *Ledger) WalkRecords(ctx context.Context, visit func(Record) bool) error {
	if runtime := l.sqliteRuntime(); runtime != nil {
		return runtime.WalkRuntimeRecords(ctx, visit)
	}
	for _, record := range l.Records() {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !visit(record) {
			break
		}
	}
	return ctx.Err()
}

// WalkCollectionRecords visits tasks with Bilibili delivery receipts.
func (l *Ledger) WalkCollectionRecords(ctx context.Context, visit func(Record) bool) error {
	if runtime := l.sqliteRuntime(); runtime != nil {
		return runtime.WalkRuntimeCollectionRecords(ctx, visit)
	}
	return l.WalkRecords(ctx, visit)
}

func (l *Ledger) cleanupCandidates(now, after time.Time, afterID string) ([]Record, error) {
	if runtime := l.sqliteRuntime(); runtime != nil {
		return runtime.ListRuntimeCleanupCandidates(now, after, afterID, cleanupPageSize)
	}
	return l.Records(), nil
}

func (l *Ledger) protectedArtifactPaths(id string) []string {
	var out []string
	for _, other := range l.Records() {
		if other.ID == id || other.Status == StatusCleaned {
			continue
		}
		out = append(out, other.ArtifactPaths...)
	}
	return out
}

// Update applies a mutation to any record.
func (l *Ledger) Update(id string, mutate func(*Record)) (Record, error) {
	return l.updateIf(id, nil, mutate)
}

func (l *Ledger) updateIf(id string, accept func(Record) bool, mutate func(*Record)) (Record, error) {
	if runtime := l.sqliteRuntime(); runtime != nil {
		return runtime.UpdateRuntimeRecord(id, func(stored *Record) error {
			current := normalizeRecord(*stored)
			if accept != nil && !accept(cloneRecord(current)) {
				return nil
			}
			record := cloneRecord(*stored)
			mutate(&record)
			record = normalizeRecord(record)
			if err := ensureNotCleaningLocked(current, record.Status); err != nil {
				return err
			}
			record.UpdatedAt = time.Now().UTC()
			record.Task.Status = record.Status
			record.Task.Error = record.Error
			record.Task.Warning = record.Warning
			record.Task.RetryCount = record.RetryCount
			record.Task.Deliveries = cloneDeliveries(record.Deliveries)
			record.Task.UpdatedAt = record.UpdatedAt
			*stored = record
			return nil
		})
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	stored, ok := l.records[id]
	if !ok {
		return Record{}, fmt.Errorf("task ledger record %q not found", id)
	}
	current := normalizeRecord(stored)
	if accept != nil && !accept(current) {
		return cloneRecord(stored), nil
	}
	previous := cloneRecord(stored)
	record := cloneRecord(stored)
	mutate(&record)
	record = normalizeRecord(record)
	if err := ensureNotCleaningLocked(current, record.Status); err != nil {
		return Record{}, err
	}
	// A mutation that grows an artifact reference may not cross the cleanup
	// boundary: media another record is currently deleting is untouchable.
	if err := l.guardReferencesDuringCleanup(record); err != nil {
		return Record{}, err
	}
	record.UpdatedAt = time.Now().UTC()
	record.Task.Status = record.Status
	record.Task.Error = record.Error
	record.Task.Warning = record.Warning
	record.Task.RetryCount = record.RetryCount
	record.Task.Deliveries = cloneDeliveries(record.Deliveries)
	record.Task.UpdatedAt = record.UpdatedAt
	l.setRecordLocked(id, cloneRecord(record))
	if err := l.saveLocked(); err != nil {
		l.setRecordLocked(id, previous)
		return Record{}, err
	}
	return cloneRecord(record), nil
}

// Cancel records an explicit operator cancellation.
//
// It refuses two cases on purpose:
//   - a finished task, because cancelling success or failure would rewrite
//     delivery history;
//   - a task with an uploading or uncertain delivery, because the platform may
//     already hold the media. Marking that "cancelled" would be a false claim
//     and could hide a duplicate that later needs manual review.
//
// Active deliveries become `skipped` so the record is terminal and can never be
// counted as delivered.
func (l *Ledger) Cancel(id string, now time.Time) (Record, error) {
	return l.CancelIf(id, now, nil)
}

// CancelIf compares an approved revision while holding the same ledger lock.
func (l *Ledger) CancelIf(id string, now time.Time, accept func(Record) bool) (Record, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if runtime := l.sqliteRuntime(); runtime != nil {
		return runtime.UpdateRuntimeRecord(id, func(stored *Record) error {
			if accept != nil && !accept(cloneRecord(*stored)) {
				return ErrActionRevision
			}
			record := normalizeRecord(*stored)
			if err := ensureNotCleaningLocked(record, StatusCanceled); err != nil {
				return err
			}
			if record.Terminal() {
				return fmt.Errorf("task %s is already %s and cannot be canceled", id, record.Status)
			}
			for _, delivery := range record.Deliveries {
				if delivery.Status == DeliveryUploading || delivery.Status == DeliveryUncertain {
					return fmt.Errorf("task %s has a delivery in flight or of unknown outcome (%s); refusing to cancel", id, delivery.Status)
				}
			}
			for index := range record.Deliveries {
				if deliveryActive(record.Deliveries[index].Status) {
					record.Deliveries[index].Status = DeliverySkipped
					record.Deliveries[index].Error = "canceled by operator"
					record.Deliveries[index].UpdatedAt = now
				}
			}
			record.Status = StatusCanceled
			record.Error = ""
			record.Warning = "canceled by operator"
			record.UpdatedAt = now
			record.Queue.State = QueueCompleted
			record.Queue.LeaseUntil = time.Time{}
			record.Queue.ScheduledAt = time.Time{}
			record.Queue.DispatchAttempts = 0
			record.Queue.NextDispatchAt = time.Time{}
			record.Queue.UpdatedAt = now
			record.Task.Status = record.Status
			record.Task.Error = ""
			record.Task.Warning = record.Warning
			record.Task.Deliveries = cloneDeliveries(record.Deliveries)
			record.Task.UpdatedAt = now
			*stored = record
			return nil
		})
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	stored, found := l.records[id]
	if !found {
		return Record{}, fmt.Errorf("task ledger record %q not found", id)
	}
	if accept != nil && !accept(cloneRecord(stored)) {
		return Record{}, ErrActionRevision
	}
	original := cloneRecord(stored)
	record := normalizeRecord(stored)
	if err := ensureNotCleaningLocked(record, StatusCanceled); err != nil {
		return cloneRecord(record), err
	}
	if record.Terminal() {
		return cloneRecord(record), fmt.Errorf("task %s is already %s and cannot be canceled", id, record.Status)
	}
	for _, delivery := range record.Deliveries {
		if delivery.Status == DeliveryUploading || delivery.Status == DeliveryUncertain {
			return cloneRecord(record), fmt.Errorf(
				"task %s has a delivery in flight or of unknown outcome (%s); refusing to cancel",
				id, delivery.Status)
		}
	}

	for index := range record.Deliveries {
		if deliveryActive(record.Deliveries[index].Status) {
			record.Deliveries[index].Status = DeliverySkipped
			record.Deliveries[index].Error = "canceled by operator"
			record.Deliveries[index].UpdatedAt = now
		}
	}
	record.Status = StatusCanceled
	record.Error = ""
	record.Warning = "canceled by operator"
	record.UpdatedAt = now
	record.Queue.State = QueueCompleted
	record.Queue.LeaseUntil = time.Time{}
	record.Queue.ScheduledAt = time.Time{}
	record.Queue.DispatchAttempts = 0
	record.Queue.NextDispatchAt = time.Time{}
	record.Queue.UpdatedAt = now
	record.Task.Status = record.Status
	record.Task.Error = ""
	record.Task.Warning = record.Warning
	record.Task.Deliveries = cloneDeliveries(record.Deliveries)
	record.Task.UpdatedAt = now
	l.setRecordLocked(id, cloneRecord(record))
	if err := l.saveLocked(); err != nil {
		l.setRecordLocked(id, original)
		return Record{}, err
	}
	return cloneRecord(record), nil
}

// ErrTaskNotActive reports that a worker tried to write to a record an operator
// had already finished with (canceled) or that cleanup already removed.
var ErrTaskNotActive = errors.New("task is not active")

// ErrTaskBeingCleaned reports that a write tried to reactivate a record whose
// artifacts are mid-cleanup, or to reference media that is being deleted.
// Cleanup completion (cleanup_pending / cleaned) stays legal; everything else
// must wait until the janitor is done.
var ErrTaskBeingCleaned = errors.New("task is being cleaned")

// recordHasDeletingArtifact reports whether any artifact of the record is in
// the deleting state, i.e. the janitor's removal is in progress.
func recordHasDeletingArtifact(record Record) bool {
	for _, artifact := range record.Artifacts {
		if artifact.State == ArtifactDeleting {
			return true
		}
	}
	return false
}

func recordIsCleaning(record Record) bool {
	return record.Status == StatusCleanupPending || recordHasDeletingArtifact(record)
}

// ensureNotCleaningLocked refuses a write that would take a record out of its
// cleanup flow. The janitor's own transitions (cleanup_pending error backoff,
// cleaned finalize) stay legal because they are exactly those two statuses.
func ensureNotCleaningLocked(stored Record, next Status) error {
	if !recordIsCleaning(stored) {
		return nil
	}
	switch next {
	case StatusCleanupPending, StatusCleaned:
		return nil
	default:
		return fmt.Errorf("%w: record is %s and its artifacts are being reclaimed", ErrTaskBeingCleaned, stored.Status)
	}
}

// UpdateActive applies a worker mutation only while the record is still active
// and its artifacts are not being cleaned.
//
// The status check runs inside the ledger lock, so it is atomic with the write.
// A stale worker callback (a download that finished just after the operator
// canceled) therefore cannot turn "canceled" back into "downloading" or "done",
// which is what an unconditional Update used to allow.
func (l *Ledger) UpdateActive(id string, mutate func(*Record)) (Record, bool, error) {
	if runtime := l.sqliteRuntime(); runtime != nil {
		applied := false
		record, err := runtime.UpdateRuntimeRecord(id, func(stored *Record) error {
			current := normalizeRecord(*stored)
			if current.Status == StatusCanceled || current.Status == StatusCleaned {
				return ErrTaskNotActive
			}
			if err := ensureNotCleaningLocked(current, StatusFailed); err != nil {
				return err
			}
			next := cloneRecord(*stored)
			mutate(&next)
			next = normalizeRecord(next)
			if next.Status == StatusCleanupPending || next.Status == StatusCleaned {
				return fmt.Errorf("%w: worker cannot enter janitor-owned state %s", ErrTaskBeingCleaned, next.Status)
			}
			next.UpdatedAt = time.Now().UTC()
			next.Task.Status = next.Status
			next.Task.Error = next.Error
			next.Task.Warning = next.Warning
			next.Task.RetryCount = next.RetryCount
			next.Task.Deliveries = cloneDeliveries(next.Deliveries)
			next.Task.UpdatedAt = next.UpdatedAt
			*stored = next
			applied = true
			return nil
		})
		return record, applied, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	stored, ok := l.records[id]
	if !ok {
		return Record{}, false, fmt.Errorf("task ledger record %q not found", id)
	}
	current := normalizeRecord(stored)
	if current.Status == StatusCanceled || current.Status == StatusCleaned {
		return cloneRecord(current), false, ErrTaskNotActive
	}
	if err := ensureNotCleaningLocked(current, StatusFailed); err != nil {
		return cloneRecord(current), false, err
	}
	previous := cloneRecord(stored)
	record := cloneRecord(stored)
	mutate(&record)
	record = normalizeRecord(record)
	if record.Status == StatusCleanupPending || record.Status == StatusCleaned {
		return cloneRecord(current), false, fmt.Errorf("%w: worker cannot enter janitor-owned state %s", ErrTaskBeingCleaned, record.Status)
	}
	if err := l.guardReferencesDuringCleanup(record); err != nil {
		return cloneRecord(current), false, err
	}
	record.UpdatedAt = time.Now().UTC()
	record.Task.Status = record.Status
	record.Task.Error = record.Error
	record.Task.Warning = record.Warning
	record.Task.RetryCount = record.RetryCount
	record.Task.Deliveries = cloneDeliveries(record.Deliveries)
	record.Task.UpdatedAt = record.UpdatedAt
	l.setRecordLocked(id, cloneRecord(record))
	if err := l.saveLocked(); err != nil {
		l.setRecordLocked(id, previous)
		return Record{}, false, err
	}
	return cloneRecord(record), true, nil
}

// Retryable reports whether the recorded artifact is still available for a
// delivery-only retry. Bot-owned artifacts must remain inside their retention
// window; externally owned forward files are never cleaned by this ledger.
func (record Record) Retryable(now time.Time) bool {
	record = normalizeRecord(record)
	// Historical imports carry an old sender's classification, not a live
	// per-target receipt. Replaying one would risk publishing content whose
	// real outcome was never observed, so reconciliation must come first.
	if record.IsLegacyImport() || record.AlertAcknowledged {
		return false
	}
	// A task-level failure cannot authorize replay of an unknown outcome.
	// Explicitly failed sibling targets may still be retried: PrepareRetry
	// resets only those targets and the worker leaves uncertain rows frozen.
	if record.UncertainDeliveryCount() > 0 && record.FailedDeliveryCount() == 0 {
		return false
	}
	// A cancellation is an operator decision, not a failure state. Reviving it
	// would silently undo that decision and could publish media the operator
	// explicitly stopped.
	if record.Status == StatusCanceled {
		return false
	}
	if record.Status == StatusCleaned || record.Status == StatusCleanupPending {
		return false
	}
	hasFailedDelivery := false
	for _, delivery := range record.Deliveries {
		if delivery.Status == DeliveryFailed {
			hasFailedDelivery = true
			break
		}
	}
	if !hasFailedDelivery && record.Status != StatusFailed {
		return false
	}
	// A failed GET without any source artifact can be explicitly retried from
	// its original URL only when the worker's execution has ended and none of
	// the frozen destinations was attempted. An ambiguous publish outcome is
	// excluded above and by FailedBeforeDelivery's strict receipt check.
	if record.FailedBeforeDelivery() {
		return record.Queue.State == QueueCompleted && !record.queueExecutionActive(now)
	}
	if record.ManagedByTGBot || record.EffectiveSourceOwnership() == SourceOwnedByTGBot {
		if len(record.ArtifactPaths) == 0 {
			return false
		}
		if record.Status == StatusDone && (record.CleanupAfter.IsZero() || !record.CleanupAfter.After(now)) {
			return false
		}
		return true
	}
	return len(record.ArtifactPaths) > 0 || len(record.Task.MediaPaths) > 0 || strings.TrimSpace(record.Task.Text) != ""
}

// PrepareRetry atomically resets only failed delivery targets and returns the
// task that the worker should queue. Completed targets remain done and will be
// skipped by the fan-out worker.
func (l *Ledger) PrepareRetry(id string, now time.Time) (Record, error) {
	return l.PrepareRetryIf(id, now, nil)
}

// PrepareRetryIf compares an approved revision while holding the same ledger lock.
func (l *Ledger) PrepareRetryIf(id string, now time.Time, accept func(Record) bool) (Record, error) {
	return l.PrepareTargetRetryIf(id, "", now, accept)
}

func (l *Ledger) PrepareTargetRetryIf(id, target string, now time.Time, accept func(Record) bool) (Record, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if runtime := l.sqliteRuntime(); runtime != nil {
		return runtime.UpdateRuntimeRecord(id, func(stored *Record) error {
			if accept != nil && !accept(cloneRecord(*stored)) {
				return ErrActionRevision
			}
			record := normalizeRecord(*stored)
			if err := ensureNotCleaningLocked(record, StatusFailed); err != nil {
				return err
			}
			if record.Status == StatusCanceled {
				return fmt.Errorf("task %s is canceled and cannot be retried", id)
			}
			if record.IsLegacyImport() {
				return errors.New("legacy-imported task requires evidence reconciliation; automatic replay is disabled")
			}
			if !record.Retryable(now) {
				return errors.New("task is not retryable while its artifact is retained")
			}
			if target != "" && record.PendingDeliveryCount() != 0 {
				return ErrActionRevision
			}
			for index := range record.Deliveries {
				delivery := &record.Deliveries[index]
				if delivery.Status == DeliveryFailed && (target == "" || delivery.TargetID == target) {
					delivery.Status = DeliveryPending
					delivery.ManualDecision = ""
					delivery.Error = ""
					delivery.UpdatedAt = now
				}
			}
			if target != "" && record.PendingDeliveryCount() != 1 {
				return ErrActionRevision
			}
			record.Status = StatusPending
			record.Error = ""
			record.Warning = ""
			record.RetryCount++
			record.Queue.Generation++
			if record.Queue.Generation == 0 {
				record.Queue.Generation = 1
			}
			record.Queue.State = QueuePending
			record.Queue.ScheduledAt = now
			record.Queue.LeaseUntil = time.Time{}
			record.Queue.ExternalID = ""
			record.Queue.DispatchAttempts = 0
			record.Queue.NextDispatchAt = time.Time{}
			record.Queue.LastError = ""
			record.Queue.UpdatedAt = now
			record.UpdatedAt = now
			if len(record.ArtifactPaths) > 0 {
				record.Task.MediaPaths = append([]string(nil), record.ArtifactPaths...)
			}
			if accept != nil {
				record.Task.MCPScoped = true
			}
			record.Task.Status = record.Status
			record.Task.Error = ""
			record.Task.Warning = ""
			record.Task.RetryCount = record.RetryCount
			record.Task.Deliveries = cloneDeliveries(record.Deliveries)
			*stored = record
			return nil
		})
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	stored, found := l.records[id]
	if !found {
		return Record{}, fmt.Errorf("task ledger record %q not found", id)
	}
	if accept != nil && !accept(cloneRecord(stored)) {
		return Record{}, ErrActionRevision
	}
	original := cloneRecord(stored)
	record := normalizeRecord(stored)
	if err := ensureNotCleaningLocked(record, StatusFailed); err != nil {
		return cloneRecord(record), err
	}
	if record.Status == StatusCanceled {
		// Checked again under the lock so a concurrent cancel between the
		// caller's check and this write cannot be overwritten.
		return cloneRecord(record), fmt.Errorf("task %s is canceled and cannot be retried", id)
	}
	if record.IsLegacyImport() {
		return cloneRecord(record), errors.New("legacy-imported task requires evidence reconciliation; automatic replay is disabled")
	}
	if !record.Retryable(now) {
		return Record{}, errors.New("task is not retryable while its artifact is retained")
	}
	if target != "" && record.PendingDeliveryCount() != 0 {
		return Record{}, ErrActionRevision
	}
	for index := range record.Deliveries {
		delivery := &record.Deliveries[index]
		if delivery.Status == DeliveryFailed && (target == "" || delivery.TargetID == target) {
			delivery.Status = DeliveryPending
			delivery.ManualDecision = ""
			delivery.Error = ""
			delivery.UpdatedAt = now
		}
	}
	if target != "" && record.PendingDeliveryCount() != 1 {
		return Record{}, ErrActionRevision
	}
	record.Status = StatusPending
	record.Error = ""
	record.Warning = ""
	record.RetryCount++
	// Invalidate any backend message from the failed run and make the retry
	// reservation durable before the scheduler call. This lets restart
	// recovery finish an approved retry without accepting a stale generation.
	record.Queue.Generation++
	if record.Queue.Generation == 0 {
		record.Queue.Generation = 1
	}
	record.Queue.State = QueuePending
	record.Queue.ScheduledAt = now
	record.Queue.LeaseUntil = time.Time{}
	record.Queue.ExternalID = ""
	record.Queue.DispatchAttempts = 0
	record.Queue.NextDispatchAt = time.Time{}
	record.Queue.LastError = ""
	record.Queue.UpdatedAt = now
	record.UpdatedAt = now
	if len(record.ArtifactPaths) > 0 {
		record.Task.MediaPaths = append([]string(nil), record.ArtifactPaths...)
	}
	if accept != nil {
		record.Task.MCPScoped = true
	}
	record.Task.Status = record.Status
	record.Task.Error = ""
	record.Task.Warning = ""
	record.Task.RetryCount = record.RetryCount
	record.Task.Deliveries = cloneDeliveries(record.Deliveries)
	l.setRecordLocked(id, cloneRecord(record))
	if err := l.saveLocked(); err != nil {
		l.setRecordLocked(id, original)
		return Record{}, err
	}
	return cloneRecord(record), nil
}

// RollbackPreparedRetry restores a retry reservation if queue acceptance fails.
// It refuses to overwrite a record that changed since preparation.
func (l *Ledger) RollbackPreparedRetry(id string, prepared Record, original Record) error {
	if runtime := l.sqliteRuntime(); runtime != nil {
		_, err := runtime.UpdateRuntimeRecord(id, func(current *Record) error {
			if current.Status != StatusPending || current.RetryCount != prepared.RetryCount || !current.UpdatedAt.Equal(prepared.UpdatedAt) {
				return errors.New("retry record changed before rollback")
			}
			*current = cloneRecord(original)
			return nil
		})
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	current, found := l.records[id]
	if !found || current.Status != StatusPending || current.RetryCount != prepared.RetryCount || !current.UpdatedAt.Equal(prepared.UpdatedAt) {
		return errors.New("retry record changed before rollback")
	}
	before := cloneRecord(current)
	restored := cloneRecord(original)
	l.setRecordLocked(id, restored)
	if err := l.saveLocked(); err != nil {
		l.setRecordLocked(id, before)
		return err
	}
	return nil
}

func DedupeKey(task Task) string {
	task = normalizeTaskContract(task, task.Kind == KindGet)
	if task.ProducerID != "" && task.ExternalKey != "" && task.PayloadClass != "" {
		return producerDedupeKey(task.ProducerID, task.ExternalKey, task.PayloadClass)
	}
	switch task.Kind {
	case KindForward:
		if task.ID != "" {
			return "forward:" + task.ID
		}
	case KindGet:
		return "get:" + task.Target.Key() + ":" + NormalizeURL(task.URL)
	case KindTag:
		return "tag:" + task.Target.Key() + ":" + strings.ToLower(strings.TrimSpace(task.Site)) + ":" + strings.TrimSpace(task.Tag) + fmt.Sprintf(":%d", task.Count)
	}
	return ""
}

func NormalizeURL(raw string) string {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return raw
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)
	u.Fragment = ""
	if u.Path == "/" {
		u.Path = ""
	}
	return u.String()
}

func sourceForTask(task Task) string {
	switch task.Kind {
	case KindGet:
		return NormalizeURL(task.URL)
	case KindForward:
		return strings.Join(task.MediaPaths, ",")
	case KindTag:
		return strings.TrimSpace(task.Site) + ":" + strings.TrimSpace(task.Tag)
	default:
		return ""
	}
}

func (l *Ledger) load() error {
	file, err := os.Open(l.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer file.Close()
	loaded := make(map[string]Record)
	err = media.WalkJSONArray(file, func(index int, record Record) error {
		if record.Task.ID != "" && record.Task.ID != record.ID {
			return fmt.Errorf("task ledger %s contains conflicting record and task ids at entry %d; refusing to start so delivery history is not lost", l.path, index)
		}
		if record.ID == "" {
			// Dropping this silently would erase delivery history and could let
			// the same content be published twice after a restart. A record
			// with business content and no id is corruption: stop and keep the
			// file for repair instead of starting with a partial history.
			if recordCarriesHistory(record) {
				return fmt.Errorf("task ledger %s contains a record without an id (%d deliveries, %d artifacts); refusing to start so delivery history is not lost", l.path, len(record.Deliveries), len(record.ArtifactPaths))
			}
			return nil
		}
		if _, exists := loaded[record.ID]; exists {
			return fmt.Errorf("task ledger %s contains a duplicate record id at entry %d; refusing to start so delivery history is not lost", l.path, index)
		}
		loaded[record.ID] = cloneRecord(normalizeRecord(record))
		return nil
	})
	if err != nil {
		return fmt.Errorf("task ledger %s is corrupt (%w); refusing to start rather than overwrite delivery history", l.path, err)
	}
	// Publish only after every entry has passed validation.
	l.records = loaded
	l.rebuildLiveIndexLocked()
	return nil
}

// recordCarriesHistory reports whether a record holds anything worth keeping.
// A structurally empty entry is safe to skip; anything else is not.
func recordCarriesHistory(record Record) bool {
	if record.Status != "" && record.Status != StatusPending {
		return true
	}
	if len(record.Deliveries) > 0 || len(record.ArtifactPaths) > 0 || len(record.Artifacts) > 0 {
		return true
	}
	if strings.TrimSpace(record.Error) != "" || strings.TrimSpace(record.Warning) != "" {
		return true
	}
	if record.RetryCount > 0 || !record.CreatedAt.IsZero() {
		return true
	}
	if strings.TrimSpace(record.Task.URL) != "" || strings.TrimSpace(record.Task.Text) != "" || len(record.Task.MediaPaths) > 0 {
		return true
	}
	return false
}

func (l *Ledger) saveLocked() error {
	if l.saveHook != nil {
		if err := l.saveHook(); err != nil {
			return fmt.Errorf("save aborted before write: %w", err)
		}
	}
	records := make([]Record, 0, len(l.records))
	for _, record := range l.records {
		records = append(records, record)
	}
	sort.Slice(records, func(i, j int) bool { return records[i].CreatedAt.Before(records[j].CreatedAt) })
	data, err := json.Marshal(records)
	if err != nil {
		return err
	}
	return state.AtomicWritePrivateFile(l.path, data)
}

func (l *Ledger) setRecordLocked(id string, record Record) {
	l.records[id] = record
	if l.liveIDs == nil {
		l.liveIDs = make(map[string]struct{})
	}
	if record.Status == StatusCleaned {
		delete(l.liveIDs, id)
	} else {
		l.liveIDs[id] = struct{}{}
	}
}

func (l *Ledger) deleteRecordLocked(id string) {
	delete(l.records, id)
	delete(l.liveIDs, id)
}

func (l *Ledger) rebuildLiveIndexLocked() {
	live := make(map[string]struct{}, len(l.records))
	for id, record := range l.records {
		if record.Status != StatusCleaned {
			live[id] = struct{}{}
		}
	}
	l.liveIDs = live
}

func fingerprintsConflict(existing, incoming Record) bool {
	return existing.RequestFingerprint != "" && incoming.RequestFingerprint != "" && existing.RequestFingerprint != incoming.RequestFingerprint
}

func cloneRecord(record Record) Record {
	record.ExecutionSteps = append([]ExecutionStep(nil), record.ExecutionSteps...)
	record.ArtifactPaths = append([]string(nil), record.ArtifactPaths...)
	record.Artifacts = cloneArtifacts(record.Artifacts)
	record.Task.MediaPaths = append([]string(nil), record.Task.MediaPaths...)
	record.Deliveries = cloneDeliveries(record.Deliveries)
	record.Task.Deliveries = cloneDeliveries(record.Task.Deliveries)
	if record.P3 != nil {
		record.P3 = cloneP3Record(*record.P3)
	}
	return record
}

func normalizeRecord(record Record) Record {
	if record.P3 != nil {
		normalizeP3Record(record.P3)
	}
	record.Task = normalizeTaskContract(record.Task, record.ManagedByTGBot)
	if record.Task.Target.Empty() && !record.Target.Empty() {
		record.Task.Target = record.Target
	}
	snapshot := record.Task
	if record.Status != "" {
		snapshot.Status = record.Status
	}
	record.Task.Deliveries = snapshot.FreezeDeliveries().Deliveries
	if record.DedupeKey == "" {
		record.DedupeKey = DedupeKey(record.Task)
	}
	if record.RequestFingerprint == "" {
		record.RequestFingerprint = requestFingerprint(record.Task)
	}
	record.Deliveries = cloneDeliveries(record.Deliveries)
	if len(record.Deliveries) == 0 {
		// Nested snapshots can already contain durable success, failure or
		// uncertainty. A task-level Done must not overwrite any of them.
		record.Deliveries = cloneDeliveries(record.Task.Deliveries)
		// Active nested rows can be stale acceptance snapshots rather than
		// outcomes. A historical terminal header must not revive that work.
		switch record.Status {
		case StatusDone, StatusCleaned, StatusFailed, StatusCanceled:
			for i := range record.Deliveries {
				if deliveryActive(record.Deliveries[i].Status) {
					record.Deliveries[i].Status = ""
					normalizeDeliveryEvidence(&record.Deliveries[i], record.Status)
				}
			}
		}
	}
	if len(record.Deliveries) == 0 && record.P3 == nil && (snapshot.Status == StatusDone || snapshot.Status == StatusCleaned) {
		// A legacy record may have lost even its target identity. Preserve a
		// required unknown outcome rather than treating an empty route as proof.
		record.Deliveries = []Delivery{{TargetID: "legacy:missing-receipt", Required: true}}
	}
	for i := range record.Deliveries {
		normalizeDeliveryEvidence(&record.Deliveries[i], snapshot.Status)
	}
	record.Task.Deliveries = cloneDeliveries(record.Deliveries)
	record.Artifacts = normalizeArtifacts(record)
	record.ArtifactPaths = artifactPaths(record.Artifacts)
	record.Queue = record.Queue.normalized(time.Now().UTC(), record.Terminal())
	return record
}

// CreateOrGetQueued persists a record with durable pending queue metadata.
// It deliberately performs no network I/O while holding the ledger lock.
func (l *Ledger) CreateOrGetQueued(record Record, now time.Time) (Record, bool, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	record = normalizeRecord(record)
	if record.Queue.Generation == 0 {
		record.Queue.Generation = 1
	}
	record.Queue.State = QueuePending
	record.Queue.ScheduledAt = now
	record.Queue.NextDispatchAt = time.Time{}
	record.Queue.DispatchAttempts = 0
	record.Queue.LastError = ""
	record.Queue.UpdatedAt = now
	return l.CreateOrGet(record)
}

// ScheduleQueue marks a record for immediate or delayed dispatch and advances
// its generation so stale backend messages can be ignored safely.
func (l *Ledger) ScheduleQueue(id string, processAt time.Time, advanceGeneration bool) (Record, error) {
	if processAt.IsZero() {
		processAt = time.Now().UTC()
	}
	return l.Update(id, func(record *Record) {
		if advanceGeneration || record.Queue.Generation == 0 {
			record.Queue.Generation++
			record.Queue.Priority = 0
			record.Queue.PrioritySet = false
			if record.Queue.Generation == 0 {
				record.Queue.Generation = 1
			}
		}
		record.Queue.ExternalID = ""
		record.Queue.LeaseUntil = time.Time{}
		record.Queue.EnqueuedAt = time.Time{}
		record.Queue.StartedAt = time.Time{}
		record.Queue.FinishedAt = time.Time{}
		record.Queue.NextDispatchAt = time.Time{}
		record.Queue.DispatchAttempts = 0
		record.Queue.LastError = ""
		record.Queue.ScheduledAt = processAt.UTC()
		if processAt.After(time.Now().UTC()) {
			record.Queue.State = QueueScheduled
		} else {
			record.Queue.State = QueuePending
		}
		record.Queue.UpdatedAt = time.Now().UTC()
	})
}

// ClaimNextDispatch atomically leases one due record to a dispatcher.
func (l *Ledger) ClaimNextDispatch(now time.Time, lease time.Duration, allowFuture bool) (Record, bool, error) {
	return l.ClaimNextDispatchByPriority(now, lease, allowFuture, nil)
}

func (l *Ledger) ClaimNextDispatchByPriority(now time.Time, lease time.Duration, allowFuture bool, priority func(Task) int) (Record, bool, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if lease <= 0 {
		lease = 30 * time.Second
	}
	if runtime := l.sqliteRuntime(); runtime != nil {
		record, ok, err := runtime.ClaimNextRuntimeRecord(now, lease, allowFuture)
		return cloneRecord(record), ok, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	var chosen Record
	for _, stored := range l.records {
		record := normalizeRecord(stored)
		if record.Terminal() || record.Status == StatusCleanupPending || recordHasDeletingArtifact(record) || record.Queue.State == QueueCompleted || record.Queue.State == QueueBlocked || record.Queue.State == QueueRunning || record.Queue.State == QueueEnqueued {
			continue
		}
		if record.Queue.State == QueueDispatching && record.Queue.LeaseUntil.After(now) {
			continue
		}
		if !allowFuture && !record.Queue.ScheduledAt.IsZero() && record.Queue.ScheduledAt.After(now) {
			continue
		}
		if !record.Queue.NextDispatchAt.IsZero() && record.Queue.NextDispatchAt.After(now) {
			continue
		}
		if priority != nil && !record.Queue.PrioritySet {
			record.Queue.Priority = priority(record.Task)
		}
		if chosen.ID == "" || dispatchPrecedes(record, chosen, now) {
			chosen = record
		}
	}
	if chosen.ID == "" {
		return Record{}, false, nil
	}
	original := cloneRecord(l.records[chosen.ID])
	chosen.Queue.State = QueueDispatching
	// Redis task IDs are unique within one queue. Keep the selected queue
	// stable for the generation if an enqueue acknowledgment is lost.
	chosen.Queue.PrioritySet = true
	chosen.Queue.LeaseUntil = now.Add(lease)
	chosen.Queue.LastError = ""
	chosen.Queue.UpdatedAt = now
	l.setRecordLocked(chosen.ID, cloneRecord(chosen))
	if err := l.saveLocked(); err != nil {
		l.setRecordLocked(chosen.ID, original)
		return Record{}, false, err
	}
	return cloneRecord(chosen), true, nil
}

func dispatchPrecedes(left, right Record, now time.Time) bool {
	ls, rs := left.Queue.ScheduledAt, right.Queue.ScheduledAt
	if ls.IsZero() {
		ls = left.CreatedAt
	}
	if rs.IsZero() {
		rs = right.CreatedAt
	}
	if !ls.After(now) && !rs.After(now) && left.Queue.Priority != right.Queue.Priority {
		return left.Queue.Priority > right.Queue.Priority
	}
	if ls.Equal(rs) {
		if !left.CreatedAt.Equal(right.CreatedAt) {
			return left.CreatedAt.Before(right.CreatedAt)
		}
		return left.ID < right.ID
	}
	return ls.Before(rs)
}

// updateDispatchClaim ignores callbacks after the lease has been replaced, the
// worker has started, or the record has been canceled.
func (l *Ledger) updateDispatchClaim(id string, generation uint64, leaseUntil time.Time, mutate func(*Record)) (Record, error) {
	return l.updateIf(id, func(record Record) bool {
		return record.Queue.Generation == generation && record.Queue.State == QueueDispatching &&
			record.Queue.LeaseUntil.Equal(leaseUntil) && !record.Terminal()
	}, mutate)
}

func (l *Ledger) MarkQueueEnqueued(id, backend, externalID string, generation uint64, leaseUntil, now time.Time) (Record, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	return l.updateDispatchClaim(id, generation, leaseUntil, func(record *Record) {
		record.Queue.State = QueueEnqueued
		record.Queue.Backend = backend
		record.Queue.ExternalID = externalID
		record.Queue.LeaseUntil = time.Time{}
		record.Queue.DispatchAttempts = 0
		record.Queue.NextDispatchAt = time.Time{}
		record.Queue.LastError = ""
		record.Queue.EnqueuedAt = now
		record.Queue.UpdatedAt = now
	})
}

func (l *Ledger) MarkQueueDispatchFailed(id string, generation uint64, leaseUntil time.Time, dispatchErr error, now time.Time) (Record, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	return l.updateDispatchClaim(id, generation, leaseUntil, func(record *Record) {
		record.Queue.State = QueuePending
		record.Queue.LeaseUntil = time.Time{}
		record.Queue.ExternalID = ""
		if dispatchErr != nil {
			// A real backend failure gets persisted exponential backoff. An
			// ambiguous enqueue (nil error in compatibility callers) must stay
			// immediately claimable with the same generation and priority.
			record.Queue.DispatchAttempts++
			record.Queue.NextDispatchAt = now.Add(dispatchBackoff(record.Queue.DispatchAttempts))
			record.Queue.LastError = dispatchErr.Error()
		} else {
			record.Queue.NextDispatchAt = time.Time{}
		}
		record.Queue.UpdatedAt = now
	})
}

func (l *Ledger) MarkQueueRunning(id string, generation uint64, backend string, now time.Time) (Record, bool, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if runtime := l.sqliteRuntime(); runtime != nil {
		accepted := false
		record, err := runtime.UpdateRuntimeRecord(id, func(stored *Record) error {
			record := normalizeRecord(*stored)
			if record.Queue.Generation != generation || record.Terminal() || record.Status == StatusCleanupPending || recordHasDeletingArtifact(record) || record.Queue.State == QueueBlocked || record.Queue.State == QueueRunning || record.Queue.State == QueueCompleted {
				return nil
			}
			record.Queue.Backend = backend
			record.Queue.State = QueueRunning
			record.Queue.StartedAt = now
			record.Queue.LeaseUntil = time.Time{}
			record.Queue.DispatchAttempts = 0
			record.Queue.NextDispatchAt = time.Time{}
			record.Queue.LastError = ""
			record.Queue.UpdatedAt = now
			*stored = record
			accepted = true
			return nil
		})
		return record, accepted, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	stored, ok := l.records[id]
	if !ok {
		return Record{}, false, fmt.Errorf("task ledger record %q not found", id)
	}
	original := cloneRecord(stored)
	record := normalizeRecord(stored)
	if record.Queue.Generation != generation || record.Terminal() || record.Status == StatusCleanupPending || recordHasDeletingArtifact(record) || record.Queue.State == QueueBlocked || record.Queue.State == QueueRunning || record.Queue.State == QueueCompleted {
		return cloneRecord(record), false, nil
	}
	record.Queue.Backend = backend
	record.Queue.State = QueueRunning
	record.Queue.StartedAt = now
	record.Queue.LeaseUntil = time.Time{}
	record.Queue.DispatchAttempts = 0
	record.Queue.NextDispatchAt = time.Time{}
	record.Queue.LastError = ""
	record.Queue.UpdatedAt = now
	l.setRecordLocked(id, cloneRecord(record))
	if err := l.saveLocked(); err != nil {
		l.setRecordLocked(id, original)
		return Record{}, false, err
	}
	return cloneRecord(record), true, nil
}

func (l *Ledger) MarkQueueCompleted(id string, generation uint64, now time.Time) (Record, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	return l.updateIf(id, func(record Record) bool {
		return generation == 0 || record.Queue.Generation == generation
	}, func(record *Record) {
		record.Queue.State = QueueCompleted
		record.Queue.LeaseUntil = time.Time{}
		record.Queue.NextDispatchAt = time.Time{}
		record.Queue.FinishedAt = now
		record.Queue.LastError = ""
		record.Queue.UpdatedAt = now
	})
}

// RecoverQueueOnStartup reconciles ledger state after an unclean shutdown.
// Downloads are safe to enqueue again. Deliveries that were actively uploading
// become uncertain and are blocked to avoid duplicate publication.
func (l *Ledger) RecoverQueueOnStartup(now time.Time) (requeued, blocked int, err error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if runtime := l.sqliteRuntime(); runtime != nil {
		return runtime.RecoverRuntimeQueue(now)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	changed := false
	// Full snapshot: one save covers every record, so a failed save must
	// roll the whole in-memory map back, not just the last mutated record.
	backup := make(map[string]Record, len(l.records))
	for backupID, backupRecord := range l.records {
		backup[backupID] = cloneRecord(backupRecord)
	}
	for id, raw := range l.records {
		record := normalizeRecord(raw)
		if record.Status == StatusCleanupPending || recordHasDeletingArtifact(record) {
			record.Status = StatusCleanupPending
			record.Task.Status = StatusCleanupPending
			record.Queue.State = QueueBlocked
			record.Queue.LeaseUntil = time.Time{}
			record.Queue.DispatchAttempts = 0
			record.Queue.NextDispatchAt = time.Time{}
			record.Queue.LastError = "cleanup interrupted by process restart; janitor must resume"
			record.Queue.UpdatedAt = now
			record.UpdatedAt = now
			l.setRecordLocked(id, cloneRecord(record))
			changed = true
			blocked++
			continue
		}
		if record.Terminal() {
			record.Queue = record.Queue.normalized(now, true)
			if record.Queue.DispatchAttempts != 0 || !record.Queue.NextDispatchAt.IsZero() {
				record.Queue.DispatchAttempts = 0
				record.Queue.NextDispatchAt = time.Time{}
				record.Queue.UpdatedAt = now
				changed = true
			}
			l.setRecordLocked(id, cloneRecord(record))
			continue
		}
		// A historical import has no live target receipt and no approved
		// current-run execution. Never let a restart turn its old sender status
		// into a fresh dispatch.
		if record.IsLegacyImport() {
			record.Queue.State = QueueBlocked
			record.Queue.LeaseUntil = time.Time{}
			record.Queue.DispatchAttempts = 0
			record.Queue.NextDispatchAt = time.Time{}
			record.Queue.LastError = "legacy-imported record requires evidence reconciliation; automatic execution is disabled"
			record.Queue.UpdatedAt = now
			record.UpdatedAt = now
			l.setRecordLocked(id, cloneRecord(record))
			changed = true
			blocked++
			continue
		}
		// A failed GET with no artifacts, target-side attempt or receipt is an
		// exhausted pre-delivery failure, not permission to publish on restart.
		// Older workers could leave its queue stuck at running after returning.
		// During startup that old execution is gone; release ONLY this stale
		// running lease. Preserve the failure and pending target for an explicit
		// operator retry. Scheduled and pending queue entries retain their
		// normal recovery behavior instead of silently losing planned retries.
		if record.FailedBeforeDelivery() &&
			(record.Queue.State == QueueRunning || record.Queue.State == QueueCompleted) {
			if record.Queue.State == QueueRunning {
				record.Queue.State = QueueCompleted
				record.Queue.LeaseUntil = time.Time{}
				record.Queue.FinishedAt = now
				record.Queue.UpdatedAt = now
				record.UpdatedAt = now
				changed = true
			}
			l.setRecordLocked(id, cloneRecord(record))
			continue
		}
		if record.Task.Kind == KindForward && record.Status == StatusUploading && allDeliveriesSucceeded(record.Deliveries) {
			// Crash after every receipt was persisted but before the completion
			// header and cleanup deadline were written: complete it, don't re-run
			// it. The media was already delivered, so a re-run would publish it a
			// second time. This is scoped to collector forwards on purpose: the
			// download (KindGet) and recording recovery behaviour must not change.
			record.Status = StatusDone
			record.Error = ""
			record.Task.Status = StatusDone
			record.Task.Error = ""
			record.Task.Deliveries = cloneDeliveries(record.Deliveries)
			record.ScheduleManagedCleanup(now)
			record.Queue = record.Queue.normalized(now, true)
			// The process restarted, so no execution lease survives: close the
			// queue as completed so the janitor can reclaim after the deadline.
			record.Queue.State = QueueCompleted
			record.Queue.LeaseUntil = time.Time{}
			if record.Queue.FinishedAt.IsZero() {
				record.Queue.FinishedAt = now
			}
			record.UpdatedAt = now
			l.setRecordLocked(id, cloneRecord(record))
			changed = true
			continue
		}
		wasUploading := record.Status == StatusUploading
		// An already-uncertain delivery is an unresolved publish outcome from
		// a previous run: a restart must not silently requeue the task, or a
		// failed re-run would authorize exactly the duplicate publication the
		// uncertainty exists to prevent.
		hasUncertain := false
		for index := range record.Deliveries {
			switch record.Deliveries[index].Status {
			case DeliveryUploading:
				record.Deliveries[index].Status = DeliveryUncertain
				record.Deliveries[index].Error = "process restarted while delivery was in progress"
				record.Deliveries[index].UpdatedAt = now
				wasUploading = true
			case DeliveryUncertain:
				hasUncertain = true
			}
		}
		if wasUploading || hasUncertain {
			if wasUploading {
				record.Status = StatusFailed
				record.Error = "process restarted while delivery was in progress; delivery state is uncertain"
			} else {
				record.Status = StatusFailed
				record.Error = "delivery outcome is uncertain; manual review is required before any retry"
			}
			record.Task.Status = record.Status
			record.Task.Error = record.Error
			record.Task.Deliveries = cloneDeliveries(record.Deliveries)
			record.Queue.State = QueueBlocked
			record.Queue.LastError = record.Error
			record.Queue.LeaseUntil = time.Time{}
			record.Queue.DispatchAttempts = 0
			record.Queue.NextDispatchAt = time.Time{}
			record.Queue.UpdatedAt = now
			blocked++
		} else {
			// Every recovered attempt receives a new generation. Any Redis task
			// retained from the previous process then becomes stale and is ignored
			// by MarkQueueRunning instead of blocking a real re-dispatch through a
			// conflicting Asynq TaskID.
			record.Queue.Generation++
			record.Queue.Priority = 0
			record.Queue.PrioritySet = false
			if record.Queue.Generation == 0 {
				record.Queue.Generation = 1
			}
			record.Status = StatusPending
			record.Error = ""
			record.Task.Status = StatusPending
			record.Task.Error = ""
			record.Queue.State = QueuePending
			record.Queue.ScheduledAt = now
			record.Queue.LeaseUntil = time.Time{}
			record.Queue.ExternalID = ""
			record.Queue.LastError = ""
			record.Queue.UpdatedAt = now
			requeued++
		}
		record.UpdatedAt = now
		l.setRecordLocked(id, cloneRecord(record))
		changed = true
	}
	if changed {
		if saveErr := l.saveLocked(); saveErr != nil {
			l.records = backup
			l.rebuildLiveIndexLocked()
			return 0, 0, saveErr
		}
	}
	return requeued, blocked, nil
}

// PrunePolicy bounds how much task history the ledger keeps.
//
// Zero values disable the corresponding bound, which is why a caller should
// always pass explicit defaults rather than a zero struct.
type PrunePolicy struct {
	// Retention is how long a terminal record is kept before age-based pruning
	// may remove it. Zero disables age-based pruning.
	Retention time.Duration
	// MaxRecords caps the total number of records. Zero disables the cap.
	MaxRecords int
}

// PruneResult reports what one prune pass removed.
type PruneResult struct {
	ByAge      int
	ByMaxCount int
}

// Prune drops terminal records that can never be acted on again.
//
// Without it the ledger grows without bound: every update re-marshals and
// rewrites the whole file, dedupe scans every record, and startup slows down
// forever. Pruning is safe by construction — active, uploading, retryable and
// cleanup_pending records are never candidates, because an operator retry or the
// janitor may still need them, and a record with a live artifact or a pending
// cleanup deadline is kept.
//
// Removing a record also ends its idempotency window, so Retention must stay
// comfortably longer than any producer's retry horizon.
func (l *Ledger) Prune(now time.Time, policy PrunePolicy) (PruneResult, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if policy.Retention <= 0 && policy.MaxRecords <= 0 {
		return PruneResult{}, nil
	}
	if runtime := l.sqliteRuntime(); runtime != nil {
		return pruneRuntimeRecords(runtime, now, policy)
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	result := PruneResult{}
	toRemove := make(map[string]struct{})

	if policy.Retention > 0 {
		for id, record := range l.records {
			if !recordIsCleaning(record) && prunableByAge(record, now, policy) {
				toRemove[id] = struct{}{}
				result.ByAge++
			}
		}
	}

	// The cap is applied to the post-age size and is deliberately stricter than
	// age-based pruning: it may only drop records whose lifecycle is fully
	// closed, oldest first.
	if policy.MaxRecords > 0 {
		remaining := len(l.records) - len(toRemove)
		if excess := remaining - policy.MaxRecords; excess > 0 {
			type candidate struct {
				id  string
				age time.Time
			}
			candidates := make([]candidate, 0, remaining)
			for id, record := range l.records {
				if _, already := toRemove[id]; already {
					continue
				}
				if !recordIsCleaning(record) && prunableByMaxCount(record) {
					candidates = append(candidates, candidate{id: id, age: pruneAgeAnchor(record)})
				}
			}
			sort.Slice(candidates, func(i, j int) bool {
				if candidates[i].age.Equal(candidates[j].age) {
					return candidates[i].id < candidates[j].id
				}
				return candidates[i].age.Before(candidates[j].age)
			})
			for _, item := range candidates {
				if excess <= 0 {
					break
				}
				toRemove[item.id] = struct{}{}
				result.ByMaxCount++
				excess--
			}
		}
	}

	if len(toRemove) == 0 {
		return PruneResult{}, nil
	}

	backup := make(map[string]Record, len(toRemove))
	for id := range toRemove {
		backup[id] = l.records[id]
		l.deleteRecordLocked(id)
	}
	if err := l.saveLocked(); err != nil {
		// Restore the exact previous state so a failed write cannot silently
		// drop history that is still on disk.
		for id, record := range backup {
			l.setRecordLocked(id, record)
		}
		return PruneResult{}, err
	}
	return result, nil
}

func pruneRuntimeRecords(runtime RuntimeStore, now time.Time, policy PrunePolicy) (PruneResult, error) {
	result := PruneResult{}
	var err error
	if policy.Retention > 0 {
		result.ByAge, err = runtime.PruneRuntime(0, now.Add(-policy.Retention), func(r Record) bool { return !recordIsCleaning(r) && prunableByAge(r, now, policy) })
		if err != nil {
			return result, err
		}
	}
	if policy.MaxRecords > 0 {
		result.ByMaxCount, err = runtime.PruneRuntime(policy.MaxRecords, time.Time{}, func(r Record) bool { return !recordIsCleaning(r) && prunableByMaxCount(r) })
	}
	return result, err
}

// pruneAgeAnchor is the timestamp a retention window is measured from. A record
// with no timestamp at all cannot be proven expired.
func pruneAgeAnchor(record Record) time.Time {
	if !record.UpdatedAt.IsZero() {
		return record.UpdatedAt
	}
	return record.CreatedAt
}

// prunableByAge reports whether a terminal record's retention window has
// elapsed.
func prunableByAge(record Record, now time.Time, policy PrunePolicy) bool {
	if !terminalForPrune(record, now) {
		return false
	}
	anchor := pruneAgeAnchor(record)
	if anchor.IsZero() {
		return false
	}
	return !anchor.Add(policy.Retention).After(now)
}

// prunableByMaxCount is the strictest rule: the size cap may only drop a record
// whose lifecycle is fully closed and that no external producer is still
// tracking. cleaned is that state, and bot-owned ownership means no producer
// holds a file-disposition expectation for it.
// requiresLongTermRetention reports whether a record holds business history,
// unverified/uncertain receipts, pending/manual collections, or dedup identity
// that must never be dropped by age or max-count pruning.
func requiresLongTermRetention(record Record) bool {
	if record.UncertainDeliveryCount() > 0 || record.HasPendingCollection() {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(record.Task.ProducerID), "legacy-tiktok-sqlite") {
		return true
	}
	isTikTok := strings.EqualFold(strings.TrimSpace(record.Task.Source.Site), "tiktok") ||
		strings.HasPrefix(strings.ToLower(strings.TrimSpace(record.Source)), "tiktok:")
	for _, d := range record.Deliveries {
		if d.Platform == PlatformBilibili {
			if deliveryComplete(d.Status) && !d.VerifiedBilibiliReceipt() {
				return true
			}
			if strings.EqualFold(strings.TrimSpace(d.CollectionStatus), "MANUAL") {
				return true
			}
		}
		if isTikTok && d.Platform == PlatformBilibili && strings.TrimSpace(d.ExternalID) == "" {
			return true
		}
		if d.Platform != PlatformTelegram && strings.TrimSpace(d.ExternalID) != "" {
			return true
		}
	}
	return false
}

func prunableByMaxCount(record Record) bool {
	record = normalizeRecord(record)
	if requiresLongTermRetention(record) || record.queueExecutionActive(time.Now().UTC()) {
		return false
	}
	if record.Status != StatusCleaned {
		return false
	}
	return record.EffectiveSourceOwnership() == SourceOwnedByTGBot
}

// terminalForPrune reports whether a record is at rest and no longer needed.
//
// cleaned is the only state that proves both that delivery finished and that the
// artifact was reclaimed, so it is always removable unless it holds long-term
// business history or reconciliation state. done/failed records are
// only removable once the retention window has closed, and even then a
// bot-owned artifact that has not been reclaimed keeps the record alive: the
// ledger holds the only pointer to that file, so dropping the record would leak
// it forever. Producer-owned files are never deleted by the control plane, so
// the record is not their only pointer.
//
// Retryability outranks age for every owner: a failed record that still carries
// an artifact, media path or text can be retried by the operator or the producer,
// and the ledger entry is what a retry is built from. Pruning it would not just
// lose history, it would destroy the only handle on a delivery that is still
// recoverable, so an old-but-retryable record is kept.
func terminalForPrune(record Record, now time.Time) bool {
	record = normalizeRecord(record)
	// Losing unknown completion history or business evidence would free its
	// dedupe key and make a later producer submission look new.
	if requiresLongTermRetention(record) || record.queueExecutionActive(now) {
		return false
	}
	switch record.Status {
	case StatusCleaned:
		return true
	case StatusDone, StatusFailed:
		// The retention window doubles as the operator's retry horizon, so an
		// open window always keeps the record.
		if !record.CleanupAfter.IsZero() && record.CleanupAfter.After(now) {
			return false
		}
		if record.Retryable(now) {
			return false
		}
		if record.EffectiveSourceOwnership() == SourceOwnedByTGBot {
			return len(record.ArtifactPaths) == 0
		}
		return true
	default:
		// pending / downloading / uploading / cleanup_pending are all still
		// actionable.
		return false
	}
}

// AbandonDelivery records that an operator gave up on one target.
//
// The decision is stored durably on the delivery (Delivery.Abandon) so the
// janitor can later tell a deliberately released dependency apart from any
// other skipped outcome. It refuses on purpose:
//   - delivered targets (rewriting real delivery history),
//   - uploads in flight or of unknown outcome: the platform may already hold
//     the media, so only the worker's own outcome may settle those — marking
//     them skipped here would fake certainty and could delete the only
//     evidence of a duplicate,
//   - targets the route never selected (there is nothing to give up),
//   - recording (P3) records, which settle through their own retention flow,
//   - tasks that are still downloading or uploading.
//
// The original failure reason stays in delivery.Error; the abandon reason
// lives in the audit record. Artifacts are never touched here.
func (l *Ledger) AbandonDelivery(id, targetID, operator, reason string, now time.Time) (Record, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	targetID = strings.TrimSpace(targetID)
	if targetID == "" {
		return Record{}, errors.New("target is required")
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "abandoned by operator"
	}
	operator = strings.TrimSpace(operator)
	if operator == "" {
		operator = "unknown-operator"
	}
	if runtime := l.sqliteRuntime(); runtime != nil {
		return runtime.UpdateRuntimeRecord(id, func(stored *Record) error {
			record := normalizeRecord(*stored)
			if err := ensureNotCleaningLocked(record, StatusFailed); err != nil {
				return err
			}
			if record.Status == StatusCleaned {
				return fmt.Errorf("task %s is already cleaned", id)
			}
			if record.P3 != nil {
				return fmt.Errorf("task %s is a recording; it settles through retention, not manual abandon", id)
			}
			if record.Status == StatusDownloading || record.Status == StatusUploading {
				return fmt.Errorf("task %s is %s; deliveries cannot be abandoned while it runs", id, record.Status)
			}
			matched := false
			for index := range record.Deliveries {
				delivery := &record.Deliveries[index]
				if delivery.TargetID != targetID && delivery.ID() != targetID {
					continue
				}
				switch delivery.Status {
				case DeliveryDone, DeliverySuccess:
					return fmt.Errorf("target %s already delivered; it cannot be abandoned", targetID)
				case DeliveryUploading:
					return fmt.Errorf("target %s is uploading; its outcome must settle first", targetID)
				case DeliveryUncertain:
					return fmt.Errorf("target %s has an uncertain outcome; the media is the only evidence and cannot be abandoned", targetID)
				case DeliveryUnselected, DeliveryUnconfigured:
					return fmt.Errorf("target %s was never selected by the route; there is nothing to abandon", targetID)
				}
				if delivery.Abandon != nil {
					return fmt.Errorf("target %s was already abandoned at %s", targetID, delivery.Abandon.At.UTC().Format(time.RFC3339))
				}
				if strings.TrimSpace(delivery.Error) == "" {
					delivery.Error = reason
				}
				delivery.Status = DeliverySkipped
				delivery.Abandon = &DeliveryAbandon{At: now, By: operator, Reason: reason}
				delivery.LeaseID = ""
				delivery.LeaseUntil = time.Time{}
				delivery.UpdatedAt = now
				matched = true
			}
			if !matched {
				return fmt.Errorf("target %s not found on task %s", targetID, id)
			}
			record.Warning = "target " + targetID + " abandoned by operator"
			record.UpdatedAt = now
			record.Task.Deliveries = cloneDeliveries(record.Deliveries)
			record.Task.Warning = record.Warning
			record.Task.UpdatedAt = now
			*stored = record
			return nil
		})
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	stored, found := l.records[id]
	if !found {
		return Record{}, fmt.Errorf("task ledger record %q not found", id)
	}
	// Transaction snapshot: if the save below fails, the in-memory record is
	// rolled back to exactly this state so memory can never run ahead of the
	// durable ledger.
	original := cloneRecord(stored)
	record := normalizeRecord(stored)
	if err := ensureNotCleaningLocked(record, StatusFailed); err != nil {
		return cloneRecord(record), err
	}
	if record.Status == StatusCleaned {
		return cloneRecord(record), fmt.Errorf("task %s is already cleaned", id)
	}
	if record.P3 != nil {
		return cloneRecord(record), fmt.Errorf("task %s is a recording; it settles through retention, not manual abandon", id)
	}
	if record.Status == StatusDownloading || record.Status == StatusUploading {
		return cloneRecord(record), fmt.Errorf("task %s is %s; deliveries cannot be abandoned while it runs", id, record.Status)
	}
	matched := false
	for index := range record.Deliveries {
		delivery := &record.Deliveries[index]
		if delivery.TargetID != targetID && delivery.ID() != targetID {
			continue
		}
		switch delivery.Status {
		case DeliveryDone, DeliverySuccess:
			return cloneRecord(record), fmt.Errorf("target %s already delivered; it cannot be abandoned", targetID)
		case DeliveryUploading:
			return cloneRecord(record), fmt.Errorf("target %s is uploading; its outcome must settle first", targetID)
		case DeliveryUncertain:
			return cloneRecord(record), fmt.Errorf("target %s has an uncertain outcome; the media is the only evidence and cannot be abandoned", targetID)
		case DeliveryUnselected, DeliveryUnconfigured:
			return cloneRecord(record), fmt.Errorf("target %s was never selected by the route; there is nothing to abandon", targetID)
		}
		if delivery.Abandon != nil {
			return cloneRecord(record), fmt.Errorf("target %s was already abandoned at %s", targetID, delivery.Abandon.At.UTC().Format(time.RFC3339))
		}
		// Preserve the original failure reason; the operator's decision and
		// reason live in the dedicated audit record.
		if strings.TrimSpace(delivery.Error) == "" {
			delivery.Error = reason
		}
		delivery.Status = DeliverySkipped
		delivery.Abandon = &DeliveryAbandon{At: now, By: operator, Reason: reason}
		delivery.LeaseID = ""
		delivery.LeaseUntil = time.Time{}
		delivery.UpdatedAt = now
		matched = true
	}
	if !matched {
		return cloneRecord(record), fmt.Errorf("target %s not found on task %s", targetID, id)
	}
	record.Warning = "target " + targetID + " abandoned by operator"
	record.UpdatedAt = now
	record.Task.Deliveries = cloneDeliveries(record.Deliveries)
	record.Task.Warning = record.Warning
	record.Task.UpdatedAt = now
	l.setRecordLocked(id, cloneRecord(record))
	if err := l.saveLocked(); err != nil {
		l.setRecordLocked(id, original)
		return Record{}, err
	}
	return cloneRecord(record), nil
}

// ReleaseMedia makes this record's artifacts reclaimable, without deleting
// them.
//
// Deletion stays with the janitor, which re-checks ownership, path
// containment, shared references, symlinks and retention. This function only
// decides that the operator took responsibility, and it refuses unless the
// final cleanup gate would actually pass — a "release" that the janitor would
// ignore is a lie, so it is rejected here instead:
//   - a task that is still pending, downloading or uploading, or that still
//     holds a valid execution lease, cannot release (a worker may be using
//     the bytes right now),
//   - an upload in flight or of unknown outcome can never be released,
//   - a target still waiting or failed must be abandoned first,
//   - at least one delivery must carry a persisted success receipt: media
//     whose every target failed or was skipped is kept by default,
//   - every remaining target must be either delivered, never selected, or
//     carry a persisted operator abandon — a bare "skipped" (cancellation,
//     retention expiry) is not a release,
//   - only artifacts tgbot owns may be released.
func (l *Ledger) ReleaseMedia(id string, now time.Time) (Record, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if runtime := l.sqliteRuntime(); runtime != nil {
		return runtime.UpdateRuntimeRecord(id, func(stored *Record) error {
			record := normalizeRecord(*stored)
			if recordHasDeletingArtifact(record) {
				return fmt.Errorf("%w: janitor deletion is already in progress", ErrTaskBeingCleaned)
			}
			if len(record.ArtifactPaths) == 0 {
				return fmt.Errorf("task %s has no recorded artifact", id)
			}
			if !record.ManagedByTGBot {
				return fmt.Errorf("task %s artifacts are not owned by tgbot", id)
			}
			if record.Status == StatusCleaned {
				return fmt.Errorf("task %s is already cleaned", id)
			}
			if record.Status == StatusCleanupPending {
				return nil
			}
			switch record.Status {
			case StatusDone, StatusFailed, StatusCanceled:
			default:
				return fmt.Errorf("task %s is %s; media can only be released once processing has settled", id, record.Status)
			}
			if record.queueExecutionActive(now) {
				return fmt.Errorf("task %s still has an active execution lease; a worker may be using the media", id)
			}
			if record.UncertainDeliveryCount() > 0 {
				return fmt.Errorf("task %s has an uncertain delivery; the media is the only evidence", id)
			}
			if record.PendingDeliveryCount() > 0 {
				return fmt.Errorf("task %s still has a pending delivery; abandon it first", id)
			}
			if record.FailedDeliveryCount() > 0 {
				return fmt.Errorf("task %s still has a failed delivery; abandon it first", id)
			}
			if record.SuccessfulDeliveryCount() == 0 {
				return fmt.Errorf("task %s has no successful delivery; media without any success receipt is kept by default", id)
			}
			if bare := record.BareSkippedTargets(); len(bare) > 0 {
				return fmt.Errorf("task %s has skipped targets without an explicit operator abandon (%s); abandon them explicitly first", id, strings.Join(bare, ", "))
			}
			if !record.RequiredDeliveriesSettled() {
				return fmt.Errorf("task %s has an unfinished required delivery", id)
			}
			record.Status = StatusCleanupPending
			record.CleanupAfter = now
			record.Warning = "media released by operator"
			record.UpdatedAt = now
			record.Task.Status = record.Status
			record.Task.Warning = record.Warning
			record.Task.UpdatedAt = now
			*stored = record
			return nil
		})
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	stored, found := l.records[id]
	if !found {
		return Record{}, fmt.Errorf("task ledger record %q not found", id)
	}
	original := cloneRecord(stored)
	record := normalizeRecord(stored)
	if recordHasDeletingArtifact(record) {
		return cloneRecord(record), fmt.Errorf("%w: janitor deletion is already in progress", ErrTaskBeingCleaned)
	}
	if len(record.ArtifactPaths) == 0 {
		return cloneRecord(record), fmt.Errorf("task %s has no recorded artifact", id)
	}
	if !record.ManagedByTGBot {
		return cloneRecord(record), fmt.Errorf("task %s artifacts are not owned by tgbot", id)
	}
	if record.Status == StatusCleaned {
		return cloneRecord(record), fmt.Errorf("task %s is already cleaned", id)
	}
	if record.Status == StatusCleanupPending {
		// Idempotent: the release was already approved and the janitor owns
		// the deletion from here.
		return cloneRecord(record), nil
	}
	switch record.Status {
	case StatusDone, StatusFailed, StatusCanceled:
	default:
		return cloneRecord(record), fmt.Errorf("task %s is %s; media can only be released once processing has settled", id, record.Status)
	}
	if record.queueExecutionActive(now) {
		return cloneRecord(record), fmt.Errorf("task %s still has an active execution lease; a worker may be using the media", id)
	}
	if record.UncertainDeliveryCount() > 0 {
		return cloneRecord(record), fmt.Errorf("task %s has an uncertain delivery; the media is the only evidence", id)
	}
	if record.PendingDeliveryCount() > 0 {
		return cloneRecord(record), fmt.Errorf("task %s still has a pending delivery; abandon it first", id)
	}
	if record.FailedDeliveryCount() > 0 {
		return cloneRecord(record), fmt.Errorf("task %s still has a failed delivery; abandon it first", id)
	}
	if record.SuccessfulDeliveryCount() == 0 {
		return cloneRecord(record), fmt.Errorf("task %s has no successful delivery; media without any success receipt is kept by default", id)
	}
	if bare := record.BareSkippedTargets(); len(bare) > 0 {
		return cloneRecord(record), fmt.Errorf("task %s has skipped targets without an explicit operator abandon (%s); abandon them explicitly first", id, strings.Join(bare, ", "))
	}
	if !record.RequiredDeliveriesSettled() {
		return cloneRecord(record), fmt.Errorf("task %s has an unfinished required delivery", id)
	}
	record.Status = StatusCleanupPending
	record.CleanupAfter = now
	record.Warning = "media released by operator"
	record.UpdatedAt = now
	record.Task.Status = record.Status
	record.Task.Warning = record.Warning
	record.Task.UpdatedAt = now
	l.setRecordLocked(id, cloneRecord(record))
	if err := l.saveLocked(); err != nil {
		l.setRecordLocked(id, original)
		return Record{}, err
	}
	return cloneRecord(record), nil
}

// conflictingCleanupReferenceLocked reports a human-readable conflict when the
// given (normalized) record references an artifact that another live record
// currently has in the deleting state — by equal path or by containment in
// either direction. The caller holds the ledger lock, so the check is
// serialized against the cleanup transition: this is the reference side of
// the "establish reference vs. approve deletion" mutex.
func (l *Ledger) conflictingCleanupReferenceLocked(record Record) string {
	deleting := make(map[string]string, 4)
	collect := func(other Record) {
		if other.ID == record.ID || other.Status == StatusCleaned {
			return
		}
		for _, artifact := range other.Artifacts {
			if artifact.State == ArtifactDeleting && artifact.Path != "" {
				deleting[filepath.Clean(artifact.Path)] = other.ID
			}
		}
	}
	if l.liveIDs != nil {
		for otherID := range l.liveIDs {
			if otherID == record.ID {
				continue
			}
			if other, ok := l.records[otherID]; ok {
				collect(other)
			}
		}
	} else {
		for _, other := range l.records {
			collect(other)
		}
	}
	if len(deleting) == 0 {
		return ""
	}
	for _, artifact := range record.Artifacts {
		path := filepath.Clean(artifact.Path)
		for deletingPath, owner := range deleting {
			if path == deletingPath || pathContains(path, deletingPath) || pathContains(deletingPath, path) {
				return fmt.Sprintf("%s (cleanup of task %s in progress)", path, owner)
			}
		}
	}
	return ""
}

// guardReferencesDuringCleanup refuses writes whose record grew a reference
// to media another record is currently deleting. It runs inside the ledger
// write paths that can add or change artifact references, under the lock.
func (l *Ledger) guardReferencesDuringCleanup(record Record) error {
	if conflicting := l.conflictingCleanupReferenceLocked(record); conflicting != "" {
		return fmt.Errorf("%w: artifact %s cannot be referenced while it is being reclaimed", ErrTaskBeingCleaned, conflicting)
	}
	return nil
}

// liveReferenceLocked reports a conflict when another live (non-cleaned)
// record references any of the record's artifact paths — the janitor side of
// the "establish reference vs. approve deletion" mutex, evaluated under the
// ledger lock inside BeginCleanup. Identity matching (hard links under a
// different path) stays with the janitor's snapshot pre-check and the
// deletion-time guard; this locked check closes the ledger-level race that a
// pre-cleanup snapshot cannot see.
func (l *Ledger) liveReferenceLocked(record Record) string {
	if shared, owner, referenced := sharedPathAndOwnerInLive(l.records, l.liveIDs, record.ID, record.ArtifactPaths); referenced {
		return fmt.Sprintf("%s (referenced by task %s)", shared, owner)
	}
	return ""
}

// ArtifactSharedWithLiveRecord reports a live (non-cleaned) record that still
// references any of paths. It is the completion-side counterpart of the
// janitor's reference guard: a shared file must not receive a cleanup deadline
// merely because this task finished publishing it.
func (l *Ledger) ArtifactSharedWithLiveRecord(id string, paths []string) (string, bool) {
	if l == nil {
		return "", false
	}
	if runtime := l.sqliteRuntime(); runtime != nil {
		shared, referenced, err := runtime.RuntimeArtifactSharedWithLiveRecord(id, paths)
		if err != nil {
			log.Printf("sqlite task ledger: shared-artifact lookup failed: %v", err)
			return "", true
		}
		return shared, referenced
	}
	l.mu.RLock()
	defer l.mu.RUnlock()
	shared, _, referenced := sharedPathAndOwnerInLive(l.records, l.liveIDs, id, paths)
	return shared, referenced
}

func sharedPathInRecords(records map[string]Record, id string, paths []string) (string, bool) {
	shared, _, referenced := sharedPathAndOwnerInLive(records, nil, id, paths)
	return shared, referenced
}

func sharedPathAndOwnerInLive(records map[string]Record, liveIDs map[string]struct{}, id string, paths []string) (string, string, bool) {
	mine := make([]string, 0, len(paths))
	for _, raw := range paths {
		clean := filepath.Clean(strings.TrimSpace(raw))
		if clean != "" && clean != "." {
			mine = append(mine, clean)
		}
	}
	if len(mine) == 0 {
		return "", "", false
	}
	matchRecord := func(other Record) (string, bool) {
		if other.ID == id || other.Status == StatusCleaned {
			return "", false
		}
		if len(other.ArtifactPaths) == 0 && len(other.Task.MediaPaths) == 0 {
			return "", false
		}
		// ArtifactPaths is the canonical set, but a legacy record can still
		// carry only Task.MediaPaths before its next write normalizes it.
		if matched, ok := matchSharedPaths(mine, other.ArtifactPaths); ok {
			return matched, true
		}
		if matched, ok := matchSharedPaths(mine, other.Task.MediaPaths); ok {
			return matched, true
		}
		return "", false
	}
	if liveIDs != nil {
		for otherID := range liveIDs {
			if otherID == id {
				continue
			}
			other, ok := records[otherID]
			if !ok {
				continue
			}
			if matched, found := matchRecord(other); found {
				return matched, other.ID, true
			}
		}
		return "", "", false
	}
	for _, other := range records {
		if matched, found := matchRecord(other); found {
			return matched, other.ID, true
		}
	}
	return "", "", false
}

func matchSharedPaths(mine, candidateRefs []string) (string, bool) {
	for _, ref := range candidateRefs {
		clean := filepath.Clean(strings.TrimSpace(ref))
		if clean == "" || clean == "." {
			continue
		}
		for _, minePath := range mine {
			if sameFileIdentity(minePath, clean) || pathContains(minePath, clean) || pathContains(clean, minePath) {
				return clean, true
			}
		}
	}
	return "", false
}

func referencingRecordID(records map[string]Record, id, path string) string {
	target := filepath.Clean(strings.TrimSpace(path))
	if target == "" || target == "." {
		return ""
	}
	matchRefs := func(refs []string) bool {
		for _, ref := range refs {
			clean := filepath.Clean(strings.TrimSpace(ref))
			if clean != "" && clean != "." && (clean == target || pathContains(clean, target) || pathContains(target, clean)) {
				return true
			}
		}
		return false
	}
	for _, other := range records {
		if other.ID == id || other.Status == StatusCleaned {
			continue
		}
		if len(other.ArtifactPaths) == 0 && len(other.Task.MediaPaths) == 0 {
			continue
		}
		if matchRefs(other.ArtifactPaths) || matchRefs(other.Task.MediaPaths) {
			return other.ID
		}
	}
	return ""
}

// BeginCleanup atomically re-validates cleanup eligibility and the absence of
// live cross-record references, then transitions the artifacts to the
// deleting state — all under the ledger lock. It is the mutex point between
// "establish a reference" and "approve deletion": a concurrent reference
// either lands before this transition (which is then refused) or after it
// (in which case the write paths refuse the reference), never in between.
// A false `began` with nil error means the record quietly lost eligibility or
// gained a reference; the janitor simply skips it this round.
func (l *Ledger) BeginCleanup(id string, now time.Time) (bool, error) {
	_, began, err := l.beginCleanupRecord(id, now)
	return began, err
}

func (l *Ledger) beginCleanupRecord(id string, now time.Time) (Record, bool, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if runtime := l.sqliteRuntime(); runtime != nil {
		return runtime.BeginRuntimeCleanup(id, now)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	stored, found := l.records[id]
	if !found {
		return Record{}, false, fmt.Errorf("task ledger record %q not found", id)
	}
	original := cloneRecord(stored)
	record := normalizeRecord(stored)
	if !eligibleForCleanup(record, now) {
		return record, false, nil
	}
	// A live cross-record reference is a normal, retriable condition (the
	// janitor skips quietly this round), not a fault: the same media may
	// legitimately be shared for a while.
	if conflicting := l.liveReferenceLocked(record); conflicting != "" {
		return record, false, nil
	}
	record.Status = StatusCleanupPending
	record.ResourceSnapshot = captureResourceSnapshot(record.ArtifactPaths)
	record.Error = ""
	// The backoff only gates eligibility; clear it so a failed retry
	// schedules a fresh window from its own attempt number.
	record.NextCleanupAt = time.Time{}
	record.TransitionArtifacts(record.ArtifactPaths, ArtifactDeleting, "cleanup_started", "retention_expired", now)
	l.setRecordLocked(id, cloneRecord(record))
	if err := l.saveLocked(); err != nil {
		l.setRecordLocked(id, original)
		return Record{}, false, err
	}
	return cloneRecord(record), true, nil
}

func (l *Ledger) finishCleanupRecord(claim Record, mutate func(*Record)) (Record, error) {
	if runtime := l.sqliteRuntime(); runtime != nil {
		return runtime.FinishRuntimeCleanup(claim.ID, claim.Queue.Generation, func(stored *Record) error {
			record := normalizeRecord(*stored)
			mutate(&record)
			record = normalizeRecord(record)
			record.UpdatedAt = time.Now().UTC()
			record.Task.Status = record.Status
			record.Task.Error = record.Error
			record.Task.UpdatedAt = record.UpdatedAt
			*stored = record
			return nil
		})
	}
	return l.Update(claim.ID, mutate)
}

var ErrActionRevision = errors.New("task revision changed")

// ResolveIf changes only the approved frozen evidence. Never release artifacts,
// schedule work, or synthesize a platform receipt from a manual observation.
func (l *Ledger) ResolveIf(id, target, decision string, accept func(Record) bool) (Record, error) {
	matched := false
	v, err := l.updateIf(id, func(r Record) bool {
		if accept == nil || !accept(cloneRecord(r)) {
			return false
		}
		switch decision {
		case "acknowledge":
			matched = target == "" && !r.AlertAcknowledged && r.UncertainDeliveryCount() == 0
		case "sent", "not_sent":
			for _, d := range r.Deliveries {
				if d.TargetID == target && target != "" {
					if matched || d.Status != DeliveryUncertain {
						matched = false
						return false
					}
					matched = true
				}
			}
		}
		return matched
	}, func(r *Record) {
		if decision == "acknowledge" {
			r.AlertAcknowledged = true
			return
		}
		for i := range r.Deliveries {
			d := &r.Deliveries[i]
			if d.TargetID != target {
				continue
			}
			d.Error = ""
			d.UpdatedAt = time.Now().UTC()
			d.ManualDecision = decision
			if decision == "sent" {
				d.Status = DeliveryDone
			} else {
				d.Status = DeliveryFailed
			}
		}
		r.Status, r.Warning = DeliveryOutcome(r.Deliveries)
		r.Error = ""
	})
	if err == nil && !matched {
		return Record{}, ErrActionRevision
	}
	return v, err
}
