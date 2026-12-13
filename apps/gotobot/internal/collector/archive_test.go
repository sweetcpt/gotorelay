package collectors

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gotobot/internal/scheduler/tasks"
)

func TestArchiveDedupeDoesNotPersistSignedMediaURL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "archive.json")
	mediaRoot := t.TempDir()
	store, err := NewArchiveStore(ArchiveConfig{Path: path, MediaRoot: mediaRoot})
	if err != nil {
		t.Fatalf("NewArchiveStore: %v", err)
	}
	post := testCollectedPost()
	if _, err := store.SaveDiscovered(post, []string{filepath.Join(mediaRoot, "item.jpg")}); err != nil {
		t.Fatalf("SaveDiscovered: %v", err)
	}
	post.Text = "updated"
	if _, err := store.SaveDiscovered(post, nil); err != nil {
		t.Fatalf("SaveDiscovered duplicate: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read archive: %v", err)
	}
	if strings.Contains(string(data), "signed-token") || strings.Contains(string(data), mediaRoot) {
		t.Fatalf("archive persisted sensitive URL or absolute path: %s", data)
	}
	record, ok, err := store.Get(post.ExternalKey())
	if err != nil || !ok || record.Text != "updated" {
		t.Fatalf("archive record = %#v, found=%v, err=%v", record, ok, err)
	}
	public := store.Public(record)
	if strings.Contains(string(mustJSON(t, public)), "local_path") || strings.Contains(string(mustJSON(t, public)), "signed-token") {
		t.Fatalf("public archive exposed internal media data: %#v", public)
	}
}

