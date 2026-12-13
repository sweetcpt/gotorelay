package tasks

import (
	"testing"
	"time"
)

func failedGetBeforeDeliveryRecord() Record {
	task := Task{
		ID: "natural-story-get", Kind: KindGet,
		URL:    "https://www.instagram.com/stories/example/123456789/",
		Text:   "naturally discovered story",
		Target: Target{Kind: PeerChannel, ID: -100123},
		Deliveries: []Delivery{{
			TargetID: "telegram:main", Platform: PlatformTelegram,
			Required: true, Status: DeliveryPending,
		}},
		Status: StatusFailed,
	}
	return RecordForTask(task, "forward", true)
}

func TestFailedGetWithoutDeliveryCanFinishQueueWithoutInventingReceipt(t *testing.T) {
	ledger := newQueueTestLedger(t)
	seed := failedGetBeforeDeliveryRecord()
	seed.Status = StatusPending
	seed.Task.Status = StatusPending
	queued, existed, err := ledger.CreateOrGetQueued(seed, time.Now().UTC())
	if err != nil || existed {
		t.Fatalf("create queued: existed=%v err=%v", existed, err)
	}
	if _, accepted, err := ledger.MarkQueueRunning(queued.ID, queued.Queue.Generation, "local", time.Now().UTC()); err != nil || !accepted {
		t.Fatalf("mark running: accepted=%v err=%v", accepted, err)
	}
	if _, err := ledger.Update(queued.ID, func(record *Record) {
		record.Status = StatusFailed
		record.Task.Status = StatusFailed
		record.Error = "gallery-dl failed before delivery"
		record.Task.Error = record.Error
	}); err != nil {
		t.Fatal(err)
	}
	failed, _ := ledger.Get(queued.ID)
	if failed.Terminal() || !failed.FailedBeforeDelivery() {
		t.Fatalf("failed GET should retain pending target but release worker queue: %#v", failed)
	}
	if _, err := ledger.MarkQueueCompleted(queued.ID, queued.Queue.Generation, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	completed, _ := ledger.Get(queued.ID)
	if completed.Queue.State != QueueCompleted || completed.Status != StatusFailed ||
		completed.Deliveries[0].Status != DeliveryPending || completed.SuccessfulDeliveryCount() != 0 {
		t.Fatalf("queue completion forged target state: %#v", completed)
	}
	if !completed.Retryable(time.Now().UTC()) {
		t.Fatal("source GET should be operator-retryable only after queue is released")
	}
	if requeued, blocked, err := ledger.RecoverQueueOnStartup(time.Now().UTC()); err != nil || requeued != 0 || blocked != 0 {
		t.Fatalf("restart requeued settled failed download: requeued=%d blocked=%d err=%v", requeued, blocked, err)
	}
	still, _ := ledger.Get(queued.ID)
	if still.Status != StatusFailed || still.Queue.State != QueueCompleted {
		t.Fatalf("restart changed exhausted natural task: %#v", still)
	}
	retry, err := ledger.PrepareRetry(queued.ID, time.Now().UTC())
	if err != nil || retry.Status != StatusPending || retry.Task.URL != seed.Task.URL ||
		len(retry.Task.MediaPaths) != 0 || retry.Deliveries[0].Status != DeliveryPending {
		t.Fatalf("safe source retry not prepared: %#v err=%v", retry, err)
	}
}

func TestRestartSettlesLegacyFailedGetRunningLeaseWithoutResending(t *testing.T) {
	ledger := newQueueTestLedger(t)
	seed := failedGetBeforeDeliveryRecord()
	seed.Status = StatusPending
	seed.Task.Status = StatusPending
	queued, existing, err := ledger.CreateOrGetQueued(seed, time.Now().UTC())
	if err != nil || existing {
		t.Fatalf("create queued: existing=%v err=%v", existing, err)
	}
	if _, accepted, err := ledger.MarkQueueRunning(queued.ID, queued.Queue.Generation, "local", time.Now().UTC()); err != nil || !accepted {
		t.Fatalf("mark running: accepted=%v err=%v", accepted, err)
	}
	if _, err := ledger.Update(queued.ID, func(record *Record) {
		record.Status = StatusFailed
		record.Task.Status = StatusFailed
		record.Error = "gallery-dl failed"
		record.Task.Error = record.Error
	}); err != nil {
		t.Fatal(err)
	}
	restarted, err := NewLedger(ledger.path)
	if err != nil {
		t.Fatal(err)
	}
	requeued, blocked, err := restarted.RecoverQueueOnStartup(time.Now().UTC())
	if err != nil || requeued != 0 || blocked != 0 {
		t.Fatalf("startup must not redeliver exhausted GET: requeued=%d blocked=%d err=%v", requeued, blocked, err)
	}
	got, found := restarted.Get(queued.ID)
	if !found || got.Status != StatusFailed || got.Queue.State != QueueCompleted ||
		got.Deliveries[0].Status != DeliveryPending || got.Deliveries[0].Attempts != 0 ||
		got.SuccessfulDeliveryCount() != 0 || !got.Retryable(time.Now().UTC()) {
		t.Fatalf("stale lease must be safely settled with no fabricated receipt: %#v found=%v", got, found)
	}
}

func TestFailedGetBeforeDeliveryRejectsAnyPublishRisk(t *testing.T) {
	base := failedGetBeforeDeliveryRecord()
	cases := map[string]func(*Record){
		"text attempted":    func(r *Record) { r.Deliveries[0].Attempts = 1 },
		"media receipt":     func(r *Record) { r.Deliveries[0].ExternalID = "remote" },
		"upload in flight":  func(r *Record) { r.Deliveries[0].Status = DeliveryUploading },
		"outcome uncertain": func(r *Record) { r.Deliveries[0].Status = DeliveryUncertain },
		"media retained":    func(r *Record) { r.ArtifactPaths = []string{"/tmp/media.mp4"} },
		"wrong kind":        func(r *Record) { r.Task.Kind = KindForward },
		"no source URL":     func(r *Record) { r.Task.URL = "" },
		"no target":         func(r *Record) { r.Deliveries = nil },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			copy := cloneRecord(base)
			change(&copy)
			if copy.FailedBeforeDelivery() {
				t.Fatal("unsafe failed task was treated as never published")
			}
		})
	}
}
