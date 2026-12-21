package store

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
)

func newSessionTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(context.Background(), filepath.Join(t.TempDir(), "sessions.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func sessionFingerprint(id string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(id)))
}

func TestInstagramAccountIdentityAndPauseIsolation(t *testing.T) {
	db := newSessionTestStore(t)
	ctx := t.Context()
	const pool = "instagram_shared"
	if _, err := db.EnsurePlatformSession(ctx, pool); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a", "b"} {
		if _, err := db.EnsurePlatformAccount(ctx, pool, id, sessionFingerprint(id)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.EnsurePlatformAccount(ctx, pool, "a", sessionFingerprint("b")); !errors.Is(err, ErrPlatformSessionIdentityChanged) {
		t.Fatal(err)
	}
	if err := db.PausePlatformAccount(ctx, pool, "a", "auth_expired"); err != nil {
		t.Fatal(err)
	}
	for _, reason := range []string{"challenge", "rate_limited"} {
		if err := db.PausePlatformSession(ctx, pool, reason); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.MigratePlatformSessionRuntime(ctx); err != nil {
		t.Fatal(err)
	}
	p, err := db.GetPlatformSession(ctx, pool)
	if err != nil || p.PauseReason != "challenge" || p.Status != "paused" {
		t.Fatal(p, err)
	}
	for id, status := range map[string]string{"a": "paused", "b": "active"} {
		a, err := db.GetPlatformAccount(ctx, pool, id)
		if err != nil || a.Status != status {
			t.Fatal(a, err)
		}
	}
	if _, err := db.EnsurePlatformAccount(ctx, pool, "a", "bad"); err == nil {
		t.Fatal("invalid fingerprint accepted")
	}
	if err := db.PausePlatformSession(ctx, pool, "invalid reason"); err == nil {
		t.Fatal("invalid pause accepted")
	}
	if err := db.PausePlatformAccount(ctx, pool, "missing", "auth_expired"); !errors.Is(err, ErrPlatformSessionNotFound) {
		t.Fatal(err)
	}
}
