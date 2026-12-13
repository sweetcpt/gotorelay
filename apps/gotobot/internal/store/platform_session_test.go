package store

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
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

func TestPlatformSessionPauseRequiresExplicitNewGeneration(t *testing.T) {
	ctx := context.Background()
	s := newSessionTestStore(t)
	initial, err := s.EnsurePlatformSession(ctx, "instagram_shared", 7)
	if err != nil || initial.Generation != 7 || initial.Status != "active" {
		t.Fatalf("initial session: %+v, %v", initial, err)
	}
	if err := s.CheckPlatformSession(ctx, "instagram_shared", 7); err != nil {
		t.Fatal(err)
	}
	if err := s.PausePlatformSession(ctx, "instagram_shared", 7, "rate_limited"); err != nil {
		t.Fatal(err)
	}
	// Repeated risk signals preserve the original pause reason/time.
	if err := s.PausePlatformSession(ctx, "instagram_shared", 7, "challenge"); err != nil {
		t.Fatal(err)
	}
	paused, err := s.EnsurePlatformSession(ctx, "instagram_shared", 100)
	if err != nil || paused.Generation != 7 || paused.Status != "paused" || paused.PauseReason != "rate_limited" || paused.PausedAt <= 0 {
		t.Fatalf("unexpected paused session after restart: %+v, %v", paused, err)
	}
	for _, generation := range []int64{6, 7, 8, 100} {
		if err := s.CheckPlatformSession(ctx, "instagram_shared", generation); err == nil {
			t.Errorf("generation %d bypassed a persistent pause", generation)
		}
	}
	if err := s.ResumePlatformSession(ctx, "instagram_shared", 6, 8); !errors.Is(err, ErrPlatformSessionStaleGeneration) {
		t.Fatalf("stale resume = %v", err)
	}
	if err := s.ResumePlatformSession(ctx, "instagram_shared", 7, 7); err == nil {
		t.Fatal("resume accepted generation without increment")
	}
	if err := s.ResumePlatformSession(ctx, "instagram_shared", 7, 8); err != nil {
		t.Fatal(err)
	}
	if err := s.CheckPlatformSession(ctx, "instagram_shared", 8); err != nil {
		t.Fatal(err)
	}
	if err := s.CheckPlatformSession(ctx, "instagram_shared", 7); !errors.Is(err, ErrPlatformSessionStaleGeneration) {
		t.Fatalf("old generation after recovery = %v", err)
	}
	if err := s.PausePlatformSession(ctx, "instagram_shared", 7, "challenge"); !errors.Is(err, ErrPlatformSessionStaleGeneration) {
		t.Fatalf("stale worker paused recovered pool: %v", err)
	}
	if err := s.ResumePlatformSession(ctx, "instagram_shared", 8, 9); !errors.Is(err, ErrPlatformSessionNotPaused) {
		t.Fatalf("unpaused generation bump = %v", err)
	}
	active, err := s.GetPlatformSession(ctx, "instagram_shared")
	if err != nil || active.Status != "active" || active.Generation != 8 || active.PauseReason != "" || active.ResumedAt <= 0 {
		t.Fatalf("unexpected resumed session: %+v, %v", active, err)
	}
}

