package scheduler

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestBudgetBlocksUntilCapacityReleased(t *testing.T) {
	b := NewBudget(100)
	release, err := b.Acquire(context.Background(), 60)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		done, err := b.Acquire(ctx, 50)
		if err == nil {
			done()
		}
		result <- err
	}()
	select {
	case err := <-result:
		t.Fatalf("acquire completed while capacity occupied: %v", err)
	case <-time.After(30 * time.Millisecond):
	}
	release()
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waiting operation did not resume")
	}
	// Releasing twice must not over-credit the pool.
	release()
	hold, err := b.Acquire(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	defer hold()
	short, stop := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer stop()
	if _, err = b.Acquire(short, 1); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline, got %v", err)
	}
}

func TestBudgetCancellationAndInvalidWeights(t *testing.T) {
	b := NewBudget(100)
	done, err := b.Acquire(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := b.Acquire(ctx, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected canceled, got %v", err)
	}
	done()
	for _, weight := range []int64{-1, 0, 101} {
		if _, err := b.Acquire(context.Background(), weight); err == nil {
			t.Fatalf("accepted weight %d", weight)
		}
	}
	again, err := b.Acquire(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	again()
}
