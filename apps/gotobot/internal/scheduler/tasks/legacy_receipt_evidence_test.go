package tasks

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeReceiptEvidenceFixture(t *testing.T, path string, records ...Record) {
	t.Helper()
	data, err := json.Marshal(records)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func bareCompletionFixture(id string, status Status, media string, managed bool, now time.Time) Record {
	target := Target{Kind: PeerChannel, ID: 81}
	owner := SourceOwnedExternal
	kind := KindForward
	if managed {
		owner = SourceOwnedByTGBot
		kind = KindGet
	}
	return Record{
		ID: id, Entry: "legacy", Target: target, Status: status,
		ManagedByTGBot: managed, ArtifactPaths: []string{media},
		CleanupAfter: now.Add(-time.Hour), CreatedAt: now.Add(-90 * 24 * time.Hour), UpdatedAt: now.Add(-60 * 24 * time.Hour),
		Task: Task{ID: id, Kind: kind, Target: target, Status: status,
			URL: "https://example.test/" + id, MediaPaths: []string{media}, SourceOwnership: owner},
	}
}

func TestLegacyCompletionEvidenceSurvivesLedgerReopen(t *testing.T) {
	for _, status := range []Status{StatusDone, StatusCleaned} {
		for _, shape := range []string{"bare", "record_target_only", "written_synthetic", "empty_delivery_status", "nested_pending", "nested_uploading", "missing_target"} {
			t.Run(string(status)+"/"+shape, func(t *testing.T) {
				root := t.TempDir()
				path := filepath.Join(root, "ledger.json")
				media := filepath.Join(root, "source.mp4")
				if err := os.WriteFile(media, []byte("retained source"), 0o600); err != nil {
					t.Fatal(err)
				}
				now := time.Now().UTC()
				legacy := bareCompletionFixture("legacy", status, media, false, now)
				switch shape {
				case "record_target_only":
					legacy.Task.Target = Target{}
					legacy.Task.Status = ""
				case "written_synthetic", "empty_delivery_status":
					delivery := Delivery{TargetID: "legacy:" + legacy.Target.Key(), Target: legacy.Target, Platform: PlatformTelegram, Required: true, Status: DeliveryDone}
					if shape == "empty_delivery_status" {
						delivery.Status = ""
					}
					legacy.Deliveries = []Delivery{delivery}
					legacy.Task.Deliveries = []Delivery{delivery}
				case "missing_target":
					legacy.Target = Target{}
					legacy.Task.Target = Target{}
				case "nested_pending", "nested_uploading":
					legacy.Task.Deliveries = []Delivery{{TargetID: "legacy:" + legacy.Target.Key(), Target: legacy.Target,
						Platform: PlatformTelegram, Required: true, Status: DeliveryPending}}
					if shape == "nested_uploading" {
						legacy.Task.Deliveries[0].Status = DeliveryUploading
					}
				}
				// Write the old format directly: RecordForTask would normalize it.
				writeReceiptEvidenceFixture(t, path, legacy)
				for cycle := 0; cycle < 3; cycle++ {
					ledger, err := NewLedger(path)
					if err != nil {
						t.Fatal(err)
					}
					record, found := ledger.Get(legacy.ID)
					if !found || record.UncertainDeliveryCount() != 1 || record.SuccessfulDeliveryCount() != 0 || record.RequiredDeliveriesComplete() || record.AllDeliveriesSettledForCleanup() {
						t.Fatalf("cycle %d promoted missing receipts: %#v", cycle, record)
					}
					if record.Retryable(now) || record.SourceDisposition(now) != DispositionRetain || !blocksNewDedupe(record, now) {
						t.Fatalf("cycle %d released uncertain completion: %#v", cycle, record)
					}
					if len(record.Task.Deliveries) != 1 || record.Task.Deliveries[0].Status != DeliveryUncertain || record.Deliveries[0].Error == "" {
						t.Fatalf("cycle %d lost nested evidence: %#v", cycle, record)
					}
					if len(record.Artifacts) != 1 || record.Artifacts[0].State != ArtifactRetained {
						t.Fatalf("cycle %d fabricated artifact deletion: %#v", cycle, record.Artifacts)
					}
					if _, err := ledger.PrepareRetry(record.ID, now); err == nil {
						t.Fatal("unknown completion became retryable")
					}
					if _, found, err := ledger.ClaimNextDispatch(now, time.Minute, false); err != nil || found {
						t.Fatalf("unknown completion dispatched: found=%t err=%v", found, err)
					}
					if _, err := ledger.Update(record.ID, func(current *Record) { current.Warning = "awaiting receipt reconciliation" }); err != nil {
						t.Fatal(err)
					}
				}
				assertExists(t, media)
			})
		}
	}
}

func TestLedgerPreservesExplicitNestedDeliveryOutcomes(t *testing.T) {
	now := time.Now().UTC()
	for _, status := range []DeliveryStatus{DeliveryDone, DeliverySuccess, DeliveryFailed, DeliveryUncertain} {
		for _, nested := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/nested=%t", status, nested), func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "ledger.json")
				record := bareCompletionFixture("explicit", StatusDone, filepath.Join(t.TempDir(), "source.mp4"), false, now)
				delivery := Delivery{TargetID: "telegram:81", Target: record.Target, Platform: PlatformTelegram, Required: true,
					Status: status, Attempts: 2, UpdatedAt: now, ExternalID: "platform-receipt-42"}
				if status == DeliveryFailed || status == DeliveryUncertain {
					delivery.Error = "existing platform outcome"
				}
				if nested {
					record.Task.Deliveries = []Delivery{delivery}
				} else {
					record.Deliveries = []Delivery{delivery}
				}
				writeReceiptEvidenceFixture(t, path, record)
				for cycle := 0; cycle < 2; cycle++ {
					ledger, err := NewLedger(path)
					if err != nil {
						t.Fatal(err)
					}
					got, _ := ledger.Get(record.ID)
					if len(got.Deliveries) != 1 || got.Deliveries[0].Status != status || got.Deliveries[0].ExternalID != delivery.ExternalID || !got.Deliveries[0].UpdatedAt.Equal(now) || got.Task.Deliveries[0].Status != status {
						t.Fatalf("task flag overwrote explicit receipt: %#v", got)
					}
					if status == DeliveryDone || status == DeliverySuccess {
						if !got.RequiredDeliveriesComplete() || got.SuccessfulDeliveryCount() != 1 || got.SourceDisposition(now) != DispositionCallerMayDelete {
							t.Fatalf("real success receipt was lost: %#v", got)
						}
					}
					if _, err := ledger.Update(record.ID, func(current *Record) { current.Warning = "round-trip" }); err != nil {
						t.Fatal(err)
					}
				}
			})
		}
	}
}

