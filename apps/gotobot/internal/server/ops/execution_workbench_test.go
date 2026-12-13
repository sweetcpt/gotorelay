package ops

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"gotobot/internal/media/processrun"
	"gotobot/internal/scheduler/tasks"
)

func TestDashboardExecutionEvidenceIsDetailOnly(t *testing.T) {
	_, _, ledger, _, mux := newAdminDashboard(t)
	task := tasks.Task{ID: "task-execution", Kind: tasks.KindGet, URL: "https://example.test/content"}
	record := tasks.RecordForTask(task, "test", true)
	record.Queue.State = tasks.QueueEnqueued
	record.Queue.EnqueuedAt = time.Now().UTC()
	if _, _, err := ledger.CreateOrGet(record); err != nil {
		t.Fatal(err)
	}
	start := time.Now().UTC()
	for range tasks.MaxExecutionSteps + 1 {
		err := ledger.AppendExecutionStep(task.ID, tasks.ExecutionStep{
			Phase: "download", Evidence: processrun.Evidence{
				Tool: "yt-dlp", Command: "yt-dlp [hidden]", StartedAt: start, EndedAt: start.Add(time.Second), Result: "exit", ExitCode: 1, Stderr: "HTTP 403",
			},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	list := httptest.NewRecorder()
	mux.ServeHTTP(list, httptest.NewRequest(http.MethodGet, "/api/tasks?queue_state=enqueued&order=updated", nil))
	var views []TaskView
	if list.Code != http.StatusOK || json.Unmarshal(list.Body.Bytes(), &views) != nil || len(views) != 1 || len(views[0].ExecutionSteps) != 0 || views[0].LastExecutionTool != "yt-dlp" {
		t.Fatalf("unexpected list: %d %s", list.Code, list.Body)
	}
	detail := httptest.NewRecorder()
	mux.ServeHTTP(detail, httptest.NewRequest(http.MethodGet, "/api/tasks/"+task.ID, nil))
	var view TaskView
	if detail.Code != http.StatusOK || json.Unmarshal(detail.Body.Bytes(), &view) != nil || len(view.ExecutionSteps) != tasks.MaxExecutionSteps || view.ExecutionStepsDropped != 1 {
		t.Fatalf("unexpected detail: %d %s", detail.Code, detail.Body)
	}
	if step := view.ExecutionSteps[0]; step.ExitCode != 1 || step.Stderr != "HTTP 403" || step.Phase != "download" {
		t.Fatalf("unexpected safe evidence: %+v", step)
	}
}

func TestDashboardReceiptRequiresObservedProof(t *testing.T) {
	receipt := tasks.Delivery{Status: tasks.DeliveryDone, ExternalID: "demo"}
	if deliveryReceiptConfirmed(receipt) {
		t.Fatal("done and a platform identifier are insufficient")
	}
	receipt.ReceiptVerifiedAt = time.Now()
	if !deliveryReceiptConfirmed(receipt) {
		t.Fatal("missing verified receipt")
	}
	receipt.Status = tasks.DeliveryUncertain
	if deliveryReceiptConfirmed(receipt) {
		t.Fatal("uncertain delivery must not appear verified")
	}
}
