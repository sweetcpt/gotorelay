package store

import (
	"path/filepath"
	"testing"
)

func TestInstagramStartupClearsOnlyAbandonedWork(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "gotorelay.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.write.ExecContext(ctx, `
CREATE TABLE IF NOT EXISTS platform_session_runtime (
 pool_name TEXT PRIMARY KEY REFERENCES platform_sessions(pool_name) ON DELETE CASCADE,
 token TEXT NOT NULL DEFAULT '',
 account_id TEXT NOT NULL DEFAULT '',
 operation_key TEXT NOT NULL DEFAULT '',
 pool_generation INTEGER NOT NULL DEFAULT 0,
 account_generation INTEGER NOT NULL DEFAULT 0,
 next_request_at INTEGER NOT NULL DEFAULT 0,
 interrupted INTEGER NOT NULL DEFAULT 0 CHECK(interrupted IN (0,1)),
 started_at INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE platform_session_discoveries(pool_name TEXT,operation_key TEXT,claimed_at INTEGER,PRIMARY KEY(pool_name,operation_key));
INSERT INTO platform_sessions(pool_name,status,generation,pause_reason) VALUES('instagram_shared','paused',1,'interrupted');
INSERT INTO platform_session_runtime(pool_name,token,interrupted,pool_generation) VALUES('instagram_shared','abandoned',1,1);
INSERT INTO platform_session_accounts(pool_name,account_id,fingerprint,generation) VALUES('instagram_shared','a','fixture',1);
INSERT INTO platform_session_discoveries VALUES('instagram_shared','discover:a',123);
INSERT INTO ops_accounts(account_id,platform,display_name,purpose,enabled,status) VALUES('a','instagram','original','test',1,'active');
INSERT INTO tasks(id,dedupe_key,request_fingerprint,site,account,content_id,status,payload_json,created_at,updated_at) VALUES('task','key','fp','instagram','a','item','queued','{}',1,1);`)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for range 2 {
		if err = db.MigratePlatformSessionRuntime(ctx); err != nil {
			t.Fatal(err)
		}
		var ok bool
		err = db.read.QueryRowContext(ctx, `SELECT
 EXISTS(SELECT 1 FROM platform_sessions WHERE pool_name='instagram_shared' AND generation=1 AND status='active' AND pause_reason='') AND
 EXISTS(SELECT 1 FROM platform_session_runtime WHERE pool_name='instagram_shared' AND token='' AND interrupted=0) AND
 EXISTS(SELECT 1 FROM platform_session_accounts WHERE account_id='a' AND fingerprint='fixture' AND generation=1) AND
 EXISTS(SELECT 1 FROM platform_session_discoveries WHERE operation_key='discover:a' AND claimed_at=123) AND
 EXISTS(SELECT 1 FROM ops_accounts WHERE account_id='a' AND display_name='original') AND
 EXISTS(SELECT 1 FROM tasks WHERE id='task' AND status='queued' AND payload_json='{}')`).Scan(&ok)
		if err != nil {
			t.Fatal(err)
		}
		if err = db.CheckPlatformPacing(ctx, "instagram_shared", "download:after_restart", 0); err != nil {
			t.Fatal(err)
		}
		if !ok {
			t.Fatal("startup failed to release stale occupancy or changed business data")
		}
	}
}
