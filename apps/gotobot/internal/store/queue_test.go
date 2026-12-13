package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
)

func TestClaimNextPriorityAndDueTime(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, tc := range []struct {
		id       string
		priority int
		due      int64
	}{{"low", 1, 0}, {"high", 10, 0}, {"future", 99, 500}} {
		_, _, err = s.CreateTask(ctx, Task{ID: tc.id, DedupeKey: tc.id, Fingerprint: "fp", Site: "s", Account: "a", ContentID: tc.id, PayloadJSON: "{}", Priority: tc.priority}, []Delivery{{ID: "d-" + tc.id, TargetType: "telegram", TargetKey: "x"}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.write.ExecContext(ctx, `UPDATE tasks SET next_attempt_at=? WHERE id=?`, tc.due, tc.id); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []string{"high", "low"} {
		task, err := s.ClaimNext(ctx, 100)
		if err != nil || task.ID != want || task.Status != "running" {
			t.Fatalf("task=%+v err=%v want=%s", task, err, want)
		}
	}
	if _, err = s.ClaimNext(ctx, 100); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected no eligible task: %v", err)
	}
}

func TestConcurrentClaimsNeverDuplicate(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for i := 0; i < 20; i++ {
		id := fmt.Sprint(i)
		_, _, err = s.CreateTask(ctx, Task{ID: id, DedupeKey: id, Fingerprint: "fp", Site: "s", Account: "a", ContentID: id, PayloadJSON: "{}"}, []Delivery{{ID: "d" + id, TargetType: "telegram", TargetKey: "x"}})
		if err != nil {
			t.Fatal(err)
		}
	}
	ids := make(chan string, 20)
	errs := make(chan error, 4)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				task, err := s.ClaimNext(ctx, 100)
				if errors.Is(err, sql.ErrNoRows) {
					return
				}
				if err != nil {
					errs <- err
					return
				}
				ids <- task.ID
			}
		}()
	}
	wg.Wait()
	close(ids)
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	seen := map[string]bool{}
	for id := range ids {
		if seen[id] {
			t.Errorf("duplicate claim %q", id)
		}
		seen[id] = true
	}
	if len(seen) != 20 {
		t.Fatalf("claimed %d tasks", len(seen))
	}
}

func TestRecoveryQuarantinesInterruptedExternalDelivery(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, id := range []string{"safe", "external"} {
		_, _, err = s.CreateTask(ctx, Task{ID: id, DedupeKey: id, Fingerprint: "fp", Site: "s", Account: "a", ContentID: id, PayloadJSON: "{}"}, []Delivery{{ID: "d-" + id, TargetType: "telegram", TargetKey: "x"}})
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err = s.write.ExecContext(ctx, `UPDATE tasks SET status='running'; UPDATE task_deliveries SET status='running' WHERE id='d-external'`); err != nil {
		t.Fatal(err)
	}
	if err = s.RecoverRunning(ctx, 100); err != nil {
		t.Fatal(err)
	}
	var state string
	if err = s.read.QueryRowContext(ctx, `SELECT status FROM tasks WHERE id='safe'`).Scan(&state); err != nil || state != "queued" {
		t.Fatalf("safe status=%q err=%v", state, err)
	}
	if err = s.read.QueryRowContext(ctx, `SELECT status FROM tasks WHERE id='external'`).Scan(&state); err != nil || state != "partial_uncertain" {
		t.Fatalf("external status=%q err=%v", state, err)
	}
	if err = s.read.QueryRowContext(ctx, `SELECT status FROM task_deliveries WHERE id='d-external'`).Scan(&state); err != nil || state != "uncertain" {
		t.Fatalf("delivery status=%q err=%v", state, err)
	}
	task, err := s.ClaimNext(ctx, 100)
	if err != nil || task.ID != "safe" {
		t.Fatalf("claim=%+v err=%v", task, err)
	}
	if _, err = s.ClaimNext(ctx, 100); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("uncertain was claimed: %v", err)
	}
}

func TestQueueDoesNotClaimUnknownFailedOrEmptyTargets(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, status := range []string{"uncertain", "running", "failed", "succeeded", "unknown"} {
		_, _, err = s.CreateTask(ctx, Task{ID: status, DedupeKey: status, Fingerprint: "fp", Site: "s", Account: "a", ContentID: status, PayloadJSON: "{}"}, []Delivery{{ID: "d-" + status, TargetType: "telegram", TargetKey: "x"}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.write.ExecContext(ctx, `UPDATE task_deliveries SET status=? WHERE id=?`, status, "d-"+status); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = s.ClaimNext(ctx, 100); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("unsafe task claimed: %v", err)
	}
}

func TestRecoveryDoesNotInventSuccessFromInconsistentStatus(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	_, _, err = s.CreateTask(ctx, Task{ID: "t", DedupeKey: "t", Fingerprint: "fp", Site: "s", Account: "a", ContentID: "t", PayloadJSON: "{}"}, []Delivery{{ID: "d", TargetType: "telegram", TargetKey: "x"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.write.ExecContext(ctx, `UPDATE tasks SET status='running'; UPDATE task_deliveries SET status='succeeded'`); err != nil {
		t.Fatal(err)
	}
	if err = s.RecoverRunning(ctx, 100); err != nil {
		t.Fatal(err)
	}
	var state string
	if err = s.read.QueryRowContext(ctx, `SELECT status FROM tasks WHERE id='t'`).Scan(&state); err != nil || state != "partial_uncertain" {
		t.Fatalf("status=%q err=%v", state, err)
	}
}
