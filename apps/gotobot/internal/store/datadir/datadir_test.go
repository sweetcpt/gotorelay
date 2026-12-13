package datadir

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readTestFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func ledgerJSON(t *testing.T, ids ...string) string {
	t.Helper()
	records := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		records = append(records, map[string]any{
			"id":         id,
			"status":     "done",
			"created_at": "2026-01-01T00:00:00Z",
			"updated_at": "2026-01-01T00:00:00Z",
		})
	}
	data, err := json.Marshal(records)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func ledgerIDs(t *testing.T, path string) map[string]bool {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	records, err := decodeLedger(data)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, record := range records {
		id, err := recordID(record)
		if err != nil {
			t.Fatal(err)
		}
		ids[id] = true
	}
	return ids
}

func TestResolveExplicitEnvironmentAndLegacy(t *testing.T) {
	base := t.TempDir()
	legacy := filepath.Join(base, "old-program")
	writeTestFile(t, filepath.Join(legacy, "config.yaml"), "state_dir: state\n")
	writeTestFile(t, filepath.Join(legacy, "state", "task-ledger.json"), "[]")
	writeTestFile(t, filepath.Join(legacy, "temp", "media.bin"), "x")

	resolution, err := Resolve(Options{CWD: legacy, ExecutableDir: legacy})
	if err != nil {
		t.Fatal(err)
	}
	if !resolution.Legacy || resolution.Layout.Root != legacy || resolution.ConfigPath != filepath.Join(legacy, "config.yaml") {
		t.Fatalf("legacy resolution mismatch: %+v", resolution)
	}

	unified := filepath.Join(base, "data")
	resolution, err = Resolve(Options{ExplicitRoot: unified, CWD: legacy, ExecutableDir: legacy})
	if err != nil {
		t.Fatal(err)
	}
	if resolution.Legacy || resolution.Source != "flag" || resolution.Layout.Root != unified {
		t.Fatalf("explicit resolution mismatch: %+v", resolution)
	}
	if resolution.ConfigPath != filepath.Join(unified, "config", "config.yaml") {
		t.Fatalf("unexpected config path %s", resolution.ConfigPath)
	}

	t.Setenv(EnvDataDir, unified)
	resolution, err = Resolve(Options{CWD: base, ExecutableDir: base})
	if err != nil {
		t.Fatal(err)
	}
	if resolution.Source != "env" || resolution.Layout.Root != unified {
		t.Fatalf("env resolution mismatch: %+v", resolution)
	}
}

func TestResolveReadsDataDirFromConfig(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "runtime")
	configPath := filepath.Join(base, "config.yaml")
	writeTestFile(t, configPath, "data_dir: "+root+"\n")
	resolution, err := Resolve(Options{ConfigPath: configPath, ConfigPathExplicit: true, CWD: base, ExecutableDir: base})
	if err != nil {
		t.Fatal(err)
	}
	if resolution.Source != "config" || resolution.Layout.Root != root {
		t.Fatalf("config resolution mismatch: %+v", resolution)
	}
}

func TestDetectLegacyRecognizesRuntimeTmp(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "config.yaml"), "token: x\n")
	writeTestFile(t, filepath.Join(root, "state", "task-ledger.json"), ledgerJSON(t, "a"))
	writeTestFile(t, filepath.Join(root, "tmp", "task-1", "media.bin"), "media")

	detected := DetectLegacy(root)
	if !detected.Found || detected.TempDir != filepath.Join(root, "tmp") {
		t.Fatalf("runtime tmp layout not detected: %+v", detected)
	}
	if paths := LegacyServicePaths(root); paths["temp"] != detected.TempDir {
		t.Fatalf("legacy temp path mismatch: %+v", paths)
	}
}

