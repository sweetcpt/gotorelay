package ops

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"gotobot/internal/scheduler/tasks"
)

type recordingOpenListReconciler struct {
	calls    int
	targetID string
	result   tasks.Record
	err      error
}

func (r *recordingOpenListReconciler) ReconcileOpenListTaskDelivery(_ context.Context, taskID, targetID string) (tasks.Record, error) {
	r.calls++
	r.targetID = targetID
	return r.result, r.err
}

func TestDashboardOpenListReconcileRouteIsReachable(t *testing.T) {
	dashboard, manager, ledger, _, mux := newAdminDashboard(t)
	seedCancelableTask(t, ledger, "reconcile-from-panel")
	reconciler := &recordingOpenListReconciler{}
	dashboard.SetTaskOpenListReconciler(reconciler)

	cookie := csrfCookie(t, mux)
	res := httptest.NewRecorder()
	body := []byte(`{"target_id":"ol:target"}`)
	mux.ServeHTTP(res, adminRequest(http.MethodPost, "/api/tasks/reconcile-from-panel/reconcile", body, cookie))
	if res.Code != http.StatusOK {
		t.Fatalf("reconcile status = %d, want 200 (body=%s)", res.Code, res.Body.String())
	}
	if reconciler.calls != 1 || reconciler.targetID != "ol:target" {
		t.Fatalf("reconciler calls=%d target=%q", reconciler.calls, reconciler.targetID)
	}
	found := false
	for _, entry := range manager.Audit() {
		if entry.Action == "task.reconcile.openlist" && entry.Subject == "reconcile-from-panel" {
			found = true
		}
	}
	if !found {
		t.Fatal("reconciliation must leave an audit entry")
	}
}

func TestDashboardOpenListReconcileFailureKeepsConflictStatus(t *testing.T) {
	dashboard, _, ledger, _, mux := newAdminDashboard(t)
	seedCancelableTask(t, ledger, "reconcile-conflict")
	reconciler := &recordingOpenListReconciler{err: errors.New("driver hash differs")}
	dashboard.SetTaskOpenListReconciler(reconciler)

	cookie := csrfCookie(t, mux)
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPost, "/api/tasks/reconcile-conflict/reconcile", []byte(`{}`), cookie))
	if res.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409 (body=%s)", res.Code, res.Body.String())
	}
	record, _ := ledger.Get("reconcile-conflict")
	if record.Status == tasks.StatusDone || record.UpdatedAt.IsZero() {
		t.Fatalf("failed reconciliation must not claim success: %#v", record)
	}
}
