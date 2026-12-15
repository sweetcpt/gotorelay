package store

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProjectLegacyReplayLedgerPreservesUncertainMessageAcrossRestart(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dbPath := filepath.Join(root, "gotorelay.db")
	s, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	legacyPath := filepath.Join(root, "collector-replay.json")
	legacy := `{"target-x\u0000x:a\u0000a":{"id":"target-x\u0000x:a\u0000a","source_key":"x:a","room_id":"a","target_id":"target-x","target":{},"status":"attention","total_seen":1,"completed":0,"last_error":"uncertain_delivery","updated_at":"2026-12-14T12:00:00Z","messages":{"x:a:1":{"status":"sending","updated_at":"2026-12-14T12:00:00Z","external_id":"maybe-accepted"}}}}`
	if err := os.WriteFile(legacyPath, []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.StageLegacy(ctx, []LegacySource{{Kind: LegacyReplayLedger, Path: legacyPath}}); err != nil {
		t.Fatal(err)
	}
	count, err := s.ProjectLegacyReplayLedger(ctx)
	if err != nil || count != 1 {
		t.Fatalf("projection count=%d err=%v", count, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	rows, err := s.LoadReplayRecords()
	if err != nil || len(rows) != 1 {
		t.Fatalf("loaded replay records=%d err=%v", len(rows), err)
	}
	var record replayLedgerRecord
	if err := json.Unmarshal(rows[0], &record); err != nil {
		t.Fatal(err)
	}
	var message replayLedgerMessageMeta
	if err := json.Unmarshal(record.Messages["x:a:1"], &message); err != nil {
		t.Fatal(err)
	}
	if record.Status != "attention" || message.Status != "sending" || !strings.Contains(string(record.Messages["x:a:1"]), `"external_id":"maybe-accepted"`) {
		t.Fatalf("uncertain replay state changed: %#v", record)
	}
	// A runtime update serializes known fields only; the migrated receipt must survive.
	if err := s.SaveReplayRecord(record.ID, []byte(`{"id":"target-x\u0000x:a\u0000a","source_key":"x:a","room_id":"a","target_id":"target-x","target":{},"status":"attention","messages":{"x:a:1":{"status":"sending"}}}`)); err != nil {
		t.Fatal(err)
	}
	rows, err = s.LoadReplayRecords()
	if err != nil || len(rows) != 1 || !strings.Contains(string(rows[0]), `"external_id":"maybe-accepted"`) {
		t.Fatalf("receipt lost after runtime update: %q err=%v", rows, err)
	}
	if count, err := s.ProjectLegacyReplayLedger(ctx); err != nil || count != 1 {
		t.Fatalf("repeat projection count=%d err=%v", count, err)
	}
}

func TestSaveReplayRecordRollsBackRunAndMessagesTogether(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	raw := []byte(`{"id":"run","source_key":"x:a","room_id":"a","target_id":"target","target":{},"status":"running","messages":{"one":{"status":"sending"}}}`)
	if err := s.SaveReplayRecord("run", raw); err != nil {
		t.Fatal(err)
	}
	bad := []byte(`{"id":"run","source_key":"x:a","room_id":"a","target_id":"target","target":{},"status":"running","messages":{"":{"status":"sending"}}}`)
	if err := s.SaveReplayRecord("run", bad); err == nil {
		t.Fatal("invalid message identity accepted")
	}
	rows, err := s.LoadReplayRecords()
	if err != nil || len(rows) != 1 || string(rows[0]) == string(bad) {
		t.Fatalf("previous replay record lost after rollback: rows=%q err=%v", rows, err)
	}
	var count int
	if err := s.read.QueryRowContext(ctx, `SELECT count(*) FROM collector_replay_messages WHERE replay_id='run'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("message rows=%d err=%v", count, err)
	}
}