func TestDetectLegacyRecognizesShowroomProductionLayout(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "config", "config.json")
	writeTestFile(t, configPath, "{}\n")
	writeTestFile(t, filepath.Join(root, "config", "videos", "live.mp4"), "media")

	detected := DetectLegacy(root)
	if !detected.Found || detected.ConfigPath != configPath {
		t.Fatalf("SHOWROOM layout not detected: %+v", detected)
	}
	if paths := LegacyServicePaths(root); paths["showroom"] != configPath {
		t.Fatalf("SHOWROOM config path mismatch: %+v", paths)
	}

	unified := t.TempDir()
	writeTestFile(t, filepath.Join(unified, "config", "config.json"), "{}\n")
	writeTestFile(t, filepath.Join(unified, "showroom", "config.json"), "{}\n")
	if !IsUnifiedLayout(unified) || DetectLegacy(unified).Found {
		t.Fatal("unified SHOWROOM layout was classified as legacy")
	}
}

func TestLegacyServicePathsRecognizeShowroomRootLayouts(t *testing.T) {
	for _, tc := range []struct {
		name         string
		configRel    string
		dashboardRel string
	}{
		{name: "flat", configRel: "config.json", dashboardRel: "state/dashboard.json"},
		{name: "nested", configRel: "config/config.json", dashboardRel: "config/state/dashboard.json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			configPath := filepath.Join(root, filepath.FromSlash(tc.configRel))
			writeTestFile(t, configPath, "{}\n")
			writeTestFile(t, filepath.Join(root, filepath.FromSlash(tc.dashboardRel)), "{}\n")
			if err := os.MkdirAll(filepath.Join(root, "tmp"), 0o700); err != nil {
				t.Fatal(err)
			}
			detected := DetectLegacy(root)
			if !detected.Found || detected.ConfigPath != configPath || detected.TempDir != filepath.Join(root, "tmp") {
				t.Fatalf("legacy SHOWROOM layout not detected: %+v", detected)
			}
			paths := LegacyServicePaths(root)
			if paths["config"] != configPath || paths["showroom"] != configPath || paths["temp"] != filepath.Join(root, "tmp") {
				t.Fatalf("legacy service paths mismatch: %+v", paths)
			}
		})
	}
}

func TestMigrationDryRunApplyAndIdempotent(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "legacy")
	target := filepath.Join(base, "data")
	writeTestFile(t, filepath.Join(source, "config.yaml"), "token: x\n")
	writeTestFile(t, filepath.Join(source, "state", "task-ledger.json"), ledgerJSON(t, "a"))
	writeTestFile(t, filepath.Join(source, "temp", "task-1", "media.bin"), "media")
	writeTestFile(t, filepath.Join(source, "collector-media", "post.jpg"), "jpg")

	plan, err := BuildMigrationPlan(source, target, "gotobot")
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Entries) != 4 || len(plan.Conflicts) != 0 {
		t.Fatalf("unexpected plan: %+v", plan)
	}
	destinations := map[string]bool{}
	for _, entry := range plan.Entries {
		destinations[entry.Destination] = true
	}
	for _, want := range []string{"config/config.yaml", "state/task-ledger.json", "tmp/task-1/media.bin", "media/collector/post.jpg"} {
		if !destinations[want] {
			t.Fatalf("missing destination %s in %+v", want, destinations)
		}
	}

	dry, err := ApplyMigration(plan, MigrationOptions{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if dry.RemainingFiles != 4 {
		t.Fatalf("dry-run remaining=%d", dry.RemainingFiles)
	}
	if _, err := os.Stat(filepath.Join(target, "config", "config.yaml")); !os.IsNotExist(err) {
		t.Fatal("dry-run wrote a file")
	}

	applied, err := ApplyMigration(plan, MigrationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if applied.Copied != 3 || applied.Merged != 1 || !applied.Verified {
		t.Fatalf("unexpected apply report: %+v", applied)
	}
	if got := readTestFile(t, filepath.Join(target, "config", "config.yaml")); got != "token: x\n" {
		t.Fatalf("config content mismatch: %q", got)
	}

	replan, err := BuildMigrationPlan(source, target, "gotobot")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range replan.Entries {
		if entry.Status != "skip-identical" {
			t.Fatalf("repeat plan should be identical, got %+v", entry)
		}
	}
	if len(replan.Conflicts) != 0 {
		t.Fatalf("repeat plan conflicts: %v", replan.Conflicts)
	}
}

func TestMigrationRejectsCollidingSourceDestinations(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "legacy")
	target := filepath.Join(base, "data")
	writeTestFile(t, filepath.Join(source, "config.json"), "{\"source\":\"root\"}\n")
	writeTestFile(t, filepath.Join(source, "config", "config.json"), "{\"source\":\"nested\"}\n")

	plan, err := BuildMigrationPlan(source, target, "showroom")
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Conflicts) == 0 {
		t.Fatalf("colliding source destinations were not reported: %+v", plan.Entries)
	}
	for _, policy := range []string{"fail", "keep", "overwrite"} {
		if _, err := ApplyMigration(plan, MigrationOptions{OnConflict: policy}); err == nil {
			t.Fatalf("colliding source destinations were accepted with policy %q", policy)
		}
	}
	if _, err := os.Stat(filepath.Join(target, "showroom", "config.json")); !os.IsNotExist(err) {
		t.Fatalf("blocked collision wrote a destination: %v", err)
	}
}

