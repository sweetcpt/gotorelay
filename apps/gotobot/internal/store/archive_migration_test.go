package store

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProjectLegacyArchivePreservesStatusesAndRecords(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	s, err := Open(ctx, filepath.Join(root, "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	path := filepath.Join(root, "archive.json")
	data := `{"x:a:1":{"source":{"platform":"X","account":"@A","content_id":"1"},"status":"legacy_seen","extra":"kept"},"x:a:2":{"source":{"platform":"x","account":"a","content_id":"2"},"status":"baseline"}}`
	if err = os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = s.StageLegacy(ctx, []LegacySource{{Kind: LegacyArchive, Path: path}}); err != nil {
		t.Fatal(err)
	}
	count, err := s.ProjectLegacyArchive(ctx)
	if err != nil || count != 2 {
		t.Fatalf("count=%d err=%v", count, err)
	}
	var status, raw string
	var baseline int
	if err = s.read.QueryRowContext(ctx, `SELECT status,record_json FROM collector_archive WHERE archive_key='x:a:1'`).Scan(&status, &raw); err != nil || status != "legacy_seen" || !strings.Contains(raw, `"extra":"kept"`) {
		t.Fatalf("status=%q rawEmpty=%v err=%v", status, raw == "", err)
	}
	if err = s.read.QueryRowContext(ctx, `SELECT is_baseline FROM seen_archive WHERE source_key='x:a' AND content_id='1'`).Scan(&baseline); err != nil || baseline != 0 {
		t.Fatalf("legacy baseline=%d err=%v", baseline, err)
	}
	if err = s.read.QueryRowContext(ctx, `SELECT is_baseline FROM seen_archive WHERE source_key='x:a' AND content_id='2'`).Scan(&baseline); err != nil || baseline != 1 {
		t.Fatalf("baseline=%d err=%v", baseline, err)
	}
	count, err = s.ProjectLegacyArchive(ctx)
	if err != nil || count != 2 {
		t.Fatalf("repeat count=%d err=%v", count, err)
	}
}

func TestProjectLegacyArchiveRollsBackInvalidBatch(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	s, err := Open(ctx, filepath.Join(root, "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	path := filepath.Join(root, "archive.json")
	if err = os.WriteFile(path, []byte(`{"valid":{"source":{"platform":"x","account":"a","content_id":"1"},"status":"legacy_seen"},"bad":{"source":{"platform":"x"},"status":"baseline"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = s.StageLegacy(ctx, []LegacySource{{Kind: LegacyArchive, Path: path}}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ProjectLegacyArchive(ctx); err == nil {
		t.Fatal("invalid identity accepted")
	}
	var count int
	if err = s.read.QueryRowContext(ctx, `SELECT count(*) FROM collector_archive`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("partial projection=%d err=%v", count, err)
	}
}
