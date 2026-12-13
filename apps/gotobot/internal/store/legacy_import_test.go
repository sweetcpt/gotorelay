package store

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestStageLegacyIsAtomicAndPreservesUnknownFields(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	s, err := Open(ctx, filepath.Join(root, "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ledger := filepath.Join(root, "ledger.json")
	archive := filepath.Join(root, "archive.json")
	if err = os.WriteFile(ledger, []byte(`[{"id":"a","extra":{"unknown":1}}]`), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(archive, []byte(`{"a":{"status":"legacy_seen"}`), 0600); err != nil {
		t.Fatal(err)
	}
	sources := []LegacySource{{Kind: LegacyTaskLedger, Path: ledger}, {Kind: LegacyArchive, Path: archive}}
	if _, err = s.StageLegacy(ctx, sources); err == nil {
		t.Fatal("truncated input accepted")
	}
	var n int
	if err = s.read.QueryRowContext(ctx, `SELECT count(*) FROM legacy_records`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("rollback count=%d err=%v", n, err)
	}
	if err = os.WriteFile(archive, []byte(`{"a":{"status":"legacy_seen"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	counts, err := s.StageLegacy(ctx, sources)
	if err != nil || counts[LegacyTaskLedger] != 1 || counts[LegacyArchive] != 1 {
		t.Fatalf("counts=%v err=%v", counts, err)
	}
	var raw string
	if err = s.read.QueryRowContext(ctx, `SELECT payload_json FROM legacy_records WHERE source_kind=? AND record_key='a'`, LegacyTaskLedger).Scan(&raw); err != nil || raw != `{"id":"a","extra":{"unknown":1}}` {
		t.Fatalf("raw=%q err=%v", raw, err)
	}
	counts, err = s.StageLegacy(ctx, sources)
	if err != nil || counts[LegacyTaskLedger] != 1 || counts[LegacyArchive] != 1 {
		t.Fatalf("repeat counts=%v err=%v", counts, err)
	}
	if err = os.WriteFile(archive, []byte(`{"a":{"status":"baseline"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = s.StageLegacy(ctx, sources); err == nil {
		t.Fatal("changed source silently reused")
	}
}

func TestStageLegacyRejectsDuplicateKeysWithoutPartialCommit(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	s, err := Open(ctx, filepath.Join(root, "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	path := filepath.Join(root, "ledger")
	if err = os.WriteFile(path, []byte(`[{"id":"a"},{"id":"a"}]`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = s.StageLegacy(ctx, []LegacySource{{Kind: LegacyTaskLedger, Path: path}}); err == nil {
		t.Fatal("duplicate accepted")
	}
	var n int
	if err = s.read.QueryRowContext(ctx, `SELECT count(*) FROM legacy_records`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("count=%d err=%v", n, err)
	}
}