func TestCompletionReceiptEvidenceCannotBeInferredFromTaskStatus(t *testing.T) {
	now := time.Now().UTC()
	for _, tt := range []struct {
		name     string
		delivery Delivery
		want     DeliveryStatus
	}{
		{"bare done", Delivery{Status: DeliveryDone}, DeliveryUncertain},
		{"bare success", Delivery{Status: DeliverySuccess}, DeliveryUncertain},
		{"timestamp only", Delivery{Status: DeliveryDone, UpdatedAt: now}, DeliveryUncertain},
		{"attempt only", Delivery{Status: DeliveryDone, Attempts: 1}, DeliveryUncertain},
		{"contradictory error", Delivery{Status: DeliveryDone, Attempts: 1, UpdatedAt: now, Error: "platform rejected"}, DeliveryUncertain},
		{"observed completion", Delivery{Status: DeliveryDone, Attempts: 1, UpdatedAt: now}, DeliveryDone},
		{"platform receipt", Delivery{Status: DeliverySuccess, ExternalID: "message-42"}, DeliverySuccess},
	} {
		t.Run(tt.name, func(t *testing.T) {
			task := Task{Status: StatusDone, Deliveries: []Delivery{tt.delivery}}
			got := task.FreezeDeliveries()
			if got.Deliveries[0].Status != tt.want {
				t.Fatalf("delivery = %#v, want %s", got.Deliveries[0], tt.want)
			}
		})
	}
	for _, status := range []Status{StatusDone, StatusCleaned} {
		task := (Task{Status: status, Target: Target{Kind: PeerChannel, ID: 1}}).FreezeDeliveries()
		if len(task.Deliveries) != 1 || task.Deliveries[0].Status != DeliveryUncertain {
			t.Fatalf("%s synthesized a receipt: %#v", status, task)
		}
	}
}