func TestShowroomLiveStartNotificationIsDeduplicatedAcrossArchiveReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "archive.json")
	store, err := NewArchiveStore(ArchiveConfig{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	var sent []string
	post := CollectedPost{
		Source: SourceIdentity{Platform: "showroom", Account: "room-42", ContentID: "live-abc"},
		Kind:   "live_start", Author: "示例成员13", DiscoveredAt: time.Date(2026, 11, 23, 8, 47, 0, 0, time.UTC),
		Metadata: map[string]string{"live_id": "record-abc"},
	}
	handler := NewArchivePostHandler(store, nil, &recordingPostSubmitter{}, ArchiveHandlerConfig{
		LiveNotifier: func(_ context.Context, message string) error { sent = append(sent, message); return nil },
	})
	if err := handler.Handle(context.Background(), post, false); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 || !strings.Contains(sent[0], "#示例成员13 #Showroom") || !strings.Contains(sent[0], "17:47:00 JST 确认开播") || !strings.Contains(sent[0], "录制编号：record-abc") {
		t.Fatalf("live notice = %#v", sent)
	}
	storeAfterRestart, err := NewArchiveStore(ArchiveConfig{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	restarted := NewArchivePostHandler(storeAfterRestart, nil, &recordingPostSubmitter{}, ArchiveHandlerConfig{
		LiveNotifier: func(_ context.Context, message string) error { sent = append(sent, message); return nil },
	})
	if err := restarted.Handle(context.Background(), post, false); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 {
		t.Fatalf("duplicate live notice after archive reload: %#v", sent)
	}
}

func TestArchiveDedupeDoesNotPersistSensitiveMetadata(t *testing.T) {
	path := filepath.Join(t.TempDir(), "archive.json")
	store, err := NewArchiveStore(ArchiveConfig{Path: path})
	if err != nil {
		t.Fatalf("NewArchiveStore: %v", err)
	}
	post := testCollectedPost()
	post.Media = nil
	post.Metadata = map[string]string{
		"live_id":    "live-1",
		"stream_url": "https://stream.invalid/live.m3u8?sig=secret",
		"ffmpeg_cmd": "ffmpeg -i https://stream.invalid/live.m3u8",
		"detail":     "Bearer real-token-value",
	}
	if _, err := store.SaveDiscovered(post, nil); err != nil {
		t.Fatalf("SaveDiscovered: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read archive: %v", err)
	}
	if strings.Contains(string(data), "stream_url") || strings.Contains(string(data), "secret") || strings.Contains(string(data), "ffmpeg_cmd") {
		t.Fatalf("archive persisted sensitive metadata: %s", data)
	}
	if !strings.Contains(string(data), "live_id") || strings.Contains(string(data), "real-token-value") {
		t.Fatalf("archive dropped safe live metadata: %s", data)
	}
}

func TestArchiveRemovesURLUserinfoBeforePersistence(t *testing.T) {
	store, err := NewArchiveStore(ArchiveConfig{Path: filepath.Join(t.TempDir(), "archive.json")})
	if err != nil {
		t.Fatalf("NewArchiveStore: %v", err)
	}
	post := testCollectedPost()
	post.Media = nil
	post.URL = "https://user:password@example.com/post/11?sig=secret&id=11#fragment"
	if _, err := store.SaveDiscovered(post, nil); err != nil {
		t.Fatalf("SaveDiscovered: %v", err)
	}
	record, found, err := store.Get(post.ExternalKey())
	if err != nil || !found {
		t.Fatalf("Get: found=%v err=%v", found, err)
	}
	if record.URL != "https://example.com/post/11?id=11" || strings.Contains(record.URL, "password") || strings.Contains(record.URL, "sig") {
		t.Fatalf("sanitized URL = %q", record.URL)
	}
}

func TestArchiveHandlerBaselineArchivesWithoutTask(t *testing.T) {
	store, err := NewArchiveStore(ArchiveConfig{Path: filepath.Join(t.TempDir(), "archive.json")})
	if err != nil {
		t.Fatalf("NewArchiveStore: %v", err)
	}
	sink := &recordingPostSubmitter{}
	handler := NewArchivePostHandler(store, nil, sink, ArchiveHandlerConfig{})
	if err := handler.Handle(context.Background(), testCollectedPost(), true); err != nil {
		t.Fatalf("baseline Handle: %v", err)
	}
	if sink.calls != 0 {
		t.Fatalf("baseline submit calls = %d, want 0", sink.calls)
	}
	record, ok, err := store.Get(testCollectedPost().ExternalKey())
	if err != nil || !ok || record.Status != ArchiveBaseline {
		t.Fatalf("baseline record = %#v, found=%v, err=%v", record, ok, err)
	}
}

func TestArchiveHandlerTreatsNoRouteAsRecordedState(t *testing.T) {
	store, err := NewArchiveStore(ArchiveConfig{Path: filepath.Join(t.TempDir(), "archive.json")})
	if err != nil {
		t.Fatalf("NewArchiveStore: %v", err)
	}
	sink := &recordingPostSubmitter{err: ErrNoRoute}
	handler := NewArchivePostHandler(store, nil, sink, ArchiveHandlerConfig{})
	post := testCollectedPost()
	post.Media = nil
	if err := handler.Handle(context.Background(), post, false); err != nil {
		t.Fatalf("no-route Handle: %v", err)
	}
	record, ok, err := store.Get(post.ExternalKey())
	if err != nil || !ok || record.Status != ArchiveUnrouted {
		t.Fatalf("unrouted record = %#v, found=%v, err=%v", record, ok, err)
	}
}

func TestArchiveHandlerDownloadsBeforeSubmittingTask(t *testing.T) {
	mediaServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("media"))
	}))
	defer mediaServer.Close()
	mediaRoot := t.TempDir()
	store, err := NewArchiveStore(ArchiveConfig{Path: filepath.Join(t.TempDir(), "archive.json"), MediaRoot: mediaRoot})
	if err != nil {
		t.Fatalf("NewArchiveStore: %v", err)
	}
	post := testCollectedPost()
	post.Media[0].URL = mediaServer.URL + "/signed-token"
	sink := &recordingPostSubmitter{}
	handler := NewArchivePostHandler(store, NewMediaDownloader(mediaServer.Client(), 1024), sink, ArchiveHandlerConfig{MediaRoot: mediaRoot})
	if err := handler.Handle(context.Background(), post, false); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if sink.calls != 1 || len(sink.records[0].Task.MediaPaths) != 1 {
		t.Fatalf("submitter calls/paths = %d/%#v", sink.calls, sink.records[0].Task.MediaPaths)
	}
	if _, err := os.Stat(sink.records[0].Task.MediaPaths[0]); err != nil {
		t.Fatalf("downloaded media: %v", err)
	}
	record, ok, err := store.Get(post.ExternalKey())
	if err != nil || !ok || record.Status != ArchiveTaskCreated {
		t.Fatalf("created record = %#v, found=%v, err=%v", record, ok, err)
	}
}

