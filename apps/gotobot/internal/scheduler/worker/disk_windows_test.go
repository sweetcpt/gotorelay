//go:build windows

package worker

import "testing"

func TestFreeDiskBytesReturnsSentinelOnWindows(t *testing.T) {
	if got := freeDiskBytes(t.TempDir()); got != -1 {
		t.Fatalf("freeDiskBytes() = %d, want -1 on Windows", got)
	}
}
