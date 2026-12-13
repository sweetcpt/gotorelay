//go:build !linux

package worker

func freeDiskBytes(string) int64 {
	return -1
}
