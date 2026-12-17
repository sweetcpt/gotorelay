package bootstrap

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gotobot/internal/config"
	"gotobot/internal/media/download"
	"gotobot/internal/store"
)

// Exercise the production bootstrap, subprocess, SQLite lease and cursor
// together. The fixture executable never makes an external request.
func TestNativeInstagramDiscoveryAcrossRestart(t *testing.T) {
	root := t.TempDir()
	cookies := filepath.Join(root, "profiles")
	if err := os.Mkdir(cookies, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(path, s string) {
		if err := os.WriteFile(path, []byte(s), 0700); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(cookies, "a.cookies"), ".instagram.com\tTRUE\t/\tTRUE\t0\tds_user_id\t101\n.instagram.com\tTRUE\t/\tTRUE\t0\tsessionid\tfixture\n")
	manifest := filepath.Join(root, "pool.json")
	payload, err := json.Marshal(map[string]any{"cookie_dir": cookies, "state_file": filepath.Join(root, "state.json"), "accounts": []map[string]string{{"id": "a", "cookie": "a.cookies"}}, "bindings": map[string]string{" Creator ": "a"}})
	if err != nil {
		t.Fatal(err)
	}
	write(manifest, string(payload))
	// Use a real offline executable on both Windows and Linux. The .exe
	// suffix is also valid on Unix and avoids platform-specific shell quoting.
	gallery := filepath.Join(root, "offline-gallery.exe")
	build := exec.CommandContext(t.Context(), "go", "build", "-mod=readonly", "-buildvcs=false", "-o", gallery, "./testdata/gallery")
	build.Env = append(os.Environ(), "GOPROXY=off", "GOTOOLCHAIN=local")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build offline gallery fixture: %v: %s", err, output)
	}
	for i, streams := range [][]string{nil, {"stories", "feed_reels"}, {"stories", "feed_reels"}} {
		db, err := store.OpenRuntime(t.Context(), filepath.Join(root, "test.db"))
		if err != nil {
			t.Fatal(err)
		}
		pool, err := download.NewInstagramPoolRuntime(db, manifest)
		if err != nil {
			t.Fatal(err)
		}
		if err := pool.SetRequestSpacing(0, 0); err != nil {
			t.Fatal(err)
		}
		cfg := config.Config{StateDir: root, CollectorStateFile: filepath.Join(root, "unused.json"), CollectorMediaDir: filepath.Join(root, "media"), InstagramPoolManifest: manifest, GalleryDLPath: gallery, CollectorSources: []config.CollectorSourceConfig{{Platform: "instagram", Enabled: true, AccountID: "creator", InstagramStreams: streams}}}
		runtime, _, err := NewConfiguredRuntime(t.Context(), Config{Config: cfg, CollectorStore: db, InstagramPoolRunner: pool, Planner: bootstrapPlanner{}, Submitter: bootstrapSubmitter{}})
		if err != nil {
			t.Fatal(err)
		}
		runtime.SetPollingGate(func(string) error { return errors.New("owner not transferred") })
		if report := runtime.RunOneBySource(t.Context(), "instagram:creator"); !report.Skipped || report.Error == nil {
			t.Fatal("owner gate bypass")
		}
		runtime.SetPollingGate(func(string) error { return nil })
		if report := runtime.RunOneBySource(t.Context(), "instagram:creator"); report.Error != nil {
			t.Fatal(report.Error)
		}
		state, ok, err := runtime.StateStore().Load("instagram:creator")
		if !ok || err != nil || !state.BaselineReady || strings.Count(state.Cursor, `"baseline_ready":true`) != max(1, len(streams)) {
			t.Fatalf("missing per-stream baseline on pass %d: %v", i, err)
		}
		calls, err := os.ReadFile(gallery + ".calls")
		want := "stories\n"
		if i > 0 {
			want += "feed\n"
		}
		if err != nil || string(calls) != want {
			t.Fatalf("pass %d: calls=%q err=%v", i, calls, err)
		}
		runtime.Close()
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
