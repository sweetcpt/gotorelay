package datadir

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRestoreDefaultsToDryRun(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "source")
	target := filepath.Join(base, "target")
	writeTestFile(t, filepath.Join(source, "config", "config.yaml"), "version: old\n")
	writeTestFile(t, filepath.Join(source, "state", "task-ledger.json"), ledgerJSON(t, "old"))
	backupDir := filepath.Join(base, "backup")
	if _, err := CreateBackup(source, backupDir, BackupOptions{Mode: BackupSlim}); err != nil {
		t.Fatal(err)
	}

	report, err := RestoreBackup(backupDir, target, RestoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if report.State != "dry-run" || report.Verified || report.Remaining == 0 {
		t.Fatalf("restore must default to a non-writing dry-run: %+v", report)
	}
	if _, err := os.Stat(filepath.Join(target, "config", "config.yaml")); !os.IsNotExist(err) {
		t.Fatal("default dry-run wrote configuration")
	}

	report, err = RestoreBackup(backupDir, target, RestoreOptions{Apply: true})
	if err != nil {
		t.Fatal(err)
	}
	if report.State != "complete" || !report.Verified {
		t.Fatalf("explicit apply did not complete: %+v", report)
	}
}

func TestRestoreBlocksNewerBusinessState(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "source")
	target := filepath.Join(base, "target")
	writeTestFile(t, filepath.Join(source, "config", "config.yaml"), "version: old\n")
	writeTestFile(t, filepath.Join(source, "state", "task-ledger.json"), ledgerJSON(t, "historic"))
	backupDir := filepath.Join(base, "backup")
	if _, err := CreateBackup(source, backupDir, BackupOptions{Mode: BackupSlim}); err != nil {
		t.Fatal(err)
	}

	configPath := filepath.Join(target, "config", "config.yaml")
	ledgerPath := filepath.Join(target, "state", "task-ledger.json")
	writeTestFile(t, configPath, "version: newest\n")
	writeTestFile(t, ledgerPath, ledgerJSON(t, "new-task"))
	future := time.Now().Add(time.Hour)
	if err := os.Chtimes(configPath, future, future); err != nil {
		t.Fatal(err)
	}

	report, err := RestoreBackup(backupDir, target, RestoreOptions{Apply: true, Replace: true})
	if err == nil {
		t.Fatal("restore must block a newer target file")
	}
	if report.State != "blocked" || len(report.Newer) != 1 || !strings.Contains(report.Newer[0], "config/config.yaml") {
		t.Fatalf("newer target was not reported: %+v", report)
	}
	if got := readTestFile(t, configPath); got != "version: newest\n" {
		t.Fatalf("blocked restore overwrote newer config: %q", got)
	}
	if !ledgerIDs(t, ledgerPath)["new-task"] {
		t.Fatal("blocked restore changed the ledger")
	}

	report, err = RestoreBackup(backupDir, target, RestoreOptions{Apply: true, Replace: true, AllowNewer: true})
	if err != nil {
		t.Fatal(err)
	}
	if !report.Verified || len(report.Newer) != 1 {
		t.Fatalf("explicit newer override failed: %+v", report)
	}
	if got := readTestFile(t, configPath); got != "version: old\n" {
		t.Fatalf("allow-newer restore did not restore config: %q", got)
	}
	ids := ledgerIDs(t, ledgerPath)
	if !ids["historic"] || !ids["new-task"] {
		t.Fatalf("restore lost ledger records: %v", ids)
	}
}

func TestSecureJoinRejectsSymlinkEscape(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlink creation is unavailable: %v", err)
	}
	if _, err := secureJoin(root, "link/escape.bin"); err == nil {
		t.Fatal("secureJoin followed a symlinked directory")
	}
	if _, err := secureJoin(root, "../escape.bin"); err == nil {
		t.Fatal("secureJoin accepted parent traversal")
	}
	if _, err := secureJoin(root, filepath.Join("state", "..", "..", "escape")); err == nil {
		t.Fatal("secureJoin accepted an embedded traversal")
	}
}

