package state

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"gotobot/internal/config"
)

// posixOnly skips mode-bit assertions on platforms where they carry no meaning.
// Windows has no POSIX permission bits: Chmod only toggles the read-only
// attribute and Mode().Perm() reports a synthetic 0666/0444. The write path is
// still exercised everywhere, only the exact numeric assertion is skipped.
func posixOnly(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits are not enforced on Windows")
	}
}

func assertPerm(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Fatalf("%s mode = %#o, want %#o", filepath.Base(path), got, want)
	}
}

func TestAtomicWritePrivateFileIsOwnerOnly(t *testing.T) {
	posixOnly(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "state", "task-ledger.json")

	if err := AtomicWritePrivateFile(path, []byte(`{"a":1}`)); err != nil {
		t.Fatalf("AtomicWritePrivateFile: %v", err)
	}

	// The parent directory is created by the writer itself, so it must also be
	// owner-only rather than inheriting a world-readable umask default.
	assertPerm(t, filepath.Join(dir, "state"), PrivateDirMode)
	assertPerm(t, path, PrivateFileMode)
}

func TestAtomicWritePrivateFileReplacesContentAndLeavesNoTempFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ledger.json")

	if err := AtomicWritePrivateFile(path, []byte("first")); err != nil {
		t.Fatalf("first write: %v", err)
	}
	if err := AtomicWritePrivateFile(path, []byte("second")); err != nil {
		t.Fatalf("second write: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if string(data) != "second" {
		t.Fatalf("content = %q, want %q", data, "second")
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".tmp-") {
			t.Fatalf("temporary file %q was left behind after a successful write", entry.Name())
		}
	}
}

// TestAtomicWriteFileStillHonoursTheCallerMode guards against tightening the
// generic writer: only the private variant may force 0600, otherwise every
// non-sensitive caller silently changes permissions too.
func TestAtomicWriteFileStillHonoursTheCallerMode(t *testing.T) {
	posixOnly(t)
	path := filepath.Join(t.TempDir(), "public.json")

	if err := AtomicWriteFile(path, []byte("{}"), 0o644); err != nil {
		t.Fatalf("AtomicWriteFile: %v", err)
	}
	assertPerm(t, path, 0o644)
}

func TestEnsurePrivateDirCreatesOwnerOnlyDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "state")

	if err := EnsurePrivateDir(dir); err != nil {
		t.Fatalf("EnsurePrivateDir: %v", err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if !info.IsDir() {
		t.Fatalf("%s is not a directory", dir)
	}
	if runtime.GOOS != "windows" {
		assertPerm(t, dir, PrivateDirMode)
	}
}

func TestEnsurePrivateDirTightensAnExistingDirectory(t *testing.T) {
	posixOnly(t)
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	// An upgraded deployment already has the directory; it must be tightened
	// rather than only being created correctly the first time.
	if err := EnsurePrivateDir(dir); err != nil {
		t.Fatalf("EnsurePrivateDir: %v", err)
	}
	assertPerm(t, dir, PrivateDirMode)
}

func TestHardenPathTightensAnExistingFile(t *testing.T) {
	posixOnly(t)
	path := filepath.Join(t.TempDir(), "session.json")
	if err := os.WriteFile(path, []byte("{}"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	HardenPath(path)
	assertPerm(t, path, PrivateFileMode)
}

// TestHardenPathNeverFailsOnAMissingPath matters because the startup sweep
// runs over every known state path, most of which do not exist yet on a fresh
// deployment. It must not panic, error, or create anything.
func TestHardenPathNeverFailsOnAMissingPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "does-not-exist.json")

	HardenPath(path)
	HardenPath("")

	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("HardenPath must not create %s (stat err = %v)", path, err)
	}
}

// TestSensitiveStoresWritePrivateFiles is the end-to-end assertion for the
// real stores rather than the helper: the file a store creates on disk must be
// owner-only.
func TestSensitiveStoresWritePrivateFiles(t *testing.T) {
	posixOnly(t)
	dir := t.TempDir()

	whitelistPath := filepath.Join(dir, "whitelist.json")
	if _, err := NewWhitelistStore(whitelistPath, []int64{7}); err != nil {
		t.Fatalf("NewWhitelistStore: %v", err)
	}
	assertPerm(t, whitelistPath, PrivateFileMode)

	configPath := filepath.Join(dir, "config.json")
	if _, err := NewRuntimeConfigStore(configPath, config.Config{}); err != nil {
		t.Fatalf("NewRuntimeConfigStore: %v", err)
	}
	assertPerm(t, configPath, PrivateFileMode)
}
