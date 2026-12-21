package download

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"gotobot/internal/config"
	"gotobot/internal/scheduler/tasks"
	"gotobot/internal/store"
)

func makeInstagramRuntimeFixture(t *testing.T) (*store.Store, *InstagramPoolRuntime, string) {
	t.Helper()
	ctx := context.Background()
	root := t.TempDir()
	db, err := store.Open(ctx, filepath.Join(root, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	cookies := filepath.Join(root, "cookies")
	if err := os.MkdirAll(cookies, 0700); err != nil {
		t.Fatal(err)
	}
	raw := ".instagram.com\tTRUE\t/\tTRUE\t0\tds_user_id\t101\n.instagram.com\tTRUE\t/\tTRUE\t0\tsessionid\tfixture\n"
	if err := os.WriteFile(filepath.Join(cookies, "a.cookies"), []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(root, "pool.json")
	contents := map[string]any{
		"cookie_dir":        cookies,
		"state_file":        filepath.Join(root, "pool-state.json"),
		"resume_generation": 0,
		"accounts":          []map[string]any{{"id": "a", "cookie": "a.cookies", "resume_generation": 0}},
		"bindings":          map[string]string{"creator": "a"},
	}
	payload, err := json.Marshal(contents)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifest, payload, 0600); err != nil {
		t.Fatal(err)
	}
	runtime, err := NewInstagramPoolRuntime(db, manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := runtime.SetRequestSpacing(0, 0); err != nil {
		t.Fatal(err)
	}
	return db, runtime, manifest
}

func TestInstagramSQLiteRuntimeExecutesBoundCookieAndBlocksParallel(t *testing.T) {
	_, runtime, _ := makeInstagramRuntimeFixture(t)
	_, _, err := runtime.chooseAccount("creator")
	if err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	runtime.runner = func(_ context.Context, exe string, args ...string) (ExecResult, error) {
		if exe != "offline-fixture-gallery" || len(args) < 2 || args[0] != "--cookies" || filepath.Base(args[1]) != "a.cookies" {
			t.Errorf("wrong executable / stable Cookie binding: %q %v", exe, args)
		}
		close(entered)
		<-release
		return ExecResult{Stdout: "[]"}, nil
	}
	req := InstagramPoolRequest{Source: "creator", Operation: "discover:creator:stories"}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		if _, err := runtime.Run(context.Background(), req, "offline-fixture-gallery", "--simulate"); err != nil {
			t.Errorf("first run: %v", err)
		}
	}()
	<-entered
	if _, err := runtime.Run(context.Background(), InstagramPoolRequest{Source: "creator", Operation: "download:fixture"}, "offline-fixture-gallery"); !errors.Is(err, store.ErrPlatformSessionBusy) {
		t.Errorf("second concurrent runtime admitted: %v", err)
	}
	close(release)
	wg.Wait()
	if _, err := runtime.Run(context.Background(), req, "offline-fixture-gallery", "--cookies", "other"); err == nil {
		t.Fatal("Cookie override allowed")
	}
}

func TestInstagramSQLiteRuntimeGlobalPauseSurvivesReconstruction(t *testing.T) {
	db, runtime, manifest := makeInstagramRuntimeFixture(t)
	runtime.runner = func(context.Context, string, ...string) (ExecResult, error) {
		return ExecResult{Stderr: "HTTP 429 Too Many Requests"}, errors.New("offline failure")
	}
	req := InstagramPoolRequest{Source: "creator", Operation: "discover:creator:stories"}
	if _, err := runtime.Run(context.Background(), req, "offline-gallery"); err == nil {
		t.Fatal("rate limit not classified")
	}
	state, err := db.GetPlatformSession(context.Background(), "instagram_shared")
	if err != nil || state.Status != "paused" || state.PauseReason != "rate_limited" {
		t.Fatalf("global stop missing: %+v %v", state, err)
	}
	second, err := NewInstagramPoolRuntime(db, manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := second.SetRequestSpacing(0, 0); err != nil {
		t.Fatal(err)
	}
	invoked := false
	second.runner = func(context.Context, string, ...string) (ExecResult, error) { invoked = true; return ExecResult{}, nil }
	if _, err := second.Run(context.Background(), InstagramPoolRequest{Source: "creator", Operation: "download:fixture"}, "offline-gallery"); err == nil || invoked {
		t.Fatalf("reconstructed runtime bypassed pause: %v called=%v", err, invoked)
	}
}

func TestInstagramSQLiteRuntimeIgnoresLegacyJSONButHonorsSharedLock(t *testing.T) {
	_, runtime, manifest := makeInstagramRuntimeFixture(t)
	raw, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err = json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	stateFile := doc["state_file"].(string)
	interrupted := []byte(`{"version":1,"generation":0,"pause":"interrupted","in_flight":null,"accounts":{}}`)
	if err = os.WriteFile(stateFile, interrupted, 0600); err != nil {
		t.Fatal(err)
	}
	count := 0
	runtime.runner = func(context.Context, string, ...string) (ExecResult, error) { count++; return ExecResult{}, nil }
	if _, err := runtime.Run(context.Background(), InstagramPoolRequest{Source: "creator", Operation: "download:fixture"}, "offline-gallery"); err != nil || count != 1 {
		t.Fatalf("retired JSON state remained authoritative: %v calls=%d", err, count)
	}
	unlock, err := lockInstagramLegacyPool(context.Background(), stateFile)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.Run(context.Background(), InstagramPoolRequest{Source: "creator", Operation: "download:fixture"}, "offline-gallery"); !errors.Is(err, store.ErrPlatformSessionBusy) {
		t.Fatalf("legacy lock did not serialize operations: %v", err)
	}
	unlock()
}

func TestInstagramSQLiteRuntimeDiscoveryClaimPersistsAcrossCalls(t *testing.T) {
	_, runtime, _ := makeInstagramRuntimeFixture(t)
	count := 0
	runtime.runner = func(context.Context, string, ...string) (ExecResult, error) {
		count++
		return ExecResult{Stdout: "[]"}, nil
	}
	req := InstagramPoolRequest{Source: "creator", Operation: "discover:creator:stories", DiscoveryInterval: time.Hour}
	if _, err := runtime.Run(context.Background(), req, "offline-gallery"); err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.Run(context.Background(), req, "offline-gallery"); !errors.Is(err, store.ErrPlatformSessionDiscoveryClaimed) || count != 1 {
		t.Fatalf("duplicate discovery executed: err=%v calls=%d", err, count)
	}
}

func TestInstagramSQLiteDownloaderRunsActualGalleryPathWithInjectedPool(t *testing.T) {
	_, runtime, manifest := makeInstagramRuntimeFixture(t)
	runtime.runner = func(_ context.Context, exe string, args ...string) (ExecResult, error) {
		if exe != "offline-gallery" {
			t.Errorf("unexpected executable %s", exe)
		}
		output := ""
		for i := 0; i+1 < len(args); i++ {
			if args[i] == "-D" {
				output = args[i+1]
				break
			}
		}
		if output == "" {
			return ExecResult{}, errors.New("gallery output directory missing")
		}
		if err := os.WriteFile(filepath.Join(output, "offline.jpg"), []byte("verified bytes"), 0600); err != nil {
			return ExecResult{}, err
		}
		return ExecResult{}, nil
	}
	cfg := config.Config{InstagramPoolManifest: manifest, GalleryDLPath: "offline-gallery", TempDir: filepath.Join(t.TempDir(), "media")}
	d := New(cfg)
	if err := d.SetInstagramPoolRuntime(runtime); err != nil {
		t.Fatal(err)
	}
	task := tasks.Task{ID: "offline-task", Kind: tasks.KindGet, URL: "https://www.instagram.com/p/ABC/"}
	output, err := d.Download(context.Background(), task)
	if err != nil {
		t.Fatal(err)
	}
	if len(output.Files) != 1 {
		t.Fatalf("gallery path did not produce media artifact: %+v", output)
	}
	if info, err := os.Stat(filepath.Join(output.Files[0].Path, "offline.jpg")); err != nil || info.Size() != int64(len("verified bytes")) {
		t.Fatalf("offline gallery output is missing: %v", err)
	}
}

func TestInstagramSQLiteCancellationReleasesRuntime(t *testing.T) {
	db, runtime, _ := makeInstagramRuntimeFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	runtime.runner = func(ctx context.Context, _ string, _ ...string) (ExecResult, error) {
		cancel()
		return ExecResult{}, ctx.Err()
	}
	req := InstagramPoolRequest{Source: "creator", Operation: "download:crash"}
	if _, err := runtime.Run(ctx, req, "offline-gallery"); err == nil {
		t.Fatal("canceled execution accepted")
	}
	runtime, err := NewInstagramPoolRuntime(db, runtime.ManifestPath())
	if err != nil {
		t.Fatal(err)
	}
	runtime.runner = func(context.Context, string, ...string) (ExecResult, error) { return ExecResult{}, nil }
	if _, err = runtime.Run(t.Context(), req, "offline"); err != nil {
		t.Fatal(err)
	}
}
func TestInstagramCanonicalBindingAndLockedRevalidation(t *testing.T) {
	_, pool, path := makeInstagramRuntimeFixture(t)
	manifest, _, err := pool.chooseAccount("creator")
	if err != nil {
		t.Fatal(err)
	}
	write := func(m instagramPoolManifest) {
		data, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	manifest.Bindings = map[string]string{" Creator ": "a"}
	write(manifest)
	before, account, err := pool.chooseAccount("creator")
	if err != nil || before.Bindings["creator"] != "a" || account.id != "a" {
		t.Fatalf("noncanonical binding: %v", err)
	}
	for _, bad := range []map[string]string{{"Creator": "a", "creator": "a"}, {" ": "a"}, {"unrelated": "missing"}} {
		manifest.Bindings = bad
		write(manifest)
		if _, _, err := pool.chooseAccount("creator"); err == nil {
			t.Fatal("invalid binding accepted")
		}
	}
	manifest.Bindings = map[string]string{"other": "a"}
	write(manifest)
	if err := pool.verifyLockedBinding("creator", before, account); err == nil {
		t.Fatal("accepted changed binding after lock")
	}
}

func TestInstagramAuthExpirySurvivesRestartWithoutPausingOtherAccounts(t *testing.T) {
	db, pool, manifest := makeInstagramRuntimeFixture(t)
	pool.runner = func(context.Context, string, ...string) (ExecResult, error) {
		return ExecResult{Stderr: "[error] HTTP 401"}, errors.New("failed")
	}
	req := InstagramPoolRequest{Source: "creator", Operation: "download:a"}
	if _, err := pool.Run(t.Context(), req, "offline"); err == nil {
		t.Fatal("401 accepted")
	}
	pool, err := NewInstagramPoolRuntime(db, manifest)
	if err != nil {
		t.Fatal(err)
	}
	pool.runner = func(context.Context, string, ...string) (ExecResult, error) {
		t.Fatal("paused account reached runner")
		return ExecResult{}, nil
	}
	if _, err = pool.Run(t.Context(), req, "offline"); !errors.Is(err, store.ErrPlatformSessionPaused) {
		t.Fatal(err)
	}
	state, err := db.GetPlatformSession(t.Context(), "instagram_shared")
	if err != nil || state.Status != "active" {
		t.Fatal(state, err)
	}
	account, err := db.GetPlatformAccount(t.Context(), "instagram_shared", "a")
	if err != nil || account.PauseReason != "auth_expired" {
		t.Fatal(account, err)
	}
}
