package tasks

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func legacyImportRecord(id string, status Status, deliveryStatus DeliveryStatus, now time.Time) Record {
	record := queueTestRecord(id)
	record.Entry = "legacy-tiktok-sqlite"
	record.Task.ProducerID = "legacy-tiktok-sqlite"
	record.Status = status
	record.Task.Status = status
	record.ManagedByTGBot = false
	record.ArtifactPaths = nil
	record.Artifacts = nil
	record.Task.MediaPaths = nil
	record.Task.Text = ""
	record.Deliveries = []Delivery{{
		TargetID:    "bilibili:legacy",
		DisplayName: "Legacy TikTok to Bilibili",
		Platform:    PlatformBilibili,
		AccountID:   "legacy",
		Required:    true,
		Status:      deliveryStatus,
		Error:       "legacy_upload_failed",
		UpdatedAt:   now,
	}}
	record.Task.Deliveries = cloneDeliveries(record.Deliveries)
	return record
}

func TestLegacyImportFailureIsNotRetryableOrRequeued(t *testing.T) {
	ledger := newQueueTestLedger(t)
	now := time.Now().UTC()
	record := legacyImportRecord("legacy-failed", StatusFailed, DeliveryFailed, now)
	if _, _, err := ledger.CreateOrGet(record); err != nil {
		t.Fatal(err)
	}
	got, _ := ledger.Get(record.ID)
	if !got.IsLegacyImport() || got.Origin() != RecordOriginLegacyImport {
		t.Fatalf("legacy origin not derived: %+v", got)
	}
	if got.Retryable(now) {
		t.Fatal("legacy import failure must not be retryable")
	}
	if _, err := ledger.PrepareRetry(record.ID, now); err == nil || !strings.Contains(err.Error(), "legacy-imported") {
		t.Fatalf("legacy retry was not refused with a clear reason: %v", err)
	}
	requeued, blocked, err := ledger.RecoverQueueOnStartup(now)
	if err != nil {
		t.Fatal(err)
	}
	if requeued != 0 || blocked != 0 {
		t.Fatalf("legacy terminal record recovery: requeued=%d blocked=%d", requeued, blocked)
	}
	got, _ = ledger.Get(record.ID)
	if got.Queue.State != QueueCompleted {
		t.Fatalf("legacy terminal queue state=%s", got.Queue.State)
	}
	if _, ok, err := ledger.ClaimNextDispatch(now.Add(time.Hour), time.Minute, false); err != nil || ok {
		t.Fatalf("legacy failure was dispatched: ok=%t err=%v", ok, err)
	}
}

func TestLegacyImportPendingIsBlockedOnRecovery(t *testing.T) {
	ledger := newQueueTestLedger(t)
	now := time.Now().UTC()
	record := legacyImportRecord("legacy-pending", StatusPending, DeliveryPending, now)
	record.Queue = QueueMetadata{State: QueueEnqueued, Generation: 3, Backend: "asynq", ExternalID: "legacy-pending:3"}
	if _, _, err := ledger.CreateOrGet(record); err != nil {
		t.Fatal(err)
	}
	requeued, blocked, err := ledger.RecoverQueueOnStartup(now)
	if err != nil {
		t.Fatal(err)
	}
	if requeued != 0 || blocked != 1 {
		t.Fatalf("legacy pending recovery: requeued=%d blocked=%d", requeued, blocked)
	}
	got, _ := ledger.Get(record.ID)
	if got.Queue.State != QueueBlocked || got.Status != StatusPending {
		t.Fatalf("legacy pending was not blocked safely: %+v", got)
	}
	if !strings.Contains(got.Queue.LastError, "legacy-imported") {
		t.Fatalf("legacy queue reason missing: %q", got.Queue.LastError)
	}
	if got.Queue.Generation != 3 || got.Queue.ExternalID != "legacy-pending:3" {
		t.Fatalf("recovery rewrote legacy generation/external id: %+v", got.Queue)
	}
	if _, ok, err := ledger.ClaimNextDispatch(now.Add(time.Hour), time.Minute, false); err != nil || ok {
		t.Fatalf("blocked legacy record was dispatched: ok=%t err=%v", ok, err)
	}
}

func TestLegacyImportOldLedgerWithoutQueueBackoffLoads(t *testing.T) {
	now := time.Now().UTC()
	record := legacyImportRecord("legacy-old-format", StatusFailed, DeliveryUncertain, now)
	// Simulate the pre-backoff on-disk format: no dispatch_attempts or
	// next_dispatch_at keys. Unknown fields must remain absent, not fabricated.
	data, err := json.Marshal([]Record{record})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "ledger.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	ledger, err := NewLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := ledger.Get(record.ID)
	if !ok {
		t.Fatal("legacy record missing after load")
	}
	if got.Origin() != RecordOriginLegacyImport || !got.IsLegacyImport() {
		t.Fatalf("legacy origin lost: %+v", got)
	}
	if got.Queue.DispatchAttempts != 0 || !got.Queue.NextDispatchAt.IsZero() {
		t.Fatalf("new queue fields fabricated on old ledger: %+v", got.Queue)
	}
	if got.UncertainDeliveryCount() != 1 || got.SuccessfulDeliveryCount() != 0 || got.RequiredDeliveriesComplete() {
		t.Fatalf("legacy uncertainty was promoted: %+v", got)
	}
	if got.Retryable(now) {
		t.Fatal("legacy uncertain record became retryable")
	}
}

func TestLiveRecordOriginStaysLive(t *testing.T) {
	record := queueTestRecord("live-origin")
	if record.IsLegacyImport() || record.Origin() != RecordOriginLive {
		t.Fatalf("live record misclassified as legacy: %+v", record)
	}
}
