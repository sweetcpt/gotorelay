package tasks

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestScanForwardCleanupBackfillCandidatesIsReadOnlyDryRun(t *testing.T) {
	dir := t.TempDir()
	ledger, err := NewLedger(filepath.Join(dir, "ledger.json"))
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	writeFile := func(name, content string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	mediaA := writeFile("a.mp4", "0123456789")
	mediaC := writeFile("c.mp4", "c")
	mediaD := writeFile("d.mp4", "d")
	mediaE := writeFile("e.mp4", "e")
	shared := writeFile("shared.mp4", "shared")
	missing := filepath.Join(dir, "missing.mp4")

	base := func(id, path string) Record {
		return Record{
			ID: id, Status: StatusDone, ManagedByTGBot: true,
			ArtifactPaths: []string{path}, CreatedAt: now, UpdatedAt: now,
			Task: Task{
				ID: id, Kind: KindForward, SourceOwnership: SourceOwnedByTGBot,
				Status: StatusDone, MediaPaths: []string{path}, CreatedAt: now, UpdatedAt: now,
			},
			Deliveries: []Delivery{{
				TargetID: "tg", Required: true, Platform: PlatformTelegram,
				Status: DeliveryDone, Attempts: 1, UpdatedAt: now,
			}},
		}
	}

	candidateA := base("candidate-a", mediaA)
	candidateB := base("candidate-b", missing)

	external := base("external", mediaC)
	external.ManagedByTGBot = false
	external.Task.SourceOwnership = SourceOwnedExternal

	scheduled := base("already-scheduled", mediaD)
	scheduled.CleanupAfter = now.Add(time.Hour)

	pending := base("pending", mediaE)
	pending.Deliveries[0].Status = DeliveryPending

	sharedRecord := base("shared", shared)
	ref := Task{ID: "replay-ref", Kind: KindForward, MediaPaths: []string{shared}, Target: Target{Kind: PeerChannel, ID: 9}}
	refRecord := RecordForTask(ref, "replay", false)
	refRecord.Status = StatusUploading
	refRecord.ArtifactPaths = []string{shared}

	for _, record := range []Record{candidateA, candidateB, external, scheduled, pending, sharedRecord, refRecord} {
		if _, _, err := ledger.CreateOrGet(record); err != nil {
			t.Fatalf("create %s: %v", record.ID, err)
		}
	}

	stat := ledger.ScanForwardCleanupBackfillCandidates()
	if stat.Count != 2 {
		t.Fatalf("candidate count = %d, want 2", stat.Count)
	}
	if want := int64(len("0123456789")); stat.Bytes != want {
		t.Fatalf("candidate bytes = %d, want %d", stat.Bytes, want)
	}
	if stat.SharedCount != 1 {
		t.Fatalf("shared candidate count = %d, want 1", stat.SharedCount)
	}
	if want := int64(len("shared")); stat.SharedBytes != want {
		t.Fatalf("shared candidate bytes = %d, want %d", stat.SharedBytes, want)
	}

	// Dry-run must not write a deadline or delete anything.
	for _, id := range []string{"candidate-a", "candidate-b", "shared"} {
		got, found := ledger.Get(id)
		if !found {
			t.Fatalf("%s disappeared from the ledger", id)
		}
		if !got.CleanupAfter.IsZero() {
			t.Fatalf("dry-run persisted a deadline on %s: %s", id, got.CleanupAfter)
		}
	}
	if _, err := os.Stat(mediaA); err != nil {
		t.Fatalf("dry-run removed a candidate artifact: %v", err)
	}
}
