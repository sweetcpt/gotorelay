//go:build !linux

package telegram

func hlsdlFreeDiskBytes(string) int64 {
	return -1
}
