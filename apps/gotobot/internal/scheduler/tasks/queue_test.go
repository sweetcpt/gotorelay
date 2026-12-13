package tasks

import (
	"path/filepath"
	"testing"
	"time"
)

func newQueueTestLedger(t *testing.T) *Ledger {
	t.Helper()
	ledger, err := NewLedger(filepath.Join(t.TempDir(), "ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	return ledger
}

func queueTestRecord(id string) Record {
	now := time.Now().UTC()
	return RecordForTask(Task{
		ID: id, Kind: KindForward, Text: "hello", MediaPaths: []string{"/recordings/test.mp4"}, Status: StatusPending,
		ProducerID: "test", ExternalKey: id, PayloadClass: PayloadText,
		SourceOwnership: SourceOwnedExternal, CreatedAt: now, UpdatedAt: now,
	}, "test", false)
}

func TestQueueMetadataPreservesBlockedTerminalState(t *testing.T) {
	queue := QueueMetadata{State: QueueBlocked, Generation: 2}
	got := queue.normalized(time.Now().UTC(), true)
	if got.State != QueueBlocked {
		t.Fatalf("blocked queue state changed to %q", got.State)
	}
}

func TestClaimNextDispatchRespectsFutureForLocalBackend(t *testing.T) {
	ledger := newQueueTestLedger(t)
	future := time.Now().UTC().Add(time.Hour)
	record := queueTestRecord("future-local")
	record.Queue = QueueMetadata{State: QueueScheduled, Generation: 1, ScheduledAt: future}
	if _, _, err := ledger.CreateOrGet(record); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := ledger.ClaimNextDispatch(time.Now().UTC(), time.Minute, false); err != nil {
		t.Fatal(err)
	} else if ok {
		t.Fatal("local dispatcher claimed a future record")
	}
	claimed, ok, err := ledger.ClaimNextDispatch(time.Now().UTC(), time.Minute, true)
	if err != nil {
		t.Fatal(err)
	}
	if !ok || claimed.ID != record.ID {
		t.Fatalf("asynq dispatcher did not claim future record: ok=%v id=%q", ok, claimed.ID)
	}
}

func TestRecoverQueueBlocksUncertainDelivery(t *testing.T) {
	ledger := newQueueTestLedger(t)
	record := queueTestRecord("uploading")
	record.Status = StatusUploading
	record.Task.Status = StatusUploading
	record.Deliveries = []Delivery{{TargetID: "bilibili:main", Platform: PlatformBilibili, Status: DeliveryUploading}}
	record.Task.Deliveries = cloneDeliveries(record.Deliveries)
	if _, _, err := ledger.CreateOrGet(record); err != nil {
		t.Fatal(err)
	}
	requeued, blocked, err := ledger.RecoverQueueOnStartup(time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if requeued != 0 || blocked != 1 {
		t.Fatalf("requeued=%d blocked=%d", requeued, blocked)
	}
	got, ok := ledger.Get(record.ID)
	if !ok {
		t.Fatal("record disappeared")
	}
	if got.Queue.State != QueueBlocked || got.Deliveries[0].Status != DeliveryUncertain {
		t.Fatalf("unexpected recovered record: queue=%q delivery=%q", got.Queue.State, got.Deliveries[0].Status)
	}
	if got.SourceDisposition(time.Now().UTC()) != DispositionRetain {
		t.Fatalf("uncertain delivery disposition=%q", got.SourceDisposition(time.Now().UTC()))
	}
}

func TestRecoverQueueAdvancesGenerationForSafeRedisRedispatch(t *testing.T) {
	ledger := newQueueTestLedger(t)
	record := queueTestRecord("restart-generation")
	record.Queue = QueueMetadata{State: QueueEnqueued, Generation: 7, Backend: "asynq", ExternalID: "restart-generation:7"}
	if _, _, err := ledger.CreateOrGet(record); err != nil {
		t.Fatal(err)
	}
	requeued, blocked, err := ledger.RecoverQueueOnStartup(time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if requeued != 1 || blocked != 0 {
		t.Fatalf("requeued=%d blocked=%d", requeued, blocked)
	}
	got, ok := ledger.Get(record.ID)
	if !ok {
		t.Fatal("record disappeared")
	}
	if got.Queue.Generation != 8 {
		t.Fatalf("generation=%d, want 8", got.Queue.Generation)
	}
	if got.Queue.State != QueuePending || got.Queue.ExternalID != "" {
		t.Fatalf("queue=%+v", got.Queue)
	}
}

func TestMarkQueueRunningRejectsStaleAndConcurrentGeneration(t *testing.T) {
	ledger := newQueueTestLedger(t)
	record, _, err := ledger.CreateOrGetQueued(queueTestRecord("generation"), time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if _, accepted, err := ledger.MarkQueueRunning(record.ID, record.Queue.Generation+1, "local", time.Now().UTC()); err != nil {
		t.Fatal(err)
	} else if accepted {
		t.Fatal("stale generation was accepted")
	}
	if _, accepted, err := ledger.MarkQueueRunning(record.ID, record.Queue.Generation, "local", time.Now().UTC()); err != nil {
		t.Fatal(err)
	} else if !accepted {
		t.Fatal("current generation was rejected")
	}
	if _, accepted, err := ledger.MarkQueueRunning(record.ID, record.Queue.Generation, "local", time.Now().UTC()); err != nil {
		t.Fatal(err)
	} else if accepted {
		t.Fatal("same generation was accepted concurrently")
	}
}