func TestUnknownCompletionKeepsFilesAndDedupeAcrossCleanupPruneAndReopen(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "ledger.json")
	now := time.Now().UTC()
	var original []Record
	for _, status := range []Status{StatusDone, StatusCleaned} {
		media := filepath.Join(root, string(status)+".mp4")
		if err := os.WriteFile(media, []byte("uncertain recording"), 0o600); err != nil {
			t.Fatal(err)
		}
		original = append(original, bareCompletionFixture("legacy-"+string(status), status, media, true, now))
	}
	writeReceiptEvidenceFixture(t, path, original...)
	ledger, err := NewLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := NewJanitor(ledger, root, time.Minute).CleanExpired(now); err != nil {
		t.Fatal(err)
	}
	for _, old := range original {
		if began, err := ledger.BeginCleanup(old.ID, now); err != nil || began {
			t.Fatalf("uncertain cleanup began=%t err=%v", began, err)
		}
		assertExists(t, old.ArtifactPaths[0])
	}
	pruned, err := ledger.Prune(now.Add(365*24*time.Hour), PrunePolicy{Retention: time.Hour, MaxRecords: 1})
	if err != nil || pruned.ByAge != 0 || pruned.ByMaxCount != 0 || len(ledger.Records()) != 2 {
		t.Fatalf("uncertain history pruned: %#v err=%v", pruned, err)
	}
	for _, old := range original {
		incoming := old.Task
		incoming.ID += "-resubmitted"
		incoming.Status = StatusPending
		incoming.Deliveries = nil
		got, existing, err := ledger.CreateOrGet(RecordForTask(incoming, "telegram", true))
		if err != nil || !existing || got.ID != old.ID {
			t.Fatalf("legacy identity reopened: record=%#v existing=%t err=%v", got, existing, err)
		}
		if _, err := ledger.Update(old.ID, func(current *Record) { current.Warning = "hold" }); err != nil {
			t.Fatal(err)
		}
	}
	reopened, err := NewLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, old := range original {
		record, found := reopened.Get(old.ID)
		if !found || record.UncertainDeliveryCount() != 1 || record.Retryable(now) {
			t.Fatalf("hold lost after restart: %#v", record)
		}
		assertExists(t, old.ArtifactPaths[0])
	}
}

func TestRealPersistedReceiptStillPermitsJanitorCleanup(t *testing.T) {
	root := t.TempDir()
	media := filepath.Join(root, "verified.mp4")
	if err := os.WriteFile(media, []byte("delivered media"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	record := bareCompletionFixture("verified", StatusDone, media, true, now)
	record.Deliveries = []Delivery{{TargetID: "telegram:81", Target: record.Target, Platform: PlatformTelegram, Required: true,
		Status: DeliveryDone, Attempts: 1, UpdatedAt: now.Add(-time.Hour)}}
	path := filepath.Join(root, "ledger.json")
	writeReceiptEvidenceFixture(t, path, record)
	ledger, err := NewLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := NewJanitor(ledger, root, time.Minute).CleanExpired(now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(media); !os.IsNotExist(err) {
		t.Fatalf("verified media not reclaimed: %v", err)
	}
	got, _ := ledger.Get(record.ID)
	if got.Status != StatusCleaned || got.SuccessfulDeliveryCount() != 1 {
		t.Fatalf("real receipt cleanup outcome = %#v", got)
	}
}

func TestUncertainReceiptStaysNonRetryableAfterTaskHeaderChanges(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "ledger.json")
	record := bareCompletionFixture("unknown", StatusDone, filepath.Join(root, "source.mp4"), false, time.Now().UTC())
	writeReceiptEvidenceFixture(t, path, record)
	ledger, err := NewLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Update(record.ID, func(current *Record) { current.Status = StatusFailed }); err != nil {
		t.Fatal(err)
	}
	ledger, err = NewLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := ledger.Get(record.ID)
	if got.Retryable(time.Now().UTC()) || !blocksNewDedupe(got, time.Now().UTC()) {
		t.Fatalf("unknown delivery became a failed retry: %#v", got)
	}
	if _, err := ledger.PrepareRetry(record.ID, time.Now().UTC()); err == nil {
		t.Fatal("unknown delivery entered retry queue")
	}
}
