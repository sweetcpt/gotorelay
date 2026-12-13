package melink

import (
	"os"
	"path/filepath"
	"testing"

	"gotobot/internal/collector"
	"gotobot/internal/store"
)

func TestImportTalkVaultReplayCacheUsesOnlyLocalExport(t *testing.T) {
	mediaRoot := t.TempDir()
	cacheDir := filepath.Join(mediaRoot, "replay-cache", "melink", "talk-vault", "43")
	mediaPath := filepath.Join(cacheDir, "media", "100.jpeg")
	if err := os.MkdirAll(filepath.Dir(mediaPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mediaPath, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cacheDir, "info.json"), []byte(`{"id":43,"name":"示例成员10"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cacheDir, "messages.json"), []byte(`[
  {"id":101,"talkRoomId":43,"textContent":"newer","type":"talk_message","postedDate":1786327200,"postedUsername":"示例成员10","chatMedia":[]},
  {"id":100,"talkRoomId":43,"textContent":"oldest","type":"talk_message","postedDate":1786323600,"postedUsername":"示例成员10","chatMedia":[{"id":100,"fileExtension":"jpeg","contentType":"image","localPath":"media\\100.jpeg"}]}
]`), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := collectors.NewReplayCacheStore(filepath.Join(t.TempDir(), "collector-replay-cache.json"), mediaRoot)
	if err != nil {
		t.Fatal(err)
	}
	imported, err := ImportTalkVaultReplayCache(store, cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := imported, 2; got != want {
		t.Fatalf("imported = %d, want %d", got, want)
	}
	entries, err := store.List("melink:talk-vault", "43")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := len(entries), 2; got != want {
		t.Fatalf("cached entries = %d, want %d", got, want)
	}
	if got, want := entries[0].Post.Source.ContentID, "100"; got != want {
		t.Fatalf("first content id = %q, want %q", got, want)
	}
	if got, want := entries[0].Post.Metadata["room_name"], "示例成员10"; got != want {
		t.Fatalf("room name = %q, want %q", got, want)
	}
	if got, want := entries[0].MediaPaths[0], mediaPath; got != want {
		t.Fatalf("media path = %q, want %q", got, want)
	}
}

func TestTalkVaultSQLiteImportRollsBackTruncatedExport(t *testing.T) {
	root := t.TempDir()
	db, err := store.OpenRuntime(t.Context(), filepath.Join(root, "runtime.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cache, err := collectors.NewSQLiteReplayCacheStore(db, root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "info.json"), []byte("{\"id\":43}"), 0o600); err != nil {
		t.Fatal(err)
	}
	valid := "[{\"id\":100,\"talkRoomId\":43,\"postedDate\":1786323600}"
	path := filepath.Join(root, "messages.json")
	if err := os.WriteFile(path, []byte(valid+","), 0o600); err != nil {
		t.Fatal(err)
	}
	if n, err := ImportTalkVaultReplayCache(cache, root); n != 0 || err == nil {
		t.Fatalf("truncated import returned %d, %v", n, err)
	}
	if n, err := cache.Count("melink:talk-vault", "43"); n != 0 || err != nil {
		t.Fatalf("truncated import left %d entries, error %v", n, err)
	}
	if err := os.WriteFile(path, []byte(valid+"]"), 0o600); err != nil {
		t.Fatal(err)
	}
	if n, err := ImportTalkVaultReplayCache(cache, root); n != 1 || err != nil {
		t.Fatalf("valid import returned %d, %v", n, err)
	}
}
