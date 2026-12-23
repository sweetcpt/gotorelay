// Package store manages the durable SQLite database used by GotoRelay.
package store

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

//go:embed schema.sql
var schema string

// Store uses one writer and a separate read pool. Every connection receives
// its own connection-local PRAGMAs via the driver DSN.
type Store struct {
	write, read *sql.DB
	instance    *os.File
}

// OpenRuntime owns the lock until both database pools close. Keep the lock
// file in place so contenders always synchronize on the same inode.
func OpenRuntime(ctx context.Context, path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path+".runtime-lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = lockRuntime(f); err != nil {
		f.Close()
		return nil, fmt.Errorf("runtime lock unavailable: %w", err)
	}
	db, err := Open(ctx, path)
	if err != nil {
		f.Close()
		return nil, err
	}
	db.instance = f
	return db, nil
}

func Open(ctx context.Context, path string) (*Store, error) {
	if path == "" {
		return nil, fmt.Errorf("sqlite path is empty")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0700); err != nil {
		return nil, err
	}
	uriPath := filepath.ToSlash(abs)
	if !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	u := &url.URL{Scheme: "file", Path: uriPath}
	q := u.Query()
	for _, pragma := range []string{"busy_timeout(5000)", "foreign_keys(1)", "synchronous(NORMAL)", "cache_size(-8000)"} {
		q.Add("_pragma", pragma)
	}
	u.RawQuery = q.Encode()
	writer, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	writer.SetMaxOpenConns(1)
	fail := func(err error) (*Store, error) { _ = writer.Close(); return nil, err }
	if _, err := writer.ExecContext(ctx, "PRAGMA journal_mode=WAL"); err != nil {
		return fail(fmt.Errorf("enable WAL: %w", err))
	}
	tx, err := writer.BeginTx(ctx, nil)
	if err != nil {
		return fail(err)
	}
	if _, err := tx.ExecContext(ctx, schema); err != nil {
		_ = tx.Rollback()
		return fail(fmt.Errorf("initialize schema: %w", err))
	}
	for _, migration := range []struct {
		table, column, definition string
	}{
		{"task_deliveries", "remote_state", `TEXT NOT NULL DEFAULT ''`},
		{"task_deliveries", "reconciled_by", `TEXT NOT NULL DEFAULT ''`},
		{"task_deliveries", "required", `INTEGER NOT NULL DEFAULT 0`},
		{"task_deliveries", "route_state", `TEXT NOT NULL DEFAULT ''`},
		{"task_deliveries", "attempts", `INTEGER NOT NULL DEFAULT 0`},
		{"task_deliveries", "manual_decision", `TEXT NOT NULL DEFAULT ''`},
		{"task_deliveries", "remote_paths_json", `TEXT NOT NULL DEFAULT ''`},
		{"task_deliveries", "ordinal", `INTEGER NOT NULL DEFAULT 0`},
		{"task_deliveries", "abandoned_at", `INTEGER NOT NULL DEFAULT 0`},
		{"task_deliveries", "abandoned_by", `TEXT NOT NULL DEFAULT ''`},
		{"task_deliveries", "abandon_reason", `TEXT NOT NULL DEFAULT ''`},
		{"task_deliveries", "openlist_web_url", `TEXT NOT NULL DEFAULT ''`},
		{"task_deliveries", "openlist_files_json", `TEXT NOT NULL DEFAULT ''`},
		{"task_deliveries", "archive_notify", `INTEGER NOT NULL DEFAULT 0 CHECK(archive_notify IN (0,1))`},
		{"task_deliveries", "archive_notified", `INTEGER NOT NULL DEFAULT 0 CHECK(archive_notified IN (0,1))`},
		{"recording_sessions", "original_path", `TEXT NOT NULL DEFAULT ''`},
		{"recording_sessions", "original_size", `INTEGER NOT NULL DEFAULT 0`},
		{"recording_sessions", "original_sha256", `TEXT NOT NULL DEFAULT ''`},
		{"recording_sessions", "delete_after_delivery", `INTEGER NOT NULL DEFAULT 0 CHECK(delete_after_delivery IN (0,1))`},
		{"task_artifacts", "cleanup_claimed_at", `INTEGER NOT NULL DEFAULT 0`},
		{"task_artifacts", "artifact_owner", `TEXT NOT NULL DEFAULT ''`},
		{"task_artifacts", "artifact_state", `TEXT NOT NULL DEFAULT ''`},
		{"task_artifacts", "delete_policy", `TEXT NOT NULL DEFAULT ''`},
		{"task_artifacts", "retain_until", `INTEGER NOT NULL DEFAULT 0`},
		{"task_artifacts", "metadata_json", `TEXT NOT NULL DEFAULT ''`},
		{"tasks", "queue_state", `TEXT NOT NULL DEFAULT 'pending'`},
		{"tasks", "next_cleanup_at", `INTEGER NOT NULL DEFAULT 0`},
		{"tasks", "record_state", `TEXT NOT NULL DEFAULT ''`},
		{"tasks", "queue_generation", `INTEGER NOT NULL DEFAULT 1`},
		{"tasks", "queue_priority_set", `INTEGER NOT NULL DEFAULT 0`},
		{"tasks", "queue_backend", `TEXT NOT NULL DEFAULT ''`},
		{"tasks", "queue_external_id", `TEXT NOT NULL DEFAULT ''`},
		{"tasks", "queue_scheduled_at", `INTEGER NOT NULL DEFAULT 0`},
		{"tasks", "queue_lease_until", `INTEGER NOT NULL DEFAULT 0`},
		{"tasks", "queue_enqueued_at", `INTEGER NOT NULL DEFAULT 0`},
		{"tasks", "queue_started_at", `INTEGER NOT NULL DEFAULT 0`},
		{"tasks", "queue_finished_at", `INTEGER NOT NULL DEFAULT 0`},
		{"tasks", "queue_dispatch_attempts", `INTEGER NOT NULL DEFAULT 0`},
		{"tasks", "queue_next_dispatch_at", `INTEGER NOT NULL DEFAULT 0`},
		{"tasks", "queue_last_error", `TEXT NOT NULL DEFAULT ''`},
		{"tasks", "queue_updated_at", `INTEGER NOT NULL DEFAULT 0`},
		{"platform_session_accounts", "last_outcome", `TEXT NOT NULL DEFAULT ''`},
		{"platform_session_accounts", "last_success_at", `INTEGER NOT NULL DEFAULT 0`},
		{"platform_session_accounts", "last_failure_at", `INTEGER NOT NULL DEFAULT 0`},
		{"platform_session_accounts", "last_used_at", `INTEGER NOT NULL DEFAULT 0`},
		{"collector_replay_messages", "record_json", `TEXT NOT NULL DEFAULT '{}'`},
		{"collector_replay_runs", "record_json", `TEXT NOT NULL DEFAULT '{}'`},
		{"ops_openlist_targets", "public_base_url", `TEXT NOT NULL DEFAULT ''`},
	} {
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pragma_table_info('`+migration.table+`') WHERE name=?)`, migration.column).Scan(&exists); err != nil {
			_ = tx.Rollback()
			return fail(fmt.Errorf("check schema %s.%s: %w", migration.table, migration.column, err))
		}
		if !exists {
			if _, err := tx.ExecContext(ctx, `ALTER TABLE `+migration.table+` ADD COLUMN `+migration.column+` `+migration.definition); err != nil {
				_ = tx.Rollback()
				return fail(fmt.Errorf("migrate schema %s.%s: %w", migration.table, migration.column, err))
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS active_cleanup_paths ON task_artifacts(task_id,file_path) WHERE cleanup_claimed_at>0 AND cleaned_at=0;
CREATE INDEX IF NOT EXISTS idx_tasks_recovery_queue ON tasks(queue_state,id) WHERE queue_state IN ('dispatching','enqueued','running');
CREATE INDEX IF NOT EXISTS idx_tasks_runtime_sched ON tasks(status,queue_state,priority DESC,queue_scheduled_at ASC,queue_next_dispatch_at ASC,created_at ASC)`); err != nil {
		_ = tx.Rollback()
		return fail(fmt.Errorf("create runtime scheduler index: %w", err))
	}
	var peerAccountColumn bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pragma_table_info('telegram_peers') WHERE name='account_id')`).Scan(&peerAccountColumn); err != nil {
		_ = tx.Rollback()
		return fail(fmt.Errorf("check peer schema: %w", err))
	}
	if !peerAccountColumn {
		// Unscoped legacy hashes remain retained under an empty account and
		// are never trusted for a specific Telegram account.
		_, err := tx.ExecContext(ctx, `CREATE TABLE telegram_peers_scoped (
 account_id TEXT NOT NULL, peer_kind TEXT NOT NULL, peer_id INTEGER NOT NULL,
 access_hash INTEGER NOT NULL DEFAULT 0, username TEXT NOT NULL DEFAULT '',
 title TEXT NOT NULL DEFAULT '', updated_at INTEGER NOT NULL,
 PRIMARY KEY (account_id,peer_kind,peer_id));
 INSERT INTO telegram_peers_scoped(account_id,peer_kind,peer_id,access_hash,username,title,updated_at)
 SELECT '',peer_kind,peer_id,access_hash,username,title,updated_at FROM telegram_peers;
 DROP TABLE telegram_peers;
 ALTER TABLE telegram_peers_scoped RENAME TO telegram_peers;`)
		if err != nil {
			_ = tx.Rollback()
			return fail(fmt.Errorf("migrate peer schema: %w", err))
		}
	}
	if err := tx.Commit(); err != nil {
		return fail(err)
	}
	reader, err := sql.Open("sqlite", u.String())
	if err != nil {
		return fail(err)
	}
	reader.SetMaxOpenConns(2)
	reader.SetMaxIdleConns(2)
	if err := reader.PingContext(ctx); err != nil {
		_ = reader.Close()
		return fail(err)
	}
	return &Store{write: writer, read: reader}, nil
}

func (s *Store) Close() error {
	err := errors.Join(s.read.Close(), s.write.Close())
	if s.instance != nil {
		err = errors.Join(err, s.instance.Close())
	}
	return err
}

// LockStreamlinkConfig shares the legacy recorder's resolved config inode
// convention. Do not unlink the lock on release.
func LockStreamlinkConfig(path string) (*os.File, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	ext := filepath.Ext(resolved)
	if ext == filepath.Base(resolved) {
		ext = ""
	}
	lock := strings.TrimSuffix(resolved, ext) + ".lock"
	if lock == resolved {
		return nil, errors.New("invalid streamlink configuration suffix")
	}
	return lockOwnerFile(lock)
}

// LockShowroomUploader excludes the old upload_and_clean cron job. Keep
// the original inode in place even after the native owner exits.
func LockShowroomUploader(dir string) (*os.File, error) {
	if !filepath.IsAbs(dir) {
		return nil, errors.New("absolute showroom owner directory required")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	return lockOwnerFile(filepath.Join(dir, ".upload_lock"))
}

func lockOwnerFile(lock string) (*os.File, error) {
	if info, err := os.Lstat(lock); err == nil && !info.Mode().IsRegular() {
		return nil, errors.New("invalid owner lock file")
	}
	f, err := os.OpenFile(lock, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	// The legacy Windows recorder locks one byte after appending to the file.
	// Lock the entire range so concurrent owners cannot choose different bytes.
	if err = lockRuntime(f); err != nil {
		f.Close()
		return nil, errors.New("recording configuration already owned")
	}
	return f, nil
}
