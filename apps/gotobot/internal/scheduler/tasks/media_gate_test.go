package tasks

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// abandonOK is a helper that abandons a target and fails the test on error.
func abandonOK(t *testing.T, ledger *Ledger, id, targetID, operator, reason string, now time.Time) Record {
	t.Helper()
	record, err := ledger.AbandonDelivery(id, targetID, operator, reason, now)
	if err != nil {
		t.Fatalf("abandon %s: %v", targetID, err)
	}
	return record
}

// newGateTask seeds a managed task with the given delivery statuses and a
// real artifact file so janitor tests can prove media survival.
func newGateTask(t *testing.T, ledger *Ledger, root, id string, status Status, cleanupAfter time.Time, deliveries []Delivery) string {
	t.Helper()
	artifact := filepath.Join(root, id+".mp4")
	if err := os.WriteFile(artifact, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	task := Task{ID: id, Kind: KindGet, URL: "https://example.test/" + id, Target: Target{Kind: PeerChannel, ID: 1}}
	if _, _, err := ledger.CreateOrGet(RecordForTask(task, "telegram", true)); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Update(id, func(record *Record) {
		record.Status = status
		record.ManagedByTGBot = true
		record.ArtifactPaths = []string{artifact}
		record.CleanupAfter = cleanupAfter
		record.Deliveries = deliveries
	}); err != nil {
		t.Fatal(err)
	}
	return artifact
}

// successDelivery models a completed upload with persisted attempt evidence.
// Tests of historical bare completion flags must construct those flags directly.
func successDelivery(id string, required bool) Delivery {
	return Delivery{
		TargetID: id, Required: required, Status: DeliverySuccess,
		Target: Target{Kind: PeerChannel, ID: 1}, Attempts: 1,
		UpdatedAt: time.Date(2026, 7, 19, 3, 0, 0, 0, time.UTC),
	}
}

// --- P0-A: uploads in flight and unknown outcomes can never be abandoned ---

func TestAbandonRefusesUploadingAndUncertainDelivery(t *testing.T) {
	root := t.TempDir()
	ledger, err := NewLedger(filepath.Join(root, "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()

	for _, tc := range []struct {
		name   string
		status DeliveryStatus
	}{
		{"uploading", DeliveryUploading},
		{"uncertain", DeliveryUncertain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := "gate-" + tc.name
			artifact := newGateTask(t, ledger, root, id, StatusUploading, time.Time{}, []Delivery{
				successDelivery("telegram", true),
				{TargetID: "bilibili", Required: false, Status: tc.status, Target: Target{Kind: PeerChannel, ID: 2}},
			})
			if _, err := ledger.AbandonDelivery(id, "bilibili", "tester", "channel retired", now); err == nil {
				t.Fatalf("abandoning a %s delivery must be refused", tc.status)
			}
			record, _ := ledger.Get(id)
			for _, delivery := range record.Deliveries {
				if delivery.TargetID == "bilibili" && delivery.Status != tc.status {
					t.Fatalf("refused abandon changed the delivery status to %s", delivery.Status)
				}
			}
			// The full release path must stay closed as well.
			if _, err := ledger.ReleaseMedia(id, now); err == nil {
				t.Fatal("release must be refused while a delivery is in flight or uncertain")
			}
			if _, err := os.Stat(artifact); err != nil {
				t.Fatalf("media must survive: %v", err)
			}
		})
	}
}

// TestAbandonDoesNotOverwriteFailureReason pins P0-A requirement 5: the
// original failure reason stays in delivery.Error; the operator decision and
// reason live in the dedicated audit record.
func TestAbandonDoesNotOverwriteFailureReason(t *testing.T) {
	root := t.TempDir()
	ledger, err := NewLedger(filepath.Join(root, "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	newGateTask(t, ledger, root, "keep-error", StatusFailed, time.Time{}, []Delivery{
		successDelivery("telegram", true),
		{TargetID: "bilibili", Required: false, Status: DeliveryFailed, Error: "upload timeout after 3 attempts", Target: Target{Kind: PeerChannel, ID: 2}},
	})

	abandonOK(t, ledger, "keep-error", "bilibili", "tester", "channel retired", now)
	record, _ := ledger.Get("keep-error")
	for _, delivery := range record.Deliveries {
		if delivery.TargetID != "bilibili" {
			continue
		}
		if delivery.Status != DeliverySkipped {
			t.Fatalf("status = %s, want skipped", delivery.Status)
		}
		if delivery.Error != "upload timeout after 3 attempts" {
			t.Fatalf("original failure reason was overwritten: %q", delivery.Error)
		}
		if delivery.Abandon == nil {
			t.Fatal("abandon audit record is missing")
		}
		if delivery.Abandon.Reason != "channel retired" || delivery.Abandon.By != "tester" {
			t.Fatalf("abandon audit = %#v", delivery.Abandon)
		}
	}
}

// TestReleaseRefusesActiveTask pins P0-A requirement 2/3: media cannot be
// released while the task itself may still be running, and the status/queue
// check happens under the ledger lock with the write.
func TestReleaseRefusesActiveTask(t *testing.T) {
	root := t.TempDir()
	ledger, err := NewLedger(filepath.Join(root, "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for _, tc := range []struct {
		name   string
		status Status
	}{
		{"pending", StatusPending},
		{"downloading", StatusDownloading},
		{"uploading", StatusUploading},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := "active-" + tc.name
			newGateTask(t, ledger, root, id, tc.status, time.Time{}, []Delivery{
				successDelivery("telegram", true),
				{TargetID: "bilibili", Required: false, Status: DeliverySkipped, Target: Target{Kind: PeerChannel, ID: 2}},
			})
			if _, err := ledger.ReleaseMedia(id, now); err == nil {
				t.Fatalf("release must be refused while the task is %s", tc.status)
			}
		})
	}
}

// --- P0-B: no success receipt, no release, no auto deletion ---

func TestReleaseRequiresSuccessReceipt(t *testing.T) {
	root := t.TempDir()
	ledger, err := NewLedger(filepath.Join(root, "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()

	t.Run("all failed then abandoned", func(t *testing.T) {
		id := "nosuccess-all-failed"
		artifact := newGateTask(t, ledger, root, id, StatusFailed, time.Time{}, []Delivery{
			{TargetID: "telegram", Required: true, Status: DeliveryFailed, Target: Target{Kind: PeerChannel, ID: 1}},
			{TargetID: "bilibili", Required: false, Status: DeliveryFailed, Target: Target{Kind: PeerChannel, ID: 2}},
		})
		abandonOK(t, ledger, id, "telegram", "tester", "gave up", now)
		abandonOK(t, ledger, id, "bilibili", "tester", "gave up", now)
		if _, err := ledger.ReleaseMedia(id, now); err == nil {
			t.Fatal("media with zero success receipts must not be releasable, even when every failure was abandoned")
		}
		if _, err := os.Stat(artifact); err != nil {
			t.Fatalf("media must survive: %v", err)
		}
		if eligibleForCleanup(mustRecord(t, ledger, id), now.Add(time.Hour)) {
			t.Fatal("janitor must never treat an abandoned-only artifact as disposable")
		}
	})

	t.Run("all skipped without abandon", func(t *testing.T) {
		id := "nosuccess-all-skipped"
		artifact := newGateTask(t, ledger, root, id, StatusCanceled, time.Time{}, []Delivery{
			{TargetID: "telegram", Required: true, Status: DeliverySkipped, Error: "canceled by operator", Target: Target{Kind: PeerChannel, ID: 1}},
		})
		if _, err := ledger.ReleaseMedia(id, now); err == nil {
			t.Fatal("bare skipped targets must not satisfy the release gate")
		}
		if _, err := os.Stat(artifact); err != nil {
			t.Fatalf("media must survive: %v", err)
		}
	})

	t.Run("zero deliveries", func(t *testing.T) {
		// A task without any frozen delivery (empty target) has no receipt
		// at all; its artifact is kept.
		id := "nosuccess-zero"
		artifact := filepath.Join(root, id+".mp4")
		if err := os.WriteFile(artifact, []byte("video"), 0o600); err != nil {
			t.Fatal(err)
		}
		task := Task{ID: id, Kind: KindGet, URL: "https://example.test/" + id}
		if _, _, err := ledger.CreateOrGet(RecordForTask(task, "telegram", true)); err != nil {
			t.Fatal(err)
		}
		if _, err := ledger.Update(id, func(record *Record) {
			record.Status = StatusDone
			record.ManagedByTGBot = true
			record.ArtifactPaths = []string{artifact}
			record.CleanupAfter = now.Add(-time.Minute)
			record.Deliveries = nil
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := ledger.ReleaseMedia(id, now); err == nil {
			t.Fatal("media without any delivery receipt must not be releasable")
		}
		if _, err := os.Stat(artifact); err != nil {
			t.Fatalf("media must survive: %v", err)
		}
	})

	t.Run("one success plus explicit abandons releases", func(t *testing.T) {
		id := "success-plus-abandons"
		artifact := newGateTask(t, ledger, root, id, StatusDone, time.Time{}, []Delivery{
			successDelivery("telegram", true),
			{TargetID: "bilibili", Required: false, Status: DeliveryFailed, Target: Target{Kind: PeerChannel, ID: 2}},
			{TargetID: "acfun", Required: false, Status: DeliveryPending, Target: Target{Kind: PeerChannel, ID: 3}},
		})
		if _, err := ledger.ReleaseMedia(id, now); err == nil {
			t.Fatal("release must be refused before the unfinished targets are abandoned")
		}
		abandonOK(t, ledger, id, "bilibili", "tester", "gave up", now)
		abandonOK(t, ledger, id, "acfun", "tester", "gave up", now)
		if _, err := ledger.ReleaseMedia(id, now); err != nil {
			t.Fatalf("release with one success plus explicit abandons: %v", err)
		}
		record := mustRecord(t, ledger, id)
		if record.Status != StatusCleanupPending {
			t.Fatalf("status = %s, want cleanup_pending", record.Status)
		}
		if !eligibleForCleanup(record, now) {
			t.Fatal("released record must be janitor-eligible")
		}
		if _, err := os.Stat(artifact); err != nil {
			t.Fatalf("media must exist until the janitor runs: %v", err)
		}
	})
}

// --- P0-C: manual abandon is a legal release of a required dependency ---

func TestAbandonedRequiredTargetSettlesCleanupGate(t *testing.T) {
	root := t.TempDir()
	ledger, err := NewLedger(filepath.Join(root, "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	artifact := newGateTask(t, ledger, root, "required-abandoned", StatusFailed, time.Time{}, []Delivery{
		successDelivery("telegram", true),
		{TargetID: "bilibili", Required: true, Status: DeliveryFailed, Error: "upload timeout", Target: Target{Kind: PeerChannel, ID: 2}},
	})
	if eligibleForCleanup(mustRecord(t, ledger, "required-abandoned"), now) {
		t.Fatal("a failed required delivery must block cleanup before the operator decides")
	}
	abandonOK(t, ledger, "required-abandoned", "bilibili", "tester", "channel retired", now)
	if _, err := ledger.ReleaseMedia("required-abandoned", now); err != nil {
		t.Fatalf("release after abandoning the required target: %v", err)
	}
	record := mustRecord(t, ledger, "required-abandoned")
	if !record.RequiredDeliveriesSettled() {
		t.Fatal("a persisted abandon must settle the required dependency")
	}
	if record.RequiredDeliveriesComplete() {
		t.Fatal("an abandon must never be counted as a completed delivery")
	}
	if !eligibleForCleanup(record, now) {
		t.Fatal("janitor must accept the persisted abandon as a released dependency")
	}

	janitor := NewJanitor(ledger, root, time.Minute)
	if err := janitor.CleanExpired(now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(artifact); !os.IsNotExist(err) {
		t.Fatal("janitor should have reclaimed the released media")
	}
	if cleaned := mustRecord(t, ledger, "required-abandoned"); cleaned.Status != StatusCleaned {
		t.Fatalf("status = %s, want cleaned", cleaned.Status)
	}
}

// TestCanceledTaskNeedsExplicitAbandonPerTarget pins the distinction between
// "skipped by cancellation" and "released by an operator": the cancel path
// alone never unlocks the media.
func TestCanceledTaskNeedsExplicitAbandonPerTarget(t *testing.T) {
	root := t.TempDir()
	ledger, err := NewLedger(filepath.Join(root, "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	artifact := newGateTask(t, ledger, root, "canceled-hold", StatusUploading, time.Time{}, []Delivery{
		successDelivery("telegram", true),
		{TargetID: "bilibili", Required: true, Status: DeliveryPending, Target: Target{Kind: PeerChannel, ID: 2}},
	})
	if _, err := ledger.Cancel("canceled-hold", now); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	canceled := mustRecord(t, ledger, "canceled-hold")
	if canceled.Status != StatusCanceled {
		t.Fatalf("status = %s, want canceled", canceled.Status)
	}
	if _, err := ledger.ReleaseMedia("canceled-hold", now); err == nil {
		t.Fatal("a cancel-skip is not an operator release; release must be refused")
	}
	if _, err := os.Stat(artifact); err != nil {
		t.Fatalf("media must survive: %v", err)
	}

	// The operator resolves the leftover target explicitly.
	abandonOK(t, ledger, "canceled-hold", "bilibili", "tester", "confirmed not wanted", now)
	if _, err := ledger.ReleaseMedia("canceled-hold", now); err != nil {
		t.Fatalf("release after explicit abandon of the cancel-skip: %v", err)
	}
	if !eligibleForCleanup(mustRecord(t, ledger, "canceled-hold"), now) {
		t.Fatal("released canceled record must be janitor-eligible")
	}
}

// --- P0-D: janitor must not cross another record's ownership boundary ---

func TestJanitorKeepsNestedArtifactOfAnotherRecord(t *testing.T) {
	root := t.TempDir()
	ledger, err := NewLedger(filepath.Join(root, "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()

	// Task B's precious file lives inside task A's artifact directory, and
	// the ledger entries are unrelated. Cleaning A must not destroy it.
	dir := filepath.Join(root, "task-A")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	precious := filepath.Join(dir, "important.mp4")
	if err := os.WriteFile(precious, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	taskA := Task{ID: "task-A", Kind: KindGet, URL: "https://example.test/a", Target: Target{Kind: PeerChannel, ID: 1}}
	if _, _, err := ledger.CreateOrGet(RecordForTask(taskA, "telegram", true)); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Update("task-A", func(record *Record) {
		record.Status = StatusDone
		record.ManagedByTGBot = true
		record.ArtifactPaths = []string{dir}
		record.CleanupAfter = now.Add(-time.Minute)
		record.Deliveries = []Delivery{successDelivery("legacy:telegram", true)}
	}); err != nil {
		t.Fatal(err)
	}

	taskB := Task{ID: "task-B", Kind: KindGet, URL: "https://example.test/b", Target: Target{Kind: PeerChannel, ID: 2}}
	if _, _, err := ledger.CreateOrGet(RecordForTask(taskB, "telegram", true)); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Update("task-B", func(record *Record) {
		record.Status = StatusFailed
		record.ManagedByTGBot = true
		record.ArtifactPaths = []string{precious}
		record.CleanupAfter = now.Add(time.Hour)
		record.Deliveries = []Delivery{successDelivery("legacy:telegram", true)}
	}); err != nil {
		t.Fatal(err)
	}

	janitor := NewJanitor(ledger, root, time.Minute)
	// First line of defense: the shared reference is detected and the whole
	// cleanup is skipped before any state transition happens.
	if err := janitor.CleanExpired(now); err != nil {
		t.Fatalf("shared-reference skip must not surface as an error: %v", err)
	}
	assertExists(t, precious)
	assertExists(t, dir)
	if record := mustRecord(t, ledger, "task-A"); record.Status != StatusDone {
		t.Fatalf("record was moved to %s before its media was actually removed", record.Status)
	}

	// Second line of defense: even when the shared check is bypassed (a
	// reference created after it), the removal itself refuses to cross the
	// ownership boundary.
	if err := removeArtifacts(root, []string{dir}, []string{precious}); err == nil {
		t.Fatal("removal must refuse a directory containing another record's file")
	} else if !strings.Contains(err.Error(), "another ledger record") {
		t.Fatalf("unexpected refusal reason: %v", err)
	}
	assertExists(t, precious)
	assertExists(t, dir)

	// Once task B no longer names the file, the same pass succeeds.
	if _, err := ledger.Update("task-B", func(record *Record) {
		record.Status = StatusCleaned
		record.ArtifactPaths = nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := janitor.CleanExpired(now.Add(time.Minute)); err != nil {
		t.Fatalf("cleanup after the boundary disappeared: %v", err)
	}
	assertMissing(t, dir)
}

func TestJanitorKeepsArtifactInsideDirectoryOwnedByAnotherRecord(t *testing.T) {
	root := t.TempDir()
	ledger, err := NewLedger(filepath.Join(root, "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()

	// The reverse containment: task A's file sits inside a directory that
	// task B (still live) owns as its artifact.
	sharedDir := filepath.Join(root, "shared")
	inner := filepath.Join(sharedDir, "inner.mp4")
	if err := os.MkdirAll(sharedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(inner, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	taskA := Task{ID: "task-A2", Kind: KindGet, URL: "https://example.test/a2", Target: Target{Kind: PeerChannel, ID: 1}}
	if _, _, err := ledger.CreateOrGet(RecordForTask(taskA, "telegram", true)); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Update("task-A2", func(record *Record) {
		record.Status = StatusDone
		record.ManagedByTGBot = true
		record.ArtifactPaths = []string{inner}
		record.CleanupAfter = now.Add(-time.Minute)
		record.Deliveries = []Delivery{successDelivery("legacy:telegram", true)}
	}); err != nil {
		t.Fatal(err)
	}
	taskB := Task{ID: "task-B2", Kind: KindGet, URL: "https://example.test/b2", Target: Target{Kind: PeerChannel, ID: 2}}
	if _, _, err := ledger.CreateOrGet(RecordForTask(taskB, "telegram", true)); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Update("task-B2", func(record *Record) {
		record.Status = StatusUploading
		record.ManagedByTGBot = true
		record.ArtifactPaths = []string{sharedDir}
		record.CleanupAfter = now.Add(time.Hour)
		record.Deliveries = []Delivery{successDelivery("legacy:telegram", true)}
	}); err != nil {
		t.Fatal(err)
	}

	janitor := NewJanitor(ledger, root, time.Minute)
	if err := janitor.CleanExpired(now); err != nil {
		t.Fatal(err)
	}
	assertExists(t, inner)
	assertExists(t, sharedDir)
	if record := mustRecord(t, ledger, "task-A2"); record.Status == StatusCleaned {
		t.Fatal("a file inside a directory another record owns must not be cleaned")
	}
}

// TestJanitorRemovesOwnedDirectoryTree proves the guard did not overreach:
// a directory artifact whose contents belong to nobody else is still fully
// reclaimed, nested files included.
func TestJanitorRemovesOwnedDirectoryTree(t *testing.T) {
	root := t.TempDir()
	ledger, err := NewLedger(filepath.Join(root, "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()

	dir := filepath.Join(root, "own-task")
	nested := filepath.Join(dir, "part1", "chunk.mkv")
	if err := os.MkdirAll(filepath.Dir(nested), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nested, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	task := Task{ID: "own-task", Kind: KindGet, URL: "https://example.test/own", Target: Target{Kind: PeerChannel, ID: 1}}
	if _, _, err := ledger.CreateOrGet(RecordForTask(task, "telegram", true)); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Update("own-task", func(record *Record) {
		record.Status = StatusDone
		record.ManagedByTGBot = true
		record.ArtifactPaths = []string{dir}
		record.CleanupAfter = now.Add(-time.Minute)
		record.Deliveries = []Delivery{successDelivery("legacy:telegram", true)}
	}); err != nil {
		t.Fatal(err)
	}

	janitor := NewJanitor(ledger, root, time.Minute)
	if err := janitor.CleanExpired(now); err != nil {
		t.Fatal(err)
	}
	assertMissing(t, dir)
}

// TestJanitorDoesNotClaimCleanedWhenOutcomeChangesDuringRemoval pins the
// finalize guard: if a delivery outcome goes uncertain while the files are
// being removed, the record must stay open for review instead of reaching
// the terminal "cleaned" state.
func TestJanitorDoesNotClaimCleanedWhenOutcomeChangesDuringRemoval(t *testing.T) {
	root := t.TempDir()
	ledger, err := NewLedger(filepath.Join(root, "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	artifact := newGateTask(t, ledger, root, "midair", StatusDone, now.Add(-time.Minute), []Delivery{successDelivery("legacy:telegram", true)})

	janitor := NewJanitor(ledger, root, time.Minute)
	janitor.remove = func(cleanupRoot string, paths []string, protected []string) error {
		// Simulate an outcome change racing with the removal.
		if _, err := ledger.Update("midair", func(record *Record) {
			record.Deliveries = []Delivery{
				successDelivery("legacy:telegram", true),
				{TargetID: "bilibili", Required: false, Status: DeliveryUncertain, Target: Target{Kind: PeerChannel, ID: 2}},
			}
		}); err != nil {
			return err
		}
		return removeArtifacts(cleanupRoot, paths, protected)
	}
	if err := janitor.CleanExpired(now); err == nil {
		t.Fatal("the unsettled finalize must surface as a failure")
	}
	if record := mustRecord(t, ledger, "midair"); record.Status == StatusCleaned {
		t.Fatal("a record whose outcome changed mid-removal must never be marked cleaned")
	}
	assertMissing(t, artifact)
}

func mustRecord(t *testing.T, ledger *Ledger, id string) Record {
	t.Helper()
	record, found := ledger.Get(id)
	if !found {
		t.Fatalf("record %s disappeared", id)
	}
	return record
}

// TestSharedArtifactDetectsContainment pins the directory-ownership rule at
// the sharedArtifact level (P0-D, first line of defense).
func TestSharedArtifactDetectsContainment(t *testing.T) {
	root := t.TempDir()
	ledger, err := NewLedger(filepath.Join(root, "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	dir := filepath.Join(root, "owner-dir")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	inner := filepath.Join(dir, "inner.mp4")
	if err := os.WriteFile(inner, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}

	newGateTask(t, ledger, root, "dir-owner", StatusDone, now.Add(time.Hour), []Delivery{successDelivery("legacy:telegram", true)})
	if _, err := ledger.Update("dir-owner", func(record *Record) {
		record.ArtifactPaths = []string{dir}
	}); err != nil {
		t.Fatal(err)
	}
	newGateTask(t, ledger, root, "file-holder", StatusUploading, now.Add(time.Hour), []Delivery{successDelivery("legacy:telegram", true)})
	if _, err := ledger.Update("file-holder", func(record *Record) {
		record.ArtifactPaths = []string{inner}
	}); err != nil {
		t.Fatal(err)
	}

	janitor := NewJanitor(ledger, root, time.Minute)
	dirRecord := mustRecord(t, ledger, "dir-owner")
	if shared := janitor.sharedArtifact(dirRecord); shared == "" {
		t.Fatal("a directory containing another record's file must be reported as shared")
	}
	fileRecord := mustRecord(t, ledger, "file-holder")
	if shared := janitor.sharedArtifact(fileRecord); shared == "" {
		t.Fatal("a file inside another record's directory must be reported as shared")
	}
}

// TestQueueExecutionActiveBlocksCleanup covers the queue lease gate on
// eligibleForCleanup.
func TestQueueExecutionActiveBlocksCleanup(t *testing.T) {
	now := time.Now().UTC()
	record := Record{
		ManagedByTGBot: true,
		Status:         StatusCleanupPending,
		CleanupAfter:   now.Add(-time.Minute),
		Deliveries:     []Delivery{successDelivery("legacy:telegram", true)},
		Queue:          QueueMetadata{State: QueueRunning},
	}
	if eligibleForCleanup(record, now) {
		t.Fatal("a running queue entry must block cleanup")
	}
	record.Queue = QueueMetadata{State: QueueDispatching, LeaseUntil: now.Add(time.Minute)}
	if eligibleForCleanup(record, now) {
		t.Fatal("a dispatching record with a live lease must block cleanup")
	}
	record.Queue = QueueMetadata{State: QueueCompleted}
	if !eligibleForCleanup(record, now) {
		t.Fatal("a settled record must stay eligible")
	}
}

// TestJanitorKeepsArtifactWhenRemoveFails is a control proving the guard
// error keeps the record retryable instead of leaking it into a terminal
// state.
func TestJanitorKeepsArtifactWhenRemoveFails(t *testing.T) {
	root := t.TempDir()
	ledger, err := NewLedger(filepath.Join(root, "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	artifact := newGateTask(t, ledger, root, "flaky-guard", StatusDone, now.Add(-time.Minute), []Delivery{successDelivery("legacy:telegram", true)})

	janitor := NewJanitor(ledger, root, time.Minute)
	janitor.remove = func(cleanupRoot string, paths []string, protected []string) error {
		return errors.New("resource busy")
	}
	if err := janitor.CleanExpired(now); err == nil {
		t.Fatal("expected the failure to surface")
	}
	assertExists(t, artifact)
	record := mustRecord(t, ledger, "flaky-guard")
	if record.Status != StatusCleanupPending || record.CleanupAttempts != 1 {
		t.Fatalf("record after failed cleanup = %#v", record)
	}
}

// TestRestartDoesNotRequeueUncertainDeliveries pins the P0-3 restart rule: a
// record that carries an uncertain delivery must come out of a restart
// blocked for manual review — never re-dispatched, which could re-download
// and re-run a delivery whose publish outcome was never proven.
func TestRestartDoesNotRequeueUncertainDeliveries(t *testing.T) {
	root := t.TempDir()
	ledger, err := NewLedger(filepath.Join(root, "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	artifact := newGateTask(t, ledger, root, "uncertain-restart", StatusPending, time.Time{}, []Delivery{
		successDelivery("telegram", true),
		{TargetID: "bilibili", Required: false, Status: DeliveryUncertain, Error: "upload stalled", Target: Target{Kind: PeerChannel, ID: 2}},
	})

	requeued, blocked, err := ledger.RecoverQueueOnStartup(now)
	if err != nil {
		t.Fatal(err)
	}
	if requeued != 0 || blocked != 1 {
		t.Fatalf("requeued=%d blocked=%d, want 0/1 for an uncertain record", requeued, blocked)
	}
	record := mustRecord(t, ledger, "uncertain-restart")
	if record.Status != StatusFailed || record.Queue.State != QueueBlocked {
		t.Fatalf("record = %s / queue %s, want failed/blocked", record.Status, record.Queue.State)
	}
	if !strings.Contains(record.Error, "uncertain") {
		t.Fatalf("restart error must explain the uncertainty: %q", record.Error)
	}
	// The automatic-retransmit guard is the blocked queue: the dispatcher
	// must not pick the record back up after a restart.
	if _, found, err := ledger.ClaimNextDispatch(now, time.Minute, false); err != nil || found {
		t.Fatalf("a blocked uncertain record must not be dispatchable: found=%t err=%v", found, err)
	}
	if _, err := os.Stat(artifact); err != nil {
		t.Fatalf("media must survive the restart: %v", err)
	}
}
