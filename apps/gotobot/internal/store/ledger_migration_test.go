package store

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProjectLegacyTaskLedgerPreservesEvidenceAndBlocksAmbiguousCompletion(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	s, err := Open(ctx, filepath.Join(root, "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	ledger := filepath.Join(root, "task-ledger.json")
	data := `[
{"id":"delivered","status":"done","dedupe_key":"dedupe-delivered","request_fingerprint":"fp-delivered","deliveries":[{"target_id":"telegram:main","platform":"telegram","account_id":"main","required":true,"status":"success","external_id":"msg-42","receipt_verified_at":"2026-12-01T01:00:00Z","updated_at":"2026-12-01T01:00:00Z"}],"artifact_paths":["/media/delivered.mp4","/media/secondary.mp4"],"artifacts":[{"id":"artifact-delivered","path":"/media/delivered.mp4","owner":"tgbot","state":"retained","size_bytes":123,"sha256":"abc","delete_policy":"after_retention","created_at":"2026-12-01T00:00:00Z","updated_at":"2026-12-01T01:00:00Z"}],"managed_by_tgbot":true,"cleanup_after":"2026-12-01T03:00:00Z","created_at":"2026-12-01T00:00:00Z","updated_at":"2026-12-01T01:00:00Z","task":{"id":"delivered","kind":"forward","source":{"site":"x","account":"acct","content_id":"c1"},"source_ownership":"tgbot","status":"done"},"unknown":{"keep":true}},
{"id":"uncertain","status":"failed","dedupe_key":"dedupe-uncertain","request_fingerprint":"fp-uncertain","deliveries":[{"target_id":"bilibili:main","platform":"bilibili","account_id":"main","required":true,"status":"uncertain","error":"timeout","updated_at":"2026-12-02T01:00:00Z"}],"artifact_paths":["/media/uncertain.mp4"],"managed_by_tgbot":true,"created_at":"2026-12-02T00:00:00Z","updated_at":"2026-12-02T01:00:00Z","task":{"id":"uncertain","kind":"forward","source":{"site":"tiktok","account":"acct","content_id":"c2"},"source_ownership":"tgbot","status":"failed"}},
{"id":"ambiguous","status":"cleaned","dedupe_key":"dedupe-ambiguous","request_fingerprint":"fp-ambiguous","artifact_paths":["/media/ambiguous.mp4"],"managed_by_tgbot":true,"created_at":"2026-12-03T00:00:00Z","updated_at":"2026-12-03T01:00:00Z","task":{"id":"ambiguous","kind":"get","target":{"kind":"channel","id":81},"url":"https://example.test/video","source":{"site":"youtube","account":"acct","content_id":"c3"},"source_ownership":"tgbot","status":"cleaned"}},
{"id":"queued","status":"pending","dedupe_key":"dedupe-queued","request_fingerprint":"fp-queued","deliveries":[{"target_id":"telegram:queue","platform":"telegram","account_id":"main","required":true,"status":"pending","updated_at":"2026-12-04T00:00:00Z"}],"queue":{"state":"pending","priority":7,"priority_set":true,"next_dispatch_at":"2026-12-04T02:00:00Z"},"created_at":"2026-12-04T00:00:00Z","updated_at":"2026-12-04T00:00:00Z","task":{"id":"queued","kind":"forward","source":{"site":"x","account":"acct","content_id":"c4"},"status":"pending"}},
{"id":"enqueued","status":"pending","dedupe_key":"dedupe-enqueued","request_fingerprint":"fp-enqueued","deliveries":[{"target_id":"telegram:enqueued","platform":"telegram","account_id":"main","required":true,"status":"pending"}],"queue":{"state":"enqueued","generation":3,"external_id":"legacy-queue-msg"},"created_at":"2026-12-05T00:00:00Z","updated_at":"2026-12-05T00:00:00Z","task":{"id":"enqueued","kind":"forward","source":{"site":"x","account":"acct","content_id":"c5"},"status":"pending"}}
]`
	if err = os.WriteFile(ledger, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err = s.StageLegacy(ctx, []LegacySource{{Kind: LegacyTaskLedger, Path: ledger}}); err != nil {
		t.Fatal(err)
	}

	count, err := s.ProjectLegacyTaskLedger(ctx)
	if err != nil || count != 5 {
		t.Fatalf("count=%d err=%v", count, err)
	}

	var taskStatus, payload string
	if err = s.read.QueryRowContext(ctx, `SELECT status,payload_json FROM tasks WHERE id='delivered'`).Scan(&taskStatus, &payload); err != nil {
		t.Fatal(err)
	}
	if taskStatus != "delivered" || !strings.Contains(payload, `"unknown":{"keep":true}`) {
		t.Fatalf("delivered status=%q raw-preserved=%t", taskStatus, strings.Contains(payload, `"unknown":{"keep":true}`))
	}
	var deliveryStatus, externalID string
	var receiptAt int64
	if err = s.read.QueryRowContext(ctx, `SELECT status,external_id,receipt_at FROM task_deliveries WHERE task_id='delivered'`).Scan(&deliveryStatus, &externalID, &receiptAt); err != nil {
		t.Fatal(err)
	}
	if deliveryStatus != "succeeded" || externalID != "msg-42" || receiptAt <= 0 {
		t.Fatalf("delivery status=%q external=%q receipt=%d", deliveryStatus, externalID, receiptAt)
	}
	var size int64
	var managed int
	if err = s.read.QueryRowContext(ctx, `SELECT file_size,managed_by_bot FROM task_artifacts WHERE task_id='delivered' AND file_path='/media/delivered.mp4'`).Scan(&size, &managed); err != nil {
		t.Fatal(err)
	}
	if size != 123 || managed != 1 {
		t.Fatalf("artifact size=%d managed=%d", size, managed)
	}
	var artifactCount int
	if err = s.read.QueryRowContext(ctx, `SELECT count(*) FROM task_artifacts WHERE task_id='delivered'`).Scan(&artifactCount); err != nil || artifactCount != 2 {
		t.Fatalf("artifact count=%d err=%v", artifactCount, err)
	}

	if err = s.read.QueryRowContext(ctx, `SELECT status FROM tasks WHERE id='uncertain'`).Scan(&taskStatus); err != nil || taskStatus != "partial_uncertain" {
		t.Fatalf("uncertain task status=%q err=%v", taskStatus, err)
	}
	if err = s.read.QueryRowContext(ctx, `SELECT status FROM task_deliveries WHERE task_id='uncertain'`).Scan(&deliveryStatus); err != nil || deliveryStatus != "uncertain" {
		t.Fatalf("uncertain delivery status=%q err=%v", deliveryStatus, err)
	}

	if err = s.read.QueryRowContext(ctx, `SELECT status FROM tasks WHERE id='ambiguous'`).Scan(&taskStatus); err != nil || taskStatus != "partial_uncertain" {
		t.Fatalf("ambiguous task status=%q err=%v", taskStatus, err)
	}
	var targetKey string
	if err = s.read.QueryRowContext(ctx, `SELECT target_key FROM task_deliveries WHERE task_id='ambiguous'`).Scan(&targetKey); err != nil || !strings.Contains(targetKey, "channel:81") {
		t.Fatalf("ambiguous target key=%q err=%v", targetKey, err)
	}
	var cleanedAt int64
	if err = s.read.QueryRowContext(ctx, `SELECT cleaned_at FROM task_artifacts WHERE task_id='ambiguous'`).Scan(&cleanedAt); err != nil || cleanedAt != 0 {
		t.Fatalf("ambiguous artifact cleaned_at=%d err=%v", cleanedAt, err)
	}

	var priority int
	var nextAttempt int64
	if err = s.read.QueryRowContext(ctx, `SELECT status,priority,next_attempt_at FROM tasks WHERE id='queued'`).Scan(&taskStatus, &priority, &nextAttempt); err != nil {
		t.Fatal(err)
	}
	if taskStatus != "queued" || priority != 7 || nextAttempt <= 0 {
		t.Fatalf("queued status=%q priority=%d next=%d", taskStatus, priority, nextAttempt)
	}
	if err = s.read.QueryRowContext(ctx, `SELECT status FROM task_deliveries WHERE task_id='queued'`).Scan(&deliveryStatus); err != nil || deliveryStatus != "pending" {
		t.Fatalf("legacy queued delivery status=%q err=%v", deliveryStatus, err)
	}
	var queueState string
	var generation uint64
	if err = s.read.QueryRowContext(ctx, `SELECT status,queue_state,queue_generation FROM tasks WHERE id='enqueued'`).Scan(&taskStatus, &queueState, &generation); err != nil || taskStatus != "partial_uncertain" || queueState != "blocked" || generation != 3 {
		t.Fatalf("legacy enqueued task status=%q queue=%q generation=%d err=%v", taskStatus, queueState, generation, err)
	}
	if err = s.read.QueryRowContext(ctx, `SELECT status FROM task_deliveries WHERE task_id='enqueued'`).Scan(&deliveryStatus); err != nil || deliveryStatus != "uncertain" {
		t.Fatalf("legacy enqueued delivery status=%q err=%v", deliveryStatus, err)
	}

	count, err = s.ProjectLegacyTaskLedger(ctx)
	if err != nil || count != 5 {
		t.Fatalf("repeat count=%d err=%v", count, err)
	}
}

func TestProjectLegacyTaskLedgerRollsBackWholeProjectionOnInvalidRecord(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	s, err := Open(ctx, filepath.Join(root, "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ledger := filepath.Join(root, "task-ledger.json")
	if err = os.WriteFile(ledger, []byte(`[
{"id":"ok","status":"pending","dedupe_key":"same","request_fingerprint":"fp","deliveries":[{"target_id":"telegram:one","platform":"telegram","status":"pending"}],"task":{"id":"ok","kind":"forward"}},
{"id":"conflict","status":"pending","dedupe_key":"same","request_fingerprint":"other","deliveries":[{"target_id":"telegram:two","platform":"telegram","status":"pending"}],"task":{"id":"conflict","kind":"forward"}}
]`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err = s.StageLegacy(ctx, []LegacySource{{Kind: LegacyTaskLedger, Path: ledger}}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ProjectLegacyTaskLedger(ctx); err == nil {
		t.Fatal("duplicate dedupe key accepted")
	}
	var count int
	if err = s.read.QueryRowContext(ctx, `SELECT count(*) FROM tasks`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("partial task projection count=%d err=%v", count, err)
	}
}
