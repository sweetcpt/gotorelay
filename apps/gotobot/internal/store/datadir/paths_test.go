package datadir

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func ledgerWithArtifact(t *testing.T, path string) string {
	t.Helper()
	records := []map[string]any{{
		"id":             "active-task",
		"status":         "downloading",
		"artifact_paths": []string{path},
		"created_at":     "2026-01-01T00:00:00Z",
		"updated_at":     "2026-01-01T00:00:00Z",
	}}
	data, err := json.Marshal(records)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestMapLegacyPathRecognizesRuntimeTmp(t *testing.T) {
	destination, category, err := MapLegacyPath("gotobot", "tmp/task-1/media.bin")
	if err != nil {
		t.Fatal(err)
	}
	if destination != "tmp/task-1/media.bin" || category != CategoryTemporary {
		t.Fatalf("runtime tmp path mapped to %q/%q", destination, category)
	}
}

func TestMapLegacyPathRecognizesShowroomProductionLayout(t *testing.T) {
	tests := []struct {
		source, destination, category string
	}{
		{source: "config/config.json", destination: "showroom/config.json", category: CategoryConfig},
		{source: "config/videos/live.mp4", destination: "showroom/videos/live.mp4", category: CategoryMedia},
		{source: "videos/live.mp4", destination: "showroom/videos/live.mp4", category: CategoryMedia},
		{source: "config/state/dashboard.json", destination: "showroom/state/dashboard.json", category: CategoryState},
		{source: "state/dashboard.json", destination: "showroom/state/dashboard.json", category: CategoryState},
		{source: "config/acfun/rules.json", destination: "showroom/acfun/rules.json", category: CategoryState},
		{source: "acfun/rules.json", destination: "showroom/acfun/rules.json", category: CategoryState},
		{source: "config/ac_cookies.json", destination: "showroom/ac_cookies.json", category: CategoryCredentials},
		{source: "config/recordings/live.mp4", destination: "showroom/recordings/live.mp4", category: CategoryMedia},
		{source: "recordings/live.mp4", destination: "showroom/recordings/live.mp4", category: CategoryMedia},
	}
	for _, test := range tests {
		t.Run(test.source, func(t *testing.T) {
			destination, category, err := MapLegacyPath("showroom", test.source)
			if err != nil {
				t.Fatal(err)
			}
			if destination != test.destination || category != test.category {
				t.Fatalf("mapped to %q/%q, want %q/%q", destination, category, test.destination, test.category)
			}
		})
	}
}

func TestMapLegacyPathKeepsRuntimeCookieLocations(t *testing.T) {
	tests := []struct {
		service, source, destination string
	}{
		{service: "gotobot", source: "cookies/instagram.txt", destination: "cookies/instagram.txt"},
		{service: "gotobot", source: "state/ops-credentials/secret", destination: "credentials/ops/secret"},
		{service: "monitor", source: "cookies/instagram.txt", destination: "monitor/cookies/instagram.txt"},
		{service: "showroom", source: "config/ac_cookies.json", destination: "showroom/ac_cookies.json"},
		{service: "streamlink", source: "profiles/demo/cookies.txt", destination: "streamlink/profiles/demo/cookies.txt"},
	}
	for _, test := range tests {
		t.Run(test.service+"/"+test.source, func(t *testing.T) {
			destination, category, err := MapLegacyPath(test.service, test.source)
			if err != nil {
				t.Fatal(err)
			}
			if destination != test.destination || category != CategoryCredentials {
				t.Fatalf("mapped to %q/%q, want %q/%q", destination, category, test.destination, CategoryCredentials)
			}
		})
	}
}

func TestMapLegacyPathPreservesStreamlinkRuntimeLayout(t *testing.T) {
	tests := []struct {
		source, destination, category string
	}{
		{source: "config.json", destination: "streamlink/config.json", category: CategoryConfig},
		{source: "recordings/live.ts", destination: "streamlink/recordings/live.ts", category: CategoryMedia},
		{source: "recordings/quarantine/live.ts", destination: "streamlink/recordings/quarantine/live.ts", category: CategoryMedia},
		{source: "quarantine/live.ts", destination: "streamlink/quarantine/live.ts", category: CategoryMedia},
		{source: "profiles/demo/cookies.txt", destination: "streamlink/profiles/demo/cookies.txt", category: CategoryCredentials},
		{source: "state.json", destination: "streamlink/state.json", category: CategoryState},
	}
	for _, test := range tests {
		t.Run(test.source, func(t *testing.T) {
			destination, category, err := MapLegacyPath("streamlink", test.source)
			if err != nil {
				t.Fatal(err)
			}
			if destination != test.destination || category != test.category {
				t.Fatalf("mapped to %q/%q, want %q/%q", destination, category, test.destination, test.category)
			}
		})
	}
}

func TestStreamlinkMigrationPreservesRuntimeLayout(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "legacy-streamlink")
	target := filepath.Join(base, "data")
	paths := map[string]string{
		"output_dir":     filepath.Join(source, "recordings"),
		"quarantine_dir": filepath.Join(source, "recordings", "quarantine"),
		"profile_dir":    filepath.Join(source, "profiles"),
		"state_file":     filepath.Join(source, "state.json"),
	}
	config, err := json.Marshal(paths)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(source, "config.json"), string(config))
	writeTestFile(t, filepath.Join(source, "recordings", "live.ts"), "media")
	writeTestFile(t, filepath.Join(source, "recordings", "quarantine", "live.ts"), "media")
	writeTestFile(t, filepath.Join(source, "profiles", "cookies.txt"), "private")
	writeTestFile(t, filepath.Join(source, "state.json"), "{}\n")

	plan, err := BuildMigrationPlan(source, target, "streamlink")
	if err != nil {
		t.Fatal(err)
	}
	report, err := ApplyMigration(plan, MigrationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !report.Verified {
		t.Fatalf("Streamlink migration was not verified: %+v", report)
	}
	for _, path := range []string{
		filepath.Join(target, "streamlink", "recordings", "live.ts"),
		filepath.Join(target, "streamlink", "recordings", "quarantine", "live.ts"),
		filepath.Join(target, "streamlink", "profiles", "cookies.txt"),
		filepath.Join(target, "streamlink", "state.json"),
	} {
		if !fileExists(path) {
			t.Errorf("runtime path missing after migration: %s", path)
		}
	}
	data, err := os.ReadFile(filepath.Join(target, "streamlink", "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rewritten map[string]string
	if err := json.Unmarshal(data, &rewritten); err != nil {
		t.Fatal(err)
	}
	for key, sourcePath := range paths {
		rel := strings.TrimLeft(strings.TrimPrefix(sourcePath, source), `/\`)
		want := filepath.Join(target, "streamlink", rel)
		if rewritten[key] != want {
			t.Errorf("%s was rewritten to %q, want %q", key, rewritten[key], want)
		}
	}
}

func TestShowroomMigrationPreservesRuntimeLayout(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "legacy-showroom")
	target := filepath.Join(base, "data")
	sourceMedia := filepath.Join(source, "videos", "live.mp4")
	targetMedia := filepath.Join(target, "showroom", "videos", "live.mp4")
	references, err := json.Marshal(map[string]string{"media_path": sourceMedia})
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(source, "config.json"), string(references))
	writeTestFile(t, sourceMedia, "media")
	writeTestFile(t, filepath.Join(source, "state", "dashboard.json"), string(references))
	writeTestFile(t, filepath.Join(source, "acfun", "rules.json"), "{}\n")

	plan, err := BuildMigrationPlan(source, target, "showroom")
	if err != nil {
		t.Fatal(err)
	}
	report, err := ApplyMigration(plan, MigrationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !report.Verified {
		t.Fatalf("Showroom migration was not verified: %+v", report)
	}
	for _, path := range []string{
		filepath.Join(target, "showroom", "config.json"),
		targetMedia,
		filepath.Join(target, "showroom", "state", "dashboard.json"),
		filepath.Join(target, "showroom", "acfun", "rules.json"),
	} {
		if !fileExists(path) {
			t.Errorf("runtime path missing after migration: %s", path)
		}
	}
	for _, path := range []string{
		filepath.Join(target, "showroom", "config.json"),
		filepath.Join(target, "showroom", "state", "dashboard.json"),
	} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var rewritten map[string]string
		if err := json.Unmarshal(data, &rewritten); err != nil {
			t.Fatal(err)
		}
		if rewritten["media_path"] != targetMedia {
			t.Errorf("media reference was not rebased to the runtime path: %q", rewritten["media_path"])
		}
	}
}

func TestShowroomMigrationRewritesNestedConfigRoot(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "legacy-showroom")
	target := filepath.Join(base, "data")
	sourceMedia := filepath.Join(source, "config", "videos", "live.mp4")
	targetMedia := filepath.Join(target, "showroom", "videos", "live.mp4")
	config, err := json.Marshal(map[string]string{"media_path": sourceMedia})
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(source, "config", "config.json"), string(config))
	writeTestFile(t, sourceMedia, "media")

	plan, err := BuildMigrationPlan(source, target, "showroom")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyMigration(plan, MigrationOptions{}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(target, "showroom", "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rewritten map[string]string
	if err := json.Unmarshal(data, &rewritten); err != nil {
		t.Fatal(err)
	}
	if rewritten["media_path"] != targetMedia {
		t.Fatalf("nested config media reference was rewritten to %q, want %q", rewritten["media_path"], targetMedia)
	}
}

func TestMigrationRewritesAbsolutePaths(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "legacy")
	target := filepath.Join(base, "data")
	sourceState := filepath.Join(source, "state")
	sourceArtifact := filepath.Join(source, "temp", "task-1", "media.bin")
	writeTestFile(t, filepath.Join(source, "config.yaml"), "state_dir: "+sourceState+"\n")
	writeTestFile(t, filepath.Join(source, "state", "task-ledger.json"), ledgerWithArtifact(t, sourceArtifact))
	writeTestFile(t, sourceArtifact, "media")

	plan, err := BuildMigrationPlan(source, target, "gotobot")
	if err != nil {
		t.Fatal(err)
	}
	report, err := ApplyMigration(plan, MigrationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if report.PathRewrites < 2 || !report.Verified {
		t.Fatalf("expected config and ledger rewrites, got %+v", report)
	}
	config := readTestFile(t, filepath.Join(target, "config", "config.yaml"))
	if strings.Contains(config, source) || !strings.Contains(config, target) {
		t.Fatalf("config path was not rebased: %q", config)
	}
	ledger := readTestFile(t, filepath.Join(target, "state", "task-ledger.json"))
	targetArtifact := filepath.Join(target, "tmp", "task-1", "media.bin")
	if strings.Contains(ledger, source) || !strings.Contains(strings.ReplaceAll(ledger, `\\`, `\`), targetArtifact) {
		t.Fatalf("ledger path was not rebased: %q", ledger)
	}
	if !PathInside(targetArtifact, target) {
		t.Fatal("rewritten artifact escaped the target root")
	}
}

func TestRestoreCrossRootRewritesAbsolutePaths(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "old-data")
	sourceState := filepath.Join(source, "state")
	sourceArtifact := filepath.Join(source, "media", "kept.bin")
	writeTestFile(t, filepath.Join(source, "config", "config.yaml"), "state_dir: "+sourceState+"\n")
	writeTestFile(t, filepath.Join(source, "state", "task-ledger.json"), ledgerWithArtifact(t, sourceArtifact))
	writeTestFile(t, sourceArtifact, "media")
	backupDir := filepath.Join(base, "backup")
	if _, err := CreateBackup(source, backupDir, BackupOptions{Mode: BackupFull}); err != nil {
		t.Fatal(err)
	}

	target := filepath.Join(base, "new-data")
	report, err := RestoreBackup(backupDir, target, RestoreOptions{Apply: true, Replace: true})
	if err != nil {
		t.Fatal(err)
	}
	if !report.Verified || report.PathRewrites < 2 {
		t.Fatalf("expected cross-root rewrites, got %+v", report)
	}
	config := readTestFile(t, filepath.Join(target, "config", "config.yaml"))
	if strings.Contains(config, source) || !strings.Contains(config, target) {
		t.Fatalf("restored config path was not rebased: %q", config)
	}
	ledger := readTestFile(t, filepath.Join(target, "state", "task-ledger.json"))
	if strings.Contains(ledger, source) {
		t.Fatalf("restored ledger still references the old root: %q", ledger)
	}
	if _, err := os.Stat(filepath.Join(target, "media", "kept.bin")); err != nil {
		t.Fatalf("media was not restored: %v", err)
	}

	// Restoring into the original root must not change the content.
	report, err = RestoreBackup(backupDir, source, RestoreOptions{Apply: true, Replace: true})
	if err != nil {
		t.Fatal(err)
	}
	if report.PathRewrite || report.PathRewrites != 0 {
		t.Fatalf("same-root restore rewrote paths: %+v", report)
	}
}

func TestVerifyRedisSnapshot(t *testing.T) {
	dir := t.TempDir()
	snapshot := RedisSnapshot{
		Schema:     SchemaVersion,
		State:      "complete",
		Backend:    "asynq",
		Queue:      "media",
		CapturedAt: time.Now().UTC(),
		Keys: []RedisKeySnapshot{{
			Key:        "asynq:{media}:t:fixture",
			DUMPBase64: base64.StdEncoding.EncodeToString([]byte("dump-payload")),
			TTLSeconds: -1,
		}},
	}
	data, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "asynq-keys.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	verified, err := VerifyRedisSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(verified.Keys) != 1 || verified.Keys[0].Key != snapshot.Keys[0].Key {
		t.Fatalf("unexpected snapshot: %+v", verified)
	}

	snapshot.Keys[0].DUMPBase64 = "not-base64!"
	data, _ = json.Marshal(snapshot)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyRedisSnapshot(path); err == nil {
		t.Fatal("invalid dump payload verified")
	}

	snapshot.State = "unavailable"
	data, _ = json.Marshal(snapshot)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyRedisSnapshot(path); err == nil {
		t.Fatal("unavailable snapshot verified")
	}
}
