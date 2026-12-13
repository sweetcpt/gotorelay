//go:build !linux

package ops

// diskFreeBytes is unavailable off Linux; the panel shows "unknown" rather than
// guessing, and every threshold decision elsewhere is Linux-only.
func diskFreeBytes(string) int64 { return -1 }
