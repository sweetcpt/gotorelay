package tasks

import (
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func canceledRecordWithDeliveries(t *testing.T) (*Ledger, string) {
	t.Helper()
	root := t.TempDir()
	ledger, err := NewLedger(filepath.Join(root, "ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	task := Task{
		ID:     "cancel-me",
		Kind:   KindGet,
		URL:    "https://example.test/video",
		Target: Target{Kind: PeerChannel, ID: 1},
	}
	record := RecordForTask(task, "telegram", true)
	record.Status = StatusDownloading
	record.Deliveries = []Delivery{
		successDelivery("legacy:telegram", true),
		{TargetID: "legacy:bilibili", Required: false, Status: DeliveryFailed, Error: "upload failed", Target: Target{Kind: PeerChannel, ID: 2}},
		{TargetID: "legacy:acfun", Required: false, Status: DeliveryPending, Target: Target{Kind: PeerChannel, ID: 3}},
	}
	record.Task.Deliveries = cloneDeliveries(record.Deliveries)
	if _, _, err := ledger.CreateOrGet(record); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Cancel("cancel-me", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	return ledger, "cancel-me"
}

// TestCanceledTaskIsNeverRetryable is the P0-3 regression: Retryable() used to
// ignore StatusCanceled, so a canceled task with a failed delivery history could
// be revived through PrepareRetry (canceled -> pending).
func TestCanceledTaskIsNeverRetryable(t *testing.T) {
	ledger, id := canceledRecordWithDeliveries(t)
	now := time.Now().UTC()

	record, found := ledger.Get(id)
	if !found {
		t.Fatal("record disappeared")
	}
	if record.Status != StatusCanceled {
		t.Fatalf("precondition: status = %q, want canceled", record.Status)
	}
	// The failed delivery must still be there: the test must not pass by
	// clearing history.
	hasFailed := false
	for _, delivery := range record.Deliveries {
		if delivery.Status == DeliveryFailed {
			hasFailed = true
		}
	}
	if !hasFailed {
		t.Fatal("precondition: cancellation must preserve the failed delivery history")
	}

	if record.Retryable(now) {
		t.Fatal("a canceled task must never be retryable")
	}
	if _, err := ledger.PrepareRetry(id, now); err == nil {
		t.Fatal("PrepareRetry must refuse a canceled task under the ledger lock")
	}
	after, _ := ledger.Get(id)
	if after.Status != StatusCanceled {
		t.Fatalf("status = %q after a refused retry, want canceled", after.Status)
	}
}

func TestCanceledPendingAndUncertainDeliveriesStayCanceled(t *testing.T) {
	for _, status := range []DeliveryStatus{DeliveryPending, DeliveryWaiting} {
		t.Run(string(status), func(t *testing.T) {
			root := t.TempDir()
			ledger, err := NewLedger(filepath.Join(root, "ledger.json"))
			if err != nil {
				t.Fatal(err)
			}
			task := Task{ID: "pending-cancel", Kind: KindGet, URL: "https://example.test/x", Target: Target{Kind: PeerChannel, ID: 1}}
			record := RecordForTask(task, "telegram", true)
			record.Deliveries = []Delivery{{TargetID: "legacy:telegram", Required: true, Status: status, Target: Target{Kind: PeerChannel, ID: 1}}}
			record.Task.Deliveries = cloneDeliveries(record.Deliveries)
			if _, _, err := ledger.CreateOrGet(record); err != nil {
				t.Fatal(err)
			}
			if _, err := ledger.Cancel("pending-cancel", time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
			got, _ := ledger.Get("pending-cancel")
			if got.Status != StatusCanceled || !got.Terminal() {
				t.Fatalf("status=%q terminal=%v", got.Status, got.Terminal())
			}
			if got.Deliveries[0].Status != DeliverySkipped {
				t.Fatalf("delivery = %q, want skipped", got.Deliveries[0].Status)
			}
			if got.Retryable(time.Now().UTC()) {
				t.Fatal("canceled record became retryable")
			}
		})
	}

	// An upload in flight or of unknown outcome must be refused outright.
	for _, status := range []DeliveryStatus{DeliveryUploading, DeliveryUncertain} {
		root := t.TempDir()
		ledger, err := NewLedger(filepath.Join(root, "ledger.json"))
		if err != nil {
			t.Fatal(err)
		}
		task := Task{ID: "in-flight", Kind: KindGet, URL: "https://example.test/y", Target: Target{Kind: PeerChannel, ID: 1}}
		record := RecordForTask(task, "telegram", true)
		record.Deliveries = []Delivery{{TargetID: "legacy:telegram", Required: true, Status: status, Target: Target{Kind: PeerChannel, ID: 1}}}
		record.Task.Deliveries = cloneDeliveries(record.Deliveries)
		if _, _, err := ledger.CreateOrGet(record); err != nil {
			t.Fatal(err)
		}
		if _, err := ledger.Cancel("in-flight", time.Now().UTC()); err == nil {
			t.Fatalf("cancel must be refused while a delivery is %s", status)
		}
	}
}

func TestCanceledTaskStaysCanceledAcrossReloadAndRecovery(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "ledger.json")
	ledger, err := NewLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	task := Task{ID: "restart", Kind: KindGet, URL: "https://example.test/z", Target: Target{Kind: PeerChannel, ID: 1}}
	record := RecordForTask(task, "telegram", true)
	record.Status = StatusPending
	record.Deliveries = []Delivery{{TargetID: "legacy:telegram", Required: true, Status: DeliveryFailed, Target: Target{Kind: PeerChannel, ID: 1}}}
	record.Task.Deliveries = cloneDeliveries(record.Deliveries)
	if _, _, err := ledger.CreateOrGet(record); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Cancel("restart", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}

	reopened, err := NewLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	requeued, blocked, err := reopened.RecoverQueueOnStartup(time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if requeued != 0 || blocked != 0 {
		t.Fatalf("requeued=%d blocked=%d; a canceled task must not be revived", requeued, blocked)
	}
	got, _ := reopened.Get("restart")
	if got.Status != StatusCanceled {
		t.Fatalf("status after recovery = %q", got.Status)
	}
	if _, err := reopened.PrepareRetry("restart", time.Now().UTC()); err == nil {
		t.Fatal("retry after restart must still be refused")
	}
}

// TestConcurrentRetryAndCancelCannotRevive runs both orderings; whatever the
// interleaving, a committed cancel is final.
func TestConcurrentRetryAndCancelCannotRevive(t *testing.T) {
	for iteration := 0; iteration < 20; iteration++ {
		root := t.TempDir()
		ledger, err := NewLedger(filepath.Join(root, "ledger.json"))
		if err != nil {
			t.Fatal(err)
		}
		task := Task{ID: "race", Kind: KindGet, URL: "https://example.test/r", Target: Target{Kind: PeerChannel, ID: 1}}
		record := RecordForTask(task, "telegram", true)
		record.Status = StatusPending
		record.Deliveries = []Delivery{{TargetID: "legacy:telegram", Required: true, Status: DeliveryFailed, Target: Target{Kind: PeerChannel, ID: 1}}}
		record.Task.Deliveries = cloneDeliveries(record.Deliveries)
		if _, _, err := ledger.CreateOrGet(record); err != nil {
			t.Fatal(err)
		}

		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); _, _ = ledger.Cancel("race", time.Now().UTC()) }()
		go func() { defer wg.Done(); _, _ = ledger.PrepareRetry("race", time.Now().UTC()) }()
		wg.Wait()

		got, _ := ledger.Get("race")
		if got.Status == StatusCanceled {
			if _, err := ledger.PrepareRetry("race", time.Now().UTC()); err == nil {
				t.Fatal("a canceled task must stay non-retryable")
			}
			continue
		}
		// If the retry won, the record is pending; a later cancel must still work.
		if _, err := ledger.Cancel("race", time.Now().UTC()); err != nil {
			t.Fatalf("iteration %d: cancel after retry failed: %v", iteration, err)
		}
		if got, _ := ledger.Get("race"); got.Status != StatusCanceled {
			t.Fatalf("iteration %d: status = %q", iteration, got.Status)
		}
	}
}
