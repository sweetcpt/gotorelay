//go:build linux

package ops

import "syscall"

// diskFreeBytes reports available bytes for the panel. -1 means "unknown", and
// the panel renders that as unknown instead of inventing a number.
func diskFreeBytes(path string) int64 {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return -1
	}
	return int64(stat.Bavail) * int64(stat.Bsize)
}