func TestArchiveHandlerCachesDownloadedIncrementForOfflineReplay(t *testing.T) {
	mediaServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("media"))
	}))
	defer mediaServer.Close()
	mediaRoot := t.TempDir()
	store, err := NewArchiveStore(ArchiveConfig{Path: filepath.Join(t.TempDir(), "archive.json"), MediaRoot: mediaRoot})
	if err != nil {
		t.Fatal(err)
	}
	replayCache, err := NewReplayCacheStore(filepath.Join(t.TempDir(), "replay-cache.json"), mediaRoot)
	if err != nil {
		t.Fatal(err)
	}
	post := testCollectedPost()
	post.Media[0].URL = mediaServer.URL + "/original"
	handler := NewArchivePostHandler(store, NewMediaDownloader(mediaServer.Client(), 1024), &recordingPostSubmitter{}, ArchiveHandlerConfig{MediaRoot: mediaRoot, ReplayCache: replayCache})
	if err := handler.Handle(context.Background(), post, false); err != nil {
		t.Fatal(err)
	}
	entries, err := replayCache.List("melink:talk-vault", "7")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := len(entries), 1; got != want {
		t.Fatalf("offline replay cache entries = %d, want %d", got, want)
	}
	if got := entries[0].MediaPaths[0]; got == "" {
		t.Fatal("cached increment has no original media path")
	}
}

func TestArchiveHandlerUsesReplayObserverInsteadOfNormalTaskRoute(t *testing.T) {
	mediaRoot := t.TempDir()
	store, err := NewArchiveStore(ArchiveConfig{Path: filepath.Join(t.TempDir(), "archive.json"), MediaRoot: mediaRoot})
	if err != nil {
		t.Fatal(err)
	}
	replayCache, err := NewReplayCacheStore(filepath.Join(t.TempDir(), "replay-cache.json"), mediaRoot)
	if err != nil {
		t.Fatal(err)
	}
	sink := &recordingPostSubmitter{}
	observer := &recordingReplayObserver{handled: true}
	post := testCollectedPost()
	post.Media = nil
	handler := NewArchivePostHandler(store, nil, sink, ArchiveHandlerConfig{MediaRoot: mediaRoot, ReplayCache: replayCache, ReplayObserver: observer})
	if err := handler.Handle(context.Background(), post, false); err != nil {
		t.Fatal(err)
	}
	if got, want := observer.calls, 1; got != want {
		t.Fatalf("replay observer calls = %d, want %d", got, want)
	}
	if sink.calls != 0 {
		t.Fatalf("normal task submit calls = %d, want 0", sink.calls)
	}
	record, found, err := store.Get(post.ExternalKey())
	if err != nil || !found || record.Status != ArchiveReplayCached {
		t.Fatalf("archive record = %#v, found=%v, err=%v", record, found, err)
	}
}

