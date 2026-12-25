package store

import (
	"context"
	"path/filepath"
	"testing"

	"gotobot/internal/scheduler/tasks"
)

// TestAppendExecutionStepPersistsInSQLiteRuntime pins the fix for the
// "task missing while recording execution evidence" error: the SQLite runtime
// ledger does not preload records into memory, so AppendExecutionStep must go
// through a transactional record update and persist the step in the payload.
func TestAppendExecutionStepPersistsInSQLiteRuntime(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "gotorelay.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ledger, err := tasks.NewSQLiteLedger(s)
	if err != nil {
		t.Fatal(err)
	}
	record := sqliteRuntimeRecord("exec-1", 0)
	if _, existing, err := ledger.CreateOrGetAndAccept(record, func(tasks.Task) error { return nil }); err != nil || existing {
		t.Fatalf("create = existing:%v err:%v", existing, err)
	}

	if err := ledger.AppendExecutionStep("exec-1", tasks.ExecutionStep{Phase: "download"}); err != nil {
		t.Fatalf("AppendExecutionStep must not fail in sqlite mode: %v", err)
	}
	got, ok := ledger.Get("exec-1")
	if !ok {
		t.Fatal("record missing after append")
	}
	if len(got.ExecutionSteps) != 1 || got.ExecutionSteps[0].Phase != "download" {
		t.Fatalf("execution step not persisted: %+v", got.ExecutionSteps)
	}

	// Rolling window stays bounded and the drop counter advances.
	for i := 0; i < tasks.MaxExecutionSteps+5; i++ {
		if err := ledger.AppendExecutionStep("exec-1", tasks.ExecutionStep{Phase: "poll", Retry: i}); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
	got, _ = ledger.Get("exec-1")
	if len(got.ExecutionSteps) != tasks.MaxExecutionSteps {
		t.Fatalf("execution steps window = %d, want %d", len(got.ExecutionSteps), tasks.MaxExecutionSteps)
	}
	if got.ExecutionStepsDropped == 0 {
		t.Fatal("dropped counter did not advance")
	}
}
