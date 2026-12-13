package store

import (
	"context"
	"path/filepath"
	"testing"
)

func TestSuccessRequiresPlatformReceiptAndAggregatesTargets(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	task := Task{ID: "t", DedupeKey: "key", Fingerprint: "fp", Site: "s", Account: "a", ContentID: "c", PayloadJSON: "{}"}
	_, _, err = s.CreateTask(ctx, task, []Delivery{{ID: "b", TargetType: "bilibili", TargetKey: "b"}, {ID: "o", TargetType: "openlist", TargetKey: "o"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"b", "o"} {
		if err := s.TransitionDelivery(ctx, id, "pending", "running"); err != nil {
			t.Fatal(err)
		}
	}
	bad := Receipt{Platform: "bilibili", ExternalID: "BV1234567890", ExternalURL: "https://www.bilibili.com/video/BV1234567890", RemoteState: "rejected", VerifiedAt: 1}
	if err := s.RecordSuccess(ctx, "b", bad, false); err == nil {
		t.Fatal("rejected Bilibili state accepted")
	}
	bad.RemoteState = "0"
	if err := s.RecordSuccess(ctx, "b", bad, false); err != nil {
		t.Fatal(err)
	}
	var status string
	if err := s.read.QueryRowContext(ctx, `SELECT status FROM tasks WHERE id='t'`).Scan(&status); err != nil || status == "delivered" {
		t.Fatalf("partial status=%q err=%v", status, err)
	}
	weak := Receipt{Platform: "openlist", ExternalID: "/media", RemoteState: "verified:size_only", VerifiedAt: 1}
	if err := s.RecordSuccess(ctx, "o", weak, false); err == nil {
		t.Fatal("size-only OpenList evidence accepted")
	}
	weak.RemoteState = "verified:range_sample"
	if err := s.RecordSuccess(ctx, "o", weak, false); err != nil {
		t.Fatal(err)
	}
	if err := s.read.QueryRowContext(ctx, `SELECT status FROM tasks WHERE id='t'`).Scan(&status); err != nil || status != "delivered" {
		t.Fatalf("final status=%q err=%v", status, err)
	}
}

func TestUncertainSuccessRequiresReconciliation(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	_, _, err = s.CreateTask(ctx, Task{ID: "t", DedupeKey: "k", Fingerprint: "f", Site: "s", Account: "a", ContentID: "c", PayloadJSON: "{}"}, []Delivery{{ID: "d", TargetType: "openlist", TargetKey: "a"}})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.TransitionDelivery(ctx, "d", "pending", "running"); err != nil {
		t.Fatal(err)
	}
	if err = s.TransitionDelivery(ctx, "d", "running", "uncertain"); err != nil {
		t.Fatal(err)
	}
	r := Receipt{Platform: "openlist", ExternalID: "/x", RemoteState: "verified:hash:sha256", VerifiedAt: 1}
	if err = s.RecordSuccess(ctx, "d", r, false); err == nil {
		t.Fatal("uncertain accepted without reconciliation")
	}
	if err = s.RecordSuccess(ctx, "d", r, true); err == nil {
		t.Fatal("reconciliation without actor accepted")
	}
	r.ReconciledBy = "operator"
	if err = s.RecordSuccess(ctx, "d", r, true); err != nil {
		t.Fatal(err)
	}
}

func TestCleanupRejectsUnverifiedStoredEvidence(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	_, _, err = s.CreateTask(ctx, Task{ID: "t", DedupeKey: "k", Fingerprint: "f", Site: "s", Account: "a", ContentID: "c", PayloadJSON: "{}"}, []Delivery{{ID: "d", TargetType: "openlist", TargetKey: "x"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.write.ExecContext(ctx, `INSERT INTO task_artifacts(task_id,file_path) VALUES('t','/x'); UPDATE tasks SET cleanup_after=1 WHERE id='t'; UPDATE task_deliveries SET status='succeeded', external_id='/x', receipt_at=1, remote_state='verified:size_only' WHERE id='d'`); err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{"verified:size_only", "VERIFIED:HASH", "garbage"} {
		if _, err = s.write.ExecContext(ctx, `UPDATE task_deliveries SET remote_state=? WHERE id='d'`, state); err != nil {
			t.Fatal(err)
		}
		ok, err := s.CanCleanup(ctx, "t", "/x", 100)
		if err != nil || ok {
			t.Fatalf("state %q eligible=%v err=%v", state, ok, err)
		}
	}
}

func TestCleanupRequiresEveryTargetAndAtLeastOne(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	_, _, err = s.CreateTask(ctx, Task{ID: "t", DedupeKey: "k", Fingerprint: "f", Site: "s", Account: "a", ContentID: "c", PayloadJSON: "{}"}, []Delivery{{ID: "a", TargetType: "telegram", TargetKey: "a"}, {ID: "b", TargetType: "telegram", TargetKey: "b"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.write.ExecContext(ctx, `INSERT INTO task_artifacts(task_id,file_path) VALUES('t','/x'); UPDATE tasks SET cleanup_after=1 WHERE id='t'; UPDATE task_deliveries SET status='succeeded',external_id='id',receipt_at=1 WHERE task_id='t'`); err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{"pending", "running", "uncertain", "failed"} {
		if _, err = s.write.ExecContext(ctx, `UPDATE task_deliveries SET status=? WHERE id='b'`, status); err != nil {
			t.Fatal(err)
		}
		ok, err := s.CanCleanup(ctx, "t", "/x", 100)
		if err != nil || ok {
			t.Fatalf("status %s eligible=%v err=%v", status, ok, err)
		}
	}
	if _, err = s.write.ExecContext(ctx, `DELETE FROM task_deliveries WHERE task_id='t'`); err != nil {
		t.Fatal(err)
	}
	ok, err := s.CanCleanup(ctx, "t", "/x", 100)
	if err != nil || ok {
		t.Fatalf("no deliveries eligible=%v err=%v", ok, err)
	}
}

func TestDeliveryStateAggregationKeepsUncertainAheadOfFailure(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	_, _, err = s.CreateTask(ctx, Task{ID: "t", DedupeKey: "k", Fingerprint: "f", Site: "s", Account: "a", ContentID: "c", PayloadJSON: "{}"}, []Delivery{{ID: "a", TargetType: "telegram", TargetKey: "a"}, {ID: "b", TargetType: "telegram", TargetKey: "b"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a", "b"} {
		if err = s.TransitionDelivery(ctx, id, "pending", "running"); err != nil {
			t.Fatal(err)
		}
	}
	if err = s.TransitionDelivery(ctx, "a", "running", "uncertain"); err != nil {
		t.Fatal(err)
	}
	if err = s.TransitionDelivery(ctx, "b", "running", "failed"); err != nil {
		t.Fatal(err)
	}
	var status string
	if err = s.read.QueryRowContext(ctx, `SELECT status FROM tasks WHERE id='t'`).Scan(&status); err != nil || status != "partial_uncertain" {
		t.Fatalf("status=%q err=%v", status, err)
	}
}

func TestDeliveryFailureChangesTaskState(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	_, _, err = s.CreateTask(ctx, Task{ID: "t", DedupeKey: "k", Fingerprint: "f", Site: "s", Account: "a", ContentID: "c", PayloadJSON: "{}"}, []Delivery{{ID: "d", TargetType: "telegram", TargetKey: "a"}})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.TransitionDelivery(ctx, "d", "pending", "running"); err != nil {
		t.Fatal(err)
	}
	if err = s.TransitionDelivery(ctx, "d", "running", "failed"); err != nil {
		t.Fatal(err)
	}
	var status string
	if err = s.read.QueryRowContext(ctx, `SELECT status FROM tasks WHERE id='t'`).Scan(&status); err != nil || status != "failed" {
		t.Fatalf("status=%q err=%v", status, err)
	}
}

func TestAggregateRejectsPriorSuccessWithoutEvidence(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	_, _, err = s.CreateTask(ctx, Task{ID: "t", DedupeKey: "k", Fingerprint: "f", Site: "s", Account: "a", ContentID: "c", PayloadJSON: "{}"}, []Delivery{{ID: "a", TargetType: "telegram", TargetKey: "a"}, {ID: "b", TargetType: "telegram", TargetKey: "b"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.write.ExecContext(ctx, `UPDATE task_deliveries SET status='succeeded' WHERE id='a'`); err != nil {
		t.Fatal(err)
	}
	if err = s.TransitionDelivery(ctx, "b", "pending", "running"); err != nil {
		t.Fatal(err)
	}
	if err = s.RecordSuccess(ctx, "b", Receipt{Platform: "telegram", ExternalID: "message", VerifiedAt: 1}, false); err != nil {
		t.Fatal(err)
	}
	var state string
	if err = s.read.QueryRowContext(ctx, `SELECT status FROM tasks WHERE id='t'`).Scan(&state); err != nil || state != "partial_uncertain" {
		t.Fatalf("status=%q err=%v", state, err)
	}
}
