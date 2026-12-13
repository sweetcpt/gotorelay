package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func TestCreateTaskAtomicAndIdempotent(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	task := Task{ID: "task-1", DedupeKey: "key", Fingerprint: "fp", Site: "site", Account: "account", ContentID: "id", PayloadJSON: "{}"}
	targets := []Delivery{{ID: "d1", TargetType: "telegram", TargetKey: "one"}, {ID: "d2", TargetType: "bilibili", TargetKey: "two"}}
	stored, created, err := s.CreateTask(ctx, task, targets)
	if err != nil || stored.ID != task.ID || stored.PayloadJSON != "{}" || !created {
		t.Fatalf("first create = %+v %v %v", stored, created, err)
	}
	task.ID = "another"
	stored, created, err = s.CreateTask(ctx, task, targets)
	if err != nil || stored.ID != "task-1" || stored.PayloadJSON != "{}" || stored.Status != "queued" || created {
		t.Fatalf("duplicate = %+v %v %v", stored, created, err)
	}
	task.Fingerprint = "different"
	if _, _, err = s.CreateTask(ctx, task, targets); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("expected conflict, got %v", err)
	}
	var count int
	if err := s.read.QueryRowContext(ctx, `SELECT count(*) FROM task_deliveries`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("delivery count %d: %v", count, err)
	}
}

func TestCreateTaskRollsBackWhenDeliveryInvalid(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	task := Task{ID: "t", DedupeKey: "key", Fingerprint: "fp", Site: "s", Account: "a", ContentID: "c", PayloadJSON: "{}"}
	if _, _, err := s.CreateTask(ctx, task, []Delivery{{ID: "same", TargetType: "a", TargetKey: "b"}, {ID: "same", TargetType: "c", TargetKey: "d"}}); err == nil {
		t.Fatal("duplicate delivery ID accepted")
	}
	var n int
	if err := s.read.QueryRowContext(ctx, `SELECT count(*) FROM tasks`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("count=%d err=%v", n, err)
	}
}

func TestDeliveryUncertainCannotBeReplayedOrCleaned(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	task := Task{ID: "t", DedupeKey: "key", Fingerprint: "fp", Site: "s", Account: "a", ContentID: "c", PayloadJSON: "{}"}
	_, _, err = s.CreateTask(ctx, task, []Delivery{{ID: "d", TargetType: "telegram", TargetKey: "a"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.TransitionDelivery(ctx, "d", "pending", "running"); err != nil {
		t.Fatal(err)
	}
	if err := s.TransitionDelivery(ctx, "d", "running", "uncertain"); err != nil {
		t.Fatal(err)
	}
	if err := s.TransitionDelivery(ctx, "d", "uncertain", "pending"); err == nil {
		t.Fatal("uncertain delivery was replayable")
	}
	var state string
	if err := s.read.QueryRowContext(ctx, `SELECT status FROM tasks WHERE id='t'`).Scan(&state); err != nil || state != "partial_uncertain" {
		t.Fatalf("status=%q err=%v", state, err)
	}
}

func TestArchiveIsScopedAndIdempotent(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.MarkSeen(ctx, "site:a", "id", true, 10); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkSeen(ctx, "site:a", "id", false, 20); err != nil {
		t.Fatal(err)
	}
	seen, err := s.IsSeen(ctx, "site:a", "id")
	if err != nil || !seen {
		t.Fatalf("seen=%v err=%v", seen, err)
	}
	seen, err = s.IsSeen(ctx, "site:b", "id")
	if err != nil || seen {
		t.Fatalf("other source seen=%v err=%v", seen, err)
	}
	var baseline, timestamp int
	if err := s.read.QueryRowContext(ctx, `SELECT is_baseline,seen_at FROM seen_archive WHERE source_key=? AND content_id=?`, "site:a", "id").Scan(&baseline, &timestamp); err != nil || baseline != 1 || timestamp != 10 {
		t.Fatalf("baseline=%d time=%d err=%v", baseline, timestamp, err)
	}
}

func TestCleanupEligibilityRequiresVerifiedTargetsAndExclusiveManagedFile(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, id := range []string{"a", "b"} {
		task := Task{ID: id, DedupeKey: id, Fingerprint: "fp", Site: "s", Account: "a", ContentID: id, PayloadJSON: "{}"}
		if _, _, err := s.CreateTask(ctx, task, []Delivery{{ID: "delivery-" + id, TargetType: "telegram", TargetKey: "x"}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.write.ExecContext(ctx, `INSERT INTO task_artifacts(task_id,file_path,managed_by_bot) VALUES ('a','/media',1),('b','/media',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.write.ExecContext(ctx, `UPDATE tasks SET cleanup_after=1 WHERE id='a'`); err != nil {
		t.Fatal(err)
	}
	eligible, err := s.CanCleanup(ctx, "a", "/media", 100)
	if err != nil || eligible {
		t.Fatalf("pending eligible=%v err=%v", eligible, err)
	}
	if _, err := s.write.ExecContext(ctx, `UPDATE task_deliveries SET status='succeeded', receipt_at=1, external_id='receipt' WHERE task_id='a'`); err != nil {
		t.Fatal(err)
	}
	eligible, err = s.CanCleanup(ctx, "a", "/media", 100)
	if err != nil || eligible {
		t.Fatalf("shared eligible=%v err=%v", eligible, err)
	}
	if _, err := s.write.ExecContext(ctx, `UPDATE task_artifacts SET cleaned_at=1 WHERE task_id='b'`); err != nil {
		t.Fatal(err)
	}
	eligible, err = s.CanCleanup(ctx, "a", "/media", 100)
	if err != nil || !eligible {
		t.Fatalf("exclusive eligible=%v err=%v", eligible, err)
	}
	if _, err := s.write.ExecContext(ctx, `UPDATE task_artifacts SET managed_by_bot=0 WHERE task_id='a'`); err != nil {
		t.Fatal(err)
	}
	eligible, err = s.CanCleanup(ctx, "a", "/media", 100)
	if err != nil || eligible {
		t.Fatalf("external eligible=%v err=%v", eligible, err)
	}
}
