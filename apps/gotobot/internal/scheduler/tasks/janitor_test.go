package tasks

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestJanitorCleansExpiredManagedArtifactsOfBothOutcomes(t *testing.T) {
	root := t.TempDir()
	ledger, err := NewLedger(filepath.Join(root, "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	managed := makeCleanupRecord(t, ledger, root, "managed", true, StatusDone, now.Add(-time.Minute))
	unexpired := makeCleanupRecord(t, ledger, root, "unexpired", true, StatusDone, now.Add(time.Minute))
	external := makeCleanupRecord(t, ledger, root, "external", false, StatusDone, now.Add(-time.Minute))
	// A failed task header with independently settled deliveries is reclaimed
	// only after its retention window. Failed deliveries are tested separately.
	failedExpired := makeCleanupRecord(t, ledger, root, "failed-expired", true, StatusFailed, now.Add(-time.Minute))
	failedFresh := makeCleanupRecord(t, ledger, root, "failed-fresh", true, StatusFailed, now.Add(time.Minute))
	// A failed record with no deadline at all is the pre-fix shape; it must
	// never be deleted on a guess.
	failedNoDeadline := makeCleanupRecord(t, ledger, root, "failed-no-deadline", true, StatusFailed, time.Time{})

	janitor := NewJanitor(ledger, root, time.Minute)
	if err := janitor.CleanExpired(now); err != nil {
		t.Fatal(err)
	}

	assertMissing(t, managed)
	assertMissing(t, failedExpired)
	assertExists(t, unexpired)
	assertExists(t, external)
	assertExists(t, failedFresh)
	assertExists(t, failedNoDeadline)

	record, found := ledger.Get("managed")
	if !found || record.Status != StatusCleaned || record.ResourceSnapshot.CapturedAt.IsZero() {
		t.Fatalf("managed ledger record = %#v", record)
	}
	if len(record.Artifacts) != 1 || record.Artifacts[0].State != ArtifactDeleted || len(record.Artifacts[0].Events) < 3 {
		t.Fatalf("managed artifact audit = %#v", record.Artifacts)
	}
	if failedRecord, ok := ledger.Get("failed-expired"); !ok || failedRecord.Status != StatusCleaned {
		t.Fatalf("failed-expired ledger record = %#v", failedRecord)
	}
}

func TestJanitorCleansArtifactsAcrossExplicitRoots(t *testing.T) {
	base := t.TempDir()
	tempRoot := filepath.Join(base, "tmp")
	collectorRoot := filepath.Join(base, "downloads", "collector-media")
	for _, root := range []string{tempRoot, collectorRoot} {
		if err := os.MkdirAll(root, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	ledger, err := NewLedger(filepath.Join(base, "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	tempArtifact := makeCleanupRecord(t, ledger, tempRoot, "temp-artifact", true, StatusDone, now.Add(-time.Minute))
	collectorArtifact := makeCleanupRecord(t, ledger, collectorRoot, "collector-artifact", true, StatusDone, now.Add(-time.Minute))

	janitor := NewJanitorWithRoots(ledger, []string{tempRoot, collectorRoot}, time.Minute)
	if err := janitor.CleanExpired(now); err != nil {
		t.Fatal(err)
	}
	assertMissing(t, tempArtifact)
	assertMissing(t, collectorArtifact)
	for _, id := range []string{"temp-artifact", "collector-artifact"} {
		record, ok := ledger.Get(id)
		if !ok || record.Status != StatusCleaned {
			t.Fatalf("record %s = %#v, want cleaned", id, record)
		}
	}
}

func TestJanitorMultipleRootsStillRejectsUnlistedArtifactPath(t *testing.T) {
	base := t.TempDir()
	allowedRoot := filepath.Join(base, "allowed")
	unlistedRoot := filepath.Join(base, "unlisted")
	for _, root := range []string{allowedRoot, unlistedRoot} {
		if err := os.MkdirAll(root, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	ledger, err := NewLedger(filepath.Join(base, "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	artifact := makeCleanupRecord(t, ledger, unlistedRoot, "unlisted-artifact", true, StatusDone, now.Add(-time.Minute))
	janitor := NewJanitorWithRoots(ledger, []string{allowedRoot}, time.Minute)
	if err := janitor.CleanExpired(now); err == nil {
		t.Fatal("artifact outside every configured cleanup root was accepted")
	}
	assertExists(t, artifact)
	record, ok := ledger.Get("unlisted-artifact")
	if !ok || record.Status != StatusCleanupPending {
		t.Fatalf("unlisted artifact record = %#v, want cleanup_pending", record)
	}
}

func TestJanitorWakesOnlyFingerprintVerifiedUnsafeRootRetries(t *testing.T) {
	base := t.TempDir()
	collectorRoot := filepath.Join(base, "downloads", "collector-media")
	if err := os.MkdirAll(collectorRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	ledger, err := NewLedger(filepath.Join(base, "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	artifact := makeCleanupRecord(t, ledger, collectorRoot, "retry-after-root-fix", true, StatusDone, now.Add(-time.Hour))
	digest := sha256.Sum256([]byte("video"))
	if _, err := ledger.Update("retry-after-root-fix", func(record *Record) {
		record.Status = StatusCleanupPending
		record.Error = `cleanup failed: unsafe artifact path: "` + artifact + `"`
		record.NextCleanupAt = now.Add(time.Hour)
		record.Artifacts = []ArtifactRef{{
			Path: artifact, Owner: SourceOwnedByTGBot, State: ArtifactRetained,
			DeletePolicy: DeleteAfterRetention, SHA256: hex.EncodeToString(digest[:]),
		}}
	}); err != nil {
		t.Fatal(err)
	}

	janitor := NewJanitorWithRoots(ledger, []string{filepath.Join(base, "tmp"), collectorRoot}, time.Minute)
	woken, err := janitor.WakeUnsafeRootRetries(now)
	if err != nil || woken != 1 {
		t.Fatalf("woken=%d err=%v, want one fingerprint-verified retry", woken, err)
	}
	record, _ := ledger.Get("retry-after-root-fix")
	if !record.NextCleanupAt.Equal(now) {
		t.Fatalf("next cleanup = %s, want %s", record.NextCleanupAt, now)
	}
	if err := janitor.CleanExpired(now); err != nil {
		t.Fatal(err)
	}
	assertMissing(t, artifact)
	record, _ = ledger.Get("retry-after-root-fix")
	if record.Status != StatusCleaned {
		t.Fatalf("record status = %s, want cleaned", record.Status)
	}
}

// TestJanitorKeepsArtifactWithUncertainDelivery is the P0 guard: a delivery
// whose outcome is unknown may already be published, and its source bytes are
// the only evidence an operator has. Cleanup must never win over that.
func TestJanitorKeepsArtifactWithUncertainDelivery(t *testing.T) {
	root := t.TempDir()
	ledger, err := NewLedger(filepath.Join(root, "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	artifact := makeCleanupRecord(t, ledger, root, "uncertain", true, StatusFailed, now.Add(-time.Hour))
	if _, err := ledger.Update("uncertain", func(record *Record) {
		record.Deliveries = []Delivery{{
			TargetID: "bilibili",
			Status:   DeliveryUncertain,
			Target:   Target{Kind: PeerChannel, ID: 2},
		}}
	}); err != nil {
		t.Fatal(err)
	}

	janitor := NewJanitor(ledger, root, time.Minute)
	if err := janitor.CleanExpired(now); err != nil {
		t.Fatal(err)
	}
	assertExists(t, artifact)
	record, _ := ledger.Get("uncertain")
	if record.Status != StatusFailed {
		t.Fatalf("uncertain record must stay failed, got %s", record.Status)
	}
}

// TestJanitorKeepsQuarantinedArtifact proves quarantined media is retained as
// evidence instead of being treated as an expired temp file.
func TestJanitorKeepsQuarantinedArtifact(t *testing.T) {
	root := t.TempDir()
	ledger, err := NewLedger(filepath.Join(root, "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	artifact := makeCleanupRecord(t, ledger, root, "quarantined", true, StatusFailed, now.Add(-time.Hour))
	if _, err := ledger.Update("quarantined", func(record *Record) {
		record.TransitionArtifacts(record.ArtifactPaths, ArtifactQuarantined, "media_invalid", "probe_failed", now)
	}); err != nil {
		t.Fatal(err)
	}

	janitor := NewJanitor(ledger, root, time.Minute)
	if err := janitor.CleanExpired(now); err != nil {
		t.Fatal(err)
	}
	assertExists(t, artifact)
}

// TestJanitorKeepsArtifactWithFailedDelivery is the P0-D rule: a complete
// download whose upload failed is the only copy left. The source may already
// be gone, so "download it again later" is not a recovery plan and a retention
// deadline must not delete it.
func TestJanitorKeepsArtifactWithFailedDelivery(t *testing.T) {
	root := t.TempDir()
	ledger, err := NewLedger(filepath.Join(root, "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	artifact := makeCleanupRecord(t, ledger, root, "upload-failed", true, StatusFailed, now.Add(-72*time.Hour))
	if _, err := ledger.Update("upload-failed", func(record *Record) {
		record.Deliveries = []Delivery{{
			TargetID: "legacy:bilibili",
			Required: true,
			Status:   DeliveryFailed,
			Error:    "upload failed",
			Target:   Target{Kind: PeerChannel, ID: 2},
		}}
	}); err != nil {
		t.Fatal(err)
	}

	janitor := NewJanitor(ledger, root, time.Minute)
	if err := janitor.CleanExpired(now); err != nil {
		t.Fatal(err)
	}
	assertExists(t, artifact)
	record, _ := ledger.Get("upload-failed")
	if record.Status != StatusFailed {
		t.Fatalf("status = %s, want failed (retained for manual retry)", record.Status)
	}
}

// TestJanitorKeepsArtifactWithPendingDelivery covers an artifact that is still
// in flight: the delivery has not settled, so nothing may be reclaimed.
func TestJanitorKeepsArtifactWithPendingDelivery(t *testing.T) {
	root := t.TempDir()
	ledger, err := NewLedger(filepath.Join(root, "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	artifact := makeCleanupRecord(t, ledger, root, "in-flight", true, StatusUploading, now.Add(-time.Hour))
	if _, err := ledger.Update("in-flight", func(record *Record) {
		record.CleanupAfter = now.Add(-time.Hour)
		record.Deliveries = []Delivery{{
			TargetID: "legacy:telegram",
			Required: true,
			Status:   DeliveryUploading,
			Target:   Target{Kind: PeerChannel, ID: 1},
		}}
	}); err != nil {
		t.Fatal(err)
	}

	janitor := NewJanitor(ledger, root, time.Minute)
	if err := janitor.CleanExpired(now); err != nil {
		t.Fatal(err)
	}
	assertExists(t, artifact)
}

// TestJanitorKeepsArtifactWithOptionalDeliveryPending is the P0 case the
// required-only guard missed: Telegram succeeded, but an optional Bilibili
// upload is still queued and will read the same file.
func TestJanitorKeepsArtifactWithOptionalDeliveryPending(t *testing.T) {
	for _, status := range []DeliveryStatus{DeliveryPending, DeliveryUploading, DeliveryWaiting} {
		t.Run(string(status), func(t *testing.T) {
			root := t.TempDir()
			ledger, err := NewLedger(filepath.Join(root, "task-ledger.json"))
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			artifact := makeCleanupRecord(t, ledger, root, "optional-"+string(status), true, StatusDone, now.Add(-24*time.Hour))
			if _, err := ledger.Update("optional-"+string(status), func(record *Record) {
				record.Deliveries = []Delivery{
					successDelivery("telegram", true),
					{TargetID: "bilibili", Required: false, Status: status, Target: Target{Kind: PeerChannel, ID: 2}},
				}
			}); err != nil {
				t.Fatal(err)
			}

			janitor := NewJanitor(ledger, root, time.Minute)
			if err := janitor.CleanExpired(now); err != nil {
				t.Fatal(err)
			}
			assertExists(t, artifact)

			// Prove the guard is what blocks it: with the same record but the
			// optional target settled, the artifact becomes eligible.
			if _, err := ledger.Update("optional-"+string(status), func(record *Record) {
				record.Deliveries[1].Status = DeliverySuccess
				record.Deliveries[1].Attempts = 1
				record.Deliveries[1].UpdatedAt = now
			}); err != nil {
				t.Fatal(err)
			}
			if err := janitor.CleanExpired(now); err != nil {
				t.Fatal(err)
			}
			assertMissing(t, artifact)
		})
	}
}

// TestJanitorRefusesSymlinkedParentEscape covers the path-validation hole:
// lexical containment passes when a directory inside the root links elsewhere.
func TestJanitorRefusesSymlinkedParentEscape(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	victim := filepath.Join(outside, "precious.mp4")
	if err := os.WriteFile(victim, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "escape")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	// Lexically this path looks like root/escape/precious.mp4.
	target := filepath.Join(link, "precious.mp4")
	if rel, relErr := filepath.Rel(root, target); relErr != nil || strings.HasPrefix(rel, "..") {
		t.Fatalf("test setup: the path must look contained lexically, rel=%q err=%v", rel, relErr)
	}
	if err := validateArtifactPath(root, target); err == nil {
		t.Fatal("a symlinked parent must not pass path validation")
	}

	ledger, err := NewLedger(filepath.Join(root, "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	task := Task{ID: "escape", Kind: KindGet, URL: "https://example.test/escape", Target: Target{Kind: PeerChannel, ID: 1}}
	if _, _, err := ledger.CreateOrGet(RecordForTask(task, "telegram", true)); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Update(task.ID, func(record *Record) {
		record.Status = StatusDone
		record.ArtifactPaths = []string{target}
		record.CleanupAfter = now.Add(-time.Minute)
		record.Deliveries = []Delivery{successDelivery("legacy:telegram", true)}
	}); err != nil {
		t.Fatal(err)
	}

	janitor := NewJanitor(ledger, root, time.Minute)
	if err := janitor.CleanExpired(now); err == nil {
		t.Fatal("cleanup must report the unsafe path instead of deleting through it")
	}
	assertExists(t, victim)
}

// TestJanitorRefusesSymlinkArtifact proves a symlink recorded as an artifact is
// not silently unlinked while the ledger claims the media is gone.
func TestJanitorRefusesSymlinkArtifact(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	victim := filepath.Join(outside, "precious.mp4")
	if err := os.WriteFile(victim, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "artifact.mp4")
	if err := os.Symlink(victim, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := removeArtifacts(root, []string{link}, nil); err == nil {
		t.Fatal("a symlink artifact must be refused, not unlinked silently")
	}
	assertExists(t, victim)
	assertExists(t, link)
}

// TestJanitorKeepsArtifactSharedWithAnotherRecord covers shared media: two
// records naming the same file means it is not exclusively disposable.
func TestJanitorKeepsArtifactSharedWithAnotherRecord(t *testing.T) {
	root := t.TempDir()
	ledger, err := NewLedger(filepath.Join(root, "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	artifact := makeCleanupRecord(t, ledger, root, "owner", true, StatusDone, now.Add(-time.Minute))
	task := Task{ID: "sharer", Kind: KindForward, Text: "x", MediaPaths: []string{artifact}, Target: Target{Kind: PeerChannel, ID: 1}}
	if _, _, err := ledger.CreateOrGet(RecordForTask(task, "telegram", true)); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Update("sharer", func(record *Record) {
		record.Status = StatusUploading
		record.ArtifactPaths = []string{artifact}
		record.CleanupAfter = now.Add(time.Hour)
	}); err != nil {
		t.Fatal(err)
	}

	janitor := NewJanitor(ledger, root, time.Minute)
	if err := janitor.CleanExpired(now); err != nil {
		t.Fatal(err)
	}
	assertExists(t, artifact)
}

// TestJanitorKeepsHardLinkedArtifactSharedWithAnotherRecord covers a second
// spelling of the same bytes: a hard link has a different path, so only an
// identity comparison can see that two records share one file.
func TestJanitorKeepsHardLinkedArtifactSharedWithAnotherRecord(t *testing.T) {
	root := t.TempDir()
	ledger, err := NewLedger(filepath.Join(root, "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	artifact := makeCleanupRecord(t, ledger, root, "owner", true, StatusDone, now.Add(-time.Minute))
	link := filepath.Join(root, "hardlink.mp4")
	if err := os.Link(artifact, link); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}

	task := Task{ID: "sharer-link", Kind: KindForward, Text: "x", MediaPaths: []string{link}, Target: Target{Kind: PeerChannel, ID: 1}}
	if _, _, err := ledger.CreateOrGet(RecordForTask(task, "telegram", true)); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Update("sharer-link", func(record *Record) {
		record.Status = StatusUploading
		record.ArtifactPaths = []string{link}
		record.CleanupAfter = now.Add(time.Hour)
	}); err != nil {
		t.Fatal(err)
	}

	janitor := NewJanitor(ledger, root, time.Minute)
	if err := janitor.CleanExpired(now); err != nil {
		t.Fatal(err)
	}
	assertExists(t, artifact)
	assertExists(t, link)
}

func TestJanitorRefusesArtifactOutsideConfiguredTempRoot(t *testing.T) {
	root := t.TempDir()
	ledger, err := NewLedger(filepath.Join(root, "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside.mp4")
	if err := os.WriteFile(outside, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	task := Task{ID: "unsafe", Kind: KindGet, URL: "https://example.test/unsafe", Target: Target{Kind: PeerChannel, ID: 1}}
	if _, _, err := ledger.CreateOrGet(RecordForTask(task, "telegram", true)); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Update(task.ID, func(record *Record) {
		record.Status = StatusDone
		record.ArtifactPaths = []string{outside}
		record.CleanupAfter = time.Now().UTC().Add(-time.Minute)
		// Route settled: the path safety check is what this test exercises.
		record.Deliveries = []Delivery{successDelivery("legacy:telegram", true)}
	}); err != nil {
		t.Fatal(err)
	}

	janitor := NewJanitor(ledger, root, time.Minute)
	if err := janitor.CleanExpired(time.Now().UTC()); err == nil {
		t.Fatal("cleanup unexpectedly accepted artifact outside configured root")
	}
	assertExists(t, outside)
	record, found := ledger.Get(task.ID)
	if !found || record.Status != StatusCleanupPending || !strings.Contains(record.Error, "unsafe artifact path") {
		t.Fatalf("unsafe ledger record = %#v", record)
	}
}

// TestJanitorRetriesCleanupAfterTransientFailure is the core P0 regression: a
// cleanup that fails for a transient reason must not become a permanent
// terminal state. The record stays cleanup_pending, waits out a bounded
// backoff, and the next janitor pass finishes the job.
func TestJanitorRetriesCleanupAfterTransientFailure(t *testing.T) {
	root := t.TempDir()
	ledger, err := NewLedger(filepath.Join(root, "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	artifact := makeCleanupRecord(t, ledger, root, "flaky", true, StatusDone, now.Add(-time.Minute))

	attempts := 0
	janitor := NewJanitor(ledger, root, time.Minute)
	janitor.remove = func(cleanupRoot string, paths []string, protected []string) error {
		attempts++
		if attempts == 1 {
			return errors.New("resource busy")
		}
		return removeArtifacts(cleanupRoot, paths, protected)
	}

	if err := janitor.CleanExpired(now); err == nil {
		t.Fatal("expected the first cleanup attempt to report its failure")
	}
	if attempts != 1 {
		t.Fatalf("remove attempts = %d, want 1", attempts)
	}
	assertExists(t, artifact)

	failed, found := ledger.Get("flaky")
	if !found || failed.Status != StatusCleanupPending {
		t.Fatalf("after failed cleanup record = %#v", failed)
	}
	if failed.CleanupAttempts != 1 {
		t.Fatalf("cleanup attempts = %d, want 1", failed.CleanupAttempts)
	}
	if failed.NextCleanupAt.IsZero() || !failed.NextCleanupAt.After(now) {
		t.Fatalf("next cleanup at = %s, want a future backoff window", failed.NextCleanupAt)
	}
	if !strings.Contains(failed.Error, "cleanup failed") {
		t.Fatalf("cleanup error = %q", failed.Error)
	}

	// Inside the backoff window the janitor must not touch the artifact again.
	if err := janitor.CleanExpired(now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if attempts != 1 {
		t.Fatalf("remove attempts during backoff = %d, want 1", attempts)
	}
	assertExists(t, artifact)

	// Once the window elapses the retry succeeds and reaches the real terminal
	// state, so the temp file cannot leak forever.
	if err := janitor.CleanExpired(now.Add(6 * time.Minute)); err != nil {
		t.Fatal(err)
	}
	if attempts != 2 {
		t.Fatalf("remove attempts after backoff = %d, want 2", attempts)
	}
	assertMissing(t, artifact)
	cleaned, _ := ledger.Get("flaky")
	if cleaned.Status != StatusCleaned {
		t.Fatalf("status after successful retry = %s, want %s", cleaned.Status, StatusCleaned)
	}
	if cleaned.Error != "" {
		t.Fatalf("cleanup error after success = %q, want empty", cleaned.Error)
	}
	if !cleaned.NextCleanupAt.IsZero() {
		t.Fatalf("next cleanup at after success = %s, want zero", cleaned.NextCleanupAt)
	}
	if len(cleaned.Artifacts) != 1 || cleaned.Artifacts[0].State != ArtifactDeleted {
		t.Fatalf("artifact audit after retry = %#v", cleaned.Artifacts)
	}
}

// TestJanitorCleanupBackoffIsBoundedAndNeverTerminal proves a permanently
// undeletable artifact settles onto a fixed slow cadence instead of either
// spinning every tick or silently dropping out of the cleanup set.
func TestJanitorCleanupBackoffIsBoundedAndNeverTerminal(t *testing.T) {
	root := t.TempDir()
	ledger, err := NewLedger(filepath.Join(root, "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	artifact := makeCleanupRecord(t, ledger, root, "stuck", true, StatusDone, now.Add(-time.Minute))

	janitor := NewJanitor(ledger, root, time.Minute)
	janitor.remove = func(string, []string, []string) error { return errors.New("permanently busy") }

	want := []time.Duration{5 * time.Minute, 15 * time.Minute, 30 * time.Minute, time.Hour, time.Hour}
	at := now
	for index, delay := range want {
		if err := janitor.CleanExpired(at); err == nil {
			t.Fatalf("attempt %d: expected a cleanup failure", index+1)
		}
		record, found := ledger.Get("stuck")
		if !found {
			t.Fatalf("attempt %d: record disappeared from the ledger", index+1)
		}
		if record.Status != StatusCleanupPending {
			t.Fatalf("attempt %d: status = %s, want %s", index+1, record.Status, StatusCleanupPending)
		}
		if record.CleanupAttempts != index+1 {
			t.Fatalf("attempt %d: cleanup attempts = %d", index+1, record.CleanupAttempts)
		}
		if delta := record.NextCleanupAt.Sub(at); delta != delay {
			t.Fatalf("attempt %d: backoff = %s, want %s", index+1, delta, delay)
		}
		if eligibleForCleanup(record, at.Add(delay-time.Second)) {
			t.Fatalf("attempt %d: record eligible before its backoff window", index+1)
		}
		if !eligibleForCleanup(record, at.Add(delay)) {
			t.Fatalf("attempt %d: record permanently ineligible after its backoff", index+1)
		}
		at = at.Add(delay)
	}
	assertExists(t, artifact)
}

// TestJanitorRetryStillRefusesArtifactOutsideConfiguredTempRoot makes sure the
// retry path cannot be used to weaken the cleanup-root check: every attempt is
// rejected before the filesystem removal seam is invoked.
func TestJanitorRetryStillRefusesArtifactOutsideConfiguredTempRoot(t *testing.T) {
	root := t.TempDir()
	ledger, err := NewLedger(filepath.Join(root, "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside.mp4")
	if err := os.WriteFile(outside, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	task := Task{ID: "unsafe-retry", Kind: KindGet, URL: "https://example.test/unsafe-retry", Target: Target{Kind: PeerChannel, ID: 1}}
	if _, _, err := ledger.CreateOrGet(RecordForTask(task, "telegram", true)); err != nil {
		t.Fatal(err)
	}
	start := time.Now().UTC()
	if _, err := ledger.Update(task.ID, func(record *Record) {
		record.Status = StatusDone
		record.ArtifactPaths = []string{outside}
		record.CleanupAfter = start.Add(-time.Minute)
		record.Deliveries = []Delivery{successDelivery("legacy:telegram", true)}
	}); err != nil {
		t.Fatal(err)
	}

	calls := 0
	janitor := NewJanitor(ledger, root, time.Minute)
	janitor.remove = func(cleanupRoot string, paths []string, protected []string) error {
		calls++
		return removeArtifacts(cleanupRoot, paths, protected)
	}

	at := start
	for attempt := 1; attempt <= 3; attempt++ {
		if err := janitor.CleanExpired(at); err == nil {
			t.Fatalf("attempt %d: cleanup accepted an artifact outside the configured root", attempt)
		}
		record, found := ledger.Get(task.ID)
		if !found || record.Status != StatusCleanupPending || !strings.Contains(record.Error, "unsafe artifact path") {
			t.Fatalf("attempt %d: unsafe ledger record = %#v", attempt, record)
		}
		if record.NextCleanupAt.IsZero() {
			t.Fatalf("attempt %d: retry was not scheduled", attempt)
		}
		at = record.NextCleanupAt
	}
	if calls != 0 {
		t.Fatalf("remove calls = %d, want 0 for an unlisted path", calls)
	}
	assertExists(t, outside)
}

// TestJanitorDoesNotRepeatSuccessfulCleanup pins the other direction: once a
// record reaches cleaned it must never be deleted again.
func TestJanitorDoesNotRepeatSuccessfulCleanup(t *testing.T) {
	root := t.TempDir()
	ledger, err := NewLedger(filepath.Join(root, "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	artifact := makeCleanupRecord(t, ledger, root, "once", true, StatusDone, now.Add(-time.Minute))

	calls := 0
	janitor := NewJanitor(ledger, root, time.Minute)
	janitor.remove = func(cleanupRoot string, paths []string, protected []string) error {
		calls++
		return removeArtifacts(cleanupRoot, paths, protected)
	}

	if err := janitor.CleanExpired(now); err != nil {
		t.Fatal(err)
	}
	assertMissing(t, artifact)
	record, _ := ledger.Get("once")
	if record.Status != StatusCleaned || record.CleanupAttempts != 0 || !record.NextCleanupAt.IsZero() {
		t.Fatalf("cleaned record = %#v", record)
	}
	for _, later := range []time.Time{now.Add(time.Minute), now.Add(24 * time.Hour)} {
		if err := janitor.CleanExpired(later); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 {
		t.Fatalf("remove calls = %d, want 1", calls)
	}
}

// TestJanitorCleanupPendingIsNotADeliveryRetry locks in that a record waiting
// on artifact cleanup is excluded from the normal delivery retry path, even
// though it has a failed delivery that would otherwise be retryable.
func TestJanitorCleanupPendingIsNotADeliveryRetry(t *testing.T) {
	root := t.TempDir()
	ledger, err := NewLedger(filepath.Join(root, "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	artifact := makeCleanupRecord(t, ledger, root, "mid-cleanup", true, StatusFailed, now.Add(-time.Minute))
	if _, err := ledger.Update("mid-cleanup", func(record *Record) {
		// A failed delivery now blocks cleanup outright (see
		// TestJanitorKeepsArtifactWithFailedDelivery), so this case models a
		// record whose route settled but whose task status is failed: it is
		// still retryable, and that retry path must not collide with cleanup.
		record.Deliveries = []Delivery{{
			TargetID:  "legacy:peer:1",
			Target:    Target{Kind: PeerChannel, ID: 1},
			Platform:  PlatformTelegram,
			Required:  true,
			Status:    DeliverySuccess,
			Attempts:  1,
			UpdatedAt: now,
		}}
	}); err != nil {
		t.Fatal(err)
	}
	before, _ := ledger.Get("mid-cleanup")
	if !before.Retryable(now) {
		t.Fatalf("precondition: record should be retryable before cleanup starts: %#v", before)
	}

	janitor := NewJanitor(ledger, root, time.Minute)
	janitor.remove = func(string, []string, []string) error { return errors.New("resource busy") }
	if err := janitor.CleanExpired(now); err == nil {
		t.Fatal("expected the cleanup attempt to fail")
	}

	after, _ := ledger.Get("mid-cleanup")
	if after.Status != StatusCleanupPending {
		t.Fatalf("status = %s, want %s", after.Status, StatusCleanupPending)
	}
	if after.Retryable(now) {
		t.Fatal("cleanup_pending must not be treated as a normal delivery retry")
	}
	if _, err := ledger.PrepareRetry("mid-cleanup", now); err == nil {
		t.Fatal("PrepareRetry must refuse a record that is mid-cleanup")
	}
	assertExists(t, artifact)
}

// makeCleanupRecord places one artifact under the supplied root. Production
// janitors may allow several explicit roots for separate managed media trees.
func makeCleanupRecord(t *testing.T, ledger *Ledger, root, id string, managed bool, status Status, cleanupAfter time.Time) string {
	t.Helper()
	artifact := filepath.Join(root, id+".mp4")
	if err := os.WriteFile(artifact, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	task := Task{ID: id, Kind: KindGet, URL: "https://example.test/" + id, Target: Target{Kind: PeerChannel, ID: 1}}
	if _, _, err := ledger.CreateOrGet(RecordForTask(task, "telegram", managed)); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Update(id, func(record *Record) {
		record.Status = status
		record.ManagedByTGBot = managed
		record.ArtifactPaths = []string{artifact}
		record.CleanupAfter = cleanupAfter
		// This cleanup fixture has an independently observed successful upload;
		// a terminal header alone does not prove its route settled. Failure and
		// uncertainty tests explicitly replace it in their own setup.
		record.Deliveries = []Delivery{successDelivery("legacy:telegram", true)}
	}); err != nil {
		t.Fatal(err)
	}
	return artifact
}

func assertExists(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("expected %s to remain: %v", path, err)
	}
}

func assertMissing(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expected %s to be deleted, err=%v", path, err)
	}
}

// newOptionalOnlyRecording builds a file-ready recording whose only delivery is
// an optional Bilibili target: the exact shape a Telegram-disabled AccountStore
// route produces.
func newOptionalOnlyRecording(t *testing.T, root, id string) (*Ledger, time.Time, Record) {
	t.Helper()
	t0 := time.Date(2026, 7, 19, 3, 0, 0, 0, time.UTC)
	ledger, err := NewLedger(filepath.Join(root, "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	record := NewRecordingRecord(RecordingInput{
		ID:         id,
		RoomKey:    "rt_test",
		RoomName:   "Test",
		FileName:   "video.mp4",
		RecordedAt: t0,
		Route: RouteSnapshot{
			Version: P3SchemaVersion,
			Mode:    RouteSerial,
			Deliveries: []DeliverySpec{{
				ID:         "bilibili:default",
				Platform:   PlatformBilibili,
				AccountID:  "default",
				Required:   false,
				Configured: true,
			}},
		},
	})
	if _, _, err := ledger.CreateOrGet(record); err != nil {
		t.Fatal(err)
	}
	for _, event := range []RecordingEvent{
		{ID: "e-recording", State: SourceRecording, At: t0},
		{ID: "e-ready", State: SourceFileReady, At: t0},
	} {
		if _, applied, err := ledger.ApplyRecordingEvent(id, event); err != nil || !applied {
			t.Fatalf("apply %s: applied=%t err=%v", event.State, applied, err)
		}
	}
	ready, found := ledger.Get(id)
	if !found {
		t.Fatal("recording disappeared")
	}
	if ready.P3.RetentionUntil.IsZero() {
		t.Fatal("the retention clock should be running once the file is ready")
	}
	return ledger, t0, ready
}

func TestJanitorExpiresDueP3OptionalDelivery(t *testing.T) {
	root := t.TempDir()
	ledger, _, ready := newOptionalOnlyRecording(t, root, "rec-expire-due")
	deadline := ready.P3.RetentionUntil

	// Before the deadline the optional target is still claimable.
	janitor := NewJanitor(ledger, root, time.Minute)
	if err := janitor.ExpireDueRecordings(deadline.Add(-time.Minute)); err != nil {
		t.Fatalf("expire before the deadline: %v", err)
	}
	early, _ := ledger.Get("rec-expire-due")
	if early.Status == StatusCleaned {
		t.Fatal("recording was settled before its retention window closed")
	}

	if err := janitor.ExpireDueRecordings(deadline.Add(time.Minute)); err != nil {
		t.Fatalf("expire after the deadline: %v", err)
	}
	settled, found := ledger.Get("rec-expire-due")
	if !found {
		t.Fatal("recording disappeared")
	}
	if settled.Status != StatusCleaned {
		t.Fatalf("record status = %s, want %s", settled.Status, StatusCleaned)
	}
	if settled.P3.State != P3Cleaned {
		t.Fatalf("p3 state = %s, want %s", settled.P3.State, P3Cleaned)
	}
	for _, delivery := range settled.P3.Deliveries {
		if delivery.ID() != "bilibili:default" {
			continue
		}
		if delivery.Status != DeliverySkipped {
			t.Fatalf("optional delivery after expiry = %#v, want skipped", delivery)
		}
	}
}

func TestJanitorDoesNotExpireP3BeforeRetentionDeadline(t *testing.T) {
	root := t.TempDir()
	ledger, _, ready := newOptionalOnlyRecording(t, root, "rec-expire-not-yet")
	deadline := ready.P3.RetentionUntil

	janitor := NewJanitor(ledger, root, time.Minute)
	// A full pass strictly inside the window must change nothing.
	if err := janitor.ExpireDueRecordings(deadline.Add(-time.Second)); err != nil {
		t.Fatalf("ExpireDueRecordings: %v", err)
	}
	after, _ := ledger.Get("rec-expire-not-yet")
	if after.Status == StatusCleaned || after.P3.State == P3Cleaned {
		t.Fatalf("recording settled early: status=%s state=%s", after.Status, after.P3.State)
	}
	for _, delivery := range after.P3.Deliveries {
		if delivery.ID() == "bilibili:default" && delivery.Status != DeliveryWaiting {
			t.Fatalf("optional delivery = %s, want %s", delivery.Status, DeliveryWaiting)
		}
	}
	if !after.P3.RetentionUntil.Equal(deadline) {
		t.Fatalf("retention deadline moved: %s, want %s", after.P3.RetentionUntil, deadline)
	}
}

// TestJanitorExpiresOnlyDueRecordings checks that one due recording does not
// drag a not-yet-due recording along with it.
func TestJanitorExpiresOnlyDueRecordings(t *testing.T) {
	root := t.TempDir()
	ledger, _, due := newOptionalOnlyRecording(t, root, "rec-due")
	// A second recording created later has a later deadline.
	later := NewRecordingRecord(RecordingInput{
		ID: "rec-not-due", RoomKey: "rt_test", FileName: "video2.mp4",
		RecordedAt: due.P3.RetentionUntil,
		Route: RouteSnapshot{
			Version: P3SchemaVersion,
			Mode:    RouteSerial,
			Deliveries: []DeliverySpec{{
				ID: "bilibili:default", Platform: PlatformBilibili, AccountID: "default", Configured: true,
			}},
		},
	})
	if _, _, err := ledger.CreateOrGet(later); err != nil {
		t.Fatal(err)
	}
	for _, event := range []RecordingEvent{
		{ID: "e-recording", State: SourceRecording, At: due.P3.RetentionUntil},
		{ID: "e-ready", State: SourceFileReady, At: due.P3.RetentionUntil},
	} {
		if _, applied, err := ledger.ApplyRecordingEvent("rec-not-due", event); err != nil || !applied {
			t.Fatalf("apply %s: applied=%t err=%v", event.State, applied, err)
		}
	}

	janitor := NewJanitor(ledger, root, time.Minute)
	if err := janitor.ExpireDueRecordings(due.P3.RetentionUntil.Add(time.Minute)); err != nil {
		t.Fatalf("ExpireDueRecordings: %v", err)
	}

	settled, _ := ledger.Get("rec-due")
	if settled.Status != StatusCleaned {
		t.Fatalf("due recording status = %s, want cleaned", settled.Status)
	}
	pending, _ := ledger.Get("rec-not-due")
	if pending.Status == StatusCleaned {
		t.Fatal("a recording whose window is still open was settled")
	}
}

// TestJanitorRetentionWaitsForActiveOptionalUploadLease covers the first half of
// the retention/lease interaction: an optional upload that is still inside its
// lease must not be settled even though the retention window has closed. The
// worker holds a valid claim, so it is entitled to finish the upload.
func TestJanitorRetentionWaitsForActiveOptionalUploadLease(t *testing.T) {
	root := t.TempDir()
	ledger, _, ready := newOptionalOnlyRecording(t, root, "rec-active-lease")
	deadline := ready.P3.RetentionUntil

	// Claimed ten minutes before the deadline with a thirty minute lease, so the
	// lease outlives the retention window by twenty minutes.
	claimAt := deadline.Add(-10 * time.Minute)
	_, claimed, err := ledger.ClaimRecordingDelivery(
		"rec-active-lease", "bilibili:default", "worker-a", claimAt, 30*time.Minute,
	)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if claimed.Status != DeliveryUploading {
		t.Fatalf("claimed status = %s, want %s", claimed.Status, DeliveryUploading)
	}
	leaseUntil := claimed.LeaseUntil
	if want := claimAt.Add(30 * time.Minute); !leaseUntil.Equal(want) {
		t.Fatalf("lease until = %s, want %s", leaseUntil, want)
	}
	if !leaseUntil.After(deadline) {
		t.Fatalf("fixture is wrong: lease %s does not outlive the deadline %s", leaseUntil, deadline)
	}

	janitor := NewJanitor(ledger, root, time.Minute)
	if err := janitor.ExpireDueRecordings(deadline.Add(time.Minute)); err != nil {
		t.Fatalf("ExpireDueRecordings: %v", err)
	}

	after, found := ledger.Get("rec-active-lease")
	if !found {
		t.Fatal("recording disappeared")
	}
	if after.Status == StatusCleaned {
		t.Fatalf("record status = %s, want it left open while the upload lease is valid", after.Status)
	}
	if after.P3.State == P3Cleaned {
		t.Fatalf("p3 state = %s, want it left open while the upload lease is valid", after.P3.State)
	}
	for _, delivery := range after.P3.Deliveries {
		if delivery.ID() != "bilibili:default" {
			continue
		}
		if delivery.Status != DeliveryUploading {
			t.Fatalf("delivery status = %s, want %s", delivery.Status, DeliveryUploading)
		}
		if delivery.LeaseID != "worker-a" {
			t.Fatalf("lease id = %q, want worker-a", delivery.LeaseID)
		}
		if !delivery.LeaseUntil.Equal(leaseUntil) {
			t.Fatalf("lease until = %s, want it unchanged at %s", delivery.LeaseUntil, leaseUntil)
		}
	}
}

// TestJanitorRetentionSettlesExpiredOptionalUploadLease covers the second half:
// once the lease has expired as well, the worker has lost the delivery and the
// retention window is closed, so the optional target is settled as skipped. The
// record then converges to cleaned instead of staying uploading forever, which
// is what made this the blocking case.
func TestJanitorRetentionSettlesExpiredOptionalUploadLease(t *testing.T) {
	root := t.TempDir()
	ledger, _, ready := newOptionalOnlyRecording(t, root, "rec-expired-lease")
	deadline := ready.P3.RetentionUntil

	claimAt := deadline.Add(-10 * time.Minute)
	_, claimed, err := ledger.ClaimRecordingDelivery(
		"rec-expired-lease", "bilibili:default", "worker-a", claimAt, 30*time.Minute,
	)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if !claimed.LeaseUntil.After(deadline) {
		t.Fatalf("fixture is wrong: lease %s does not outlive the deadline %s", claimed.LeaseUntil, deadline)
	}

	// One minute past the lease the upload is abandoned, so both the retention
	// window and the lease have closed.
	janitor := NewJanitor(ledger, root, time.Minute)
	if err := janitor.ExpireDueRecordings(claimed.LeaseUntil.Add(time.Minute)); err != nil {
		t.Fatalf("ExpireDueRecordings: %v", err)
	}

	settled, found := ledger.Get("rec-expired-lease")
	if !found {
		t.Fatal("recording disappeared")
	}
	if settled.Status != StatusCleaned {
		t.Fatalf("record status = %s, want %s", settled.Status, StatusCleaned)
	}
	if settled.P3.State != P3Cleaned {
		t.Fatalf("p3 state = %s, want %s", settled.P3.State, P3Cleaned)
	}
	for _, delivery := range settled.P3.Deliveries {
		if delivery.ID() != "bilibili:default" {
			continue
		}
		if delivery.Status != DeliverySkipped {
			t.Fatalf("delivery status = %s, want %s", delivery.Status, DeliverySkipped)
		}
		if delivery.Error != "retention_expired" {
			t.Fatalf("delivery error = %q, want retention_expired", delivery.Error)
		}
		if delivery.LeaseID != "" {
			t.Fatalf("lease id = %q, want it cleared", delivery.LeaseID)
		}
		if !delivery.LeaseUntil.IsZero() {
			t.Fatalf("lease until = %s, want it cleared", delivery.LeaseUntil)
		}
	}
}