func TestMigrationRejectsEquivalentDestinationSpellings(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "legacy")
	aPath := filepath.Join(source, "a.json")
	bPath := filepath.Join(source, "b.json")
	writeTestFile(t, aPath, "a")
	writeTestFile(t, bPath, "b")
	aSum, err := fileSHA256(aPath)
	if err != nil {
		t.Fatal(err)
	}
	bSum, err := fileSHA256(bPath)
	if err != nil {
		t.Fatal(err)
	}
	aInfo, err := os.Stat(aPath)
	if err != nil {
		t.Fatal(err)
	}
	bInfo, err := os.Stat(bPath)
	if err != nil {
		t.Fatal(err)
	}

	for _, policy := range []string{"fail", "keep", "overwrite"} {
		t.Run(policy, func(t *testing.T) {
			target := filepath.Join(base, "data-"+policy)
			plan := MigrationPlan{
				Schema:     SchemaVersion,
				Tool:       "gotorelay-data",
				SourceRoot: source,
				TargetRoot: target,
				Service:    "showroom",
				Entries: []MigrationEntry{
					{SourcePath: "a.json", Destination: "showroom/config.json", Category: CategoryConfig, Size: aInfo.Size(), SourceSize: aInfo.Size(), SourceModTime: aInfo.ModTime().UTC(), SHA256: aSum},
					{SourcePath: "b.json", Destination: "showroom/./config.json", Category: CategoryConfig, Size: bInfo.Size(), SourceSize: bInfo.Size(), SourceModTime: bInfo.ModTime().UTC(), SHA256: bSum},
				},
			}
			if _, err := ApplyMigration(plan, MigrationOptions{OnConflict: policy}); err == nil || !strings.Contains(err.Error(), "multiple source files map") {
				t.Fatalf("equivalent destinations were not rejected: %v", err)
			}
			if _, err := os.Stat(target); !os.IsNotExist(err) {
				t.Fatalf("blocked migration created the target tree: %v", err)
			}
		})
	}
}

func TestMigrationRejectsWindowsDestinationAliases(t *testing.T) {
	if !runtimeIsWindows() {
		t.Skip("Windows path aliases are platform-specific")
	}
	base := t.TempDir()
	source := filepath.Join(base, "legacy")
	writeTestFile(t, filepath.Join(source, "a.json"), "a")
	writeTestFile(t, filepath.Join(source, "b.json"), "b")
	aSum, err := fileSHA256(filepath.Join(source, "a.json"))
	if err != nil {
		t.Fatal(err)
	}
	bSum, err := fileSHA256(filepath.Join(source, "b.json"))
	if err != nil {
		t.Fatal(err)
	}
	aInfo, err := os.Stat(filepath.Join(source, "a.json"))
	if err != nil {
		t.Fatal(err)
	}
	bInfo, err := os.Stat(filepath.Join(source, "b.json"))
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(base, "data")
	plan := MigrationPlan{
		Schema:     SchemaVersion,
		Tool:       "gotorelay-data",
		SourceRoot: source,
		TargetRoot: target,
		Service:    "showroom",
		Entries: []MigrationEntry{
			{SourcePath: "a.json", Destination: "showroom/config.json", Category: CategoryConfig, Size: aInfo.Size(), SourceSize: aInfo.Size(), SourceModTime: aInfo.ModTime().UTC(), SHA256: aSum},
			{SourcePath: "b.json", Destination: "showroom/config.json.", Category: CategoryConfig, Size: bInfo.Size(), SourceSize: bInfo.Size(), SourceModTime: bInfo.ModTime().UTC(), SHA256: bSum},
		},
	}
	if _, err := ApplyMigration(plan, MigrationOptions{}); err == nil {
		t.Fatal("Windows destination aliases were accepted")
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("blocked alias migration created the target tree: %v", err)
	}
}

