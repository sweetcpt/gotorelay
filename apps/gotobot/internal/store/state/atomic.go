package state

import (
	"log"
	"os"
	"path/filepath"
)

const (
	// PrivateFileMode is for state that must not be readable by other local
	// users: sessions, cookies, tokens, the task ledger and the operator stores.
	PrivateFileMode os.FileMode = 0o600
	// PrivateDirMode is for the directory holding that state.
	PrivateDirMode os.FileMode = 0o700
)

// AtomicWriteFile writes a file atomically, creating its directory world-readable.
// Use AtomicWritePrivateFile for anything sensitive.
func AtomicWriteFile(path string, data []byte, mode os.FileMode) error {
	return atomicWriteFile(path, data, mode, 0o755)
}

// AtomicWritePrivateFile writes a sensitive file atomically with owner-only
// permissions, and ensures its directory is owner-only as well.
//
// Permissions are applied to the temporary file before the rename, so the file
// is never visible with a wider mode than intended.
func AtomicWritePrivateFile(path string, data []byte) error {
	return atomicWriteFile(path, data, PrivateFileMode, PrivateDirMode)
}

func atomicWriteFile(path string, data []byte, mode, dirMode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), dirMode); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

// EnsurePrivateDir creates dir if needed and tightens it to owner-only.
//
// The chmod is best-effort: on Windows the mode bits carry no meaning and
// Chmod reports success without enforcing anything, and on an existing
// directory owned by another user it can legitimately fail. Neither case may
// stop startup, so only the directory creation error is returned.
func EnsurePrivateDir(dir string) error {
	if err := os.MkdirAll(dir, PrivateDirMode); err != nil {
		return err
	}
	hardenPath(dir, PrivateDirMode)
	return nil
}

// HardenPath tightens an existing path's permissions best-effort. It never
// reports an error, so it is safe to call on every startup for state files that
// a previous deployment may have created world-readable.
func HardenPath(path string) {
	hardenPath(path, PrivateFileMode)
}

func hardenPath(path string, mode os.FileMode) {
	if path == "" {
		return
	}
	info, err := os.Stat(path)
	if err != nil {
		// Missing or unreadable: nothing to tighten.
		return
	}
	if info.Mode().Perm() == mode.Perm() {
		return
	}
	if err := os.Chmod(path, mode); err != nil {
		log.Printf("[state] could not tighten permissions on %s: %v", path, err)
	}
}
