package store

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProjectLegacyReplayKeepsCachedMediaMetadata(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	s, err := Open(ctx, filepath.Join(root, "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	path := filepath.Join(root, "replay.json")
	data := `{"melink:room:1":{"source":{"platform":"melink","account":"room","content_id":"1"},"text":"example","media":[{"local_path":"relative.mp4","fingerprint":"abc"}]}}`
	if err = os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = s.StageLegacy(ctx, []LegacySource{{Kind: LegacyReplayCache, Path: path}}); err != nil {
		t.Fatal(err)
	}
	count, err := s.ProjectLegacyReplay(ctx)
	if err != nil || count != 1 {
		t.Fatalf("count=%d err=%v", count, err)
	}
	var raw string
	if err = s.read.QueryRowContext(ctx, `SELECT record_json FROM collector_replay_cache WHERE source_key='melink:room' AND content_id='1'`).Scan(&raw); err != nil || !strings.Contains(raw, `"fingerprint":"abc"`) {
		t.Fatalf("missing cached data: err=%v", err)
	}
	count, err = s.ProjectLegacyReplay(ctx)
	if err != nil || count != 1 {
		t.Fatalf("repeat count=%d err=%v", count, err)
	}
}

func TestProjectLegacyReplayRollsBackInvalidIdentity(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	s, err := Open(ctx, filepath.Join(root, "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	path := filepath.Join(root, "replay.json")
	if err = os.WriteFile(path, []byte(`{"valid":{"source":{"platform":"x","account":"a","content_id":"1"}},"bad":{"source":{"platform":"x"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = s.StageLegacy(ctx, []LegacySource{{Kind: LegacyReplayCache, Path: path}}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ProjectLegacyReplay(ctx); err == nil {
		t.Fatal("invalid identity accepted")
	}
	var count int
	if err = s.read.QueryRowContext(ctx, `SELECT count(*) FROM collector_replay_cache`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("partial projection=%d err=%v", count, err)
	}
}
