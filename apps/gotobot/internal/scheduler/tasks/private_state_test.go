package tasks

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// posixOnly skips mode-bit assertions where they are not enforced. Windows
// ignores POSIX permission bits, so only the existence/content behaviour is
// checked there.
func posixOnly(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits are not enforced on Windows")
	}
}

func assertPrivateMode(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", filepath.Base(path), err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("%s mode = %#o, want 0600", filepath.Base(path), got)
	}
}

// TestTaskStoresWriteOwnerOnlyFiles pins the permission of the two state files
// the worker owns. The task ledger and the recent-task list both contain user
// ids, message links and artifact paths, so a world-readable file would leak
// operational data to any other local user.
func TestTaskStoresWriteOwnerOnlyFiles(t *testing.T) {
	posixOnly(t)
	dir := t.TempDir()

	ledgerPath := filepath.Join(dir, "task-ledger.json")
	ledger, err := NewLedger(ledgerPath)
	if err != nil {
		t.Fatalf("NewLedger: %v", err)
	}
	task := Task{ID: "perm-1", Kind: KindForward}
	if _, _, err := ledger.CreateOrGet(RecordForTask(task, "forward", false)); err != nil {
		t.Fatalf("CreateOrGet: %v", err)
	}
	assertPrivateMode(t, ledgerPath)

	recentPath := filepath.Join(dir, "tasks-recent.json")
	if _, err := NewRecentStore(recentPath, 10); err != nil {
		t.Fatalf("NewRecentStore: %v", err)
	}
	assertPrivateMode(t, recentPath)
}
