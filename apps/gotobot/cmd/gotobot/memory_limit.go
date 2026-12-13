package main

import "runtime/debug"

// configureMemoryBudget sets Go's soft memory limit before starting workers.
// It does not limit child processes or guarantee a ceiling for RSS.
func configureMemoryBudget() {
	debug.SetMemoryLimit(550 << 20)
	debug.SetGCPercent(50)
}
