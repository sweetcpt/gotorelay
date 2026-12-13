package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestPlatformSessionRuntimeClaimRestartAndExplicitInterruptionRecovery(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "sessions.db")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	fingerprint := sessionFingerprint("login-A")
	if _, err = s.EnsurePlatformSession(ctx, "instagram_shared", 0); err != nil {
		t.Fatal(err)
	}
	if _, err = s.EnsurePlatformAccount(ctx, "instagram_shared", "a", fingerprint, 0); err != nil {
		t.Fatal(err)
	}
	claim, err := s.ClaimPlatformSession(ctx, "instagram_shared", "a", fingerprint, 0, 0, "download:fixture", 0)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err = s.ClaimPlatformSession(ctx, "instagram_shared", "a", fingerprint, 0, 0, "download:fixture", 0); !errors.Is(err, ErrPlatformSessionBusy) {
		t.Fatalf("restart bypassed in-flight marker: %v", err)
	}
	if err = s.ResetPlatformSessionInterruption(ctx, "instagram_shared", 0); !errors.Is(err, ErrPlatformSessionInterrupted) {
		t.Fatalf("unpaused operation was reset: %v", err)
	}
	if err = s.PausePlatformSession(ctx, "instagram_shared", 0, "interrupted"); err != nil {
		t.Fatal(err)
	}
	if err = s.ResumePlatformSession(ctx, "instagram_shared", 0, 1); !errors.Is(err, ErrPlatformSessionBusy) {
		t.Fatalf("operator resume bypassed interrupted state: %v", err)
	}
	if err = s.ResetPlatformSessionInterruption(ctx, "instagram_shared", 0); err != nil {
		t.Fatal(err)
	}
	if err = s.ResumePlatformSession(ctx, "instagram_shared", 0, 1); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ClaimPlatformSession(ctx, "instagram_shared", "a", fingerprint, 0, 0, "download:fixture", 0); !errors.Is(err, ErrPlatformSessionStaleGeneration) {
		t.Fatalf("stale claim admitted: %v", err)
	}
	next, err := s.ClaimPlatformSession(ctx, "instagram_shared", "a", fingerprint, 1, 0, "download:fixture", 0)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.CompletePlatformSession(ctx, claim, false, 0); !errors.Is(err, ErrPlatformSessionLeaseLost) {
		t.Fatalf("stale completion mutated new claim: %v", err)
	}
	if err = s.CompletePlatformSession(ctx, next, false, 0); err != nil {
		t.Fatal(err)
	}
}

func TestPlatformSessionRuntimeDiscoveryClaimAndAccountPause(t *testing.T) {
	ctx := context.Background()
	s := newSessionTestStore(t)
	fa, fb := sessionFingerprint("a"), sessionFingerprint("b")
	if _, err := s.EnsurePlatformSession(ctx, "instagram_shared", 4); err != nil {
		t.Fatal(err)
	}
	for id, fingerprint := range map[string]string{"a": fa, "b": fb} {
		if _, err := s.EnsurePlatformAccount(ctx, "instagram_shared", id, fingerprint, 0); err != nil {
			t.Fatal(err)
		}
	}
	claim, err := s.ClaimPlatformSession(ctx, "instagram_shared", "a", fa, 4, 0, "discover:creator:stories", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.ClaimPlatformSession(ctx, "instagram_shared", "b", fb, 4, 0, "download:fixture", 0); !errors.Is(err, ErrPlatformSessionBusy) {
		t.Fatalf("parallel account bypassed pool lock: %v", err)
	}
	if err = s.CompletePlatformSession(ctx, claim, false, 0); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ClaimPlatformSession(ctx, "instagram_shared", "b", fb, 4, 0, "discover:creator:stories", time.Hour); !errors.Is(err, ErrPlatformSessionDiscoveryClaimed) {
		t.Fatalf("same discovery replayed: %v", err)
	}
	if err = s.PausePlatformAccount(ctx, "instagram_shared", "a", 4, 0, "auth_expired"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ClaimPlatformSession(ctx, "instagram_shared", "a", fa, 4, 0, "download:fixture", 0); !errors.Is(err, ErrPlatformSessionPaused) {
		t.Fatalf("blocked login bypassed pause: %v", err)
	}
	other, err := s.ClaimPlatformSession(ctx, "instagram_shared", "b", fb, 4, 0, "download:fixture", 0)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.CompletePlatformSession(ctx, other, false, 0); err != nil {
		t.Fatal(err)
	}
}

func TestPlatformSessionRuntimeUncertainStopsUntilOperatorRecovery(t *testing.T) {
	ctx := context.Background()
	s := newSessionTestStore(t)
	fingerprint := sessionFingerprint("a")
	if _, err := s.EnsurePlatformSession(ctx, "instagram_shared", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.EnsurePlatformAccount(ctx, "instagram_shared", "a", fingerprint, 0); err != nil {
		t.Fatal(err)
	}
	claim, err := s.ClaimPlatformSession(ctx, "instagram_shared", "a", fingerprint, 0, 0, "download:fixture", 0)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.CompletePlatformSession(ctx, claim, true, 0); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ClaimPlatformSession(ctx, "instagram_shared", "a", fingerprint, 0, 0, "download:fixture", 0); err == nil {
		t.Fatal("uncertain request restarted")
	}
	if err = s.ResumePlatformSession(ctx, "instagram_shared", 0, 1); !errors.Is(err, ErrPlatformSessionBusy) {
		t.Fatalf("recovery bypassed interrupted marker: %v", err)
	}
}
