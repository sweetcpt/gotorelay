package store

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

// Race instrumentation changes SQLite timing. Always verify all rows and restart.
var raceInstrumented bool

func TestCollectorArchiveReplaySQLite100KAndRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "collector.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if db != nil {
			db.Close()
		}
	}()
	// Seed historical tasks in one transaction to exercise the same indexed
	// queries the runtime uses without staging a second in-memory ledger.
	if _, err := db.write.ExecContext(ctx, `WITH RECURSIVE sequence(n) AS (
 VALUES(0) UNION ALL SELECT n+1 FROM sequence WHERE n<99999
) INSERT INTO tasks(id,dedupe_key,request_fingerprint,site,account,content_id,status,queue_state,payload_json,created_at,updated_at)
SELECT printf('history-%06d',n),printf('history-%06d',n),'fixture','x','fixture',
 printf('post-%06d',n),'delivered','completed','{}',n+1,n+1 FROM sequence`); err != nil {
		t.Fatal(err)
	}
	archive := make([]CollectorArchiveRow, 100000)
	replay := make([]CollectorReplayRow, 100000)
	for i := 0; i < 100000; i++ {
		source := fmt.Sprintf("site:account-%04d", i%1000)
		id := fmt.Sprintf("post-%06d", i)
		key := source + ":" + id
		archive[i] = CollectorArchiveRow{ArchiveKey: key, SourceKey: source, ContentID: id, Status: "discovered", RecordJSON: `{"status":"discovered"}`}
		replay[i] = CollectorReplayRow{CacheKey: key, SourceKey: source, ContentID: id, RecordJSON: `{"source":{"platform":"site","account":"x"}}`, PublishedAt: int64(i + 1)}
	}
	started := time.Now()
	if n, err := db.PutCollectorArchiveBatchIfAbsent(ctx, archive); err != nil || n != 100000 {
		t.Fatalf("archive insert %d: %v", n, err)
	}
	if elapsed := time.Since(started); !raceInstrumented && elapsed > 30*time.Second {
		t.Fatalf("100k archive insert too slow: %s", elapsed)
	}
	started = time.Now()
	if err := db.PutCollectorReplayBatch(ctx, replay); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(started); !raceInstrumented && elapsed > 30*time.Second {
		t.Fatalf("100k replay insert too slow: %s", elapsed)
	}
	started = time.Now()
	rows, err := db.ListCollectorReplayBySource(ctx, "site:account-0007")
	if err != nil || len(rows) != 100 {
		t.Fatalf("indexed replay source rows=%d err=%v", len(rows), err)
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("indexed 100k replay query too slow: %s", elapsed)
	}
	if n, err := db.CountCollectorReplayBySource(ctx, "site:account-0007"); err != nil || n != 100 {
		t.Fatalf("replay count=%d err=%v", n, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if count, err := db.RuntimeRecordCount(); err != nil || count != 100000 {
		t.Fatalf("restarted task count=%d err=%v", count, err)
	}
	record, found, err := db.GetRuntimeRecord("history-099999")
	if err != nil || !found || record.Task.Source.ContentID != "post-099999" {
		t.Fatalf("indexed task lookup: found=%v err=%v", found, err)
	}
	if _, claimed, err := db.ClaimNextRuntimeRecord(time.Now(), time.Minute, false); err != nil || claimed {
		t.Fatalf("scheduler claimed a historical task: claimed=%v err=%v", claimed, err)
	}
	row, found, err := db.GetCollectorArchive(ctx, "site:account-0007:post-000007")
	if err != nil || !found || row.Status != "discovered" {
		t.Fatalf("archive restart row=%+v found=%v err=%v", row, found, err)
	}
	rowReplay, found, err := db.GetCollectorReplay(ctx, "site:account-0007:post-000007")
	if err != nil || !found || rowReplay.PublishedAt != 8 {
		t.Fatalf("replay restart row=%+v found=%v err=%v", rowReplay, found, err)
	}
}
