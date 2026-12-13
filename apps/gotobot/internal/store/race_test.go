//go:build race

package store

func init() { raceInstrumented = true }
