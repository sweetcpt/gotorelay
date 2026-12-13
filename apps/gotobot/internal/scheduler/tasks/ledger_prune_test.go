package tasks

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// seedPruneRecord creates a record and applies mutate to it. Ledger.Update
// always stamps UpdatedAt with the current time, so age is controlled separately
// through backdateRecord.
func seedPruneRecord(t *testing.T, ledger *Ledger, id string, mutate func(*Record)) {
	t.Helper()
	task := Task{ID: id, Kind: KindGet, URL: "https://example.test/" + id, Target: Target{Kind: PeerChannel, ID: 1}}
	if _, _, err := ledger.CreateOrGet(RecordForTask(task, "telegram", true)); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Update(id, func(record *Record) {
		mutate(record)
	}); err != nil {
		t.Fatal(err)
	}
}

// backdateRecord rewrites a stored record's timestamps and persists them, so a
// retention window can be tested without waiting for wall-clock time.
func backdateRecord(t *testing.T, ledger *Ledger, id string, updated time.Time) {
	t.Helper()
	ledger.mu.Lock()
	defer ledger.mu.Unlock()
	record, ok := ledger.records[id]
	if !ok {
		t.Fatalf("record %q not found", id)
	}
	record.CreatedAt = updated
	record.UpdatedAt = updated
	ledger.records[id] = record
	if err := ledger.saveLocked(); err != nil {
		t.Fatal(err)
	}
}