func TestMigrationRevalidatesTargetAfterPlan(t *testing.T) {
	for _, policy := range []string{"fail", "keep", "overwrite"} {
		t.Run(policy, func(t *testing.T) {
			base := t.TempDir()
			source := filepath.Join(base, "legacy")
			target := filepath.Join(base, "data")
			writeTestFile(t, filepath.Join(source, "config.yaml"), "planned: config\n")
			plan, err := BuildMigrationPlan(source, target, "gotobot")
			if err != nil {
				t.Fatal(err)
			}
			targetConfig := filepath.Join(target, "config", "config.yaml")
			writeTestFile(t, targetConfig, "newer: config\n")

			report, err := ApplyMigration(plan, MigrationOptions{OnConflict: policy})
			switch policy {
			case "fail":
				if err == nil {
					t.Fatal("target appearing after the plan was not blocked")
				}
			case "keep":
				if err != nil {
					t.Fatalf("keep policy rejected the refreshed conflict: %v", err)
				}
				if len(report.Conflicts) == 0 {
					t.Fatalf("keep policy did not report the refreshed conflict: %+v", report)
				}
			case "overwrite":
				if err != nil {
					t.Fatalf("overwrite policy rejected the refreshed conflict: %v", err)
				}
			}
			want := "newer: config\n"
			if policy == "overwrite" {
				want = "planned: config\n"
			}
			if got := readTestFile(t, targetConfig); got != want {
				t.Fatalf("target content = %q, want %q", got, want)
			}
		})
	}
}

func TestMigrationRejectsSourceHashMismatchBeforePublish(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "legacy")
	target := filepath.Join(base, "data")
	writeTestFile(t, filepath.Join(source, "config.yaml"), "planned: config\n")
	plan, err := BuildMigrationPlan(source, target, "gotobot")
	if err != nil {
		t.Fatal(err)
	}
	plan.Entries[0].SHA256 = strings.Repeat("0", 64)
	if _, err := ApplyMigration(plan, MigrationOptions{}); err == nil {
		t.Fatal("source checksum mismatch was accepted")
	}
	if _, err := os.Stat(filepath.Join(target, "config", "config.yaml")); !os.IsNotExist(err) {
		t.Fatalf("checksum mismatch published a destination: %v", err)
	}
}

func TestMigrationMergesLedgerAndDetectsConflicts(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "legacy")
	target := filepath.Join(base, "data")
	writeTestFile(t, filepath.Join(source, "config.yaml"), "new: config\n")
	writeTestFile(t, filepath.Join(source, "state", "task-ledger.json"), ledgerJSON(t, "old-task"))
	writeTestFile(t, filepath.Join(target, "config", "config.yaml"), "custom: config\n")
	writeTestFile(t, filepath.Join(target, "state", "task-ledger.json"), ledgerJSON(t, "new-task"))

	plan, err := BuildMigrationPlan(source, target, "gotobot")
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Conflicts) != 1 || !strings.Contains(plan.Conflicts[0], "config/config.yaml") {
		t.Fatalf("expected config conflict, got %v", plan.Conflicts)
	}
	if _, err := ApplyMigration(plan, MigrationOptions{}); err == nil {
		t.Fatal("strict conflict policy should block")
	}
	if got := readTestFile(t, filepath.Join(target, "config", "config.yaml")); got != "custom: config\n" {
		t.Fatalf("blocked migration modified config: %q", got)
	}

	report, err := ApplyMigration(plan, MigrationOptions{OnConflict: "keep"})
	if err != nil {
		t.Fatal(err)
	}
	if report.Merged != 1 {
		t.Fatalf("expected ledger merge, got %+v", report)
	}
	ids := ledgerIDs(t, filepath.Join(target, "state", "task-ledger.json"))
	if !ids["new-task"] || !ids["old-task"] {
		t.Fatalf("ledger merge lost records: %v", ids)
	}
	if got := readTestFile(t, filepath.Join(target, "config", "config.yaml")); got != "custom: config\n" {
		t.Fatalf("keep policy overwrote config: %q", got)
	}
}

