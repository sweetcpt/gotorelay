package store

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestProjectLegacyPlatformSessionPreservesPauseGeneration(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	s, err := Open(ctx, filepath.Join(root, "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	path := filepath.Join(root, "instagram-session.json")
	if err = os.WriteFile(path, []byte(`{"version":1,"session_id":"main","status":"paused","reason":"rate_limited","paused_at":"2026-12-05T06:07:08Z","resume_generation":4}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err = s.StageLegacy(ctx, []LegacySource{{Kind: LegacyPlatformSession, Path: path}}); err != nil {
		t.Fatal(err)
	}
	count, err := s.ProjectLegacyPlatformSession(ctx)
	if err != nil || count != 1 {
		t.Fatalf("count=%d err=%v", count, err)
	}
	var status, reason string
	var generation int
	var pausedAt int64
	if err = s.read.QueryRowContext(ctx, `SELECT status,generation,pause_reason,paused_at FROM platform_sessions WHERE pool_name='main'`).Scan(&status, &generation, &reason, &pausedAt); err != nil {
		t.Fatal(err)
	}
	if status != "paused" || generation != 4 || reason != "rate_limited" || pausedAt <= 0 {
		t.Fatalf("status=%q generation=%d reason=%q paused=%d", status, generation, reason, pausedAt)
	}
}
