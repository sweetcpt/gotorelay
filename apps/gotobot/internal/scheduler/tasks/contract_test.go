package tasks

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDedupeKeySeparatesPayloadClasses(t *testing.T) {
	base := Task{ProducerID: "idol-monitor", ExternalKey: "x:123", Target: Target{Kind: PeerChannel, ID: 1}}
	text := base
	text.Kind = KindForward
	text.Text = "caption"
	text.PayloadClass = PayloadText
	media := base
	media.Kind = KindForward
	media.MediaPaths = []string{"C:/recordings/x.mp4"}
	media.PayloadClass = PayloadMedia
	if DedupeKey(text) == DedupeKey(media) {
		t.Fatalf("text and media payloads must have separate dedupe keys: %q", DedupeKey(text))
	}
}

func TestProducerDedupeKeyHasUnambiguousTupleEncoding(t *testing.T) {
	left := Task{Kind: KindForward, ProducerID: "a", ExternalKey: "b:c", PayloadClass: PayloadText}
	right := Task{Kind: KindForward, ProducerID: "a:b", ExternalKey: "c", PayloadClass: PayloadText}
	if DedupeKey(left) == DedupeKey(right) {
		t.Fatalf("tuple components produced the same dedupe key: %q", DedupeKey(left))
	}
}

func TestLedgerRejectsIdempotencyKeyPayloadMismatch(t *testing.T) {
	ledger, err := NewLedger(filepath.Join(t.TempDir(), "ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	first := Task{
		ID: "first", Kind: KindForward, Text: "first caption",
		ProducerID: "idol-monitor", ExternalKey: "x:123", PayloadClass: PayloadText,
		SourceOwnership: SourceOwnedExternal,
		Target:          Target{Kind: PeerChannel, ID: 1},
	}
	if _, existing, err := ledger.CreateOrGet(RecordForTask(first, "api-v1", false)); err != nil || existing {
		t.Fatalf("create first: existing=%t err=%v", existing, err)
	}
	second := first
	second.ID = "second"
	second.Text = "different caption"
	if _, _, err := ledger.CreateOrGet(RecordForTask(second, "api-v1", false)); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("mismatched idempotent request error = %v, want ErrIdempotencyConflict", err)
	}
}

func TestLegacyGetStableIDBindsPayloadWithoutBreakingURLDedupe(t *testing.T) {
	ledger, err := NewLedger(filepath.Join(t.TempDir(), "ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	first := Task{
		ID: "legacy-social-get-stable", Kind: KindGet,
		URL:    "https://x.com/example/status/123",
		Text:   "original caption",
		Target: Target{Kind: PeerChannel, ID: 42},
		Source: RouteSource{Site: "x", Account: "example", ContentID: "123"},
	}
	if _, existing, err := ledger.CreateOrGet(RecordForTask(first, "forward", true)); err != nil || existing {
		t.Fatalf("create first: existing=%t err=%v", existing, err)
	}
	if got, existing, err := ledger.CreateOrGet(RecordForTask(first, "forward", true)); err != nil || !existing || got.ID != first.ID {
		t.Fatalf("identical stable-id retry: id=%q existing=%t err=%v", got.ID, existing, err)
	}

	changed := first
	changed.Text = "changed caption"
	if _, _, err := ledger.CreateOrGet(RecordForTask(changed, "forward", true)); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("changed stable-id payload error = %v, want ErrIdempotencyConflict", err)
	}

	duplicateURL := first
	duplicateURL.ID = "ordinary-unique-get-id"
	got, existing, err := ledger.CreateOrGet(RecordForTask(duplicateURL, "forward", true))
	if err != nil || !existing || got.ID != first.ID {
		t.Fatalf("existing GET URL dedupe changed: id=%q existing=%t err=%v", got.ID, existing, err)
	}
}