func TestBackupModesAndVerify(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "data")
	writeTestFile(t, filepath.Join(root, "config", "config.yaml"), "token: x\n")
	writeTestFile(t, filepath.Join(root, "credentials", "ops", "existing-secret"), "secret")
	writeTestFile(t, filepath.Join(root, "cookies", "instagram.txt"), "session")
	writeTestFile(t, filepath.Join(root, "logs", "cookies", "account.txt"), "session")
	writeTestFile(t, filepath.Join(root, "state", "ops-credentials", "secret"), "secret")
	writeTestFile(t, filepath.Join(root, "state", "task-ledger.json"), ledgerJSON(t, "a"))
	writeTestFile(t, filepath.Join(root, "media", "big.bin"), "media")
	writeTestFile(t, filepath.Join(root, "logs", "app.log"), "log")
	writeTestFile(t, filepath.Join(root, "cache", "thumb.bin"), "cache")
	writeTestFile(t, filepath.Join(root, "tmp", "scratch.bin"), "tmp")
	writeTestFile(t, filepath.Join(root, "backups", "old", "manifest.json"), "{}")

	slimDir := filepath.Join(base, "slim")
	slim, err := CreateBackup(root, slimDir, BackupOptions{Mode: BackupSlim})
	if err != nil {
		t.Fatal(err)
	}
	paths := map[string]bool{}
	for _, file := range slim.Files {
		paths[file.Path] = true
	}
	for _, want := range []string{"config/config.yaml", "credentials/ops/existing-secret", "cookies/instagram.txt", "logs/cookies/account.txt", "state/ops-credentials/secret", "state/task-ledger.json"} {
		if !paths[want] {
			t.Fatalf("slim backup missing %s", want)
		}
	}
	for _, unwanted := range []string{"media/big.bin", "logs/app.log", "cache/thumb.bin", "tmp/scratch.bin"} {
		if paths[unwanted] {
			t.Fatalf("slim backup included %s", unwanted)
		}
	}
	if _, err := VerifyBackup(slimDir); err != nil {
		t.Fatal(err)
	}
	fullDir := filepath.Join(base, "full")
	full, err := CreateBackup(root, fullDir, BackupOptions{Mode: BackupFull})
	if err != nil {
		t.Fatal(err)
	}
	fullPaths := map[string]bool{}
	for _, file := range full.Files {
		fullPaths[file.Path] = true
	}
	for _, want := range []string{"media/big.bin", "logs/app.log", "cache/thumb.bin"} {
		if !fullPaths[want] {
			t.Fatalf("full backup missing %s", want)
		}
	}
	if fullPaths["tmp/scratch.bin"] || fullPaths["backups/old/manifest.json"] {
		t.Fatal("full backup included volatile or backup data")
	}

	tampered := filepath.Join(fullDir, "files", "media", "big.bin")
	writeTestFile(t, tampered, "tampered")
	if _, err := VerifyBackup(fullDir); err == nil {
		t.Fatal("tampered backup verified")
	}
}

func TestBackupIncludesDurableSiblingOfNestedOutput(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "data")
	writeTestFile(t, filepath.Join(root, "custom", "config.yaml"), "token: x\n")
	writeTestFile(t, filepath.Join(root, "state", "task-ledger.json"), ledgerJSON(t, "a"))
	backupDir := filepath.Join(root, "custom", "backup")

	manifest, err := CreateBackup(root, backupDir, BackupOptions{Mode: BackupSlim})
	if err != nil {
		t.Fatal(err)
	}
	paths := map[string]bool{}
	for _, file := range manifest.Files {
		paths[file.Path] = true
	}
	if !paths["custom/config.yaml"] || !paths["state/task-ledger.json"] {
		t.Fatalf("nested backup output excluded durable siblings: %+v", manifest.Files)
	}
	for path := range paths {
		if strings.HasPrefix(path, "custom/backup/") {
			t.Fatalf("backup included its own output: %s", path)
		}
	}
	if _, err := VerifyBackup(backupDir); err != nil {
		t.Fatal(err)
	}
}

