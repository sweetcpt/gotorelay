package collectors

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeReplayCacheFixture(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}

func TestReplayCacheReadsOnlyCachedFilesInChronologicalOrder(t *testing.T) {
	mediaRoot := t.TempDir()
	cache, err := NewReplayCacheStore(filepath.Join(t.TempDir(), "replay-cache.json"), mediaRoot)
	if err != nil {
		t.Fatal(err)
	}
	mediaPath := filepath.Join(mediaRoot, "replay-cache", "melink", "talk-vault", "43", "media", "oldest.jpg")
	if err := writeReplayCacheFixture(mediaPath, []byte("original-image")); err != nil {
		t.Fatal(err)
	}
	newer := CollectedPost{Source: SourceIdentity{Platform: "melink", Account: "43", ContentID: "newer"}, Text: "newer", PublishedAt: time.Date(2026, 8, 10, 2, 0, 0, 0, time.UTC)}
	undated := CollectedPost{Source: SourceIdentity{Platform: "melink", Account: "43", ContentID: "undated"}, Text: "undated", DiscoveredAt: time.Date(2026, 8, 10, 3, 0, 0, 0, time.UTC)}
	oldest := CollectedPost{
		Source: SourceIdentity{Platform: "melink", Account: "43", ContentID: "oldest"}, Text: "oldest", PublishedAt: time.Date(2026, 8, 10, 1, 0, 0, 0, time.UTC),
		Media: []MediaCandidate{{ID: "oldest-media", Type: "image"}},
	}
	if err := cache.Store(newer, nil); err != nil {
		t.Fatal(err)
	}
	if err := cache.Store(undated, nil); err != nil {
		t.Fatal(err)
	}
	if err := cache.Store(oldest, []string{mediaPath}); err != nil {
		t.Fatal(err)
	}
	entries, err := cache.List("melink:talk-vault", "43")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := len(entries), 3; got != want {
		t.Fatalf("cached entry count = %d, want %d", got, want)
	}
	if got, want := entries[0].Post.ExternalKey(), oldest.ExternalKey(); got != want {
		t.Fatalf("first cached key = %q, want %q", got, want)
	}
	if got, want := entries[1].Post.ExternalKey(), newer.ExternalKey(); got != want {
		t.Fatalf("second cached key = %q, want %q", got, want)
	}
	if got, want := entries[2].Post.ExternalKey(), undated.ExternalKey(); got != want {
		t.Fatalf("undated cached key = %q, want %q", got, want)
	}
	if got, want := entries[0].MediaPaths[0], mediaPath; got != want {
		t.Fatalf("cached media path = %q, want %q", got, want)
	}
	rooms := cache.Rooms()
	if got, want := len(rooms), 1; got != want || rooms[0].Platform != "melink" || rooms[0].RoomID != "43" || rooms[0].Count != 3 {
		t.Fatalf("cache rooms = %#v", rooms)
	}
}

