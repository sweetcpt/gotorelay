package worker

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"gotobot/internal/media/processrun"
	"gotobot/internal/scheduler/tasks"
)

func TestWorkerPersistsObservedProcessFailure(t *testing.T) {
	if os.Getenv("GOTOBOT_WORKER_EVIDENCE_HELPER") == "1" {
		os.Stderr.WriteString("HTTP Error 429: https://example.invalid/?token=unsafe-evidence")
		os.Exit(17)
	}
	path := filepath.Join(t.TempDir(), "tasks.json")
	ledger, err := tasks.NewLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	task := tasks.Task{ID: "test-command", Kind: tasks.KindGet, Status: tasks.StatusDownloading, RetryCount: 2}
	initial, _, err := ledger.CreateOrGet(tasks.RecordForTask(task, "test", true))
	if err != nil {
		t.Fatal(err)
	}
	w := &Worker{ledger: ledger}
	delivery := &tasks.Delivery{TargetID: "demo", Platform: tasks.PlatformBilibili, Attempts: 2}
	ctx := w.observeExecution(context.Background(), &task, "delivery", delivery)
	result, err := processrun.RunWithOptions(ctx, processrun.Options{
		Env: append(os.Environ(), "GOTOBOT_WORKER_EVIDENCE_HELPER=1"),
	}, os.Args[0], "-test.run=^TestWorkerPersistsObservedProcessFailure$")
	if err == nil || result.ExitCode != 17 {
		t.Fatalf("unexpected child result: %d, %v", result.ExitCode, err)
	}
	recorded, ok := ledger.Get(task.ID)
	if !ok || len(recorded.ExecutionSteps) != 1 || recorded.Status != initial.Status || !recorded.UpdatedAt.Equal(initial.UpdatedAt) {
		t.Fatalf("evidence changed task state: %+v", recorded)
	}
	if err := w.recordTask(task, nil); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("unsafe-evidence")) {
		t.Fatal("ledger retained raw process output")
	}
	reopened, err := tasks.NewLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	record, ok := reopened.Get(task.ID)
	if !ok || len(record.ExecutionSteps) != 1 || record.Status != initial.Status {
		t.Fatalf("evidence must survive worker update and reopen: %+v", record)
	}
	step := record.ExecutionSteps[0]
	if step.TargetID != "demo" || step.TargetTry != 2 || step.Retry != 2 || step.ExitCode != 17 || step.Stderr != "HTTP 429" {
		t.Fatalf("unexpected process record: %+v", step)
	}
}
