package main

import (
	"runtime/debug"
	"testing"
)

func TestConfigureMemoryBudget(t *testing.T) {
	previousLimit := debug.SetMemoryLimit(-1)
	previousGC := debug.SetGCPercent(-1)
	defer debug.SetMemoryLimit(previousLimit)
	defer debug.SetGCPercent(previousGC)
	configureMemoryBudget()
	if got := debug.SetMemoryLimit(-1); got != 550<<20 {
		t.Fatalf("memory limit=%d, want %d", got, int64(550<<20))
	}
	if got := debug.SetGCPercent(-1); got != 50 {
		t.Fatalf("GC percent=%d, want 50", got)
	}
}
