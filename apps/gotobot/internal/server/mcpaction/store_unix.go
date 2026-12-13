//go:build !windows

package mcpaction

import (
	"golang.org/x/sys/unix"
	"os"
	"path/filepath"
)

func lockFile(f *os.File) error { return unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) }
func durableReplace(src, dst string) error {
	if err := os.Rename(src, dst); err != nil {
		return err
	}
	d, e := os.Open(filepath.Dir(dst))
	if e != nil {
		return e
	}
	defer d.Close()
	return d.Sync()
}
