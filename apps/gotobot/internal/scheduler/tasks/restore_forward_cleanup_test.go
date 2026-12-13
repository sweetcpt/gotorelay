package tasks

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// reload simulates a process restart: the durable ledger is re-read from disk.
func reloadLedger(t *testing.T, path string) *Ledger {
	t.Helper()
	ledger, err := NewLedger(path)
	if err != nil {
		t.Fatalf("reload ledger: %v", err)
	}
	return ledger
}

func writeRecoveryMedia(t *testing.T, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestRecoverBackfillsForwardCompletionWithoutRepublish covers the crash window
// where every target already persisted a success receipt but the process died
// before writing the done status and cleanup deadline. A restart must complete
// the record (done + deadline) and must NOT requeue it, because the media was
// already delivered and a re-run would publish it twice.
func TestRecoverBackfillsForwardCompletionWithoutRepublish(t *testing.T) {
	dir := t.TempDir()
	ledgerPath := filepath.Join(dir, "task-ledger.json")
	media := writeRecoveryMedia(t, dir, "clip.mp4")
	now := time.Now().UTC()

	ledger, err := NewLedger(ledgerPath)
	if err != nil {
		t.Fatal(err)
	}
	record := Record{
		ID: "fwd-recover", Status: StatusUploading, ManagedByTGBot: true,
		ArtifactPaths: []string{media}, CreatedAt: now, UpdatedAt: now,
		Task: Task{
			ID: "fwd-recover", Kind: KindForward, SourceOwnership: SourceOwnedByTGBot,
			Status: StatusUploading, MediaPaths: []string{media}, CreatedAt: now, UpdatedAt: now,
		},
		Deliveries: []Delivery{{
			TargetID: "tg", Required: true, Platform: PlatformTelegram,
			Status: DeliveryDone, Attempts: 1, UpdatedAt: now,
		}},
		Queue: QueueMetadata{State: QueueRunning, Generation: 1},
	}
	if _, _, err := ledger.CreateOrGet(record); err != nil {
		t.Fatal(err)
	}

	// Restart: reload from disk and recover.
	restarted := reloadLedger(t, ledgerPath)
	recoverAt := now.Add(time.Minute)
	requeued, blocked, err := restarted.RecoverQueueOnStartup(recoverAt)
	if err != nil {
		t.Fatal(err)
	}
	if requeued != 0 || blocked != 0 {
		t.Fatalf("requeued=%d blocked=%d, want 0/0 (completion must only be back-filled)", requeued, blocked)
	}
	got, ok := restarted.Get("fwd-recover")
	if !ok {
		t.Fatal("record disappeared after recovery")
	}
	if got.Status != StatusDone {
		t.Fatalf("status = %s, want done (back-filled completion)", got.Status)
	}
	if got.CleanupAfter.IsZero() {
		t.Fatal("recovery must back-fill the cleanup deadline")
	}
	if delta := got.CleanupAfter.Sub(recoverAt); delta < DefaultManagedArtifactRetention-time.Minute || delta > DefaultManagedArtifactRetention+time.Minute {
		t.Fatalf("cleanup deadline delta = %s, want ~%s", delta, DefaultManagedArtifactRetention)
	}
	if got.Queue.State == QueuePending || got.Deliveries[0].Status != DeliveryDone {
		t.Fatalf("recovery must not requeue or disturb the done receipt: queue=%s delivery=%s", got.Queue.State, got.Deliveries[0].Status)
	}
	if _, err := os.Stat(media); err != nil {
		t.Fatalf("back-filled record must keep its media until the deadline: %v", err)
	}

	// The back-filled deadline still respects shared references: a live other
	// record keeps the file until it is released, then the janitor reclaims it.
	sharer := Record{
		ID: "replay-ref", Status: StatusUploading, ManagedByTGBot: false,
		ArtifactPaths: []string{media}, CreatedAt: now, UpdatedAt: now,
		Task: Task{ID: "replay-ref", Kind: KindForward, MediaPaths: []string{media}, CreatedAt: now, UpdatedAt: now},
	}
	if _, _, err := restarted.CreateOrGet(sharer); err != nil {
		t.Fatal(err)
	}
	janitor := NewJanitor(restarted, dir, time.Minute)
	if err := janitor.CleanExpired(got.CleanupAfter.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(media); err != nil {
		t.Fatalf("shared artifact removed before the other reference was released: %v", err)
	}
	if _, err := restarted.Update("replay-ref", func(r *Record) {
		r.Status = StatusCleaned
		r.ArtifactPaths = nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := janitor.CleanExpired(got.CleanupAfter.Add(2 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(media); !os.IsNotExist(err) {
		t.Fatalf("released shared artifact was not reclaimed: %v", err)
	}
}

// TestRecoverMarksUncertainWhenReceiptNotPersisted covers the crash window where
// not even a success receipt was saved (the upload was still in progress). A
// restart must keep the file, mark the outcome for reconciliation and must NOT
// re-send or requeue, because the platform may already have the content.
func TestRecoverMarksUncertainWhenReceiptNotPersisted(t *testing.T) {
	dir := t.TempDir()
	ledgerPath := filepath.Join(dir, "task-ledger.json")
	media := writeRecoveryMedia(t, dir, "clip.mp4")
	now := time.Now().UTC()

	ledger, err := NewLedger(ledgerPath)
	if err != nil {
		t.Fatal(err)
	}
	record := Record{
		ID: "fwd-unknown", Status: StatusUploading, ManagedByTGBot: true,
		ArtifactPaths: []string{media}, CreatedAt: now, UpdatedAt: now,
		Task: Task{
			ID: "fwd-unknown", Kind: KindForward, SourceOwnership: SourceOwnedByTGBot,
			Status: StatusUploading, MediaPaths: []string{media}, CreatedAt: now, UpdatedAt: now,
		},
		Deliveries: []Delivery{{
			TargetID: "tg", Required: true, Platform: PlatformTelegram,
			Status: DeliveryUploading, Attempts: 1, UpdatedAt: now,
		}},
		Queue: QueueMetadata{State: QueueRunning, Generation: 1},
	}
	if _, _, err := ledger.CreateOrGet(record); err != nil {
		t.Fatal(err)
	}

	restarted := reloadLedger(t, ledgerPath)
	requeued, blocked, err := restarted.RecoverQueueOnStartup(now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if requeued != 0 || blocked != 1 {
		t.Fatalf("requeued=%d blocked=%d, want 0/1 (unknown outcome must block, not re-run)", requeued, blocked)
	}
	got, ok := restarted.Get("fwd-unknown")
	if !ok {
		t.Fatal("record disappeared after recovery")
	}
	if got.Status != StatusFailed {
		t.Fatalf("status = %s, want failed (pending reconciliation)", got.Status)
	}
	if got.Queue.State != QueueBlocked {
		t.Fatalf("queue = %s, want blocked", got.Queue.State)
	}
	if got.Deliveries[0].Status != DeliveryUncertain {
		t.Fatalf("delivery = %s, want uncertain (manual review, no re-send)", got.Deliveries[0].Status)
	}
	if !got.CleanupAfter.IsZero() {
		t.Fatalf("an unsettled outcome must not schedule cleanup: %s", got.CleanupAfter)
	}
	if _, err := os.Stat(media); err != nil {
		t.Fatalf("unknown-outcome media must be retained: %v", err)
	}
}

// TestRecoverDoesNotBackfillNonForwardUploadingRecord pins that the completion
// back-fill is scoped to collector forwards: a download (KindGet) left in the
// same uploading+done shape keeps its existing recovery behaviour (blocked for
// review, no synthetic deadline) so download/recording semantics do not change.
func TestRecoverDoesNotBackfillNonForwardUploadingRecord(t *testing.T) {
	dir := t.TempDir()
	ledgerPath := filepath.Join(dir, "task-ledger.json")
	media := writeRecoveryMedia(t, dir, "download.mp4")
	now := time.Now().UTC()

	ledger, err := NewLedger(ledgerPath)
	if err != nil {
		t.Fatal(err)
	}
	record := Record{
		ID: "get-uploading", Status: StatusUploading, ManagedByTGBot: true,
		ArtifactPaths: []string{media}, CreatedAt: now, UpdatedAt: now,
		Task: Task{
			ID: "get-uploading", Kind: KindGet, Status: StatusUploading,
			MediaPaths: []string{media}, CreatedAt: now, UpdatedAt: now,
		},
		Deliveries: []Delivery{{
			TargetID: "tg", Required: true, Platform: PlatformTelegram,
			Status: DeliveryDone, Attempts: 1, UpdatedAt: now,
		}},
		Queue: QueueMetadata{State: QueueRunning, Generation: 1},
	}
	if _, _, err := ledger.CreateOrGet(record); err != nil {
		t.Fatal(err)
	}

	restarted := reloadLedger(t, ledgerPath)
	if _, _, err := restarted.RecoverQueueOnStartup(now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	got, ok := restarted.Get("get-uploading")
	if !ok {
		t.Fatal("record disappeared after recovery")
	}
	if got.Status != StatusFailed || got.Queue.State != QueueBlocked {
		t.Fatalf("non-forward recovery changed: status=%s queue=%s, want failed/blocked", got.Status, got.Queue.State)
	}
	if !got.CleanupAfter.IsZero() {
		t.Fatalf("non-forward record must not be given a cleanup deadline: %s", got.CleanupAfter)
	}
}