func TestOperationLockRejectsConcurrentWriters(t *testing.T) {
	root := t.TempDir()
	release, err := acquireOperationLock(root, "restore")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := acquireOperationLock(root, "restore"); err == nil {
		t.Fatal("second operation lock was granted")
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	release, err = acquireOperationLock(root, "restore")
	if err != nil {
		t.Fatalf("lock was not released: %v", err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
}

func TestBackupRefusesExistingOutput(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "data")
	writeTestFile(t, filepath.Join(root, "config", "config.yaml"), "token: x\n")
	out := filepath.Join(base, "backup")
	if err := os.MkdirAll(out, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateBackup(root, out, BackupOptions{Mode: BackupSlim}); err == nil {
		t.Fatal("backup wrote into an existing output directory")
	}
}

func TestFullBackupProtectsReferencedTaskDirectory(t *testing.T) {
	base := t.TempDir()
	layout := NewLayout(filepath.Join(base, "data"))
	if err := layout.Ensure(); err != nil {
		t.Fatal(err)
	}
	referenced := filepath.Join(layout.TempDir, "task-1", "clip.bin")
	sibling := filepath.Join(layout.TempDir, "task-1", "clip.part")
	unreferenced := filepath.Join(layout.TempDir, "task-2", "other.bin")
	writeTestFile(t, filepath.Join(layout.StateDir, "task-ledger.json"), ledgerWithArtifact(t, referenced))
	for _, path := range []string{referenced, sibling, unreferenced} {
		writeTestFile(t, path, "media")
	}
	backupDir := filepath.Join(base, "backup")
	manifest, err := CreateBackup(layout.Root, backupDir, BackupOptions{Mode: BackupFull})
	if err != nil {
		t.Fatal(err)
	}
	paths := map[string]bool{}
	for _, file := range manifest.Files {
		paths[file.Path] = true
	}
	if !paths["tmp/task-1/clip.bin"] || !paths["tmp/task-1/clip.part"] {
		t.Fatalf("full backup omitted referenced task directory media: %v", paths)
	}
	if paths["tmp/task-2/other.bin"] {
		t.Fatal("full backup included an unreferenced temporary file")
	}
}

func TestManifestDestinationTraversalRejected(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "source")
	writeTestFile(t, filepath.Join(source, "config", "config.yaml"), "version: old\n")
	backupDir := filepath.Join(base, "backup")
	if _, err := CreateBackup(source, backupDir, BackupOptions{Mode: BackupSlim}); err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(backupDir, "manifest.json")
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	var manifest BackupManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	manifest.Files[0].Destination = "../escape"
	updated, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, updated, 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(base, "target")
	if _, err := RestoreBackup(backupDir, target, RestoreOptions{Apply: true, Replace: true}); err == nil {
		t.Fatal("restore accepted a manifest destination traversal")
	}
	if _, err := os.Stat(filepath.Join(base, "escape")); !os.IsNotExist(err) {
		t.Fatal("manifest traversal wrote outside the target")
	}
}

func TestLifecycleProtectsDirectoryWithRecentActivity(t *testing.T) {
	base := t.TempDir()
	layout := NewLayout(filepath.Join(base, "data"))
	if err := layout.Ensure(); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(layout.StateDir, "task-ledger.json"), "[]")
	recent := filepath.Join(layout.TempDir, "task-recent", "active.bin")
	oldSibling := filepath.Join(layout.TempDir, "task-recent", "old.part")
	stale := filepath.Join(layout.TempDir, "task-stale", "old.bin")
	for _, path := range []string{recent, oldSibling, stale} {
		writeTestFile(t, path, "x")
	}
	old := time.Now().Add(-30 * 24 * time.Hour)
	for _, path := range []string{oldSibling, stale} {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	report, err := Cleanup(layout, LifecycleOptions{IncludeTemp: true, DryRun: false})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(oldSibling); err != nil {
		t.Fatalf("old sibling in a recently active task directory was deleted: %v", err)
	}
	if _, err := os.Stat(recent); err != nil {
		t.Fatalf("recent file was deleted: %v", err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatal("stale task directory was not expired")
	}
	if len(report.KeptProtected) == 0 {
		t.Fatalf("recent activity was not reported: %+v", report)
	}
}

func TestLifecycleRequiresReadableLedgerBeforeDeletingTemporaryMedia(t *testing.T) {
	for _, content := range []string{"missing", "null"} {
		t.Run(content, func(t *testing.T) {
			layout := NewLayout(t.TempDir())
			artifact := filepath.Join(layout.TempDir, "untracked-task", "video.mp4")
			writeTestFile(t, artifact, "fixture media")
			old := time.Now().Add(-30 * 24 * time.Hour)
			if err := os.Chtimes(artifact, old, old); err != nil {
				t.Fatal(err)
			}
			if content != "missing" {
				writeTestFile(t, filepath.Join(layout.StateDir, "task-ledger.json"), content)
			}
			if _, err := Cleanup(layout, LifecycleOptions{IncludeTemp: true, AllowActive: true}); err == nil {
				t.Fatal("temporary cleanup accepted an unavailable ledger")
			}
			if _, err := os.Stat(artifact); err != nil {
				t.Fatalf("temporary media was not preserved: %v", err)
			}
		})
	}
}

func TestVerifyBackupRejectsSymlinkPayload(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "source")
	writeTestFile(t, filepath.Join(source, "config", "config.yaml"), "token: x\n")
	backupDir := filepath.Join(base, "backup")
	manifest, err := CreateBackup(source, backupDir, BackupOptions{Mode: BackupSlim})
	if err != nil {
		t.Fatal(err)
	}
	payload := filepath.Join(backupDir, "files", filepath.FromSlash(manifest.Files[0].Path))
	if err := os.Remove(payload); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(base, "outside.bin")
	writeTestFile(t, outside, "x")
	if err := os.Symlink(outside, payload); err != nil {
		t.Skipf("symlink creation is unavailable: %v", err)
	}
	if _, err := VerifyBackup(backupDir); err == nil {
		t.Fatal("backup verification followed a symlinked payload")
	}
}
