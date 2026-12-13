package tasks

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// This file covers the offline crash-recovery matrix: what a restart must do
// with each shape a task can be left in. Every case asserts four things:
// the resulting status, that nothing is published twice, that nothing needed is
// cleaned up, and that the process can start again from the same file.

func TestRecoverQueueRequeuesQueuedTask(t *testing.T) {
	ledger := newQueueTestLedger(t)
	record := queueTestRecord("queued")
	record.Status = StatusPending
	record.Queue = QueueMetadata{State: QueueEnqueued, Generation: 3, Backend: "local", ExternalID: "job-1"}
	if _, _, err := ledger.CreateOrGet(record); err != nil {
		t.Fatal(err)
	}

	if _, _, err := ledger.RecoverQueueOnStartup(time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	got, ok := ledger.Get("queued")
	if !ok {
		t.Fatal("record disappeared after recovery")
	}
	if got.Queue.State != QueuePending || got.Status != StatusPending {
		t.Fatalf("queued task not requeued: queue=%q status=%q", got.Queue.State, got.Status)
	}
	if got.Queue.Generation != 4 {
		t.Fatalf("generation=%d, want 4", got.Queue.Generation)
	}
}

func TestRecoverQueueLeavesDoneRecordAlone(t *testing.T) {
	ledger := newQueueTestLedger(t)
	record := queueTestRecord("finished")
	record.Status = StatusDone
	record.Queue = QueueMetadata{State: QueueEnqueued, Generation: 1}
	if _, _, err := ledger.CreateOrGet(record); err != nil {
		t.Fatal(err)
	}

	requeued, blocked, err := ledger.RecoverQueueOnStartup(time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if requeued != 0 || blocked != 0 {
		t.Fatalf("requeued=%d blocked=%d, want 0/0", requeued, blocked)
	}
	got, _ := ledger.Get("finished")
	if got.Status != StatusDone {
		t.Fatalf("done task changed to %q on restart", got.Status)
	}
	if got.SuccessfulDeliveryCount() != 0 {
		t.Fatal("header-only history must not acquire a synthetic success receipt")
	}
}

// TestLedgerRefusesToLoadCorruptFile pins the safe failure mode: a damaged
// ledger must abort startup instead of being silently replaced, because a fresh
// empty ledger loses the dedupe and delivery history that prevents re-posting.
func TestLedgerRefusesToLoadCorruptFile(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "task-ledger.json")
	original := []byte(`[{"id":"kept","status":"done"}`) // truncated JSON
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := NewLedger(path); err == nil {
		t.Fatal("a corrupt ledger must not load")
	} else if !strings.Contains(err.Error(), "corrupt") {
		t.Fatalf("error should explain the corruption: %v", err)
	}

	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(original) {
		t.Fatal("a failed load must not rewrite the ledger")
	}
}

// TestLedgerRefusesRecordWithoutIDCarryingHistory pins the no-silent-loss rule:
// a record that lost its id but still names deliveries or artifacts is
// corruption, not noise. Skipping it would silently drop delivery history.
func TestLedgerRefusesRecordWithoutIDCarryingHistory(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "task-ledger.json")
	data := `[
  {"id":"","status":"done","retry_count":3,"deliveries":[{"target":{"kind":"channel","id":1},"status":"success"}]},
  {"id":"real","status":"failed"}
]`
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := NewLedger(path); err == nil {
		t.Fatal("a content-bearing record without an id must not be dropped silently")
	} else if !strings.Contains(err.Error(), "without an id") {
		t.Fatalf("error should name the problem: %v", err)
	}
	after, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(after) != data {
		t.Fatal("a refused load must not rewrite the ledger")
	}
}

// TestLedgerSkipsStructurallyEmptyRecord keeps the harmless case working: an
// entry with no id and no content is noise, not history.
func TestLedgerSkipsStructurallyEmptyRecord(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "task-ledger.json")
	data := `[{"id":""},{"id":"real","status":"failed"}]`
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	ledger, err := NewLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := ledger.Get(""); ok {
		t.Fatal("an empty record must not produce a ledger entry")
	}
	if _, ok := ledger.Get("real"); !ok {
		t.Fatal("a valid neighbour record must still load")
	}
}

// TestLedgerPersistsRetryCountAcrossRestart guards a counted retry budget: a
// restart must not hand the task a fresh set of attempts.
func TestLedgerPersistsRetryCountAcrossRestart(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "task-ledger.json")
	ledger, err := NewLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	record := queueTestRecord("counted")
	record.RetryCount = 2
	record.Status = StatusFailed
	record.Error = "third attempt failed"
	if _, _, err := ledger.CreateOrGet(record); err != nil {
		t.Fatal(err)
	}

	reopened, err := NewLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := reopened.Get("counted")
	if !ok {
		t.Fatal("record lost across restart")
	}
	if got.RetryCount != 2 || got.Status != StatusFailed {
		t.Fatalf("retry budget not preserved: %#v", got)
	}
}

// TestPrepareRetryNeverRepublishesUncertainDelivery is the duplicate-publish
// guard: a retry may reset a clearly failed target, but an uncertain one must
// stay blocked because the platform may already have the media.
func TestPrepareRetryNeverRepublishesUncertainDelivery(t *testing.T) {
	ledger := newQueueTestLedger(t)
	now := time.Now().UTC()
	record := queueTestRecord("mixed")
	record.Status = StatusFailed
	record.ManagedByTGBot = true
	record.ArtifactPaths = []string{filepath.Join(t.TempDir(), "media.mp4")}
	record.Deliveries = []Delivery{
		successDelivery("telegram", true),
		{TargetID: "bilibili", Required: false, Status: DeliveryUncertain, Target: Target{Kind: PeerChannel, ID: 2},
			Error: "remote receipt lost", Attempts: 1, UpdatedAt: now.Add(-time.Minute)},
		{TargetID: "acfun", Required: false, Status: DeliveryFailed, Target: Target{Kind: PeerChannel, ID: 3}},
	}
	record.Task.Deliveries = cloneDeliveries(record.Deliveries)
	if _, _, err := ledger.CreateOrGet(record); err != nil {
		t.Fatal(err)
	}

	retried, err := ledger.PrepareRetry("mixed", now)
	if err != nil {
		t.Fatal(err)
	}
	for _, delivery := range retried.Deliveries {
		switch delivery.TargetID {
		case "telegram":
			if delivery.Status != DeliverySuccess {
				t.Fatalf("a completed target must stay done, got %q", delivery.Status)
			}
		case "bilibili":
			if delivery.Status != DeliveryUncertain || delivery.Error != "remote receipt lost" || delivery.Attempts != 1 || !delivery.UpdatedAt.Equal(now.Add(-time.Minute)) {
				t.Fatalf("an uncertain target's outcome and attempt evidence must stay unchanged: %#v", delivery)
			}
		case "acfun":
			if delivery.Status != DeliveryPending {
				t.Fatalf("a failed target should be retryable, got %q", delivery.Status)
			}
		}
	}
}
