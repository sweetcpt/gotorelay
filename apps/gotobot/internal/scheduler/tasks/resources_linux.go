//go:build linux

package tasks

import (
	"bufio"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func captureResourceSnapshot(paths []string) ResourceSnapshot {
	snapshot := ResourceSnapshot{CapturedAt: time.Now().UTC()}
	if len(paths) > 0 {
		var stat syscall.Statfs_t
		if syscall.Statfs(filepath.Dir(paths[0]), &stat) == nil {
			snapshot.FreeDiskBytes = int64(stat.Bavail) * int64(stat.Bsize)
		}
	}
	file, err := os.Open("/proc/meminfo")
	if err != nil {
		return snapshot
	}
	defer file.Close()
	values := map[string]int64{}
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 2 {
			continue
		}
		value, err := strconv.ParseInt(fields[1], 10, 64)
		if err == nil {
			values[strings.TrimSuffix(fields[0], ":")] = value * 1024
		}
	}
	snapshot.AvailableMemoryBytes = values["MemAvailable"]
	snapshot.SwapFreeBytes = values["SwapFree"]
	return snapshot
}
