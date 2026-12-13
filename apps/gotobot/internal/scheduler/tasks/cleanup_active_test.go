package tasks

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// newCleaningLedger seeds a due managed record and opens its cleanup window,
// returning the artifact path. The record is left in the deleting state so
// tests can prove every other write path is locked out.
func newCleaningLedger(t *testing.T) (*Ledger, string, string) {
	t.Helper()
	root := t.TempDir()
	ledger, err := NewLedger(filepath.Join(root, "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	artifact := filepath.Join(root, "cleaning.mp4")
	if err := os.WriteFile(artifact, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	task := Task{ID: "cleaning-owner", Kind: KindGet, URL: "https://example.test/clean", Target: Target{Kind: PeerChannel, ID: 1}}
	if _, _, err := ledger.CreateOrGet(RecordForTask(task, "telegram", true)); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Update("cleaning-owner", func(record *Record) {
		record.Status = StatusDone
		record.ManagedByTGBot = true
		record.ArtifactPaths = []string{artifact}
		record.CleanupAfter = time.Now().UTC().Add(-time.Minute)
		record.Deliveries = []Delivery{successDelivery("legacy:telegram", true)}
	}); err != nil {
		t.Fatal(err)
	}
	if began, err := ledger.BeginCleanup("cleaning-owner", time.Now().UTC()); err != nil || !began {
		t.Fatalf("BeginCleanup: began=%t err=%v", began, err)
	}
	return ledger, root, artifact
}

// TestUpdateActiveRefusesReferenceDuringCleanup pins P0-A: the worker-facing
// write path must not be able to create a reference to media that another
// record is deleting.
func TestUpdateActiveRefusesReferenceDuringCleanup(t *testing.T) {
	ledger, root, artifact := newCleaningLedger(t)
	task := Task{ID: "active-sharer", Kind: KindGet, URL: "https://example.test/as", Target: Target{Kind: PeerChannel, ID: 2}}
	if _, _, err := ledger.CreateOrGet(RecordForTask(task, "telegram", true)); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Update("active-sharer", func(record *Record) {
		record.Status = StatusUploading
		record.ManagedByTGBot = true
	}); err != nil {
		t.Fatal(err)
	}

	if _, _, err := ledger.UpdateActive("active-sharer", func(record *Record) {
		record.ArtifactPaths = append(record.ArtifactPaths, artifact)
	}); err == nil {
		t.Fatal("UpdateActive must refuse a reference to media mid-cleanup")
	}
	sharer := mustRecord(t, ledger, "active-sharer")
	for _, path := range sharer.ArtifactPaths {
		if path == artifact {
			t.Fatal("the refused reference must not remain on the record")
		}
	}

	// The janitor must still be able to finish its legal deletion, and the
	// media must be gone afterwards.
	janitor := NewJanitor(ledger, root, time.Minute)
	if err := janitor.CleanExpired(time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(artifact); !os.IsNotExist(err) {
		t.Fatal("janitor should complete the approved cleanup")
	}
}

// TestUpdateActiveCannotReactivateCleaningRecord pins the other half: a
// record whose artifacts are being deleted must not be flipped back to an
// active status by a stale worker callback.
func TestUpdateActiveCannotReactivateCleaningRecord(t *testing.T) {
	ledger, root, artifact := newCleaningLedger(t)
	for _, status := range []Status{StatusUploading, StatusPending, StatusDownloading, StatusDone, StatusFailed, StatusCleaned} {
		if _, _, err := ledger.UpdateActive("cleaning-owner", func(record *Record) {
			record.Status = status
		}); err == nil {
			t.Fatalf("reactivating a cleaning record as %s must be refused", status)
		}
	}
	record := mustRecord(t, ledger, "cleaning-owner")
	if record.Status != StatusCleanupPending {
		t.Fatalf("status = %s, want cleanup_pending", record.Status)
	}
	janitor := NewJanitor(ledger, root, time.Minute)
	if err := janitor.CleanExpired(time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(artifact); !os.IsNotExist(err) {
		t.Fatal("janitor must still complete the cleanup")
	}
	if cleaned := mustRecord(t, ledger, "cleaning-owner"); cleaned.Status != StatusCleaned {
		t.Fatalf("status = %s, want cleaned", cleaned.Status)
	}
}

// TestUpdateCannotReactivateCleaningRecord covers the generic write path while
// keeping the janitor's own completion writes legal.
func TestUpdateCannotReactivateCleaningRecord(t *testing.T) {
	ledger, root, artifact := newCleaningLedger(t)
	if _, err := ledger.Update("cleaning-owner", func(record *Record) {
		record.Status = StatusPending
	}); err == nil {
		t.Fatal("Update must refuse to reactivate a cleaning record")
	}
	if record := mustRecord(t, ledger, "cleaning-owner"); record.Status != StatusCleanupPending {
		t.Fatalf("status = %s, want cleanup_pending", record.Status)
	}
	// The janitor's failure path keeps cleanup_pending and its success path
	// sets cleaned; both must remain legal.
	janitor := NewJanitor(ledger, root, time.Minute)
	if err := janitor.CleanExpired(time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(artifact); !os.IsNotExist(err) {
		t.Fatal("janitor must complete the cleanup")
	}
}

// TestCancelRefusesCleaningRecord pins the same rule on cancel: hijacking a
// cleanup into "canceled" would strand the artifact.
func TestCancelRefusesCleaningRecord(t *testing.T) {
	ledger, _, _ := newCleaningLedger(t)
	if _, err := ledger.Cancel("cleaning-owner", time.Now().UTC()); err == nil {
		t.Fatal("cancel must refuse a record whose artifacts are being cleaned")
	}
}

// TestClaimNextDispatchSkipsCleaningRecord pins the dispatcher: a record
// waiting for cleanup must not be re-dispatched into a new run.
func TestClaimNextDispatchSkipsCleaningRecord(t *testing.T) {
	ledger, _, _ := newCleaningLedger(t)
	if _, found, err := ledger.ClaimNextDispatch(time.Now().UTC(), time.Minute, false); err != nil {
		t.Fatal(err)
	} else if found {
		t.Fatal("a cleaning record must not be dispatched")
	}
}

// TestRecoverQueueKeepsCleaningRecord pins restart behavior: the record comes
// back as cleanup_pending (never pending), stays blocked, and the janitor can
// still finish the deletion.
func TestRecoverQueueKeepsCleaningRecord(t *testing.T) {
	_, root, artifact := newCleaningLedger(t)
	path := filepath.Join(root, "task-ledger.json")
	reopened, err := NewLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	requeued, blocked, err := reopened.RecoverQueueOnStartup(time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if requeued != 0 {
		t.Fatalf("requeued = %d, want 0 for a record that was being cleaned", requeued)
	}
	_ = blocked
	record := mustRecord(t, reopened, "cleaning-owner")
	if record.Status != StatusCleanupPending {
		t.Fatalf("status after restart = %s, want cleanup_pending (janitor must be able to finish)", record.Status)
	}
	if record.Queue.State != QueueBlocked {
		t.Fatalf("queue = %s, want blocked", record.Queue.State)
	}
	janitor := NewJanitor(reopened, root, time.Minute)
	if err := janitor.CleanExpired(time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(artifact); !os.IsNotExist(err) {
		t.Fatal("the janitor must finish the interrupted cleanup after a restart")
	}
}

// TestErrTaskBeingCleanedIsDistinguishable keeps the error class machine
// checkable for the worker.
func TestErrTaskBeingCleanedIsDistinguishable(t *testing.T) {
	ledger, _, _ := newCleaningLedger(t)
	_, _, err := ledger.UpdateActive("cleaning-owner", func(record *Record) {
		record.Status = StatusUploading
	})
	if !errors.Is(err, ErrTaskBeingCleaned) {
		t.Fatalf("error = %v, want ErrTaskBeingCleaned", err)
	}
}
