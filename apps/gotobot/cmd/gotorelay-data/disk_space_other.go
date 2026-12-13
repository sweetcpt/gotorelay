//go:build !linux && !windows

package main

import "fmt"

func freeDiskBytes(string) (int64, error) {
	return 0, fmt.Errorf("disk space query is unsupported on this platform")
}
