//go:build !linux

package tasks

import "time"

func captureResourceSnapshot([]string) ResourceSnapshot {
	return ResourceSnapshot{CapturedAt: time.Now().UTC()}
}
