package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestOpenInitializesDatabase(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state", "gotorelay.db")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for name, expected := range map[string]string{"journal_mode": "wal", "foreign_keys": "1", "busy_timeout": "5000", "cache_size": "-8000", "synchronous": "1"} {
		var actual string
		if err := s.read.QueryRowContext(ctx, "PRAGMA "+name).Scan(&actual); err != nil {
			t.Fatal(err)
		}
		if actual != expected {
			t.Errorf("%s = %q, want %q", name, actual, expected)
		}
	}
	for _, name := range []string{"tasks", "task_deliveries", "task_artifacts", "seen_archive", "platform_sessions", "telegram_peers"} {
		var count int
		if err := s.read.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?", name).Scan(&count); err != nil || count != 1 {
			t.Errorf("table %s count=%d err=%v", name, count, err)
		}
	}
}

func TestOpenUpgradesPreRuntimeSchemaInPlace(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	oldSchema := schema
	for _, line := range []string{
		"    record_state        TEXT NOT NULL DEFAULT '', -- precise tasks.Status; scheduling uses status above\n",
		"    next_cleanup_at     INTEGER NOT NULL DEFAULT 0,\n",
		"    queue_state         TEXT NOT NULL DEFAULT 'pending',\n",
		"    queue_generation    INTEGER NOT NULL DEFAULT 1,\n",
		"    queue_priority_set  INTEGER NOT NULL DEFAULT 0,\n",
		"    queue_backend       TEXT NOT NULL DEFAULT '',\n",
		"    queue_external_id   TEXT NOT NULL DEFAULT '',\n",
		"    queue_scheduled_at  INTEGER NOT NULL DEFAULT 0,\n",
		"    queue_lease_until   INTEGER NOT NULL DEFAULT 0,\n",
		"    queue_enqueued_at   INTEGER NOT NULL DEFAULT 0,\n",
		"    queue_started_at    INTEGER NOT NULL DEFAULT 0,\n",
		"    queue_finished_at   INTEGER NOT NULL DEFAULT 0,\n",
		"    queue_dispatch_attempts INTEGER NOT NULL DEFAULT 0,\n",
		"    queue_next_dispatch_at INTEGER NOT NULL DEFAULT 0,\n",
		"    queue_last_error    TEXT NOT NULL DEFAULT '',\n",
		"    queue_updated_at    INTEGER NOT NULL DEFAULT 0,\n",
		"    remote_state TEXT NOT NULL DEFAULT '',\n",
		"    reconciled_by TEXT NOT NULL DEFAULT '',\n",
		"    required     INTEGER NOT NULL DEFAULT 0,\n",
		"    route_state  TEXT NOT NULL DEFAULT '',\n",
		"    attempts     INTEGER NOT NULL DEFAULT 0,\n",
		"    manual_decision TEXT NOT NULL DEFAULT '',\n",
		"    abandoned_at INTEGER NOT NULL DEFAULT 0,\n",
		"    abandoned_by TEXT NOT NULL DEFAULT '',\n",
		"    abandon_reason TEXT NOT NULL DEFAULT '',\n",
		"    cleanup_claimed_at INTEGER NOT NULL DEFAULT 0,\n",
	} {
		oldSchema = strings.ReplaceAll(oldSchema, line, "")
	}
	if _, err := db.ExecContext(ctx, oldSchema); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for table, columns := range map[string][]string{
		"tasks":           {"record_state", "next_cleanup_at", "queue_state", "queue_generation", "queue_priority_set", "queue_backend", "queue_external_id", "queue_scheduled_at", "queue_lease_until", "queue_enqueued_at", "queue_started_at", "queue_finished_at", "queue_dispatch_attempts", "queue_next_dispatch_at", "queue_last_error", "queue_updated_at"},
		"task_deliveries": {"remote_state", "reconciled_by", "required", "route_state", "attempts", "manual_decision", "abandoned_at", "abandoned_by", "abandon_reason"},
		"task_artifacts":  {"cleanup_claimed_at"},
	} {
		for _, column := range columns {
			var n int
			if err := s.read.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('`+table+`') WHERE name=?`, column).Scan(&n); err != nil || n != 1 {
				t.Fatalf("column %s.%s count=%d err=%v", table, column, n, err)
			}
		}
	}
	var indexCount int
	if err := s.read.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='index' AND name='idx_tasks_runtime_sched'`).Scan(&indexCount); err != nil || indexCount != 1 {
		t.Fatalf("runtime scheduler index count=%d err=%v", indexCount, err)
	}
}

func TestRollbackAndConcurrentReaders(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "db.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	tx, err := s.write.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO seen_archive(source_key,content_id,seen_at) VALUES('site:acct','rolled-back',1)`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.read.QueryRowContext(ctx, `SELECT count(*) FROM seen_archive`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("rollback count=%d err=%v", n, err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				var count int
				if err := s.read.QueryRowContext(ctx, `SELECT count(*) FROM seen_archive`).Scan(&count); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	for i := 0; i < 10; i++ {
		if _, err := s.write.ExecContext(ctx, `INSERT INTO seen_archive(source_key,content_id,seen_at) VALUES('site:acct',?,1)`, i); err != nil {
			t.Fatal(err)
		}
	}
	wg.Wait()
}

func TestReopenPreservesRowsAndConnectionsEnforceForeignKeys(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "db.sqlite")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.write.ExecContext(ctx, `INSERT INTO seen_archive(source_key,content_id,seen_at) VALUES('s:a','id',1)`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var n int
	if err := s.read.QueryRowContext(ctx, `SELECT count(*) FROM seen_archive`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("reopen count=%d err=%v", n, err)
	}
	conn1, err := s.read.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn1.Close()
	conn2, err := s.read.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn2.Close()
	for _, conn := range []*sql.Conn{conn1, conn2} {
		var fk int
		if err := conn.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&fk); err != nil || fk != 1 {
			t.Fatalf("foreign_keys=%d err=%v", fk, err)
		}
	}
	if _, err := s.write.ExecContext(ctx, `INSERT INTO task_artifacts(task_id,file_path) VALUES('missing','x')`); err == nil {
		t.Fatal("foreign key violation accepted")
	}
}
