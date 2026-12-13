package tasks

import (
	"context"
	"errors"
	"time"
)

// RuntimeStore is the narrow durable boundary used by a SQLite-backed Ledger.
// The tasks package owns business rules; an implementation owns transactional
// persistence and cross-record SQL predicates. Implementations must treat
// normalized task/delivery/artifact/queue columns as authoritative and may use
// payload_json only as a per-record compatibility envelope for fields that do
// not participate in scheduling, receipts, or cleanup authorization.
type RuntimeStore interface {
	CreateOrGetRuntimeRecord(Record) (Record, bool, error)
	CreateOrGetAndAcceptRuntimeRecord(Record, func(Task) error) (Record, bool, error)
	GetRuntimeRecord(string) (Record, bool, error)
	ListRuntimeRecords() ([]Record, error)
	WalkRuntimeRecords(context.Context, func(Record) bool) error
	WalkRuntimeCollectionRecords(context.Context, func(Record) bool) error
	UpdateRuntimeRecord(string, func(*Record) error) (Record, error)
	ClaimNextRuntimeRecord(time.Time, time.Duration, bool) (Record, bool, error)
	RecoverRuntimeQueue(time.Time) (requeued, blocked int, err error)
	BeginRuntimeCleanup(string, time.Time) (Record, bool, error)
	FinishRuntimeCleanup(string, uint64, func(*Record) error) (Record, error)
	ListRuntimeCleanupCandidates(time.Time, time.Time, string, int) ([]Record, error)
	RuntimeArtifactSharedWithLiveRecord(string, []string) (string, bool, error)
	RuntimeRecordCount() (int, error)
	PruneRuntime(int, time.Time, func(Record) bool) (int, error)
	RecordingPage(string) ([]string, error)
}

// NewSQLiteLedger preserves the existing *Ledger API while replacing the JSON
// file/map persistence engine with a transactional RuntimeStore. It intentionally
// does not preload records into memory.
func NewSQLiteLedger(store RuntimeStore) (*Ledger, error) {
	if store == nil {
		return nil, errors.New("sqlite task runtime store is required")
	}
	return &Ledger{runtime: store}, nil
}

func (l *Ledger) sqliteRuntime() RuntimeStore {
	if l == nil {
		return nil
	}
	return l.runtime
}
