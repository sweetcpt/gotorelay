package tasks

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// newCleanupRaceLedger seeds a due managed record with one real artifact so
// janitor race tests can prove media survival.
func newCleanupRaceLedger(t *testing.T) (*Ledger, string, string, string) {
	t.Helper()
	root := t.TempDir()
	ledger, err := NewLedger(filepath.Join(root, "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	artifact := filepath.Join(root, "race.mp4")
	if err := os.WriteFile(artifact, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	task := Task{ID: "race-owner", Kind: KindGet, URL: "https://example.test/race", Target: Target{Kind: PeerChannel, ID: 1}}
	if _, _, err := ledger.CreateOrGet(RecordForTask(task, "telegram", true)); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Update("race-owner", func(record *Record) {
		record.Status = StatusDone
		record.ManagedByTGBot = true
		record.ArtifactPaths = []string{artifact}
		record.CleanupAfter = time.Now().UTC().Add(-time.Minute)
		record.Deliveries = []Delivery{successDelivery("legacy:telegram", true)}
	}); err != nil {
		t.Fatal(err)
	}
	return ledger, root, path0(root), artifact
}

func path0(root string) string { return filepath.Join(root, "task-ledger.json") }

// sharerRecord builds a second ledger record that references an existing path.
func sharerRecord(t *testing.T, ledger *Ledger, artifact string, id string, status Status) {
	t.Helper()
	task := Task{ID: id, Kind: KindGet, URL: "https://example.test/" + id, Target: Target{Kind: PeerChannel, ID: 2}}
	record := RecordForTask(task, "telegram", true)
	record.Status = status
	record.ManagedByTGBot = true
	record.ArtifactPaths = []string{artifact}
	if _, _, err := ledger.CreateOrGet(record); err != nil {
		t.Fatalf("create %s: %v", id, err)
	}
}

// TestBeginCleanupRefusesLiveReference pins the atomic mutex point: when
// another live record still references the artifact, the cleanup transition
// must not start — even though the janitor's earlier snapshot looked clean.
func TestBeginCleanupRefusesLiveReference(t *testing.T) {
	ledger, _, _, artifact := newCleanupRaceLedger(t)
	now := time.Now().UTC()

	// A record created after the janitor's snapshot but before the locked
	// transition: BeginCleanup must refuse to start.
	sharerRecord(t, ledger, artifact, "race-sharer", StatusUploading)
	began, err := ledger.BeginCleanup("race-owner", now)
	if err != nil {
		t.Fatalf("BeginCleanup: %v", err)
	}
	if began {
		t.Fatal("cleanup must not start while another live record references the media")
	}
	if _, err := os.Stat(artifact); err != nil {
		t.Fatalf("media must survive a refused cleanup: %v", err)
	}
	record := mustRecord(t, ledger, "race-owner")
	if record.Status == StatusCleanupPending && len(record.Artifacts) > 0 && record.Artifacts[0].State == ArtifactDeleting {
		t.Fatal("a refused cleanup must not leave artifacts in the deleting state")
	}

	// Once the reference is gone the same call proceeds atomically.
	if _, err := ledger.Update("race-sharer", func(record *Record) {
		record.Status = StatusCleaned
		record.ArtifactPaths = nil
	}); err != nil {
		t.Fatal(err)
	}
	began, err = ledger.BeginCleanup("race-owner", now)
	if err != nil || !began {
		t.Fatalf("BeginCleanup after the reference disappeared: began=%t err=%v", began, err)
	}
	if artifacts := mustRecord(t, ledger, "race-owner").Artifacts; len(artifacts) != 1 || artifacts[0].State != ArtifactDeleting {
		t.Fatalf("the approved cleanup must transition artifacts to deleting: %#v", artifacts)
	}
}

// TestReferenceCreationRefusedDuringCleanup is the controllable sync point:
// a new record tries to reference the media while the janitor is mid-removal
// (artifact already in the deleting state). The ledger must refuse the
// reference, so nothing can be broken by the removal that follows.
func TestReferenceCreationRefusedDuringCleanup(t *testing.T) {
	ledger, root, _, artifact := newCleanupRaceLedger(t)
	now := time.Now().UTC()

	began, err := ledger.BeginCleanup("race-owner", now)
	if err != nil || !began {
		t.Fatalf("precondition: cleanup should start cleanly: began=%t err=%v", began, err)
	}

	// Mid-removal sync point: the artifact is deleting; a new record for the
	// same media must be refused instead of being created and immediately
	// destroyed by the ongoing removal.
	task := Task{ID: "race-late", Kind: KindGet, URL: "https://example.test/late", Target: Target{Kind: PeerChannel, ID: 2}}
	record := RecordForTask(task, "telegram", true)
	record.Status = StatusUploading
	record.ManagedByTGBot = true
	record.ArtifactPaths = []string{artifact}
	if _, _, err := ledger.CreateOrGet(record); err == nil {
		t.Fatal("creating a reference to media mid-cleanup must be refused")
	} else if !strings.Contains(err.Error(), "cleanup of task race-owner in progress") {
		t.Fatalf("refusal should explain the cleanup conflict: %v", err)
	}
	if _, found := ledger.Get("race-late"); found {
		t.Fatal("the refused record must not stay in the ledger")
	}

	// The removal that follows therefore cannot destroy a live reference.
	janitor := NewJanitor(ledger, root, time.Minute)
	if err := janitor.CleanExpired(now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(artifact); !os.IsNotExist(err) {
		t.Fatal("media should have been reclaimed by the approved cleanup")
	}
	if cleaned := mustRecord(t, ledger, "race-owner"); cleaned.Status != StatusCleaned {
		t.Fatalf("status = %s, want cleaned", cleaned.Status)
	}
}

// TestReferenceUpdateRefusedDuringCleanup covers the same mutex on Update:
// an existing record must not grow a reference to media that is being
// cleaned by another record.
func TestReferenceUpdateRefusedDuringCleanup(t *testing.T) {
	ledger, _, _, artifact := newCleanupRaceLedger(t)
	now := time.Now().UTC()

	sharerRecord(t, ledger, filepath.Join(filepath.Dir(artifact), "unrelated.mp4"), "race-other", StatusUploading)
	began, err := ledger.BeginCleanup("race-owner", now)
	if err != nil || !began {
		t.Fatalf("precondition: cleanup should start: began=%t err=%v", began, err)
	}
	if _, err := ledger.Update("race-other", func(record *Record) {
		record.ArtifactPaths = append(record.ArtifactPaths, artifact)
	}); err == nil {
		t.Fatal("adding a reference to media mid-cleanup must be refused")
	}
	updated := mustRecord(t, ledger, "race-other")
	for _, path := range updated.ArtifactPaths {
		if path == artifact {
			t.Fatal("the refused reference must not remain on the record")
		}
	}
}

// TestNestedReferenceRefusedDuringCleanup pins containment: referencing a
// path INSIDE a directory that is being cleaned must also be refused.
func TestNestedReferenceRefusedDuringCleanup(t *testing.T) {
	ledger, root, _, _ := newCleanupRaceLedger(t)
	now := time.Now().UTC()

	dir := filepath.Join(root, "race-dir")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	inner := filepath.Join(dir, "inner.mp4")
	if err := os.WriteFile(inner, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Update("race-owner", func(record *Record) {
		record.ArtifactPaths = []string{dir}
	}); err != nil {
		t.Fatal(err)
	}
	began, err := ledger.BeginCleanup("race-owner", now)
	if err != nil || !began {
		t.Fatalf("precondition: cleanup should start: began=%t err=%v", began, err)
	}
	task := Task{ID: "race-nested", Kind: KindGet, URL: "https://example.test/nested", Target: Target{Kind: PeerChannel, ID: 2}}
	record := RecordForTask(task, "telegram", true)
	record.Status = StatusUploading
	record.ManagedByTGBot = true
	record.ArtifactPaths = []string{inner}
	if _, _, err := ledger.CreateOrGet(record); err == nil {
		t.Fatal("a nested reference into a cleaning directory must be refused")
	}
}

// TestNormalCleanupUnaffectedByReferenceGuard proves the mutex did not
// overreach: ordinary non-shared cleanup still works end to end.
func TestNormalCleanupUnaffectedByReferenceGuard(t *testing.T) {
	ledger, root, _, artifact := newCleanupRaceLedger(t)
	now := time.Now().UTC()
	janitor := NewJanitor(ledger, root, time.Minute)
	if err := janitor.CleanExpired(now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(artifact); !os.IsNotExist(err) {
		t.Fatal("ordinary cleanup should still reclaim the artifact")
	}
	if cleaned := mustRecord(t, ledger, "race-owner"); cleaned.Status != StatusCleaned {
		t.Fatalf("status = %s, want cleaned", cleaned.Status)
	}
}

func TestUpdateActiveRacesBeginCleanupWithoutDeletingReferencedMedia(t *testing.T) {
	ledger, root, _, artifact := newCleanupRaceLedger(t)
	sharerRecord(t, ledger, filepath.Join(root, "unrelated.mp4"), "race-active-sharer", StatusUploading)

	start := make(chan struct{})
	updateDone := make(chan error, 1)
	cleanupDone := make(chan struct {
		began bool
		err   error
	}, 1)
	var workers sync.WaitGroup
	workers.Add(2)
	go func() {
		defer workers.Done()
		<-start
		_, _, err := ledger.UpdateActive("race-active-sharer", func(record *Record) {
			record.ArtifactPaths = append(record.ArtifactPaths, artifact)
		})
		updateDone <- err
	}()
	go func() {
		defer workers.Done()
		<-start
		began, err := ledger.BeginCleanup("race-owner", time.Now().UTC())
		cleanupDone <- struct {
			began bool
			err   error
		}{began: began, err: err}
	}()
	close(start)
	workers.Wait()
	updateErr := <-updateDone
	cleanup := <-cleanupDone
	if cleanup.err != nil {
		t.Fatalf("BeginCleanup: %v", cleanup.err)
	}
	if updateErr == nil && cleanup.began {
		t.Fatal("reference creation and cleanup must not both win the ledger lock")
	}
	if updateErr != nil && !cleanup.began {
		t.Fatalf("both operations failed: UpdateActive=%v BeginCleanup=%t", updateErr, cleanup.began)
	}
	if cleanup.began && !errors.Is(updateErr, ErrTaskBeingCleaned) {
		t.Fatalf("UpdateActive error = %v, want ErrTaskBeingCleaned after cleanup wins", updateErr)
	}

	janitor := NewJanitor(ledger, root, time.Minute)
	if err := janitor.CleanExpired(time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if cleanup.began {
		if _, err := os.Stat(artifact); !os.IsNotExist(err) {
			t.Fatalf("janitor should finish the uncontested cleanup: %v", err)
		}
	} else if _, err := os.Stat(artifact); err != nil {
		t.Fatalf("a successful concurrent reference must keep media alive: %v", err)
	}
}