func TestBackupSlimUsesLegacyServiceClassification(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "showroom-legacy")
	writeTestFile(t, filepath.Join(root, "config", "config.json"), "{}\n")
	writeTestFile(t, filepath.Join(root, "state", "runtime.json"), "{}\n")
	writeTestFile(t, filepath.Join(root, "acfun", "rules.json"), "{}\n")
	writeTestFile(t, filepath.Join(root, "cookies", "account.txt"), "session")
	writeTestFile(t, filepath.Join(root, "config", "videos", "live.mp4"), "media")

	backupDir := filepath.Join(base, "backup")
	manifest, err := CreateBackup(root, backupDir, BackupOptions{Mode: BackupSlim, Service: "showroom"})
	if err != nil {
		t.Fatal(err)
	}
	paths := map[string]bool{}
	for _, file := range manifest.Files {
		paths[file.Path] = true
	}
	for _, want := range []string{"config/config.json", "state/runtime.json", "acfun/rules.json", "cookies/account.txt"} {
		if !paths[want] {
			t.Fatalf("slim SHOWROOM backup missing %s: %+v", want, manifest.Files)
		}
	}
	if paths["config/videos/live.mp4"] {
		t.Fatal("slim SHOWROOM backup included media")
	}
	if _, err := VerifyBackup(backupDir); err != nil {
		t.Fatal(err)
	}
}

func TestBackupRejectsCollidingSourceDestinations(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "showroom-legacy")
	writeTestFile(t, filepath.Join(root, "config.json"), "{\"source\":\"root\"}\n")
	writeTestFile(t, filepath.Join(root, "config", "config.json"), "{\"source\":\"nested\"}\n")
	backupDir := filepath.Join(base, "backup")

	if _, err := CreateBackup(root, backupDir, BackupOptions{Mode: BackupSlim, Service: "showroom"}); err == nil {
		t.Fatal("backup with colliding destinations was accepted")
	}
	if _, err := os.Stat(backupDir); !os.IsNotExist(err) {
		t.Fatalf("blocked backup left an output directory: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, ".gotorelay-locks")); !os.IsNotExist(err) {
		t.Fatalf("blocked backup created a lock directory: %v", err)
	}
}

func TestVerifyBackupRejectsEquivalentDestinations(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "data")
	writeTestFile(t, filepath.Join(root, "config", "a.json"), "a")
	writeTestFile(t, filepath.Join(root, "config", "b.json"), "b")
	backupDir := filepath.Join(base, "backup")
	manifest, err := CreateBackup(root, backupDir, BackupOptions{Mode: BackupSlim})
	if err != nil {
		t.Fatal(err)
	}
	manifest.Files[0].Destination = "config/a.json"
	manifest.Files[1].Destination = "config/./a.json"
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(backupDir, "manifest.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyBackup(backupDir); err == nil {
		t.Fatal("backup with equivalent destinations verified")
	}
}

func TestRestoreMergesLedgerAndRollbackKeepsNewTasks(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "old")
	writeTestFile(t, filepath.Join(source, "config", "config.yaml"), "version: old\n")
	writeTestFile(t, filepath.Join(source, "state", "task-ledger.json"), ledgerJSON(t, "historic-task"))
	backupDir := filepath.Join(base, "backup")
	if _, err := CreateBackup(source, backupDir, BackupOptions{Mode: BackupSlim}); err != nil {
		t.Fatal(err)
	}

	target := filepath.Join(base, "new")
	writeTestFile(t, filepath.Join(target, "state", "task-ledger.json"), ledgerJSON(t, "new-task"))
	writeTestFile(t, filepath.Join(target, "config", "config.yaml"), "version: new\n")

	report, err := RestoreBackup(backupDir, target, RestoreOptions{Apply: true, Replace: true, AllowNewer: true})
	if err != nil {
		t.Fatal(err)
	}
	if !report.Verified || report.Merged != 1 || report.Overwritten == 0 {
		t.Fatalf("unexpected restore report: %+v", report)
	}
	ids := ledgerIDs(t, filepath.Join(target, "state", "task-ledger.json"))
	if !ids["new-task"] || !ids["historic-task"] {
		t.Fatalf("restore lost ledger records: %v", ids)
	}
	if got := readTestFile(t, filepath.Join(target, "config", "config.yaml")); got != "version: old\n" {
		t.Fatalf("rollback did not restore config: %q", got)
	}

	// A conflicting restore without --replace must abort before writing.
	writeTestFile(t, filepath.Join(target, "config", "config.yaml"), "version: newest\n")
	if _, err := RestoreBackup(backupDir, target, RestoreOptions{Apply: true}); err == nil {
		t.Fatal("restore without replace should block on conflict")
	}
	if got := readTestFile(t, filepath.Join(target, "config", "config.yaml")); got != "version: newest\n" {
		t.Fatalf("blocked restore modified config: %q", got)
	}
	ids = ledgerIDs(t, filepath.Join(target, "state", "task-ledger.json"))
	if !ids["new-task"] {
		t.Fatal("blocked restore changed the ledger")
	}
}

