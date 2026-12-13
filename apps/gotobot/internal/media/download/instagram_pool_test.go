package download

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"gotobot/internal/config"
	"gotobot/internal/scheduler/tasks"
)

func TestInstagramPoolAdapterObservesMonitorPause(t *testing.T) {
	python := os.Getenv("TGBOT_TEST_PYTHON")
	if python == "" {
		t.Skip("set TGBOT_TEST_PYTHON to enable the cross-process pool integration test")
	}
	dir := t.TempDir()
	cookies := filepath.Join(dir, "cookies")
	if err := os.Mkdir(cookies, 0o700); err != nil {
		t.Fatal(err)
	}
	fixture := ".instagram.com\tTRUE\t/\tTRUE\t0\tds_user_id\t101\n.instagram.com\tTRUE\t/\tTRUE\t0\tsessionid\tfixture\n"
	if err := os.WriteFile(filepath.Join(cookies, "a.cookies"), []byte(fixture), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(dir, "pool.json")
	raw, err := json.Marshal(map[string]any{
		"cookie_dir": cookies, "state_file": filepath.Join(dir, "pool-state.json"),
		"accounts": []map[string]string{{"id": "a", "cookie": "a.cookies"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifest, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	monitor, err := filepath.Abs("../../../../../services/monitor")
	if err != nil {
		t.Fatal(err)
	}
	prepare := exec.Command(python, "-B", "-c", "import sys; sys.path.insert(0, sys.argv[1]); from instagram_pool import InstagramPool; InstagramPool(sys.argv[2], spacing=(0,0)).run('creator','discover',lambda p: (None,'rate_limited'))", monitor, manifest)
	if out, err := prepare.CombinedOutput(); err != nil {
		t.Fatalf("Monitor pool fixture failed: %v %s", err, out)
	}
	cfg := config.Config{
		InstagramPoolManifest: manifest, InstagramPoolScript: filepath.Join(monitor, "instagram_pool.py"),
		InstagramPoolPython: python, GalleryDLPath: "this-gallery-must-not-run",
	}
	rawURL := "https://www.instagram.com/p/123/"
	name, args, err := instagramPoolCommand(cfg, tasks.Task{ID: "id"}, 0, rawURL, []string{"--", rawURL})
	if err != nil {
		t.Fatal(err)
	}
	out, err := runCommand(context.Background(), name, args...)
	if err == nil || !strings.Contains(out.Stderr, "Instagram pool: rate_limited") {
		t.Fatalf("Go adapter missed Monitor pause: %v %s", err, out.Stderr)
	}
}

func TestInstagramPoolCommandSharesCanonicalSource(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Config{
		InstagramPoolManifest:    filepath.Join(dir, "pool.json"),
		InstagramPoolScript:      filepath.Join(dir, "instagram_pool.py"),
		InstagramPoolPython:      "python3",
		InstagramRequestSleepMin: 30 * time.Second,
		InstagramRequestSleepMax: 60 * time.Second,
		GalleryDLPath:            "gallery-dl",
	}
	task := tasks.Task{ID: "durable-id", Source: tasks.RouteSource{Site: "instagram", Account: "canonical-account"}}
	exe, args, err := instagramPoolCommand(cfg, task, 0, "https://www.instagram.com/p/123/", []string{"-D", dir})
	if err != nil || exe != "python3" {
		t.Fatalf("exe=%q err=%v", exe, err)
	}
	want := []string{"-I", "-B", cfg.InstagramPoolScript, "--", cfg.InstagramPoolManifest, "canonical-account",
		"download:durable-id:0", "30", "60", "900", "gallery-dl", "-D", dir}
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("wrong pool args: %q", args)
	}
}

func TestInstagramCookieScopeRejectsLookalikeHost(t *testing.T) {
	for _, raw := range []string{
		"https://instagram.com.invalid/p/123", "https://invalid.test/instagram.com/hello",
		"https://instagram.com@invalid.test/p/123", "http://instagram.com/p/123",
	} {
		if isInstagramURL(raw) {
			t.Fatalf("non-Instagram URL passed the Cookie scope boundary: %s", raw)
		}
	}
}