func TestPlatformSessionAccountAndPoolIsolation(t *testing.T) {
	ctx := context.Background()
	s := newSessionTestStore(t)
	for _, name := range []string{"instagram_shared", "instagram_other"} {
		if _, err := s.EnsurePlatformSession(ctx, name, 0); err != nil {
			t.Fatal(err)
		}
	}
	a := sessionFingerprint("account-a")
	b := sessionFingerprint("account-b")
	for _, item := range []struct{ pool, id, fingerprint string }{
		{"instagram_shared", "a", a}, {"instagram_shared", "b", b}, {"instagram_other", "a", a},
	} {
		if _, err := s.EnsurePlatformAccount(ctx, item.pool, item.id, item.fingerprint, 0); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.PausePlatformAccount(ctx, "instagram_shared", "a", 0, 0, "auth_expired"); err != nil {
		t.Fatal(err)
	}
	if err := s.CheckPlatformAccount(ctx, "instagram_shared", "a", a, 0, 0); !errors.Is(err, ErrPlatformSessionPaused) {
		t.Fatalf("blocked account allowed: %v", err)
	}
	for _, item := range []struct{ pool, id, fingerprint string }{
		{"instagram_shared", "b", b}, {"instagram_other", "a", a},
	} {
		if err := s.CheckPlatformAccount(ctx, item.pool, item.id, item.fingerprint, 0, 0); err != nil {
			t.Errorf("%s/%s was affected by another account: %v", item.pool, item.id, err)
		}
	}
	if err := s.PausePlatformSession(ctx, "instagram_shared", 0, "challenge"); err != nil {
		t.Fatal(err)
	}
	if err := s.CheckPlatformAccount(ctx, "instagram_shared", "b", b, 0, 0); !errors.Is(err, ErrPlatformSessionPaused) {
		t.Fatalf("pool pause did not block account b: %v", err)
	}
	if err := s.CheckPlatformAccount(ctx, "instagram_other", "a", a, 0, 0); err != nil {
		t.Fatalf("other pool was blocked: %v", err)
	}
	if err := s.ResumePlatformSession(ctx, "instagram_shared", 0, 1); err != nil {
		t.Fatal(err)
	}
	if err := s.CheckPlatformAccount(ctx, "instagram_shared", "a", a, 1, 0); !errors.Is(err, ErrPlatformSessionPaused) {
		t.Fatalf("pool recovery bypassed account pause: %v", err)
	}
	if err := s.ResumePlatformAccount(ctx, "instagram_shared", "a", 0, 0, 1); !errors.Is(err, ErrPlatformSessionStaleGeneration) {
		t.Fatalf("stale pool generation resumed account: %v", err)
	}
	if err := s.ResumePlatformAccount(ctx, "instagram_shared", "a", 1, 0, 1); err != nil {
		t.Fatal(err)
	}
	if err := s.CheckPlatformAccount(ctx, "instagram_shared", "a", a, 1, 1); err != nil {
		t.Fatal(err)
	}
	if err := s.CheckPlatformAccount(ctx, "instagram_shared", "a", a, 0, 1); !errors.Is(err, ErrPlatformSessionStaleGeneration) {
		t.Fatalf("old pool token bypassed recovery: %v", err)
	}
	if err := s.CheckPlatformAccount(ctx, "instagram_shared", "a", a, 1, 0); !errors.Is(err, ErrPlatformSessionStaleGeneration) {
		t.Fatalf("old account token bypassed recovery: %v", err)
	}
	if err := s.PausePlatformAccount(ctx, "instagram_shared", "a", 0, 1, "auth_expired"); !errors.Is(err, ErrPlatformSessionStaleGeneration) {
		t.Fatalf("stale pool token re-paused account: %v", err)
	}
}

func TestPlatformSessionAccountIdentityCannotRotate(t *testing.T) {
	ctx := context.Background()
	s := newSessionTestStore(t)
	if _, err := s.EnsurePlatformSession(ctx, "instagram_shared", 0); err != nil {
		t.Fatal(err)
	}
	first := sessionFingerprint("first-login")
	second := sessionFingerprint("second-login")
	if _, err := s.EnsurePlatformAccount(ctx, "instagram_shared", "login-a", first, 3); err != nil {
		t.Fatal(err)
	}
	if err := s.PausePlatformAccount(ctx, "instagram_shared", "login-a", 0, 3, "auth_expired"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.EnsurePlatformAccount(ctx, "instagram_shared", "login-a", second, 999); !errors.Is(err, ErrPlatformSessionIdentityChanged) {
		t.Fatalf("credential rotation reused account id: %v", err)
	}
	if err := s.CheckPlatformAccount(ctx, "instagram_shared", "login-a", second, 0, 3); !errors.Is(err, ErrPlatformSessionIdentityChanged) {
		t.Fatalf("mismatched login permitted: %v", err)
	}
	account, err := s.GetPlatformAccount(ctx, "instagram_shared", "login-a")
	if err != nil || account.Fingerprint != first || account.Generation != 3 || account.Status != "paused" {
		t.Fatalf("account state mutated: %+v, %v", account, err)
	}
	if err := s.ResumePlatformAccount(ctx, "instagram_shared", "login-a", 0, 3, 4); err != nil {
		t.Fatal(err)
	}
	if err := s.CheckPlatformAccount(ctx, "instagram_shared", "login-a", first, 0, 4); err != nil {
		t.Fatal(err)
	}
}

func TestPlatformSessionValidationAndMissingRowsFailClosed(t *testing.T) {
	ctx := context.Background()
	s := newSessionTestStore(t)
	if err := s.CheckPlatformSession(ctx, "not-created", 0); !errors.Is(err, ErrPlatformSessionNotFound) {
		t.Fatalf("missing pool allowed: %v", err)
	}
	for _, name := range []string{"", " ", " instagram_shared", "instagram_shared\n", "x\x00y"} {
		if _, err := s.EnsurePlatformSession(ctx, name, 0); err == nil {
			t.Errorf("accepted invalid pool key %q", name)
		}
	}
	if _, err := s.EnsurePlatformSession(ctx, "instagram_shared", -1); err == nil {
		t.Fatal("negative generation accepted")
	}
	if _, err := s.EnsurePlatformSession(ctx, "instagram_shared", 0); err != nil {
		t.Fatal(err)
	}
	if err := s.PausePlatformSession(ctx, "instagram_shared", 0, ""); err == nil {
		t.Fatal("empty reason accepted")
	}
	if err := s.CheckPlatformSession(ctx, "instagram_shared", 1); !errors.Is(err, ErrPlatformSessionUnapprovedGeneration) {
		t.Fatalf("future generation should need explicit operator resume: %v", err)
	}
	if err := s.CheckPlatformAccount(ctx, "instagram_shared", "a", sessionFingerprint("a"), 0, 0); !errors.Is(err, ErrPlatformSessionNotFound) {
		t.Fatalf("missing account allowed: %v", err)
	}
	if _, err := s.EnsurePlatformAccount(ctx, "instagram_shared", "a", "raw-id", 0); err == nil {
		t.Fatal("unhashed login identity accepted")
	}
	if _, err := s.EnsurePlatformAccount(ctx, "missing-pool", "a", sessionFingerprint("a"), 0); !errors.Is(err, ErrPlatformSessionNotFound) {
		t.Fatalf("orphan account created: %v", err)
	}
}

func TestPlatformSessionConcurrentResumeIsCompareAndSwap(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "shared.db")
	first, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if _, err := first.EnsurePlatformSession(ctx, "instagram_shared", 0); err != nil {
		t.Fatal(err)
	}
	if err := first.PausePlatformSession(ctx, "instagram_shared", 0, "rate_limited"); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	results := make([]error, 2)
	for i, s := range []*Store{first, second} {
		wg.Add(1)
		go func(i int, s *Store) {
			defer wg.Done()
			results[i] = s.ResumePlatformSession(ctx, "instagram_shared", 0, int64(i+1))
		}(i, s)
	}
	wg.Wait()
	success, stale := 0, 0
	for _, err := range results {
		switch {
		case err == nil:
			success++
		case errors.Is(err, ErrPlatformSessionStaleGeneration):
			stale++
		default:
			t.Fatalf("unexpected concurrent resume result %v", err)
		}
	}
	if success != 1 || stale != 1 {
		t.Fatalf("CAS results = %v; want one success and one stale", results)
	}
	state, err := second.GetPlatformSession(ctx, "instagram_shared")
	if err != nil || state.Status != "active" || state.Generation < 1 || state.Generation > 2 {
		t.Fatalf("committed state: %+v, %v", state, err)
	}
}

func TestPlatformSessionPausePersistsAcrossReopen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "persistent.db")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	fingerprint := sessionFingerprint("immutable-login")
	if _, err := s.EnsurePlatformSession(ctx, "instagram_shared", 2); err != nil {
		t.Fatal(err)
	}
	if _, err := s.EnsurePlatformAccount(ctx, "instagram_shared", "a", fingerprint, 5); err != nil {
		t.Fatal(err)
	}
	if err := s.PausePlatformAccount(ctx, "instagram_shared", "a", 2, 5, "auth_expired"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if pool, err := s.EnsurePlatformSession(ctx, "instagram_shared", 999); err != nil || pool.Generation != 2 {
		t.Fatalf("restart changed pool generation: %+v %v", pool, err)
	}
	if account, err := s.EnsurePlatformAccount(ctx, "instagram_shared", "a", fingerprint, 999); err != nil ||
		account.Generation != 5 || account.Status != "paused" {
		t.Fatalf("restart silently resumed account: %+v %v", account, err)
	}
	if err := s.CheckPlatformAccount(ctx, "instagram_shared", "a", fingerprint, 2, 999); !errors.Is(err, ErrPlatformSessionUnapprovedGeneration) {
		t.Fatalf("higher config generation bypassed persisted pause: %v", err)
	}
}

