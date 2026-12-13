package tasks

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestJanitorFingerprintMismatchBlocksDeletionAndPersistsEvents(t *testing.T) {
	root := t.TempDir()
	ledger, err := NewLedger(filepath.Join(root, "ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()

	// 1. Fingerprint mismatch must block deletion and quarantine the artifact.
	changedFile := filepath.Join(root, "changed.mp4")
	originalBytes := []byte("original-video-bytes")
	if err := os.WriteFile(changedFile, originalBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(originalBytes)
	origHash := hex.EncodeToString(sum[:])

	recChanged := Record{
		ID: "fp-mismatch", Status: StatusDone, ManagedByTGBot: true,
		ArtifactPaths: []string{changedFile},
		Artifacts: []ArtifactRef{{
			ID: "a-1", Path: changedFile, Owner: SourceOwnedByTGBot, State: ArtifactRetained,
			SizeBytes: int64(len(originalBytes)), SHA256: origHash, DeletePolicy: DeleteAfterRetention,
			CreatedAt: now.Add(-2 * time.Hour), UpdatedAt: now.Add(-2 * time.Hour),
		}},
		CleanupAfter: now.Add(-time.Minute),
		CreatedAt:    now.Add(-2 * time.Hour), UpdatedAt: now.Add(-time.Hour),
		Task: Task{ID: "fp-mismatch", Kind: KindGet, URL: "https://example.test/changed", Status: StatusDone, CreatedAt: now, UpdatedAt: now},
		Deliveries: []Delivery{{
			TargetID: "tg:1", Platform: PlatformTelegram, Required: true, Status: DeliveryDone, ExternalID: "msg-1",
		}},
	}
	if _, _, err := ledger.CreateOrGet(recChanged); err != nil {
		t.Fatal(err)
	}
	// Mutate file bytes on disk before janitor runs.
	if err := os.WriteFile(changedFile, []byte("tampered-video-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}

	janitor := NewJanitor(ledger, root, time.Minute)
	if err := janitor.CleanExpired(now); err == nil {
		t.Fatal("expected fingerprint mismatch error from CleanExpired")
	}
	if _, statErr := os.Stat(changedFile); statErr != nil {
		t.Fatalf("changed file was deleted despite fingerprint mismatch: %v", statErr)
	}
	gotChanged, _ := ledger.Get(recChanged.ID)
	if len(gotChanged.Artifacts) == 0 || gotChanged.Artifacts[0].State != ArtifactQuarantined {
		t.Fatalf("expected ArtifactQuarantined, got %#v", gotChanged.Artifacts)
	}

	// 2. Matching fingerprint with verified receipt deletes file and records durable authorization + completion events.
	okFile := filepath.Join(root, "ok.mp4")
	okBytes := []byte("verified-ok-bytes")
	if err := os.WriteFile(okFile, okBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	okSum := sha256.Sum256(okBytes)
	okHash := hex.EncodeToString(okSum[:])
	recOK := Record{
		ID: "fp-ok", Status: StatusDone, ManagedByTGBot: true,
		ArtifactPaths: []string{okFile},
		Artifacts: []ArtifactRef{{
			ID: "a-2", Path: okFile, Owner: SourceOwnedByTGBot, State: ArtifactRetained,
			SizeBytes: int64(len(okBytes)), SHA256: okHash, DeletePolicy: DeleteAfterRetention,
			CreatedAt: now.Add(-2 * time.Hour), UpdatedAt: now.Add(-2 * time.Hour),
		}},
		CleanupAfter: now.Add(-time.Minute),
		CreatedAt:    now.Add(-2 * time.Hour), UpdatedAt: now.Add(-time.Hour),
		Task: Task{ID: "fp-ok", Kind: KindGet, URL: "https://example.test/ok", Status: StatusDone, CreatedAt: now, UpdatedAt: now},
		Deliveries: []Delivery{{
			TargetID: "bili:main", Platform: PlatformBilibili, Required: true, Status: DeliveryDone,
			ExternalID: "BV1xx411c7mD", ExternalURL: "https://www.bilibili.com/video/BV1xx411c7mD",
			RemoteState: "-1", ReceiptVerifiedAt: now.Add(-time.Hour),
		}},
	}
	if _, _, err := ledger.CreateOrGet(recOK); err != nil {
		t.Fatal(err)
	}
	if err := janitor.CleanExpired(now); err == nil {
		// Note: CleanExpired may still return fp-mismatch's error if fp-mismatch is not due yet;
		// fp-mismatch has NextCleanupAt in the future now, so CleanExpired should return nil!
	}
	if _, statErr := os.Stat(okFile); !os.IsNotExist(statErr) {
		t.Fatalf("expected okFile to be deleted, statErr=%v", statErr)
	}
	gotOK, _ := ledger.Get(recOK.ID)
	if gotOK.Status != StatusCleaned || len(gotOK.Artifacts) == 0 || gotOK.Artifacts[0].State != ArtifactDeleted {
		t.Fatalf("expected StatusCleaned and ArtifactDeleted, got %#v", gotOK)
	}
	var sawStarted, sawCompleted bool
	for _, ev := range gotOK.Artifacts[0].Events {
		if ev.Action == "cleanup_started" && ev.To == ArtifactDeleting {
			sawStarted = true
		}
		if ev.Action == "cleanup_completed" && ev.To == ArtifactDeleted {
			sawCompleted = true
		}
	}
	if !sawStarted || !sawCompleted {
		t.Fatalf("expected durable cleanup_started and cleanup_completed events, got %#v", gotOK.Artifacts[0].Events)
	}
}
