package tasks

import (
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestPrepareRetryResetsQueueBackoffAndAdvancesGeneration(t *testing.T) {
	ledger := newQueueTestLedger(t)
	now := time.Now().UTC()
	media := filepath.Join(t.TempDir(), "retained.mp4")
	record := queueTestRecord("retry-queue-state")
	record.ManagedByTGBot = true
	record.Status = StatusFailed
	record.Task.Kind = KindGet
	record.Task.URL = "https://example.test/video/1"
	record.Task.Status = StatusFailed
	record.ArtifactPaths = []string{media}
	record.Deliveries = []Delivery{{
		TargetID: "telegram:1", Platform: PlatformTelegram, Required: true,
		Status: DeliveryFailed, Error: "upload failed", Attempts: 1, UpdatedAt: now,
	}}
	record.Task.Deliveries = cloneDeliveries(record.Deliveries)
	record.Queue = QueueMetadata{
		State: QueueCompleted, Generation: 3, DispatchAttempts: 2,
		NextDispatchAt: now.Add(time.Minute), LastError: "backend down",
	}
	if _, _, err := ledger.CreateOrGet(record); err != nil {
		t.Fatal(err)
	}
	got, _ := ledger.Get(record.ID)
	if !got.Retryable(now) {
		t.Fatalf("fixture is not retryable: %+v", got)
	}
	prepared, err := ledger.PrepareRetry(record.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if prepared.Status != StatusPending || prepared.RetryCount != 1 {
		t.Fatalf("retry state=%s count=%d", prepared.Status, prepared.RetryCount)
	}
	if prepared.Queue.State != QueuePending || !prepared.Queue.ScheduledAt.Equal(now) {
		t.Fatalf("retry queue was not made durable: %+v", prepared.Queue)
	}
	if prepared.Queue.Generation != 4 {
		t.Fatalf("retry generation=%d, want 4", prepared.Queue.Generation)
	}
	if prepared.Queue.DispatchAttempts != 0 || !prepared.Queue.NextDispatchAt.IsZero() || prepared.Queue.LastError != "" {
		t.Fatalf("retry kept infrastructure backoff: %+v", prepared.Queue)
	}
	if prepared.Deliveries[0].Status != DeliveryPending || prepared.Deliveries[0].Error != "" {
		t.Fatalf("failed target was not reset: %+v", prepared.Deliveries[0])
	}
	if _, err := ledger.PrepareRetry(record.ID, now); err == nil {
		t.Fatal("second prepare retry must be idempotently refused while pending")
	}
	again, _ := ledger.Get(record.ID)
	if again.RetryCount != 1 {
		t.Fatalf("duplicate retry consumed budget: %d", again.RetryCount)
	}
}

func TestConcurrentPrepareRetryHasSingleWinner(t *testing.T) {
	ledger := newQueueTestLedger(t)
	now := time.Now().UTC()
	media := filepath.Join(t.TempDir(), "retained.mp4")
	record := queueTestRecord("concurrent-retry")
	record.ManagedByTGBot = true
	record.Status = StatusFailed
	record.Task.Kind = KindGet
	record.Task.URL = "https://example.test/video/2"
	record.Task.Status = StatusFailed
	record.ArtifactPaths = []string{media}
	record.Deliveries = []Delivery{{
		TargetID: "telegram:2", Platform: PlatformTelegram, Required: true,
		Status: DeliveryFailed, Error: "upload failed", Attempts: 1, UpdatedAt: now,
	}}
	record.Task.Deliveries = cloneDeliveries(record.Deliveries)
	if _, _, err := ledger.CreateOrGet(record); err != nil {
		t.Fatal(err)
	}

	type result struct {
		ok  bool
		err error
	}
	results := make(chan result, 2)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := ledger.PrepareRetry(record.ID, now)
			results <- result{ok: err == nil, err: err}
		}()
	}
	wg.Wait()
	close(results)
	winners := 0
	for item := range results {
		if item.ok {
			winners++
		} else if item.err == nil {
			t.Fatal("failed retry returned nil error")
		}
	}
	if winners != 1 {
		t.Fatalf("concurrent retry winners=%d, want exactly 1", winners)
	}
	got, _ := ledger.Get(record.ID)
	if got.RetryCount != 1 || got.Status != StatusPending {
		t.Fatalf("concurrent retry state: %+v", got)
	}
}
