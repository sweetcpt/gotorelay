package datadir

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOperationLockRejectsSymlinkedLockDirectory(t *testing.T) {
	root := t.TempDir()
	other := t.TempDir()
	if err := os.Symlink(other, filepath.Join(root, ".gotorelay-locks")); err != nil {
		t.Skipf("creating a directory symlink is unavailable: %v", err)
	}
	release, err := acquireOperationLock(root, "test")
	if err == nil {
		_ = release()
		t.Fatal("operation lock accepted a symlinked lock directory")
	}
}

// TestCrossOperationRootMutex proves that migration, backup, restore and
// lifecycle cleanup share one root lock instead of per-operation lock names.
func TestCrossOperationRootMutex(t *testing.T) {
	base := t.TempDir()
	layout := NewLayout(filepath.Join(base, "data"))
	if err := layout.Ensure(); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(layout.ConfigDir, "config.yaml"), "token: fixture\n")
	writeTestFile(t, filepath.Join(layout.StateDir, "task-ledger.json"), ledgerJSON(t, "existing-task"))

	backupDir := filepath.Join(base, "backup")
	if _, err := CreateBackup(layout.Root, backupDir, BackupOptions{Mode: BackupSlim, AllowActive: true}); err != nil {
		t.Fatal(err)
	}

	legacy := filepath.Join(base, "legacy")
	writeTestFile(t, filepath.Join(legacy, "state", "extra.json"), `{"source":"legacy"}`)
	plan, err := BuildMigrationPlan(legacy, layout.Root, "gotobot")
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Conflicts) != 0 {
		t.Fatalf("cross-operation fixture unexpectedly conflicts: %v", plan.Conflicts)
	}

	release, err := acquireOperationLock(layout.Root, "held-test")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = release() }()

	assertBlocked := func(operation string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "another data-directory operation") {
			t.Fatalf("%s was not blocked by the shared root lock: %v", operation, err)
		}
	}

	t.Run("backup", func(t *testing.T) {
		out := filepath.Join(base, "backup-locked")
		_, err := CreateBackup(layout.Root, out, BackupOptions{Mode: BackupSlim, AllowActive: true})
		assertBlocked("backup", err)
		if _, statErr := os.Lstat(out); !os.IsNotExist(statErr) {
			t.Fatal("blocked backup created an output directory")
		}
	})
	t.Run("restore", func(t *testing.T) {
		_, err := RestoreBackup(backupDir, layout.Root, RestoreOptions{Apply: true, Replace: true, AllowNewer: true})
		assertBlocked("restore", err)
	})
	t.Run("lifecycle", func(t *testing.T) {
		_, err := Cleanup(layout, LifecycleOptions{DryRun: false, IncludeTemp: true})
		assertBlocked("lifecycle", err)
	})
	t.Run("migrate", func(t *testing.T) {
		_, err := ApplyMigration(plan, MigrationOptions{AllowActiveSource: true})
		assertBlocked("migrate", err)
	})
}