func TestLifecycleProtectsUnfinishedDeliveryMedia(t *testing.T) {
	base := t.TempDir()
	layout := NewLayout(filepath.Join(base, "data"))
	if err := layout.Ensure(); err != nil {
		t.Fatal(err)
	}
	ledger := `[{"id":"active","status":"downloading","artifact_paths":["` + filepath.ToSlash(filepath.Join(layout.TempDir, "task-1", "active.bin")) + `"],"task":{"media_paths":[]}}]`
	writeTestFile(t, filepath.Join(layout.StateDir, "task-ledger.json"), ledger)
	active := filepath.Join(layout.TempDir, "task-1", "active.bin")
	sibling := filepath.Join(layout.TempDir, "task-1", "active.part")
	stale := filepath.Join(layout.TempDir, "task-2", "stale.bin")
	cache := filepath.Join(layout.CacheDir, "old.bin")
	log := filepath.Join(layout.LogsDir, "old.log")
	media := filepath.Join(layout.MediaDir, "keep.bin")
	for _, path := range []string{active, sibling, stale, cache, log, media} {
		writeTestFile(t, path, "x")
	}
	old := time.Now().Add(-30 * 24 * time.Hour)
	for _, path := range []string{active, sibling, stale, cache, log, media} {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}

	report, err := Cleanup(layout, LifecycleOptions{IncludeTemp: true, DryRun: false})
	if err != nil {
		t.Fatal(err)
	}
	if report.State != "complete" {
		t.Fatalf("unexpected lifecycle state: %+v", report)
	}
	if _, err := os.Stat(active); err != nil {
		t.Fatalf("active media was deleted: %v", err)
	}
	if _, err := os.Stat(sibling); err != nil {
		t.Fatalf("sibling part file in the active task directory was deleted: %v", err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatal("stale tmp file was not expired")
	}
	if _, err := os.Stat(cache); !os.IsNotExist(err) {
		t.Fatal("old cache file was not expired")
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Fatal("old log file was not expired")
	}
	if _, err := os.Stat(media); err != nil {
		t.Fatalf("media was touched: %v", err)
	}
	if len(report.KeptProtected) != 2 {
		t.Fatalf("expected active file and sibling to be protected, got %+v", report.KeptProtected)
	}
}

func TestMergeLedgerJSONRejectsCorruption(t *testing.T) {
	if _, _, err := MergeLedgerJSON([]byte("not-json"), []byte(ledgerJSON(t, "a"))); err == nil {
		t.Fatal("corrupt existing ledger must be rejected")
	}
	if _, _, err := MergeLedgerJSON(nil, []byte("null")); err == nil {
		t.Fatal("null snapshot ledger must be rejected")
	}
	merged, stats, err := MergeLedgerJSON([]byte(ledgerJSON(t, "a")), []byte(ledgerJSON(t, "a", "b")))
	if err != nil {
		t.Fatal(err)
	}
	if stats.Added != 1 || stats.Kept != 1 {
		t.Fatalf("unexpected merge stats: %+v", stats)
	}
	var records []map[string]any
	if err := json.Unmarshal(merged, &records); err != nil || len(records) != 2 {
		t.Fatalf("merged ledger invalid: %v records=%d", err, len(records))
	}
}
