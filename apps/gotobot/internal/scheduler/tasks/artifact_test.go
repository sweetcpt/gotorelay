package tasks

import (
	"path/filepath"
	"testing"
	"time"
)

func TestNormalizeRecordBackfillsExternalArtifact(t *testing.T) {
	now := time.Now().UTC()
	path := filepath.Join(t.TempDir(), "recording.mp4")
	record := normalizeRecord(Record{
		ID: "external", Status: StatusDone, UpdatedAt: now,
		Task: Task{ID: "external", Kind: KindForward, MediaPaths: []string{path}, SourceOwnership: SourceOwnedExternal},
	})
	if len(record.Artifacts) != 1 {
		t.Fatalf("artifacts = %#v", record.Artifacts)
	}
	artifact := record.Artifacts[0]
	if artifact.Path != path || artifact.Owner != SourceOwnedExternal || artifact.DeletePolicy != DeleteByExternalOwner || artifact.State != ArtifactRetained {
		t.Fatalf("artifact = %#v", artifact)
	}
	if artifact.ID == "" || len(artifact.Events) != 1 || artifact.Events[0].Action != "discovered" {
		t.Fatalf("artifact audit = %#v", artifact)
	}
}

func TestArtifactTransitionIsAuditedAndQuarantineControlsDisposition(t *testing.T) {
	now := time.Now().UTC()
	path := filepath.Join(t.TempDir(), "bad.mp4")
	record := normalizeRecord(Record{
		ID: "quarantine", Status: StatusFailed, UpdatedAt: now,
		Task: Task{ID: "quarantine", Kind: KindForward, MediaPaths: []string{path}, SourceOwnership: SourceOwnedExternal},
	})
	record.TransitionArtifacts([]string{path}, ArtifactQuarantined, "probe_failed", "invalid media", now.Add(time.Second))
	if got := record.SourceDisposition(now.Add(2 * time.Second)); got != DispositionQuarantine {
		t.Fatalf("disposition = %q", got)
	}
	artifact := record.Artifacts[0]
	if artifact.State != ArtifactQuarantined || len(artifact.Events) != 2 {
		t.Fatalf("artifact = %#v", artifact)
	}
	last := artifact.Events[len(artifact.Events)-1]
	if last.From != ArtifactRetained || last.To != ArtifactQuarantined || last.Action != "probe_failed" {
		t.Fatalf("last event = %#v", last)
	}
}

func TestDeletedArtifactRetainsAuditButDropsLegacyPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.mp4")
	record := normalizeRecord(Record{
		ID: "deleted", Status: StatusDone,
		ManagedByTGBot: true,
		ArtifactPaths:  []string{path},
		Task:           Task{ID: "deleted", Kind: KindGet, URL: "https://example.test/video", SourceOwnership: SourceOwnedByTGBot},
	})
	record.TransitionArtifacts(nil, ArtifactDeleted, "cleanup_completed", "retention_expired", time.Now().UTC())
	if len(record.ArtifactPaths) != 0 || len(record.Artifacts) != 1 || record.Artifacts[0].State != ArtifactDeleted {
		t.Fatalf("record = %#v", record)
	}
}
