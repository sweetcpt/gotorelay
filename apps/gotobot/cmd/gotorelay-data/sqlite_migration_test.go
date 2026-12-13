package main

import (
	"database/sql"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	_ "modernc.org/sqlite"
)

func TestRunMigrateSQLiteBacksUpProjectsAndAtomicallyPublishes(t *testing.T) {
	root := t.TempDir()
	stateDir := filepath.Join(root, "state")
	configDir := filepath.Join(root, "config")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	ledger := `[{"id":"task-1","status":"pending","dedupe_key":"task-1","request_fingerprint":"fp-1","deliveries":[{"target_id":"telegram:main","platform":"telegram","status":"pending"}],"task":{"id":"task-1","kind":"forward","source":{"site":"x","account":"a","content_id":"1"},"status":"pending"}}]`
	archive := `{"x:a:1":{"source":{"platform":"x","account":"a","content_id":"1"},"status":"task_created","task_id":"task-1"}}`
	replay := `{"x:a:1":{"source":{"platform":"x","account":"a","content_id":"1"},"text":"cached"}}`
	sessionPath := filepath.Join(stateDir, "instagram-session.json")
	files := map[string]string{
		filepath.Join(stateDir, "task-ledger.json"):            ledger,
		filepath.Join(stateDir, "collector-archive.json"):      archive,
		filepath.Join(stateDir, "collector-replay-cache.json"): replay,
		sessionPath: `{"version":1,"session_id":"ig-main","status":"ready","resume_generation":2}`,
	}
	for path, body := range files {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	configBody := "instagram_session_state_file: " + filepath.ToSlash(sessionPath) + "\n"
	if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte(configBody), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := runMigrateSQLite([]string{"--data-dir", root}); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(stateDir, "gotorelay.db")
	if _, err := os.Stat(dbPath); err != nil {
		t.Fatal(err)
	}
	for path, want := range files {
		got, err := os.ReadFile(path)
		if err != nil || string(got) != want {
			t.Fatalf("source changed %s: got=%q err=%v", path, got, err)
		}
	}
	backups, err := filepath.Glob(filepath.Join(root, "backups", "sqlite-migration-*"))
	if err != nil || len(backups) != 1 {
		t.Fatalf("backups=%v err=%v", backups, err)
	}
	for _, name := range []string{"task-ledger.json", "archive.json", "replay-cache.json", "platform-session.json"} {
		if _, err := os.Stat(filepath.Join(backups[0], name)); err != nil {
			t.Fatalf("backup missing %s: %v", name, err)
		}
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for query, want := range map[string]int{
		`SELECT count(*) FROM tasks`:                  1,
		`SELECT count(*) FROM task_deliveries`:        1,
		`SELECT count(*) FROM collector_archive`:      1,
		`SELECT count(*) FROM collector_replay_cache`: 1,
		`SELECT count(*) FROM platform_sessions`:      1,
	} {
		var got int
		if err := db.QueryRow(query).Scan(&got); err != nil || got != want {
			t.Fatalf("%s = %d err=%v want=%d", query, got, err, want)
		}
	}
	if matches, _ := filepath.Glob(filepath.Join(stateDir, ".gotorelay.db.migrate-*")); len(matches) != 0 {
		t.Fatalf("temporary databases left behind: %v", matches)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm()&0o077 != 0 {
			t.Fatalf("database permissions are not private: %v", info.Mode().Perm())
		}
	}
	// Repeating a completed offline migration verifies the original inputs
	// without rewriting the database or creating another backup.
	if err := runMigrateSQLite([]string{"--data-dir", root}); err != nil {
		t.Fatalf("repeat migration: %v", err)
	}
	backups, err = filepath.Glob(filepath.Join(root, "backups", "sqlite-migration-*"))
	if err != nil || len(backups) != 1 {
		t.Fatalf("repeat migration created backups: %v, %v", backups, err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "task-ledger.json"), []byte("[]"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runMigrateSQLite([]string{"--data-dir", root}); err == nil {
		t.Fatal("accepted changed legacy input over existing migration")
	}
	var count int
	if err := db.QueryRow("SELECT count(*) FROM tasks").Scan(&count); err != nil || count != 1 {
		t.Fatalf("existing database changed: count=%d err=%v", count, err)
	}
}

func TestRunMigrateSQLiteFailureKeepsSourcesAndDoesNotPublishDatabase(t *testing.T) {
	root := t.TempDir()
	stateDir := filepath.Join(root, "state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	ledgerPath := filepath.Join(stateDir, "task-ledger.json")
	archivePath := filepath.Join(stateDir, "collector-archive.json")
	ledger := `[{"id":"task-1","status":"pending","dedupe_key":"task-1","request_fingerprint":"fp-1","deliveries":[{"target_id":"telegram:main","platform":"telegram","status":"pending"}],"task":{"id":"task-1","kind":"forward","status":"pending"}}]`
	badArchive := `{"broken":`
	if err := os.WriteFile(ledgerPath, []byte(ledger), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(archivePath, []byte(badArchive), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runMigrateSQLite([]string{"--data-dir", root}); err == nil {
		t.Fatal("invalid archive migration succeeded")
	}
	if _, err := os.Stat(filepath.Join(stateDir, "gotorelay.db")); !os.IsNotExist(err) {
		t.Fatalf("failed migration published database: %v", err)
	}
	for path, want := range map[string]string{ledgerPath: ledger, archivePath: badArchive} {
		got, err := os.ReadFile(path)
		if err != nil || string(got) != want {
			t.Fatalf("source changed %s: got=%q err=%v", path, got, err)
		}
	}
	backups, err := filepath.Glob(filepath.Join(root, "backups", "sqlite-migration-*"))
	if err != nil || len(backups) != 1 {
		t.Fatalf("failed migration should retain verified backup: backups=%v err=%v", backups, err)
	}
	if matches, _ := filepath.Glob(filepath.Join(stateDir, ".gotorelay.db.migrate-*")); len(matches) != 0 {
		t.Fatalf("failed migration left temp databases: %v", matches)
	}
}