func TestReplayCacheRejectsMissingOriginalMedia(t *testing.T) {
	cache, err := NewReplayCacheStore(filepath.Join(t.TempDir(), "replay-cache.json"), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	post := CollectedPost{
		Source: SourceIdentity{Platform: "melink", Account: "43", ContentID: "missing"},
		Media:  []MediaCandidate{{ID: "missing-media", Type: "image"}},
	}
	if err := cache.Store(post, []string{filepath.Join(t.TempDir(), "missing.jpg")}); err == nil {
		t.Fatal("Store accepted a missing original media file")
	}
}

func TestReplayCacheRefreshPublishedAtUpdatesOnlyMatchingCachedPosts(t *testing.T) {
	cache, err := NewReplayCacheStore(filepath.Join(t.TempDir(), "replay-cache.json"), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	discovered := time.Date(2026, 8, 17, 3, 0, 0, 0, time.UTC)
	undated := CollectedPost{
		Source:       SourceIdentity{Platform: "joylink", Account: "46", ContentID: "1305920"},
		Text:         "preserve this text",
		DiscoveredAt: discovered,
	}
	other := CollectedPost{
		Source:       SourceIdentity{Platform: "joylink", Account: "46", ContentID: "1305921"},
		Text:         "remain undated",
		DiscoveredAt: discovered,
	}
	if err := cache.Store(undated, nil); err != nil {
		t.Fatal(err)
	}
	if err := cache.Store(other, nil); err != nil {
		t.Fatal(err)
	}

	published := time.Date(2026, 8, 16, 10, 48, 52, 123000000, time.UTC)
	updated, missing, err := cache.RefreshPublishedAt([]CollectedPost{
		{Source: undated.Source, Text: "must not replace cached text", PublishedAt: published},
		{Source: SourceIdentity{Platform: "joylink", Account: "46", ContentID: "not-cached"}, PublishedAt: published},
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated != 1 || missing != 1 {
		t.Fatalf("refresh counts = updated %d missing %d, want 1/1", updated, missing)
	}
	entries, err := cache.List("joylink:kainan-joy", "46")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("cached entries = %d, want 2", len(entries))
	}
	var found CollectedPost
	for _, entry := range entries {
		if entry.Post.ExternalKey() == undated.ExternalKey() {
			found = entry.Post
		}
	}
	if !found.PublishedAt.Equal(published) || found.Text != undated.Text || !found.DiscoveredAt.Equal(discovered) {
		t.Fatalf("refreshed post = %#v", found)
	}
	rooms := cache.Rooms()
	if len(rooms) != 1 || rooms[0].MissingPublished != 1 {
		t.Fatalf("cache rooms after refresh = %#v", rooms)
	}
}

func TestReplayCacheStorePreservesPublishedAtWhenSameKeyUpdateIsUndated(t *testing.T) {
	cache, err := NewReplayCacheStore(filepath.Join(t.TempDir(), "replay-cache.json"), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source := SourceIdentity{Platform: "melink", Account: "43", ContentID: "stable"}
	published := time.Date(2026, 8, 18, 10, 48, 52, 0, time.UTC)
	if err := cache.Store(CollectedPost{Source: source, Text: "original", PublishedAt: published}, nil); err != nil {
		t.Fatal(err)
	}
	if err := cache.Store(CollectedPost{Source: source, Text: "same post", DiscoveredAt: time.Now().UTC()}, nil); err != nil {
		t.Fatal(err)
	}
	entries, err := cache.List("melink:talk-vault", "43")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("cached entries = %d, want 1", len(entries))
	}
	if !entries[0].Post.PublishedAt.Equal(published) {
		t.Fatalf("published timestamp was overwritten: got %s, want %s", entries[0].Post.PublishedAt, published)
	}
}

func TestReplayCacheListMarksCleanedMediaMissingWithoutFailingRoom(t *testing.T) {
	mediaRoot := t.TempDir()
	cache, err := NewReplayCacheStore(filepath.Join(t.TempDir(), "replay-cache.json"), mediaRoot)
	if err != nil {
		t.Fatal(err)
	}
	oldFile := filepath.Join(mediaRoot, "old.jpg")
	newFile := filepath.Join(mediaRoot, "new.jpg")
	if err := os.WriteFile(oldFile, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newFile, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 8, 18, 10, 0, 0, 0, time.UTC)
	oldPost := CollectedPost{
		Source:      SourceIdentity{Platform: "joylink", Account: "46", ContentID: "1"},
		PublishedAt: t0,
		Media:       []MediaCandidate{{ID: "m1", Type: "image"}},
	}
	newPost := CollectedPost{
		Source:      SourceIdentity{Platform: "joylink", Account: "46", ContentID: "2"},
		PublishedAt: t0.Add(time.Minute),
		Media:       []MediaCandidate{{ID: "m2", Type: "image"}},
	}
	if err := cache.Store(oldPost, []string{oldFile}); err != nil {
		t.Fatal(err)
	}
	if err := cache.Store(newPost, []string{newFile}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(oldFile); err != nil {
		t.Fatal(err)
	}

	entries, err := cache.List("joylink", "46")
	if err != nil {
		t.Fatalf("List failed after retention cleanup: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("entries = %d, want 2", len(entries))
	}
	if !entries[0].MediaMissing || len(entries[0].MediaPaths) != 0 {
		t.Fatalf("cleaned post = %+v, want MediaMissing=true and empty MediaPaths", entries[0])
	}
	if entries[1].MediaMissing || len(entries[1].MediaPaths) != 1 {
		t.Fatalf("intact post = %+v, want MediaMissing=false and 1 media path", entries[1])
	}
}
