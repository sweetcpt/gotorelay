package tasks

import (
	"errors"
	"sync"
	"testing"
	"time"
)

func TestDispatchFailurePersistsBackoffAndResetsOnEnqueue(t *testing.T) {
	ledger := newQueueTestLedger(t)
	now := time.Now().UTC()
	record, _, err := ledger.CreateOrGetQueued(queueTestRecord("dispatch-backoff"), now)
	if err != nil {
		t.Fatal(err)
	}
	claimed, ok, err := ledger.ClaimNextDispatch(now, time.Minute, false)
	if err != nil || !ok {
		t.Fatalf("initial claim: ok=%t err=%v", ok, err)
	}
	failure := errors.New("redis unavailable")
	failed, err := ledger.MarkQueueDispatchFailed(claimed.ID, claimed.Queue.Generation, claimed.Queue.LeaseUntil, failure, now)
	if err != nil {
		t.Fatal(err)
	}
	if failed.Queue.State != QueuePending || failed.Queue.DispatchAttempts != 1 {
		t.Fatalf("dispatch failure state: %+v", failed.Queue)
	}
	if want := now.Add(dispatchBackoff(1)); !failed.Queue.NextDispatchAt.Equal(want) {
		t.Fatalf("next dispatch=%s want %s", failed.Queue.NextDispatchAt, want)
	}
	if failed.Queue.LastError != failure.Error() {
		t.Fatalf("last error=%q", failed.Queue.LastError)
	}
	if _, ok, err := ledger.ClaimNextDispatch(now, time.Minute, false); err != nil || ok {
		t.Fatalf("claim before backoff: ok=%t err=%v", ok, err)
	}
	reclaimed, ok, err := ledger.ClaimNextDispatch(failed.Queue.NextDispatchAt, time.Minute, false)
	if err != nil || !ok {
		t.Fatalf("claim at backoff deadline: ok=%t err=%v", ok, err)
	}
	if reclaimed.Queue.Generation != record.Queue.Generation {
		t.Fatalf("claim changed generation: %d -> %d", record.Queue.Generation, reclaimed.Queue.Generation)
	}
	if _, err := ledger.MarkQueueEnqueued(reclaimed.ID, "local", "job-1", reclaimed.Queue.Generation, reclaimed.Queue.LeaseUntil, now); err != nil {
		t.Fatal(err)
	}
	got, _ := ledger.Get(record.ID)
	if got.Queue.DispatchAttempts != 0 || !got.Queue.NextDispatchAt.IsZero() || got.Queue.LastError != "" {
		t.Fatalf("successful enqueue did not clear backoff: %+v", got.Queue)
	}
}

func TestDispatchBackoffPersistsAcrossRestart(t *testing.T) {
	ledger := newQueueTestLedger(t)
	now := time.Now().UTC()
	record, _, err := ledger.CreateOrGetQueued(queueTestRecord("restart-backoff"), now)
	if err != nil {
		t.Fatal(err)
	}
	claimed, ok, err := ledger.ClaimNextDispatch(now, time.Minute, false)
	if err != nil || !ok {
		t.Fatalf("claim: ok=%t err=%v", ok, err)
	}
	if _, err := ledger.MarkQueueDispatchFailed(claimed.ID, claimed.Queue.Generation, claimed.Queue.LeaseUntil, errors.New("backend down"), now); err != nil {
		t.Fatal(err)
	}

	reopened, err := NewLedger(ledger.path)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := reopened.Get(record.ID)
	if !ok {
		t.Fatal("record lost across restart")
	}
	if got.Queue.DispatchAttempts != 1 || got.Queue.NextDispatchAt.IsZero() {
		t.Fatalf("backoff not durable: %+v", got.Queue)
	}
	if _, ok, err := reopened.ClaimNextDispatch(now, time.Minute, false); err != nil || ok {
		t.Fatalf("restart ignored backoff: ok=%t err=%v", ok, err)
	}
	if _, ok, err := reopened.ClaimNextDispatch(got.Queue.NextDispatchAt, time.Minute, false); err != nil || !ok {
		t.Fatalf("deadline claim after restart: ok=%t err=%v", ok, err)
	}
}

func TestDispatchBackoffGrowsAndCaps(t *testing.T) {
	if got := dispatchBackoff(1); got != initialDispatchBackoff {
		t.Fatalf("first backoff=%s want %s", got, initialDispatchBackoff)
	}
	if got := dispatchBackoff(2); got != 2*initialDispatchBackoff {
		t.Fatalf("second backoff=%s", got)
	}
	if got := dispatchBackoff(100); got != maxDispatchBackoff {
		t.Fatalf("capped backoff=%s want %s", got, maxDispatchBackoff)
	}
	if got := dispatchBackoff(0); got != initialDispatchBackoff {
		t.Fatalf("zero attempts backoff=%s", got)
	}
}

func TestConcurrentDispatchClaimHasSingleWinner(t *testing.T) {
	ledger := newQueueTestLedger(t)
	now := time.Now().UTC()
	if _, _, err := ledger.CreateOrGetQueued(queueTestRecord("concurrent-dispatch"), now); err != nil {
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
			_, ok, err := ledger.ClaimNextDispatch(now, time.Minute, false)
			results <- result{ok: ok, err: err}
		}()
	}
	wg.Wait()
	close(results)
	winners := 0
	for item := range results {
		if item.err != nil {
			t.Fatal(item.err)
		}
		if item.ok {
			winners++
		}
	}
	if winners != 1 {
		t.Fatalf("concurrent dispatch winners=%d, want exactly 1", winners)
	}
}

func TestCancelClearsDispatchBackoffAndPreventsClaim(t *testing.T) {
	ledger := newQueueTestLedger(t)
	now := time.Now().UTC()
	record, _, err := ledger.CreateOrGetQueued(queueTestRecord("cancel-backoff"), now)
	if err != nil {
		t.Fatal(err)
	}
	claimed, ok, err := ledger.ClaimNextDispatch(now, time.Minute, false)
	if err != nil || !ok {
		t.Fatalf("claim: ok=%t err=%v", ok, err)
	}
	if _, err := ledger.MarkQueueDispatchFailed(claimed.ID, claimed.Queue.Generation, claimed.Queue.LeaseUntil, errors.New("backend down"), now); err != nil {
		t.Fatal(err)
	}
	canceled, err := ledger.Cancel(record.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if canceled.Status != StatusCanceled || canceled.Queue.State != QueueCompleted {
		t.Fatalf("cancel did not settle queue: status=%s queue=%s", canceled.Status, canceled.Queue.State)
	}
	if canceled.Queue.DispatchAttempts != 0 || !canceled.Queue.NextDispatchAt.IsZero() {
		t.Fatalf("cancel kept dispatch backoff: %+v", canceled.Queue)
	}
	if _, ok, err := ledger.ClaimNextDispatch(now.Add(24*time.Hour), time.Minute, false); err != nil || ok {
		t.Fatalf("canceled record was dispatched: ok=%t err=%v", ok, err)
	}
}
