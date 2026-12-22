package tasks

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLedgerReturnsExistingRecordForNormalizedTelegramURL(t *testing.T) {
	ledger, err := NewLedger(filepath.Join(t.TempDir(), "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}

	first := Task{ID: "first", Kind: KindGet, URL: " https://Example.COM/media#fragment ", Target: Target{Kind: PeerChannel, ID: 44}}
	record, existing, err := ledger.CreateOrGet(RecordForTask(first, "telegram", true))
	if err != nil {
		t.Fatal(err)
	}
	if existing || record.ID != "first" {
		t.Fatalf("first submission = %#v, existing=%t", record, existing)
	}

	duplicate := first
	duplicate.ID = "second"
	duplicate.URL = "https://example.com/media"
	record, existing, err = ledger.CreateOrGet(RecordForTask(duplicate, "telegram", true))
	if err != nil {
		t.Fatal(err)
	}
	if !existing || record.ID != "first" {
		t.Fatalf("duplicate submission = %#v, existing=%t; want first record", record, existing)
	}
}

func TestLateDispatchFailureAfterCancellationDoesNotPersistBackoff(t *testing.T) {
	ledger, err := NewLedger(filepath.Join(t.TempDir(), "ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	task := Task{ID: "cancel-during-enqueue", Kind: KindGet, URL: "https://example.test/a", Target: Target{Kind: PeerChannel, ID: 1}}
	record, _, err := ledger.CreateOrGet(RecordForTask(task, "telegram", true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Update(task.ID, func(r *Record) {
		r.Status = StatusCanceled
		r.Task.Status = StatusCanceled
		r.Queue.State = QueueCompleted
	}); err != nil {
		t.Fatal(err)
	}
	// A late successful enqueue acknowledgment may arrive after cancellation;
	// it must not make the terminal queue entry dispatchable again.
	lateSuccess, err := ledger.MarkQueueEnqueued(task.ID, "mock", "external", record.Queue.Generation, record.Queue.LeaseUntil, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if lateSuccess.Status != StatusCanceled || lateSuccess.Queue.State != QueueCompleted || lateSuccess.Queue.ExternalID != "" || !lateSuccess.Queue.EnqueuedAt.IsZero() {
		t.Fatalf("late success revived canceled task: status=%q queue=%#v", lateSuccess.Status, lateSuccess.Queue)
	}
	updated, err := ledger.MarkQueueDispatchFailed(task.ID, record.Queue.Generation, record.Queue.LeaseUntil, errors.New("backend unavailable"), time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if updated.Queue.DispatchAttempts != 0 || !updated.Queue.NextDispatchAt.IsZero() || updated.Queue.State != QueueCompleted || updated.Status != StatusCanceled {
		t.Fatalf("late failure changed canceled task: status=%q queue=%#v", updated.Status, updated.Queue)
	}
	reopened, err := NewLedger(ledger.path)
	if err != nil {
		t.Fatal(err)
	}
	persisted, ok := reopened.Get(task.ID)
	if !ok || persisted.Queue.DispatchAttempts != 0 || !persisted.Queue.NextDispatchAt.IsZero() || persisted.Status != StatusCanceled {
		t.Fatalf("canceled ledger after restart = %#v, found=%t", persisted, ok)
	}
}

func TestLedgerAllowsNewSubmissionAfterFailedDownloadWithoutArtifact(t *testing.T) {
	ledger, err := NewLedger(filepath.Join(t.TempDir(), "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}

	first := Task{ID: "failed-download", Kind: KindGet, URL: "https://instagram.com/p/example", Target: Target{Kind: PeerChannel, ID: 44}}
	if _, existing, err := ledger.CreateOrGet(RecordForTask(first, "telegram", true)); err != nil || existing {
		t.Fatalf("first submission existing=%t err=%v", existing, err)
	}
	if _, err := ledger.Update(first.ID, func(record *Record) {
		record.Status = StatusFailed
		record.Error = "no available cookie"
	}); err != nil {
		t.Fatal(err)
	}

	second := first
	second.ID = "retry-after-cookie-upload"
	record, existing, err := ledger.CreateOrGet(RecordForTask(second, "telegram", true))
	if err != nil {
		t.Fatal(err)
	}
	if existing || record.ID != second.ID {
		t.Fatalf("failed download was incorrectly deduplicated: record=%#v existing=%t", record, existing)
	}
}

func TestLedgerKeepsArtifactRetainedFailureIdempotentAcrossNewID(t *testing.T) {
	ledger, err := NewLedger(filepath.Join(t.TempDir(), "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}

	first := Task{ID: "failed-with-artifact", Kind: KindGet, URL: "https://example.com/retained", Target: Target{Kind: PeerChannel, ID: 44}}
	if _, existing, err := ledger.CreateOrGet(RecordForTask(first, "telegram", true)); err != nil || existing {
		t.Fatalf("first submission existing=%t err=%v", existing, err)
	}
	artifact := filepath.Join(t.TempDir(), "retained.mp4")
	if _, err := ledger.Update(first.ID, func(record *Record) {
		record.Status = StatusFailed
		record.Error = "delivery failed"
		record.ArtifactPaths = []string{artifact}
	}); err != nil {
		t.Fatal(err)
	}

	second := first
	second.ID = "new-submission-with-retained-artifact"
	record, existing, err := ledger.CreateOrGet(RecordForTask(second, "telegram", true))
	if err != nil {
		t.Fatal(err)
	}
	if !existing || record.ID != first.ID {
		t.Fatalf("retained artifact failure was not deduplicated: record=%#v existing=%t", record, existing)
	}
}

func TestLedgerPersistsP0FieldsAndForwardIDIsIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "task-ledger.json")
	ledger, err := NewLedger(path)
	if err != nil {
		t.Fatal(err)
	}

	task := Task{ID: "showroom-123", Kind: KindForward, Target: Target{Kind: PeerChannel, ID: 99}, MediaPaths: []string{"C:/recordings/one.mp4"}}
	record, existing, err := ledger.CreateOrGet(RecordForTask(task, "forward", false))
	if err != nil || existing {
		t.Fatalf("create forward record: record=%#v existing=%t err=%v", record, existing, err)
	}
	expires := time.Now().UTC().Add(2 * time.Hour).Round(time.Second)
	_, err = ledger.Update(task.ID, func(r *Record) {
		r.Status = StatusFailed
		r.Error = "telegram unavailable"
		r.RetryCount = 2
		r.ArtifactPaths = []string{"C:/recordings/one.mp4"}
		r.CleanupAfter = expires
		r.ResourceSnapshot = ResourceSnapshot{CapturedAt: time.Now().UTC(), FreeDiskBytes: 123, AvailableMemoryBytes: 456, SwapFreeBytes: 789}
	})
	if err != nil {
		t.Fatal(err)
	}

	reloaded, err := NewLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	got, found := reloaded.Get(task.ID)
	if !found {
		t.Fatal("record missing after reload")
	}
	if got.Status != StatusFailed || got.Error != "telegram unavailable" || got.RetryCount != 2 || got.ManagedByTGBot || !got.CleanupAfter.Equal(expires) {
		t.Fatalf("persisted record = %#v", got)
	}
	if len(got.ArtifactPaths) != 1 || got.ResourceSnapshot.FreeDiskBytes != 123 {
		t.Fatalf("persisted artifacts/snapshot = %#v", got)
	}

	second, existing, err := reloaded.CreateOrGet(RecordForTask(task, "forward", false))
	if err != nil || !existing || second.ID != task.ID {
		t.Fatalf("same forward ID: record=%#v existing=%t err=%v", second, existing, err)
	}
}

func TestLedgerLoadsOldRecordWithLegacyDelivery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "task-ledger.json")
	legacy := `[
  {
    "id": "legacy-get",
    "entry": "telegram",
    "target": {"kind": "channel", "id": 81},
    "status": "failed",
    "managed_by_tgbot": true,
    "task": {
      "id": "legacy-get",
      "kind": "get",
      "target": {"kind": "channel", "id": 81},
      "status": "failed"
    }
  }
]`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}

	ledger, err := NewLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	record, found := ledger.Get("legacy-get")
	if !found {
		t.Fatal("legacy record not loaded")
	}
	if len(record.Deliveries) != 1 {
		t.Fatalf("deliveries = %#v, want one legacy target", record.Deliveries)
	}
	delivery := record.Deliveries[0]
	if !delivery.Required || delivery.Target.Kind != PeerChannel || delivery.Target.ID != 81 {
		t.Fatalf("legacy delivery = %#v", delivery)
	}
}

func TestDeliveryOutcomeKeepsOptionalFailureAsWarning(t *testing.T) {
	deliveries := []Delivery{
		{TargetID: "required", Required: true, Status: DeliveryDone, Attempts: 1, UpdatedAt: time.Now().UTC()},
		{TargetID: "optional", Required: false, Status: DeliveryFailed, Error: "telegram unavailable"},
	}
	status, warning := DeliveryOutcome(deliveries)
	if status != StatusDone {
		t.Fatalf("status = %q, want %q", status, StatusDone)
	}
	if warning == "" {
		t.Fatal("optional failure should leave a warning")
	}
}

func TestPrepareRetryResetsOnlyFailedDeliveries(t *testing.T) {
	ledger, err := NewLedger(filepath.Join(t.TempDir(), "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	artifact := `C:\private\video.mp4`
	task := Task{
		ID:         "retry-deliveries",
		Kind:       KindGet,
		Target:     Target{Kind: PeerChannel, ID: 1},
		MediaPaths: []string{artifact},
		Deliveries: []Delivery{
			{TargetID: "done", Required: true, Target: Target{Kind: PeerChannel, ID: 1}, Status: DeliveryDone, Attempts: 1, UpdatedAt: time.Now().UTC()},
			{TargetID: "failed", Required: false, Target: Target{Kind: PeerChannel, ID: 2}, Status: DeliveryFailed, Error: "offline"},
		},
	}
	if _, _, err := ledger.CreateOrGet(RecordForTask(task, "telegram", true)); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Update(task.ID, func(record *Record) {
		record.Status = StatusDone
		record.Warning = "optional target failed"
		record.ArtifactPaths = []string{artifact}
		record.CleanupAfter = time.Now().UTC().Add(time.Hour)
		record.Deliveries[1].Status = DeliveryFailed
	}); err != nil {
		t.Fatal(err)
	}

	retry, err := ledger.PrepareRetry(task.ID, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if retry.Status != StatusPending || retry.Warning != "" || retry.RetryCount != 1 {
		t.Fatalf("retry record = %#v", retry)
	}
	if len(retry.Task.MediaPaths) != 1 || retry.Task.MediaPaths[0] != artifact {
		t.Fatalf("retry media paths = %#v", retry.Task.MediaPaths)
	}
	if retry.Deliveries[0].Status != DeliveryDone || retry.Deliveries[1].Status != DeliveryPending {
		t.Fatalf("retry deliveries = %#v", retry.Deliveries)
	}
}

func TestLedgerCompactMarshalAndLegacyIndentedLoadCompatibility(t *testing.T) {
	path := filepath.Join(t.TempDir(), "task-ledger.json")
	legacyIndented := `[
  {
    "id": "legacy-indented-1",
    "entry": "telegram",
    "target": {"kind": "channel", "id": 77},
    "status": "done",
    "managed_by_tgbot": true,
    "task": {
      "id": "legacy-indented-1",
      "kind": "get",
      "url": "https://example.test/legacy",
      "target": {"kind": "channel", "id": 77},
      "status": "done"
    }
  }
]`
	if err := os.WriteFile(path, []byte(legacyIndented), 0o600); err != nil {
		t.Fatal(err)
	}

	ledger, err := NewLedger(path)
	if err != nil {
		t.Fatalf("load legacy indented ledger: %v", err)
	}
	if _, found := ledger.Get("legacy-indented-1"); !found {
		t.Fatal("legacy indented record missing after load")
	}

	// Trigger a save and confirm the file is persisted in compact JSON without
	// multi-line indentation while remaining 100% reloadable.
	if _, err := ledger.Update("legacy-indented-1", func(record *Record) {
		record.Warning = "compact-check"
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("\n  ")) {
		t.Fatalf("expected compact JSON on disk, got indented payload: %s", string(raw))
	}

	reloaded, err := NewLedger(path)
	if err != nil {
		t.Fatalf("reload compact ledger: %v", err)
	}
	got, found := reloaded.Get("legacy-indented-1")
	if !found || got.Warning != "compact-check" || got.Status != StatusDone {
		t.Fatalf("reloaded compact record = %#v, found=%t", got, found)
	}
}

func TestLedgerLiveIndexRollbackAndCrossRecordReferenceGate(t *testing.T) {
	root := t.TempDir()
	ledger, err := NewLedger(filepath.Join(root, "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	artifact := filepath.Join(root, "shared.mp4")
	if err := os.WriteFile(artifact, []byte("media"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Seed historical cleaned records referencing the same path; they must be
	// pruned from liveIDs and must never block cleanup.
	for i := 0; i < 8; i++ {
		id := fmt.Sprintf("cleaned-history-%d", i)
		rec := RecordForTask(Task{
			ID:     id,
			Kind:   KindGet,
			URL:    "https://example.test/" + id,
			Target: Target{Kind: PeerChannel, ID: 1},
		}, "telegram", true)
		rec.Status = StatusCleaned
		rec.ArtifactPaths = []string{artifact}
		if _, _, err := ledger.CreateOrGet(rec); err != nil {
			t.Fatal(err)
		}
	}

	owner := RecordForTask(Task{
		ID:     "cleanup-owner",
		Kind:   KindGet,
		URL:    "https://example.test/owner",
		Target: Target{Kind: PeerChannel, ID: 1},
	}, "telegram", true)
	if _, _, err := ledger.CreateOrGet(owner); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Update("cleanup-owner", func(r *Record) {
		r.Status = StatusDone
		r.ManagedByTGBot = true
		r.ArtifactPaths = []string{artifact}
		r.CleanupAfter = time.Now().UTC().Add(-time.Minute)
		r.Deliveries = []Delivery{successDelivery("legacy:telegram", true)}
	}); err != nil {
		t.Fatal(err)
	}

	sharer := RecordForTask(Task{
		ID:     "live-sharer",
		Kind:   KindGet,
		URL:    "https://example.test/sharer",
		Target: Target{Kind: PeerChannel, ID: 2},
	}, "telegram", true)
	sharer.Status = StatusUploading
	sharer.ArtifactPaths = []string{artifact}
	if _, _, err := ledger.CreateOrGet(sharer); err != nil {
		t.Fatal(err)
	}

	// Live sharer blocks BeginCleanup and reports the live task ID.
	ledger.mu.RLock()
	if _, cleanedIndexed := ledger.liveIDs["cleaned-history-0"]; cleanedIndexed {
		ledger.mu.RUnlock()
		t.Fatal("cleaned historical record should not remain in liveIDs index")
	}
	conflict := ledger.liveReferenceLocked(mustRecordNoLock(ledger, "cleanup-owner"))
	ledger.mu.RUnlock()
	if !strings.Contains(conflict, "live-sharer") {
		t.Fatalf("liveReferenceLocked = %q, want reference to live-sharer", conflict)
	}

	now := time.Now().UTC()
	if began, err := ledger.BeginCleanup("cleanup-owner", now); err != nil || began {
		t.Fatalf("BeginCleanup with live sharer: began=%t err=%v", began, err)
	}

	// Failed persistence while transitioning live-sharer to StatusCleaned must
	// roll back both records and liveIDs so cleanup stays blocked.
	ledger.saveHook = func() error { return errors.New("injected save error") }
	if _, err := ledger.Update("live-sharer", func(r *Record) {
		r.Status = StatusCleaned
	}); err == nil {
		t.Fatal("expected injected save error")
	}
	ledger.saveHook = nil

	if began, err := ledger.BeginCleanup("cleanup-owner", now); err != nil || began {
		t.Fatalf("BeginCleanup after rolled-back clean transition: began=%t err=%v", began, err)
	}

	// Once live-sharer actually persists as StatusCleaned, only cleaned
	// historical records remain and BeginCleanup proceeds.
	if _, err := ledger.Update("live-sharer", func(r *Record) {
		r.Status = StatusCleaned
	}); err != nil {
		t.Fatal(err)
	}
	if began, err := ledger.BeginCleanup("cleanup-owner", now); err != nil || !began {
		t.Fatalf("BeginCleanup after live sharer cleaned: began=%t err=%v", began, err)
	}
}

func mustRecordNoLock(ledger *Ledger, id string) Record {
	return ledger.records[id]
}

func TestAllowsManualRedownloadBoundaries(t *testing.T) {
	now := time.Now().UTC()
	target := Target{Kind: PeerChannel, ID: 8}
	base := func(status Status, kind Kind, producer, extKey string, deliveries []Delivery) Record {
		rec := RecordForTask(Task{
			ID:          "existing",
			Kind:        kind,
			ChatID:      target.ID,
			Target:      target,
			URL:         "https://www.tiktok.com/@demo/video/1",
			ProducerID:  producer,
			ExternalKey: extKey,
			Status:      status,
			CreatedAt:   now,
			UpdatedAt:   now,
			Deliveries:  deliveries,
		}, "telegram", true)
		rec.Status = status
		rec.Task.Status = status
		rec.Queue.State = QueueCompleted
		return rec
	}
	incoming := func(kind Kind, producer, extKey string) Record {
		return RecordForTask(Task{
			ID:          "incoming",
			Kind:        kind,
			ChatID:      target.ID,
			Target:      target,
			URL:         "https://www.tiktok.com/@demo/video/1",
			ProducerID:  producer,
			ExternalKey: extKey,
			Status:      StatusPending,
			CreatedAt:   now,
			UpdatedAt:   now,
		}, "telegram", true)
	}
	succeeded := []Delivery{{TargetID: "tg:8", Platform: PlatformTelegram, Target: target, Required: true, Status: DeliverySuccess, ExternalID: "msg-1", ReceiptVerifiedAt: now}}
	partialSuccessFailed := []Delivery{
		{TargetID: "tg:8", Platform: PlatformTelegram, Target: target, Required: true, Status: DeliverySuccess, ExternalID: "msg-1", ReceiptVerifiedAt: now},
		{TargetID: "bili:1", Platform: PlatformBilibili, Target: target, Required: false, Status: DeliveryFailed, Error: "boom"},
	}
	uncertain := []Delivery{{TargetID: "tg:8", Platform: PlatformTelegram, Target: target, Required: true, Status: DeliveryUncertain}}
	pending := []Delivery{{TargetID: "tg:8", Platform: PlatformTelegram, Target: target, Required: true, Status: DeliveryPending}}

	tests := []struct {
		name     string
		existing Record
		incoming Record
		want     bool
	}{
		{name: "done manual KindGet allowed", existing: base(StatusDone, KindGet, "", "", succeeded), incoming: incoming(KindGet, "", ""), want: true},
		{name: "cleaned manual KindGet allowed", existing: base(StatusCleaned, KindGet, "", "", succeeded), incoming: incoming(KindGet, "", ""), want: true},
		{name: "cleanup pending manual KindGet allowed", existing: base(StatusCleanupPending, KindGet, "", "", succeeded), incoming: incoming(KindGet, "", ""), want: true},
		{name: "cleanup pending with pending delivery blocked", existing: base(StatusCleanupPending, KindGet, "", "", pending), incoming: incoming(KindGet, "", ""), want: false},
		{name: "cleanup pending with failed delivery blocked", existing: base(StatusCleanupPending, KindGet, "", "", partialSuccessFailed), incoming: incoming(KindGet, "", ""), want: false},
		{name: "failed before delivery allowed", existing: base(StatusFailed, KindGet, "", "", pending), incoming: incoming(KindGet, "", ""), want: true},
		{name: "KindTag blocked even when done", existing: base(StatusDone, KindTag, "", "", succeeded), incoming: incoming(KindTag, "", ""), want: false},
		{name: "existing only ProducerID blocked", existing: base(StatusDone, KindGet, "showroom", "", succeeded), incoming: incoming(KindGet, "", ""), want: false},
		{name: "existing only ExternalKey blocked", existing: base(StatusDone, KindGet, "", "ext-1", succeeded), incoming: incoming(KindGet, "", ""), want: false},
		{name: "incoming only ProducerID blocked", existing: base(StatusDone, KindGet, "", "", succeeded), incoming: incoming(KindGet, "showroom", ""), want: false},
		{name: "incoming only ExternalKey blocked", existing: base(StatusDone, KindGet, "", "", succeeded), incoming: incoming(KindGet, "", "ext-1"), want: false},
		{name: "canceled blocked", existing: base(StatusCanceled, KindGet, "", "", nil), incoming: incoming(KindGet, "", ""), want: false},
		{name: "failed with partial success blocked", existing: base(StatusFailed, KindGet, "", "", partialSuccessFailed), incoming: incoming(KindGet, "", ""), want: false},
		{name: "uncertain delivery blocked", existing: base(StatusDone, KindGet, "", "", uncertain), incoming: incoming(KindGet, "", ""), want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := AllowsManualRedownload(tc.existing, tc.incoming, now); got != tc.want {
				t.Fatalf("AllowsManualRedownload() = %t, want %t", got, tc.want)
			}
		})
	}

	// Retryable failure with retained artifact must remain blocked.
	retryable := base(StatusFailed, KindGet, "", "", []Delivery{
		{TargetID: "tg:8", Platform: PlatformTelegram, Target: target, Required: true, Status: DeliveryFailed, Error: "temp"},
	})
	retryable.ArtifactPaths = []string{"/tmp/video.mp4"}
	retryable.CleanupAfter = now.Add(5 * time.Minute)
	if AllowsManualRedownload(retryable, incoming(KindGet, "", ""), now) {
		t.Fatal("retryable failed record with retained artifact must be blocked")
	}

	// Active queue execution must remain blocked.
	running := base(StatusDone, KindGet, "", "", succeeded)
	running.Queue.State = QueueRunning
	if AllowsManualRedownload(running, incoming(KindGet, "", ""), now) {
		t.Fatal("running queue record must be blocked")
	}
}

func TestJSONLedgerManualRedownloadConsistency(t *testing.T) {
	now := time.Now().UTC()
	target := Target{Kind: PeerChannel, ID: 8}
	ledger, err := NewLedger(filepath.Join(t.TempDir(), "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	makeRec := func(id string) Record {
		return RecordForTask(Task{
			ID:        id,
			Kind:      KindGet,
			ChatID:    target.ID,
			Target:    target,
			URL:       "https://www.tiktok.com/@demo/video/repeat",
			Status:    StatusPending,
			CreatedAt: now,
			UpdatedAt: now,
			Deliveries: []Delivery{{
				TargetID: "telegram:8",
				Platform: PlatformTelegram,
				Target:   target,
				Required: true,
				Status:   DeliveryPending,
			}},
		}, "telegram", true)
	}

	// 1st -> done -> 2nd -> accept fail rollback -> 2nd retry -> done -> 3rd.
	for i, id := range []string{"j-1", "j-2", "j-3"} {
		rec := makeRec(id)
		if i == 1 {
			if _, existing, err := ledger.CreateOrGetAndAccept(rec, func(Task) error { return errors.New("queue full") }); err == nil || existing {
				t.Fatalf("expected accept error for %s, got existing=%t err=%v", id, existing, err)
			}
			if _, ok := ledger.Get(id); ok {
				t.Fatalf("rolled-back task %s persisted in JSON ledger", id)
			}
		}
		got, existing, err := ledger.CreateOrGetAndAccept(rec, func(Task) error { return nil })
		if err != nil || existing || got.ID != id {
			t.Fatalf("create %s = id:%s existing:%t err:%v", id, got.ID, existing, err)
		}
		if _, err := ledger.Update(id, func(r *Record) {
			r.Status = StatusDone
			r.Task.Status = StatusDone
			r.Queue.State = QueueCompleted
			r.Deliveries[0].Status = DeliverySuccess
			r.Deliveries[0].ExternalID = "msg-" + id
			r.Deliveries[0].ReceiptVerifiedAt = now
		}); err != nil {
			t.Fatal(err)
		}
	}

	// A completed record entering janitor cleanup must not block later resends.
	if _, err := ledger.Update("j-1", func(r *Record) {
		r.Status = StatusCleanupPending
		r.Task.Status = StatusCleanupPending
		r.Queue.State = QueueCompleted
	}); err != nil {
		t.Fatal(err)
	}
	j4 := makeRec("j-4")
	if got, existing, err := ledger.CreateOrGetAndAccept(j4, func(Task) error { return nil }); err != nil || existing || got.ID != "j-4" {
		t.Fatalf("resend with cleanup_pending history = id:%s existing:%t err:%v", got.ID, existing, err)
	}
	if _, err := ledger.Update("j-4", func(r *Record) {
		r.Status = StatusDone
		r.Task.Status = StatusDone
		r.Queue.State = QueueCompleted
		r.Deliveries[0].Status = DeliverySuccess
		r.Deliveries[0].ExternalID = "msg-j-4"
		r.Deliveries[0].ReceiptVerifiedAt = now
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Update("j-1", func(r *Record) {
		r.Status = StatusCleaned
		r.Task.Status = StatusCleaned
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Update("j-2", func(r *Record) {
		r.Status = StatusCleanupPending
		r.Task.Status = StatusCleanupPending
	}); err != nil {
		t.Fatal(err)
	}
	j5 := makeRec("j-5")
	if got, existing, err := ledger.CreateOrGetAndAccept(j5, func(Task) error { return nil }); err != nil || existing || got.ID != "j-5" {
		t.Fatalf("resend with mixed cleanup history = id:%s existing:%t err:%v", got.ID, existing, err)
	}

	// Partial success failure must remain blocked in JSON ledger too (matching SQLite).
	partial := RecordForTask(Task{
		ID:        "j-partial",
		Kind:      KindGet,
		ChatID:    target.ID,
		Target:    target,
		URL:       "https://www.tiktok.com/@demo/video/partial",
		Status:    StatusPending,
		CreatedAt: now,
		UpdatedAt: now,
		Deliveries: []Delivery{
			{TargetID: "telegram:8", Platform: PlatformTelegram, Target: target, Required: true, Status: DeliveryPending},
			{TargetID: "bili:1", Platform: PlatformBilibili, Target: target, Required: false, Status: DeliveryPending},
		},
	}, "telegram", true)
	if _, existing, err := ledger.CreateOrGet(partial); err != nil || existing {
		t.Fatalf("create partial = existing:%t err:%v", existing, err)
	}
	if _, err := ledger.Update(partial.ID, func(r *Record) {
		r.Status = StatusFailed
		r.Task.Status = StatusFailed
		r.Queue.State = QueueCompleted
		r.Deliveries[0].Status = DeliverySuccess
		r.Deliveries[0].ExternalID = "msg-ok"
		r.Deliveries[0].ReceiptVerifiedAt = now
		r.Deliveries[1].Status = DeliveryFailed
		r.Deliveries[1].Error = "expired"
	}); err != nil {
		t.Fatal(err)
	}
	partialDup := partial
	partialDup.ID = "j-partial-dup"
	if got, existing, err := ledger.CreateOrGet(partialDup); err != nil || !existing || got.ID != partial.ID {
		t.Fatalf("partial-success failed dup must be blocked, got id:%s existing:%t err:%v", got.ID, existing, err)
	}

	// Cleaned KindTag under telegram entry must still be blocked via CreateOrGet (matching SQLite).
	cleanedTag := RecordForTask(Task{
		ID:        "j-tag-cleaned",
		Kind:      KindTag,
		ChatID:    target.ID,
		Target:    target,
		Site:      "instagram",
		Tag:       "cleaned-tag",
		Count:     2,
		Status:    StatusPending,
		CreatedAt: now,
		UpdatedAt: now,
		Deliveries: []Delivery{
			{TargetID: "telegram:8", Platform: PlatformTelegram, Target: target, Required: true, Status: DeliveryPending},
		},
	}, "telegram", true)
	if _, existing, err := ledger.CreateOrGet(cleanedTag); err != nil || existing {
		t.Fatalf("create cleanedTag = existing:%t err:%v", existing, err)
	}
	if _, err := ledger.Update(cleanedTag.ID, func(r *Record) {
		r.Status = StatusCleaned
		r.Task.Status = StatusCleaned
		r.Queue.State = QueueCompleted
		r.Deliveries[0].Status = DeliverySuccess
		r.Deliveries[0].ExternalID = "msg-tag-1"
		r.Deliveries[0].ReceiptVerifiedAt = now
	}); err != nil {
		t.Fatal(err)
	}
	cleanedTagDup := cleanedTag
	cleanedTagDup.ID = "j-tag-cleaned-dup"
	if got, existing, err := ledger.CreateOrGet(cleanedTagDup); err != nil || !existing || got.ID != cleanedTag.ID {
		t.Fatalf("cleaned KindTag dup must be blocked in JSON ledger, got id:%s existing:%t err:%v", got.ID, existing, err)
	}

	// Non-retryable failed KindGet after a delivery attempt must remain blocked via CreateOrGet (matching SQLite).
	attemptedFail := RecordForTask(Task{
		ID:        "j-attempted-fail",
		Kind:      KindGet,
		ChatID:    target.ID,
		Target:    target,
		URL:       "https://www.tiktok.com/@demo/video/attempted-fail",
		Status:    StatusPending,
		CreatedAt: now,
		UpdatedAt: now,
		Deliveries: []Delivery{
			{TargetID: "telegram:8", Platform: PlatformTelegram, Target: target, Required: true, Status: DeliveryPending},
		},
	}, "telegram", true)
	if _, existing, err := ledger.CreateOrGet(attemptedFail); err != nil || existing {
		t.Fatalf("create attemptedFail = existing:%t err:%v", existing, err)
	}
	if _, err := ledger.Update(attemptedFail.ID, func(r *Record) {
		r.Status = StatusFailed
		r.Task.Status = StatusFailed
		r.Queue.State = QueueCompleted
		r.ArtifactPaths = nil
		r.Deliveries[0].Status = DeliveryFailed
		r.Deliveries[0].Attempts = 1
		r.Deliveries[0].Error = "upload rejected"
	}); err != nil {
		t.Fatal(err)
	}
	attemptedFailDup := attemptedFail
	attemptedFailDup.ID = "j-attempted-fail-dup"
	if got, existing, err := ledger.CreateOrGet(attemptedFailDup); err != nil || !existing || got.ID != attemptedFail.ID {
		t.Fatalf("attempted non-retryable failed dup must be blocked in JSON ledger, got id:%s existing:%t err:%v", got.ID, existing, err)
	}
}
