//go:build windows

package api

import (
	"os"
	"syscall"
)

// hasMultipleLinks reports whether the file at path has more than one hard
// link. os.FileInfo carries no link count on Windows, so the file is reopened
// by path and queried via GetFileInformationByHandle. Any failure to read the
// count is treated as unsafe: the path is rejected instead of let through.
func hasMultipleLinks(path string, info os.FileInfo) bool {
	if info == nil || !info.Mode().IsRegular() {
		return false
	}
	ptr, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return true
	}
	handle, err := syscall.CreateFile(ptr,
		syscall.GENERIC_READ,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
		nil,
		syscall.OPEN_EXISTING,
		syscall.FILE_ATTRIBUTE_NORMAL,
		0)
	if err != nil {
		return true
	}
	defer syscall.CloseHandle(handle)
	var data syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(handle, &data); err != nil {
		return true
	}
	return data.NumberOfLinks > 1
}