func newPruneLedger(t *testing.T) (*Ledger, string) {
	t.Helper()
	root := t.TempDir()
	ledger, err := NewLedger(filepath.Join(root, "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	return ledger, root
}

// TestPruneKeepsRecordsThatAreStillActionable is the central safety guarantee:
// pruning must never remove a record that a retry, the janitor or an in-flight
// delivery still depends on.
func TestPruneKeepsRecordsThatAreStillActionable(t *testing.T) {
	ledger, root := newPruneLedger(t)
	now := time.Now().UTC()
	artifact := filepath.Join(root, "retained.mp4")
	if err := os.WriteFile(artifact, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Still being worked on.
	seedPruneRecord(t, ledger, "active", func(record *Record) { record.Status = StatusPending })
	seedPruneRecord(t, ledger, "uploading", func(record *Record) {
		record.Status = StatusUploading
		record.Deliveries = []Delivery{{TargetID: "t", Platform: PlatformTelegram, Required: true, Status: DeliveryUploading}}
	})
	// Failed but still retryable: a bot-owned artifact is retained.
	seedPruneRecord(t, ledger, "retryable-failed", func(record *Record) {
		record.Status = StatusFailed
		record.ManagedByTGBot = true
		record.ArtifactPaths = []string{artifact}
		record.CleanupAfter = now.Add(24 * time.Hour)
		record.Deliveries = []Delivery{{TargetID: "t", Platform: PlatformTelegram, Required: true, Status: DeliveryFailed}}
	})
	// Mid-cleanup: the janitor still owes a deletion.
	seedPruneRecord(t, ledger, "cleanup-pending", func(record *Record) {
		record.Status = StatusCleanupPending
		record.ManagedByTGBot = true
		record.ArtifactPaths = []string{artifact}
		record.CleanupAfter = now.Add(-time.Hour)
	})
	// Done, but the artifact has not been reclaimed yet, so the janitor still
	// needs the ledger entry to find the file.
	seedPruneRecord(t, ledger, "awaiting-cleanup", func(record *Record) {
		record.Status = StatusDone
		record.ManagedByTGBot = true
		record.ArtifactPaths = []string{artifact}
		record.CleanupAfter = now.Add(48 * time.Hour)
	})

	// Prune far in the future so only the safety rules can be holding records
	// back, not the retention window.
	result, err := ledger.Prune(now.Add(365*24*time.Hour), PrunePolicy{Retention: time.Hour, MaxRecords: 1})
	if err != nil {
		t.Fatal(err)
	}
	if result.ByAge != 0 || result.ByMaxCount != 0 {
		t.Fatalf("prune removed actionable records: %#v", result)
	}
	for _, id := range []string{"active", "uploading", "retryable-failed", "cleanup-pending", "awaiting-cleanup"} {
		if _, found := ledger.Get(id); !found {
			t.Fatalf("record %q was pruned while still actionable", id)
		}
	}
}

// TestPruneRemovesOnlyExpiredTerminalRecords covers the age rule in both
// directions: inside the window nothing goes, past it the record goes.
func TestPruneRemovesOnlyExpiredTerminalRecords(t *testing.T) {
	ledger, _ := newPruneLedger(t)
	now := time.Now().UTC()

	seedPruneRecord(t, ledger, "cleaned-old", func(record *Record) { record.Status = StatusCleaned })
	backdateRecord(t, ledger, "cleaned-old", now.Add(-48*time.Hour))
	seedPruneRecord(t, ledger, "cleaned-recent", func(record *Record) { record.Status = StatusCleaned })
	backdateRecord(t, ledger, "cleaned-recent", now.Add(-time.Hour))
	seedPruneRecord(t, ledger, "pending-old", func(record *Record) { record.Status = StatusPending })
	backdateRecord(t, ledger, "pending-old", now.Add(-72*time.Hour))

	// Inside the window: even the oldest record is not old enough yet.
	early, err := ledger.Prune(now.Add(-47*time.Hour), PrunePolicy{Retention: 24 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if early.ByAge != 0 {
		t.Fatalf("records were pruned before their retention window closed: %#v", early)
	}

	result, err := ledger.Prune(now, PrunePolicy{Retention: 24 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if result.ByAge != 1 {
		t.Fatalf("by age = %d, want 1", result.ByAge)
	}
	if _, found := ledger.Get("cleaned-old"); found {
		t.Fatal("an expired cleaned record survived pruning")
	}
	if _, found := ledger.Get("cleaned-recent"); !found {
		t.Fatal("a cleaned record inside its retention window was pruned")
	}
	if _, found := ledger.Get("pending-old"); !found {
		t.Fatal("an active record was pruned because it was old")
	}
}

// TestPruneSizeCapOnlyDropsClosedRecords pins the stricter rule for the size
// cap: it may drop closed bot-owned records, oldest first, and nothing else.
func TestPruneSizeCapOnlyDropsClosedRecords(t *testing.T) {
	ledger, _ := newPruneLedger(t)
	now := time.Now().UTC()

	seedPruneRecord(t, ledger, "closed-oldest", func(record *Record) { record.Status = StatusCleaned })
	backdateRecord(t, ledger, "closed-oldest", now.Add(-72*time.Hour))
	seedPruneRecord(t, ledger, "closed-middle", func(record *Record) { record.Status = StatusCleaned })
	backdateRecord(t, ledger, "closed-middle", now.Add(-48*time.Hour))
	seedPruneRecord(t, ledger, "closed-newest", func(record *Record) { record.Status = StatusCleaned })
	backdateRecord(t, ledger, "closed-newest", now.Add(-24*time.Hour))
	seedPruneRecord(t, ledger, "still-active", func(record *Record) { record.Status = StatusPending })
	backdateRecord(t, ledger, "still-active", now.Add(-96*time.Hour))

	// Age pruning is disabled, so only the cap can act.
	result, err := ledger.Prune(now, PrunePolicy{MaxRecords: 2})
	if err != nil {
		t.Fatal(err)
	}
	if result.ByMaxCount != 2 || result.ByAge != 0 {
		t.Fatalf("prune result = %#v, want 2 removed by the cap", result)
	}
	for _, id := range []string{"closed-oldest", "closed-middle"} {
		if _, found := ledger.Get(id); found {
			t.Fatalf("oldest closed record %q survived the cap", id)
		}
	}
	for _, id := range []string{"closed-newest", "still-active"} {
		if _, found := ledger.Get(id); !found {
			t.Fatalf("record %q was removed but is newer or still active", id)
		}
	}
}

// TestPruneSizeCapSparesExternallyOwnedRecords keeps a producer's record alive
// while the producer may still be polling for a file disposition.
func TestPruneSizeCapSparesExternallyOwnedRecords(t *testing.T) {
	ledger, _ := newPruneLedger(t)
	now := time.Now().UTC()

	seedPruneRecord(t, ledger, "cap-bot", func(record *Record) { record.Status = StatusCleaned })
	seedPruneRecord(t, ledger, "cap-external", func(record *Record) {
		record.Status = StatusCleaned
		record.ManagedByTGBot = false
		record.Task.SourceOwnership = SourceOwnedExternal
	})

	result, err := ledger.Prune(now, PrunePolicy{MaxRecords: 1})
	if err != nil {
		t.Fatal(err)
	}
	if result.ByMaxCount != 1 {
		t.Fatalf("by max count = %d, want 1", result.ByMaxCount)
	}
	if _, found := ledger.Get("cap-external"); !found {
		t.Fatal("the size cap must not drop an externally owned record")
	}
}

// TestPruneKeepsIdempotencyInsideTheWindowAndReleasesItAfter proves the
// idempotency contract survives pruning: a producer resubmitting the same
// external key dedupes while the record exists, and only becomes a new task
// after the retention window has closed and the record is gone.
func TestPruneKeepsIdempotencyInsideTheWindowAndReleasesItAfter(t *testing.T) {
	ledger, _ := newPruneLedger(t)
	now := time.Now().UTC()

	producerTask := Task{
		ID:              "producer-1",
		Kind:            KindForward,
		Target:          Target{Kind: PeerChannel, ID: 1},
		Text:            "caption",
		ProducerID:      "idol-monitor",
		ExternalKey:     "post-42",
		PayloadClass:    PayloadText,
		SourceOwnership: SourceOwnedExternal,
	}
	if _, existing, err := ledger.CreateOrGet(RecordForTask(producerTask, "api", false)); err != nil || existing {
		t.Fatalf("first submit: existing=%t err=%v", existing, err)
	}
	if _, err := ledger.Update("producer-1", func(record *Record) { record.Status = StatusDone }); err != nil {
		t.Fatal(err)
	}

	duplicate := RecordForTask(producerTask, "api", false)
	duplicate.ID = "producer-1-again"
	if _, existing, err := ledger.CreateOrGet(duplicate); err != nil || !existing {
		t.Fatalf("inside the retention window the same external key must dedupe: existing=%t err=%v", existing, err)
	}

	// Not old enough yet: the record must survive so idempotency still holds.
	early, err := ledger.Prune(now.Add(-time.Minute), PrunePolicy{Retention: 24 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if early.ByAge != 0 {
		t.Fatalf("record was pruned inside its idempotency window: %#v", early)
	}
	if _, found := ledger.Get("producer-1"); !found {
		t.Fatal("record disappeared inside its idempotency window")
	}

	result, err := ledger.Prune(now.Add(48*time.Hour), PrunePolicy{Retention: 24 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if result.ByAge != 1 {
		t.Fatalf("by age = %d, want 1", result.ByAge)
	}
	if _, found := ledger.Get("producer-1"); found {
		t.Fatal("expired terminal record survived pruning")
	}

	// Once pruned, the same external key is a genuinely new task.
	if _, existing, err := ledger.CreateOrGet(RecordForTask(producerTask, "api", false)); err != nil || existing {
		t.Fatalf("after pruning the same external key must be accepted as new: existing=%t err=%v", existing, err)
	}
}

// TestPruneKeepsOldRetryableExternalFailure pins the interaction between the age
// rule and the retry contract: a producer-owned failure that still carries a
// retry payload is retryable no matter how old it is, so pruning it would turn a
// recoverable delivery into an unrecoverable one and silently break the
// producer's retry.
func TestPruneKeepsOldRetryableExternalFailure(t *testing.T) {
	ledger, _ := newPruneLedger(t)
	now := time.Now().UTC()

	seedPruneRecord(t, ledger, "external-retryable", func(record *Record) {
		record.Status = StatusFailed
		record.ManagedByTGBot = false
		record.Task.SourceOwnership = SourceOwnedExternal
		record.Deliveries = []Delivery{{TargetID: "t", Platform: PlatformTelegram, Required: true, Status: DeliveryFailed}}
		record.Task.MediaPaths = []string{"retained.mp4"}
	})
	// Well past the retention window: age alone would have removed it.
	backdateRecord(t, ledger, "external-retryable", now.Add(-60*24*time.Hour))

	stored, found := ledger.Get("external-retryable")
	if !found {
		t.Fatal("seed record is missing")
	}
	if !stored.Retryable(now) {
		t.Fatalf("fixture is not retryable: %#v", stored)
	}

	result, err := ledger.Prune(now, PrunePolicy{Retention: 30 * 24 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if result.ByAge != 0 || result.ByMaxCount != 0 {
		t.Fatalf("prune removed a retryable external failure: %#v", result)
	}
	if _, found := ledger.Get("external-retryable"); !found {
		t.Fatal("a retryable external failure was pruned after its retention window closed")
	}
}

// TestPruneCanRemoveOldExternalFailureWithoutRetryPayload is the converse: once
// the producer-owned record has nothing left to retry with, age pruning may
// reclaim it.
func TestPruneCanRemoveOldExternalFailureWithoutRetryPayload(t *testing.T) {
	ledger, _ := newPruneLedger(t)
	now := time.Now().UTC()

	seedPruneRecord(t, ledger, "external-empty", func(record *Record) {
		record.Status = StatusFailed
		record.ManagedByTGBot = false
		record.Task.SourceOwnership = SourceOwnedExternal
		record.Deliveries = []Delivery{{TargetID: "t", Platform: PlatformTelegram, Required: true, Status: DeliveryFailed}}
	})
	backdateRecord(t, ledger, "external-empty", now.Add(-60*24*time.Hour))

	stored, found := ledger.Get("external-empty")
	if !found {
		t.Fatal("seed record is missing")
	}
	if stored.Retryable(now) {
		t.Fatalf("fixture must not be retryable: %#v", stored)
	}

	result, err := ledger.Prune(now, PrunePolicy{Retention: 30 * 24 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if result.ByAge != 1 {
		t.Fatalf("by age = %d, want 1", result.ByAge)
	}
	if _, found := ledger.Get("external-empty"); found {
		t.Fatal("an expired external failure with no retry payload survived pruning")
	}
}

// TestPruneBoundsLedgerGrowth exercises the long-running behaviour the change
// exists for: thousands of terminal records are bounded, the survivors are the
// newest, and the ledger still round-trips through disk.
//
// The fixture is written in a single pass on purpose: seeding thousands of
// records through Update would rewrite the whole JSON file each time, which is
// exactly the quadratic cost pruning is meant to contain.
func TestPruneBoundsLedgerGrowth(t *testing.T) {
	now := time.Now().UTC()
	const total = 3000

	records := make([]Record, 0, total)
	for i := 0; i < total; i++ {
		id := fmt.Sprintf("bulk-%04d", i)
		task := Task{ID: id, Kind: KindGet, URL: "https://example.test/" + id, Target: Target{Kind: PeerChannel, ID: 1}}
		record := RecordForTask(task, "telegram", true)
		record.Status = StatusCleaned
		stamp := now.Add(-time.Duration(total-i) * time.Minute)
		record.CreatedAt = stamp
		record.UpdatedAt = stamp
		records = append(records, record)
	}
	encoded, err := json.MarshalIndent(records, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "task-ledger.json")
	if err := os.WriteFile(path, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	ledger, err := NewLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(ledger.Records()); got != total {
		t.Fatalf("seeded records = %d, want %d", got, total)
	}

	// Cap only: age pruning is left off so the assertion is unambiguous.
	result, err := ledger.Prune(now, PrunePolicy{MaxRecords: 500})
	if err != nil {
		t.Fatal(err)
	}
	if result.ByMaxCount != total-500 {
		t.Fatalf("by max count = %d, want %d", result.ByMaxCount, total-500)
	}
	remaining := ledger.Records()
	if len(remaining) != 500 {
		t.Fatalf("records after prune = %d, want 500", len(remaining))
	}
	// The survivors must be the newest ones.
	for _, record := range remaining {
		if record.ID < fmt.Sprintf("bulk-%04d", total-500) {
			t.Fatalf("pruning kept an older record: %s", record.ID)
		}
	}

	// The pruned ledger must still load and stay bounded.
	stored, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var decoded []Record
	if err := json.Unmarshal(stored, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded) != 500 {
		t.Fatalf("stored records = %d, want 500", len(decoded))
	}
	reloaded, err := NewLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(reloaded.Records()); got != 500 {
		t.Fatalf("reloaded records = %d, want 500", got)
	}
}

// TestPruneIsDisabledByAZeroPolicy keeps the default behaviour explicit: an
// unconfigured ledger never drops anything.
func TestPruneIsDisabledByAZeroPolicy(t *testing.T) {
	ledger, _ := newPruneLedger(t)
	seedPruneRecord(t, ledger, "untouched", func(record *Record) { record.Status = StatusCleaned })
	backdateRecord(t, ledger, "untouched", time.Now().UTC().Add(-10*365*24*time.Hour))

	result, err := ledger.Prune(time.Now().UTC(), PrunePolicy{})
	if err != nil {
		t.Fatal(err)
	}
	if result.ByAge != 0 || result.ByMaxCount != 0 {
		t.Fatalf("a zero policy pruned records: %#v", result)
	}
	if _, found := ledger.Get("untouched"); !found {
		t.Fatal("a zero policy must not remove any record")
	}
}