func TestArchiveHandlerTranslationFailureKeepsOriginalAndSubmits(t *testing.T) {
	store, err := NewArchiveStore(ArchiveConfig{Path: filepath.Join(t.TempDir(), "archive.json")})
	if err != nil {
		t.Fatalf("NewArchiveStore: %v", err)
	}
	post := testCollectedPost()
	post.Media = nil
	sink := &recordingPostSubmitter{}
	handler := NewArchivePostHandler(store, nil, sink, ArchiveHandlerConfig{Translator: fakeTranslator{err: errors.New("quota")}})
	if err := handler.Handle(context.Background(), post, false); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(sink.posts) != 1 || sink.posts[0].Text != post.Text || sink.posts[0].TranslatedText != "" {
		t.Fatalf("submitted post = %#v", sink.posts)
	}
	record, _, _ := store.Get(post.ExternalKey())
	if record.Metadata["translation_status"] != "failed" {
		t.Fatalf("translation metadata = %#v", record.Metadata)
	}
}

func TestArchiveHandlerUsesTranslationWithoutBlockingOriginalArchive(t *testing.T) {
	store, err := NewArchiveStore(ArchiveConfig{Path: filepath.Join(t.TempDir(), "archive.json")})
	if err != nil {
		t.Fatalf("NewArchiveStore: %v", err)
	}
	post := testCollectedPost()
	post.Media = nil
	sink := &recordingPostSubmitter{}
	handler := NewArchivePostHandler(store, nil, sink, ArchiveHandlerConfig{Translator: fakeTranslator{result: TranslationResult{Text: "你好"}}})
	if err := handler.Handle(context.Background(), post, false); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(sink.posts) != 1 || sink.posts[0].TranslatedText != "你好" {
		t.Fatalf("submitted translation = %#v", sink.posts)
	}
	record, _, _ := store.Get(post.ExternalKey())
	if record.TranslatedText != "你好" {
		t.Fatalf("archive translation = %#v", record)
	}
}

func testCollectedPost() CollectedPost {
	return CollectedPost{
		Source:       SourceIdentity{Platform: "melink", Account: "7", ContentID: "11"},
		Text:         "hello",
		URL:          "https://melink.invalid/post/11",
		PublishedAt:  time.Unix(100, 0).UTC(),
		DiscoveredAt: time.Unix(101, 0).UTC(),
		Media:        []MediaCandidate{{ID: "media-1", Type: "jpg", URL: "https://media.invalid/signed-token", AltText: "alt"}},
	}
}

type recordingPostSubmitter struct {
	records []tasks.Record
	posts   []CollectedPost
	calls   int
	err     error
}

type recordingReplayObserver struct {
	handled bool
	err     error
	calls   int
}

func (o *recordingReplayObserver) OwnsCachedReplay(CollectedPost) bool { return true }

func (o *recordingReplayObserver) DeliverCachedReplay(_ context.Context, _ CollectedPost) (bool, error) {
	o.calls++
	return o.handled, o.err
}

func (s *recordingPostSubmitter) Submit(_ context.Context, post CollectedPost, mediaPaths []string) (tasks.Record, bool, error) {
	s.calls++
	if s.err != nil {
		return tasks.Record{}, false, s.err
	}
	record := tasks.Record{ID: post.ExternalKey(), Task: tasks.Task{MediaPaths: append([]string(nil), mediaPaths...)}}
	s.records = append(s.records, record)
	s.posts = append(s.posts, post)
	return record, false, nil
}

type fakeTranslator struct {
	result TranslationResult
	err    error
}

func (f fakeTranslator) Translate(context.Context, string, []string) (TranslationResult, error) {
	return f.result, f.err
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal test value: %v", err)
	}
	return data
}

func TestManagedMediaPathRejectsSymlinkAncestor(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	post := testCollectedPost()
	first, err := managedMediaPath(root, post.ExternalKey(), post.Media[0], 0)
	if err != nil {
		t.Fatalf("initial managedMediaPath: %v", err)
	}
	managedDir := filepath.Dir(first)
	if err := os.RemoveAll(managedDir); err != nil {
		t.Fatalf("remove managed dir: %v", err)
	}
	if err := os.Symlink(outside, managedDir); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := managedMediaPath(root, post.ExternalKey(), post.Media[0], 0); err == nil {
		t.Fatal("managedMediaPath unexpectedly accepted a symlink ancestor")
	}
}
