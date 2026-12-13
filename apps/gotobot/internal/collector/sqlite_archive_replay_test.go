package collectors

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"gotobot/internal/store"
)

func TestSQLiteArchiveAndReplayPreserveBaselineDedupeCursorAndRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "collector.db")
	mediaRoot := t.TempDir()
	db, err := store.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	archive, err := NewSQLiteArchiveStore(db, mediaRoot)
	if err != nil {
		t.Fatal(err)
	}
	cursorStore, err := NewSQLiteStateStore(db)
	if err != nil {
		t.Fatal(err)
	}
	cursor := CollectorState{SourceKey: "melink:room", Cursor: "cursor-42", BaselineReady: true, LastSuccessAt: time.Now().UTC()}
	if err := cursorStore.Save(cursor); err != nil {
		t.Fatal(err)
	}
	post := CollectedPost{Source: SourceIdentity{Platform: "MeLink", Account: "@Room", ContentID: "post-1"}, Text: "fixture", DiscoveredAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
	first, err := archive.SaveDiscovered(post, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := archive.MarkBaseline(first.ExternalKey); err != nil {
		t.Fatal(err)
	}
	if err := archive.MarkTaskCreated(first.ExternalKey, "task-1"); err != nil {
		t.Fatal(err)
	}
	if claimed, err := archive.MarkLiveNotified(first.ExternalKey); err != nil || !claimed {
		t.Fatalf("first live notification claim=%v err=%v", claimed, err)
	}
	if claimed, err := archive.MarkLiveNotified(first.ExternalKey); err != nil || claimed {
		t.Fatalf("duplicate live notification claim=%v err=%v", claimed, err)
	}
	if err := archive.MarkBaseline(first.ExternalKey); err != nil {
		t.Fatal(err)
	}
	got, found, err := archive.Get(first.ExternalKey)
	if err != nil || !found || got.Status != ArchiveTaskCreated || got.TaskID != "task-1" {
		t.Fatalf("baseline overwrote task cursor: %+v %v %v", got, found, err)
	}
	if _, err := archive.SaveDiscovered(CollectedPost{Source: post.Source, Text: "updated"}, nil); err != nil {
		t.Fatal(err)
	}
	got, _, err = archive.Get(first.ExternalKey)
	if err != nil || got.Status != ArchiveTaskCreated || got.TaskID != "task-1" || got.Text != "updated" {
		t.Fatalf("archive dedupe merge lost state: %+v err=%v", got, err)
	}
	replay, err := NewSQLiteReplayCacheStore(db, mediaRoot)
	if err != nil {
		t.Fatal(err)
	}
	published := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	entry := CollectedPost{Source: post.Source, Text: "cached", PublishedAt: published}
	if err := replay.Store(entry, nil); err != nil {
		t.Fatal(err)
	}
	if err := replay.Store(CollectedPost{Source: post.Source, Text: "updated but undated"}, nil); err != nil {
		t.Fatal(err)
	}
	items, err := replay.List("melink:room", "room")
	if err != nil || len(items) != 1 || !items[0].Post.PublishedAt.Equal(published) {
		t.Fatalf("replay dedupe lost published timestamp: %#v err=%v", items, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = store.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	archive, err = NewSQLiteArchiveStore(db, mediaRoot)
	if err != nil {
		t.Fatal(err)
	}
	got, found, err = archive.Get(first.ExternalKey)
	if err != nil || !found || got.TaskID != "task-1" || got.Status != ArchiveTaskCreated {
		t.Fatalf("archive restart lost state: %+v %v %v", got, found, err)
	}
	replay, err = NewSQLiteReplayCacheStore(db, mediaRoot)
	if err != nil {
		t.Fatal(err)
	}
	items, err = replay.List("melink:room", "room")
	if err != nil || len(items) != 1 || !items[0].Post.PublishedAt.Equal(published) {
		t.Fatalf("replay restart lost cached post: %#v err=%v", items, err)
	}
	cursorStore, err = NewSQLiteStateStore(db)
	if err != nil {
		t.Fatal(err)
	}
	restored, found, err := cursorStore.Load("melink:room")
	if err != nil || !found || restored.Cursor != "cursor-42" || !restored.BaselineReady {
		t.Fatalf("cursor restart lost state: %+v found=%v err=%v", restored, found, err)
	}
}