func TestExternalSourceDispositionIsConservative(t *testing.T) {
	now := time.Now().UTC()
	record := RecordForTask(Task{
		ID: "external", Kind: KindForward,
		MediaPaths:      []string{"C:/recordings/video.mp4"},
		SourceOwnership: SourceOwnedExternal,
		Target:          Target{Kind: PeerChannel, ID: 1},
		Deliveries: []Delivery{{
			TargetID: "telegram:main", Required: true, Status: DeliveryPending,
		}},
	}, "api-v1", false)
	record.ArtifactPaths = append([]string(nil), record.Task.MediaPaths...)
	if got := record.SourceDisposition(now); got != DispositionRetryLater {
		t.Fatalf("pending disposition = %q, want %q", got, DispositionRetryLater)
	}

	record.Status = StatusDone
	record.Deliveries[0].Status = DeliveryDone
	record.Deliveries[0].Attempts = 1
	record.Deliveries[0].UpdatedAt = now
	if got := record.SourceDisposition(now); got != DispositionCallerMayDelete {
		t.Fatalf("successful disposition = %q, want %q", got, DispositionCallerMayDelete)
	}

	record.Deliveries = append(record.Deliveries, Delivery{
		TargetID: "bilibili:main", Required: false, Status: DeliveryFailed, Error: "offline",
	})
	if got := record.SourceDisposition(now); got != DispositionRetain {
		t.Fatalf("failed optional disposition = %q, want %q", got, DispositionRetain)
	}
	if !record.RetryableDeliveriesRemaining(now) {
		t.Fatal("failed optional delivery should remain retryable while external media is retained")
	}
}

func TestExternalTextTaskCanRetryWithoutArtifact(t *testing.T) {
	ledger, err := NewLedger(filepath.Join(t.TempDir(), "ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	task := Task{
		ID: "text-retry", Kind: KindForward, Text: "caption",
		ProducerID: "idol-monitor", ExternalKey: "x:caption", PayloadClass: PayloadText,
		SourceOwnership: SourceOwnedExternal,
		Deliveries: []Delivery{{
			TargetID: "telegram:main", Required: true, Status: DeliveryFailed, Error: "offline",
		}},
	}
	if _, _, err := ledger.CreateOrGet(RecordForTask(task, "api-v1", false)); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Update(task.ID, func(record *Record) {
		record.Status = StatusFailed
		record.Deliveries[0].Status = DeliveryFailed
	}); err != nil {
		t.Fatal(err)
	}
	record, _ := ledger.Get(task.ID)
	if !record.Retryable(time.Now().UTC()) {
		t.Fatal("text-only failed delivery should be retryable")
	}
	retry, err := ledger.PrepareRetry(task.ID, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if retry.Task.Text != "caption" || len(retry.Task.MediaPaths) != 0 {
		t.Fatalf("retry task payload = %#v", retry.Task)
	}
}

func TestCreateOrGetAndAcceptRollsBackFailedAcceptance(t *testing.T) {
	ledger, err := NewLedger(filepath.Join(t.TempDir(), "ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	task := Task{
		ID: "accept-fails", Kind: KindForward, Text: "caption",
		ProducerID: "idol-monitor", ExternalKey: "x:accept", PayloadClass: PayloadText,
		SourceOwnership: SourceOwnedExternal,
		Target:          Target{Kind: PeerChannel, ID: 1},
	}
	_, _, err = ledger.CreateOrGetAndAccept(RecordForTask(task, "api-v1", false), func(Task) error {
		return errors.New("queue full")
	})
	if !errors.Is(err, ErrTaskAcceptance) {
		t.Fatalf("acceptance error = %v, want ErrTaskAcceptance", err)
	}
	if _, found := ledger.Get(task.ID); found {
		t.Fatal("failed acceptance left a durable record")
	}
	accepted, existing, err := ledger.CreateOrGetAndAccept(RecordForTask(task, "api-v1", false), func(Task) error { return nil })
	if err != nil || existing || accepted.ID != task.ID {
		t.Fatalf("retry after rollback: record=%#v existing=%t err=%v", accepted, existing, err)
	}
}

func TestLegacyRecordBackfillsPayloadAndOwnership(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.json")
	legacy := []Record{{
		ID: "legacy-forward", Entry: "forward", Status: StatusDone,
		Task: Task{ID: "legacy-forward", Kind: KindForward, MediaPaths: []string{"C:/recordings/a.mp4"}, Status: StatusDone},
	}}
	data, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	ledger, err := NewLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	record, found := ledger.Get("legacy-forward")
	if !found {
		t.Fatal("legacy record missing")
	}
	if record.Task.PayloadClass != PayloadMedia || record.EffectiveSourceOwnership() != SourceOwnedExternal {
		t.Fatalf("backfilled contract = payload %q ownership %q", record.Task.PayloadClass, record.EffectiveSourceOwnership())
	}
	if record.SuccessfulDeliveryCount() != 0 || record.SourceDisposition(time.Now().UTC()) != DispositionRetain {
		t.Fatal("backfilling the legacy contract must not manufacture success or authorize media deletion")
	}
}
