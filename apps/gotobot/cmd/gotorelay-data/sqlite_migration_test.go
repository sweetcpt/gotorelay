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
	cookieDir := filepath.Join(stateDir, "instagram-cookies")
	if err := os.MkdirAll(cookieDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cookieDir, "a.cookies"), []byte(".instagram.com\tTRUE\t/\tTRUE\t0\tds_user_id\t12345\n.instagram.com\tTRUE\t/\tTRUE\t0\tsessionid\tfixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ledger := `[{"id":"task-1","status":"pending","dedupe_key":"task-1","request_fingerprint":"fp-1","deliveries":[{"target_id":"telegram:main","platform":"telegram","status":"pending"}],"task":{"id":"task-1","kind":"forward","source":{"site":"x","account":"a","content_id":"1"},"status":"pending"}}]`
	archive := `{"x:a:1":{"source":{"platform":"x","account":"a","content_id":"1"},"status":"task_created","task_id":"task-1"}}`
	replay := `{"x:a:1":{"source":{"platform":"x","account":"a","content_id":"1"},"text":"cached"}}`
	replayLedger := `{"target-x\u0000x:a\u0000a":{"id":"target-x\u0000x:a\u0000a","source_key":"x:a","room_id":"a","target_id":"target-x","target":{},"status":"attention","total_seen":1,"completed":0,"last_error":"uncertain_delivery","updated_at":"2026-12-14T12:00:00Z","messages":{"x:a:1":{"status":"sending","updated_at":"2026-12-14T12:00:00Z"}}}}`
	opsAccounts := `{"schema_version":4,"accounts":{"bili-main":{"id":"bili-main","platform":"bilibili","display_name":"Bili","purpose":"upload","enabled":true,"status":"ready","credential_ref":"secretref:bili-main"}},"telegram_targets":{"tg-main":{"id":"tg-main","platform":"telegram","chat_id":-100123,"display_name":"main","enabled":true,"verification":"verified"}},"room_rules":{"room-1":{"room_key":"room-1","source_platform":"showroom","telegram_enabled":true,"telegram_target_ids":["tg-main"],"tags":["live"]}},"notification_rules":{"notice-main":{"id":"notice-main","name":"notice","enabled":true,"event_types":["collector.live_start"],"target_ids":["tg-main"]}},"integrations":{"telegram":{"platform":"telegram","enabled":false}},"failures":[]}`
	collectorStatePath := filepath.Join(stateDir, "collector-state.json")
	poolManifestPath := filepath.Join(configDir, "instagram-pool.json")
	poolStatePath := filepath.Join(stateDir, "instagram-pool-state.json")
	poolManifest := `{"cookie_dir":"` + filepath.ToSlash(cookieDir) + `","state_file":"` + filepath.ToSlash(poolStatePath) + `","resume_generation":2,"accounts":[{"id":"a","cookie":"a.cookies","resume_generation":3}],"bindings":{"creator":"a"}}`
	poolState := `{"version":1,"generation":2,"pause":"rate_limited","in_flight":null,"next_request":0,"accounts":{"a":{"generation":3,"blocked":false,"last_outcome":"ok"}},"discoveries":{}}`
	files := map[string]string{
		filepath.Join(stateDir, "task-ledger.json"):            ledger,
		filepath.Join(stateDir, "collector-archive.json"):      archive,
		filepath.Join(stateDir, "collector-replay-cache.json"): replay,
		filepath.Join(stateDir, "collector-replay.json"):       replayLedger,
		filepath.Join(stateDir, "ops-accounts.json"):           opsAccounts,
		collectorStatePath: `{"youtube:channel-a":{"source_key":"youtube:channel-a","cursor":"20261214T120000Z","baseline_ready":true,"last_success_at":"2026-12-14T12:00:00Z","consecutive_failures":0,"updated_at":"2026-12-14T12:00:00Z"},"x:account-b":{"source_key":"x:account-b","cursor":"post-42","baseline_ready":false,"consecutive_failures":2,"updated_at":"2026-12-14T12:05:00Z"}}`,
		poolManifestPath:   poolManifest,
		poolStatePath:      poolState,
	}
	for path, body := range files {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	configBody := "collector_state_file: " + filepath.ToSlash(collectorStatePath) + "\ncollector_replay_file: " + filepath.ToSlash(filepath.Join(stateDir, "collector-replay.json")) + "\nops_accounts_file: " + filepath.ToSlash(filepath.Join(stateDir, "ops-accounts.json")) + "\ninstagram_pool_manifest: " + filepath.ToSlash(poolManifestPath) + "\ninstagram_pool_script: " + filepath.ToSlash(filepath.Join(root, "instagram_pool.py")) + "\ninstagram_pool_python: python3\n"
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
	for _, name := range []string{"task-ledger.json", "archive.json", "replay-cache.json", "replay-ledger.json", "ops-accounts.json", "instagram-pool-manifest.json", "instagram-pool-state.json", "collector-state.json"} {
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
		`SELECT count(*) FROM tasks`:                     1,
		`SELECT count(*) FROM task_deliveries`:           1,
		`SELECT count(*) FROM collector_archive`:         1,
		`SELECT count(*) FROM collector_replay_cache`:    1,
		`SELECT count(*) FROM collector_replay_runs`:     1,
		`SELECT count(*) FROM collector_replay_messages`: 1,
		`SELECT count(*) FROM ops_accounts`:              1,
		`SELECT count(*) FROM ops_telegram_targets`:      1,
		`SELECT count(*) FROM ops_room_rules`:            1,
		`SELECT count(*) FROM ops_notification_rules`:    1,
		`SELECT count(*) FROM platform_sessions`:         1,
		`SELECT count(*) FROM platform_session_accounts`: 1,
		`SELECT count(*) FROM platform_session_runtime`:  1,
		`SELECT count(*) FROM collector_state`:           2,
	} {
		var got int
		if err := db.QueryRow(query).Scan(&got); err != nil || got != want {
			t.Fatalf("%s = %d err=%v want=%d", query, got, err, want)
		}
		var poolStatus, poolReason string
		if err := db.QueryRow(`SELECT status,pause_reason FROM platform_sessions WHERE pool_name='instagram_shared'`).Scan(&poolStatus, &poolReason); err != nil || poolStatus != "paused" || poolReason != "rate_limited" {
			t.Fatalf("Instagram global risk stop not migrated: status=%q reason=%q err=%v", poolStatus, poolReason, err)
		}
		var replayStatus, messageStatus string
		if err := db.QueryRow(`SELECT status FROM collector_replay_runs WHERE target_id='target-x'`).Scan(&replayStatus); err != nil || replayStatus != "attention" {
			t.Fatalf("replay run status=%q err=%v", replayStatus, err)
		}
		if err := db.QueryRow(`SELECT status FROM collector_replay_messages WHERE external_key='x:a:1'`).Scan(&messageStatus); err != nil || messageStatus != "sending" {
			t.Fatalf("replay message status=%q err=%v", messageStatus, err)
		}
	}
	var baseline bool
	var cursor string
	if err := db.QueryRow(`SELECT json_extract(record_json,'$.baseline_ready'),json_extract(record_json,'$.cursor') FROM collector_state WHERE source_key=?`, "youtube:channel-a").Scan(&baseline, &cursor); err != nil || !baseline || cursor != "20261214T120000Z" {
		t.Fatalf("collector cursor/baseline not projected: baseline=%v cursor=%q err=%v", baseline, cursor, err)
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
