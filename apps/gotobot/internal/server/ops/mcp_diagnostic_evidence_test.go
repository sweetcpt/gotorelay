package ops

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gotobot/internal/server/mcpdiag"
	"gotobot/internal/scheduler/tasks"
)

func newDiagnosticEvidenceFixture(t *testing.T) *MCPReadService {
	t.Helper()
	now := time.Now().UTC()
	store, err := NewStore(filepath.Join(t.TempDir(), "events.jsonl"), 100)
	if err != nil {
		t.Fatal(err)
	}
	ledger, err := tasks.NewLedger(filepath.Join(t.TempDir(), "tasks.json"))
	if err != nil {
		t.Fatal(err)
	}

	legacyTask := tasks.Task{
		ID: "legacy-failed", Kind: tasks.KindForward, Status: tasks.StatusFailed,
		ProducerID: "legacy-tiktok-sqlite", SourceOwnership: tasks.SourceOwnedExternal,
		CreatedAt: now, UpdatedAt: now,
	}
	legacy := tasks.RecordForTask(legacyTask, "legacy-tiktok-sqlite", false)
	legacy.Status = tasks.StatusFailed
	legacy.Deliveries = []tasks.Delivery{{
		TargetID: "bilibili:legacy", Platform: tasks.PlatformBilibili, Required: true,
		Status: tasks.DeliveryFailed, Error: "legacy_upload_failed", UpdatedAt: now,
	}}
	legacy.Task.Deliveries = append([]tasks.Delivery(nil), legacy.Deliveries...)
	legacy.Task.Status = tasks.StatusFailed

	uncertainTask := tasks.Task{
		ID: "live-uncertain", Kind: tasks.KindGet, URL: "https://example.test/video/1",
		Status: tasks.StatusFailed, CreatedAt: now, UpdatedAt: now,
	}
	uncertain := tasks.RecordForTask(uncertainTask, "fixture", true)
	uncertain.Status = tasks.StatusFailed
	uncertain.Deliveries = []tasks.Delivery{{
		TargetID: "bilibili:live", Platform: tasks.PlatformBilibili, Required: true,
		Status: tasks.DeliveryUncertain, Error: "remote receipt lost", Attempts: 1, UpdatedAt: now,
	}}
	uncertain.Task.Deliveries = append([]tasks.Delivery(nil), uncertain.Deliveries...)
	uncertain.Task.Status = tasks.StatusFailed

	queueTask := tasks.Task{
		ID: "queue-backoff", Kind: tasks.KindGet, URL: "https://example.test/video/2",
		Status: tasks.StatusPending, CreatedAt: now, UpdatedAt: now,
	}
	queue := tasks.RecordForTask(queueTask, "fixture", true)
	queue.Status = tasks.StatusPending
	queue.Deliveries = []tasks.Delivery{{
		TargetID: "telegram:1", Platform: tasks.PlatformTelegram, Required: true,
		Status: tasks.DeliveryPending, UpdatedAt: now,
	}}
	queue.Task.Deliveries = append([]tasks.Delivery(nil), queue.Deliveries...)
	queue.Queue = tasks.QueueMetadata{
		State: tasks.QueuePending, Generation: 2, Backend: "local", DispatchAttempts: 2,
		NextDispatchAt: now.Add(time.Minute), LastError: "redis dial failed host=private.example",
	}

	for _, record := range []tasks.Record{legacy, uncertain, queue} {
		if _, _, err := ledger.CreateOrGet(record); err != nil {
			t.Fatal(err)
		}
	}
	d := &Dashboard{store: store, ledger: ledger}
	svc, err := NewMCPReadService(d, "fixture-signing-key-0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

func diagnosticFactsMap(facts []mcpdiag.Fact) map[string]string {
	out := make(map[string]string, len(facts))
	for _, fact := range facts {
		out[fact.Key] = fact.Value
	}
	return out
}

func TestDiagnoseTaskSeparatesLegacyFailureFromLiveUncertainty(t *testing.T) {
	svc := newDiagnosticEvidenceFixture(t)
	legacy, err := svc.DiagnoseTask(context.Background(), "legacy-failed")
	if err != nil {
		t.Fatal(err)
	}
	if !diagnosticContainsString(legacy.PossibleCauses, "legacy_import_evidence_not_live_receipt") {
		t.Fatalf("legacy cause missing: %v", legacy.PossibleCauses)
	}
	if diagnosticContainsString(legacy.PossibleCauses, "delivery_stage_failed") {
		t.Fatalf("legacy import was merged into a live delivery failure: %v", legacy.PossibleCauses)
	}
	if legacy.EvidenceComplete {
		t.Fatal("legacy diagnosis must be incomplete without a live receipt")
	}
	if !diagnosticContainsString(legacy.Missing, "live_delivery_receipt") {
		t.Fatalf("missing live receipt evidence: %v", legacy.Missing)
	}
	legacyFacts := diagnosticFactsMap(legacy.Facts)
	if legacyFacts["record_origin"] != "legacy_import" || legacyFacts["legacy_import"] != "true" {
		t.Fatalf("legacy origin facts: %+v", legacyFacts)
	}
	if legacyFacts["retryable"] != "false" {
		t.Fatalf("legacy import marked retryable: %+v", legacyFacts)
	}
	if len(legacy.Related) == 0 {
		t.Fatal("legacy related evidence missing")
	}
	for _, entry := range legacy.Related {
		if entry.ErrorCode != "legacy_import_failed" && entry.ErrorCode != "legacy_import_unverified" {
			t.Fatalf("legacy evidence code=%q", entry.ErrorCode)
		}
		if entry.Retryable {
			t.Fatalf("legacy evidence marked retryable: %+v", entry)
		}
	}

	live, err := svc.DiagnoseTask(context.Background(), "live-uncertain")
	if err != nil {
		t.Fatal(err)
	}
	liveFacts := diagnosticFactsMap(live.Facts)
	if liveFacts["record_origin"] != "live" || liveFacts["uncertain_deliveries"] != "1" || liveFacts["retryable"] != "false" {
		t.Fatalf("live uncertain facts: %+v", liveFacts)
	}
	if !diagnosticContainsString(live.PossibleCauses, "execution_outcome_uncertain") {
		t.Fatalf("uncertain cause missing: %v", live.PossibleCauses)
	}
	if !diagnosticContainsString(live.SuggestedChecks, "read_existing_operation_or_receipt_before_any_retry") {
		t.Fatalf("uncertain check missing: %v", live.SuggestedChecks)
	}
	if !live.EvidenceComplete {
		t.Fatalf("live diagnosis should have ledger/event evidence: %+v", live.Missing)
	}
}

func TestDiagnoseTaskSurfacesQueueBackoffWithoutRawError(t *testing.T) {
	svc := newDiagnosticEvidenceFixture(t)
	diagnosis, err := svc.DiagnoseTask(context.Background(), "queue-backoff")
	if err != nil {
		t.Fatal(err)
	}
	facts := diagnosticFactsMap(diagnosis.Facts)
	if facts["queue_dispatch_attempts"] != "2" {
		t.Fatalf("dispatch attempts=%q", facts["queue_dispatch_attempts"])
	}
	if facts["queue_last_error_code"] != "queue_dispatch_failed" {
		t.Fatalf("queue error code=%q", facts["queue_last_error_code"])
	}
	if facts["queue_next_dispatch_at"] == "unknown" {
		t.Fatalf("backoff deadline missing: %+v", facts)
	}
	if !diagnosticContainsString(diagnosis.PossibleCauses, "queue_dispatch_or_backend_failure") {
		t.Fatalf("queue cause missing: %v", diagnosis.PossibleCauses)
	}
	for _, fact := range diagnosis.Facts {
		if strings.Contains(fact.Value, "private.example") || strings.Contains(fact.Value, "redis dial failed") {
			t.Fatalf("raw queue error leaked: %+v", fact)
		}
	}
	for _, entry := range diagnosis.Related {
		if strings.Contains(entry.Summary, "private.example") || strings.Contains(entry.Summary, "redis dial failed") {
			t.Fatalf("raw queue error leaked into related evidence: %+v", entry)
		}
	}
}

func diagnosticContainsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
