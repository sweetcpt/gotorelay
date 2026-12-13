// Package scheduler provides the shared resource budget for background work.
package scheduler

import (
	"context"
	"fmt"
	"sync"

	"golang.org/x/sync/semaphore"
)

const DefaultBudget int64 = 100

type Budget struct {
	capacity int64
	pool     *semaphore.Weighted
}

func NewBudget(capacity int64) *Budget {
	if capacity <= 0 {
		panic("scheduler budget capacity must be positive")
	}
	return &Budget{capacity: capacity, pool: semaphore.NewWeighted(capacity)}
}

// Acquire returns an idempotent release function; canceled waiters hold no
// weight. Operations must defer the release after a successful acquisition.
func (b *Budget) Acquire(ctx context.Context, weight int64) (func(), error) {
	if weight <= 0 || weight > b.capacity {
		return nil, fmt.Errorf("weight %d outside budget", weight)
	}
	if err := b.pool.Acquire(ctx, weight); err != nil {
		return nil, err
	}
	var once sync.Once
	return func() { once.Do(func() { b.pool.Release(weight) }) }, nil
}

// Shared is the single admission pool for subprocesses and native transfers.
// Acquire only around the transfer itself, never across nested child work.
var Shared = NewBudget(DefaultBudget)

const TransferWeight int64 = 20
