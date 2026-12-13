package taskread

import (
	"context"
	"testing"
	"time"

	"gotobot/internal/scheduler/tasks"
)

func TestUncertainAndOriginFiltersSeparateEvidenceClasses(t *testing.T) {
	now := fixedNow
	legacyFailed := makeRecord(baseTask("legacy-failed", now.Add(-time.Hour)), tasks.StatusFailed, []tasks.Delivery{{
		TargetID: "bilibili:legacy", Platform: tasks.PlatformBilibili, Required: true,
		Status: tasks.DeliveryFailed, Error: "legacy_upload_failed", UpdatedAt: now,
	}}, nil, nil)
	legacyFailed.Entry = "legacy-tiktok-sqlite"
	legacyFailed.Task.ProducerID = "legacy-tiktok-sqlite"

	legacyDoneUncertain := makeRecord(baseTask("legacy-done-uncertain", now.Add(-2*time.Hour)), tasks.StatusDone, []tasks.Delivery{{
		TargetID: "bilibili:legacy", Platform: tasks.PlatformBilibili, Required: true,
		Status: tasks.DeliveryUncertain, Error: "legacy_delivery_receipt_unverified", UpdatedAt: now,
	}}, nil, nil)
	legacyDoneUncertain.Entry = "legacy-tiktok-sqlite"
	legacyDoneUncertain.Task.ProducerID = "legacy-tiktok-sqlite"

	liveUncertain := makeRecord(baseTask("live-uncertain", now.Add(-3*time.Hour)), tasks.StatusFailed, []tasks.Delivery{{
		TargetID: "bilibili:live", Platform: tasks.PlatformBilibili, Required: true,
		Status: tasks.DeliveryUncertain, Error: "remote receipt lost", Attempts: 1, UpdatedAt: now,
	}}, nil, nil)

	reader := newTestReader(t, legacyFailed, legacyDoneUncertain, liveUncertain)

	all, err := reader.List(context.Background(), Filter{})
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]TaskSummary{}
	for _, item := range all.Items {
		byID[item.TaskID] = item
	}
	if byID["legacy-failed"].Origin != "legacy_import" || byID["legacy-failed"].FailureKinds[0] != "legacy_import_failed" {
		t.Fatalf("legacy failed projection: %+v", byID["legacy-failed"])
	}
	for _, kind := range byID["legacy-failed"].FailureKinds {
		if kind == "download" || kind == "file_missing" || kind == "telegram" {
			t.Fatalf("legacy failure inferred live failure kind %q: %v", kind, byID["legacy-failed"].FailureKinds)
		}
	}
	if byID["legacy-done-uncertain"].FailureKinds[0] != "legacy_import_unverified" {
		t.Fatalf("legacy uncertain projection: %+v", byID["legacy-done-uncertain"])
	}
	if byID["live-uncertain"].Origin != "live" {
		t.Fatalf("live origin=%q", byID["live-uncertain"].Origin)
	}

	uncertainOnly, err := reader.List(context.Background(), Filter{UncertainOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(uncertainOnly.Items) != 2 {
		t.Fatalf("uncertain_only returned %d: %+v", len(uncertainOnly.Items), uncertainOnly.Items)
	}
	for _, item := range uncertainOnly.Items {
		if item.Deliveries.Uncertain != 1 {
			t.Fatalf("uncertain filter returned non-uncertain task: %+v", item)
		}
	}

	legacyOnly, err := reader.List(context.Background(), Filter{Origin: "legacy_import"})
	if err != nil {
		t.Fatal(err)
	}
	if len(legacyOnly.Items) != 2 {
		t.Fatalf("legacy origin returned %d records", len(legacyOnly.Items))
	}
	for _, item := range legacyOnly.Items {
		if item.Origin != "legacy_import" {
			t.Fatalf("origin filter leaked live record: %+v", item)
		}
	}

	legacyFailure, err := reader.List(context.Background(), Filter{FailureKind: "legacy_import_failed"})
	if err != nil {
		t.Fatal(err)
	}
	if len(legacyFailure.Items) != 1 || legacyFailure.Items[0].TaskID != "legacy-failed" {
		t.Fatalf("legacy failure filter: %+v", legacyFailure.Items)
	}

	uncertainFailure, err := reader.List(context.Background(), Filter{FailureKind: "uncertain"})
	if err != nil {
		t.Fatal(err)
	}
	if len(uncertainFailure.Items) != 1 || uncertainFailure.Items[0].TaskID != "live-uncertain" {
		t.Fatalf("uncertain failure filter: %+v", uncertainFailure.Items)
	}

	fileMissing, err := reader.List(context.Background(), Filter{FailureKind: "file_missing"})
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range fileMissing.Items {
		if item.TaskID == "legacy-failed" {
			t.Fatal("legacy import was reported as a live file_missing failure")
		}
	}
}

func TestFilterRejectsUnknownOrigin(t *testing.T) {
	reader := newTestReader(t)
	if _, err := reader.List(context.Background(), Filter{Origin: "legacy-history"}); err == nil {
		t.Fatal("unknown origin filter accepted")
	}
}

func TestDetailProjectsQueueBackoffAndOrigin(t *testing.T) {
	now := fixedNow
	record := makeRecord(baseTask("legacy-queue-detail", now.Add(-time.Hour)), tasks.StatusFailed, []tasks.Delivery{{
		TargetID: "bilibili:legacy", Platform: tasks.PlatformBilibili, Required: true,
		Status: tasks.DeliveryFailed, Error: "legacy_upload_failed", UpdatedAt: now,
	}}, nil, nil)
	record.Entry = "legacy-tiktok-sqlite"
	record.Task.ProducerID = "legacy-tiktok-sqlite"
	record.Queue = tasks.QueueMetadata{
		State: tasks.QueuePending, Generation: 3, DispatchAttempts: 2,
		NextDispatchAt: now.Add(time.Minute), LeaseUntil: now.Add(30 * time.Second),
		LastError: "queue dispatch failed",
	}
	reader := newTestReader(t, record)
	detail, ok, err := reader.Get(context.Background(), record.ID)
	if err != nil || !ok {
		t.Fatalf("get: ok=%t err=%v", ok, err)
	}
	if detail.Origin != "legacy_import" {
		t.Fatalf("origin=%q", detail.Origin)
	}
	if detail.QueueDispatchAttempts != 2 || detail.QueueGeneration != 3 {
		t.Fatalf("queue counters: %+v", detail)
	}
	if !detail.QueueNextDispatchAt.Equal(now.Add(time.Minute)) || !detail.QueueLeaseUntil.Equal(now.Add(30*time.Second)) {
		t.Fatalf("queue deadlines: next=%s lease=%s", detail.QueueNextDispatchAt, detail.QueueLeaseUntil)
	}
	if detail.QueueLastErrorCode != "queue_dispatch_failed" {
		t.Fatalf("queue error code=%q", detail.QueueLastErrorCode)
	}
	overview, err := reader.Overview(context.Background(), time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	if overview.LegacyImported != 1 || overview.DispatchBackoff != 1 {
		t.Fatalf("overview evidence counters: %+v", overview)
	}
}
