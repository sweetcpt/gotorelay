package collectors

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// The cursor is intentionally NOT needed for archive dedupe. A future scan
// can discover old content after cursor roll; the handler must still refuse
// submitting any task for the persistent, independently keyed archive entry.
func TestLegacySeenPreventsResendAfterCursorRollRestartAndRepeat(t *testing.T) {
	path := filepath.Join(t.TempDir(), "collector-archive.json")
	archive, err := NewArchiveStore(ArchiveConfig{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	const past = 1205 // above the socialfeed cursor cap of 1000
	seeds := make([]LegacyArchiveSeed, 0, past)
	for i := 0; i < past; i++ {
		seeds = append(seeds, LegacyArchiveSeed{
			Post:   CollectedPost{Source: SourceIdentity{Platform: "x", Account: "900000", ContentID: fmt.Sprintf("%d", i+1)}},
			Status: ArchiveLegacySeen,
		})
	}
	if count, err := archive.ImportLegacySeeds(seeds); err != nil || count != past {
		t.Fatalf("import: %d %v", count, err)
	}
	// The source's bounded cursor eventually evicts ID=1. Archive remains.
	for restart := 0; restart < 3; restart++ {
		archive, err = NewArchiveStore(ArchiveConfig{Path: path})
		if err != nil {
			t.Fatal(err)
		}
		sink := &recordingPostSubmitter{}
		handler := NewArchivePostHandler(archive, nil, sink, ArchiveHandlerConfig{})
		for _, id := range []string{"1", "27", "1205", "1"} {
			post := CollectedPost{Source: SourceIdentity{Platform: "x", Account: "900000", ContentID: id}}
			if err := handler.Handle(context.Background(), post, false); err != nil {
				t.Fatal(err)
			}
			got, found, err := archive.Get(post.ExternalKey())
			if err != nil || !found || got.Status != ArchiveLegacySeen || got.TaskID != "" {
				t.Fatalf("persisted legacy record changed: found=%v status=%s task=%q err=%v", found, got.Status, got.TaskID, err)
			}
		}
		if sink.calls != 0 {
			t.Fatalf("restart %d produced %d duplicate deliveries", restart, sink.calls)
		}
		if count, err := archive.ImportLegacySeeds(seeds); err != nil || count != 0 {
			t.Fatalf("repeated import = %d, %v; want idempotent zero", count, err)
		}
	}
}

func TestLegacySeenImportFailureIsAtomicAndCannotForgeReceipt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "archive.json")
	store, err := NewArchiveStore(ArchiveConfig{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	safe := LegacyArchiveSeed{Post: CollectedPost{Source: SourceIdentity{Platform: "instagram", Account: "7654", ContentID: "123"}}, Status: ArchiveLegacySeen}
	for _, bad := range []LegacyArchiveSeed{
		{Post: CollectedPost{Source: SourceIdentity{Platform: "instagram", Account: "7654", ContentID: "124"}}, Status: ArchiveTaskCreated},
		{Post: safe.Post, Status: ArchiveLegacySeen, ErrorCode: "delivered"},
		{Post: safe.Post, Status: ArchiveLegacyCompleted},
	} {
		if count, err := store.ImportLegacySeeds([]LegacyArchiveSeed{safe, bad}); err == nil || count != 0 {
			t.Fatalf("invalid batch partly accepted: %d %v", count, err)
		}
		if _, found, err := store.Get(safe.Post.ExternalKey()); found || err != nil {
			t.Fatalf("invalid import retained in memory: found=%v err=%v", found, err)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("invalid import persisted an archive: %v", err)
		}
	}
	if count, err := store.ImportLegacySeeds([]LegacyArchiveSeed{safe}); count != 1 || err != nil {
		t.Fatalf("valid legacy_seen import: %d %v", count, err)
	}
	// Existing task evidence wins. A subsequent seen import cannot downgrade
	// a real task or invent a successful target receipt.
	record := CollectedPost{Source: SourceIdentity{Platform: "instagram", Account: "7654", ContentID: "new"}}
	if _, err := store.SaveDiscovered(record, nil); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkTaskCreated(record.ExternalKey(), "actual-task"); err != nil {
		t.Fatal(err)
	}
	count, err := store.ImportLegacySeeds([]LegacyArchiveSeed{{Post: record, Status: ArchiveLegacySeen}})
	if err != nil || count != 0 {
		t.Fatalf("existing task should win: %d %v", count, err)
	}
	got, found, err := store.Get(record.ExternalKey())
	if err != nil || !found || got.Status != ArchiveTaskCreated || got.TaskID != "actual-task" {
		t.Fatalf("real task evidence downgraded: %#v found=%v err=%v", got, found, err)
	}
}

func TestArchiveNullCannotDiscardPermanentLegacySeenOnRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "collector-archive.json")
	if err := os.WriteFile(path, []byte("null"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewArchiveStore(ArchiveConfig{Path: path}); err == nil {
		t.Fatal("JSON null must block archive startup, not rebaseline or resend")
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "null" {
		t.Fatalf("invalid archive evidence must remain untouched, err=%v", err)
	}
}
