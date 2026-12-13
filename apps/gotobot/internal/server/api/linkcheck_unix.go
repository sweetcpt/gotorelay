//go:build !windows

package api

import (
	"os"
	"syscall"
)

// hasMultipleLinks reports whether the file at path has more than one hard
// link. A file reachable through a hard link can point outside the allowed
// media roots without any symlink being involved, so such files must be
// rejected. On POSIX the link count comes from stat, so path is not needed.
func hasMultipleLinks(path string, info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return true
	}
	return st.Nlink > 1
}