func TestPlatformAccountConcurrentResumeIsCompareAndSwap(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "shared.db")
	first, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	identity := sessionFingerprint("login")
	if _, err := first.EnsurePlatformSession(ctx, "instagram_shared", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := first.EnsurePlatformAccount(ctx, "instagram_shared", "a", identity, 4); err != nil {
		t.Fatal(err)
	}
	if err := first.PausePlatformAccount(ctx, "instagram_shared", "a", 1, 4, "auth_expired"); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	results := make([]error, 2)
	for i, s := range []*Store{first, second} {
		wg.Add(1)
		go func(i int, s *Store) {
			defer wg.Done()
			results[i] = s.ResumePlatformAccount(ctx, "instagram_shared", "a", 1, 4, int64(5+i))
		}(i, s)
	}
	wg.Wait()
	success, stale := 0, 0
	for _, err := range results {
		switch {
		case err == nil:
			success++
		case errors.Is(err, ErrPlatformSessionStaleGeneration):
			stale++
		default:
			t.Fatalf("unexpected concurrent account resume: %v", err)
		}
	}
	if success != 1 || stale != 1 {
		t.Fatalf("account CAS results=%v", results)
	}
	state, err := first.GetPlatformAccount(ctx, "instagram_shared", "a")
	if err != nil || state.Status != "active" || state.Generation < 5 || state.Generation > 6 {
		t.Fatalf("account state=%+v, %v", state, err)
	}
}
