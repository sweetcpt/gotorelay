package ops

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gotobot/internal/scheduler/tasks"
)

// recordingCanceler delegates to the ledger so the test exercises the real
// cancel semantics, and records the call to prove routing reached the service.
type recordingCanceler struct {
	ledger *tasks.Ledger
	calls  int
}

func (c *recordingCanceler) CancelTask(_ context.Context, id string) (tasks.Record, error) {
	c.calls++
	return c.ledger.Cancel(id, time.Now().UTC())
}

func seedCancelableTask(t *testing.T, ledger *tasks.Ledger, id string) {
	t.Helper()
	task := tasks.Task{
		ID:     id,
		Kind:   tasks.KindGet,
		URL:    "https://example.test/" + id,
		Target: tasks.Target{Kind: tasks.PeerChannel, ID: 1},
	}
	if _, _, err := ledger.CreateOrGet(tasks.RecordForTask(task, "telegram", true)); err != nil {
		t.Fatal(err)
	}
}

// TestDashboardCancelRouteIsReachable is the P0-1 regression: the browser posts
// to /api/tasks/{id}/cancel on the dashboard listener, which used to answer 404
// because only /retry was routed there.
func TestDashboardCancelRouteIsReachable(t *testing.T) {
	dashboard, manager, ledger, _, mux := newAdminDashboard(t)
	canceler := &recordingCanceler{ledger: ledger}
	dashboard.SetTaskCanceler(canceler)
	seedCancelableTask(t, ledger, "cancel-from-panel")

	cookie := csrfCookie(t, mux)
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPost, "/api/tasks/cancel-from-panel/cancel", nil, cookie))
	if res.Code != http.StatusOK {
		t.Fatalf("cancel status = %d, want 200 (body=%s)", res.Code, res.Body.String())
	}
	if canceler.calls != 1 {
		t.Fatalf("canceler calls = %d, want 1", canceler.calls)
	}
	record, _ := ledger.Get("cancel-from-panel")
	if record.Status != tasks.StatusCanceled {
		t.Fatalf("status = %q, want canceled", record.Status)
	}

	var view map[string]any
	if err := json.Unmarshal(res.Body.Bytes(), &view); err != nil {
		t.Fatalf("response is not JSON: %v", err)
	}
	if view["id"] != "cancel-from-panel" {
		t.Fatalf("response id = %v", view["id"])
	}

	found := false
	for _, entry := range manager.Audit() {
		if entry.Action == "task.cancel" && entry.Subject == "cancel-from-panel" {
			found = true
		}
	}
	if !found {
		t.Fatal("a cancel must leave an audit entry")
	}
}

func TestDashboardCancelRequiresCSRFAndSameOrigin(t *testing.T) {
	dashboard, _, ledger, _, mux := newAdminDashboard(t)
	dashboard.SetTaskCanceler(&recordingCanceler{ledger: ledger})
	seedCancelableTask(t, ledger, "csrf-guarded")

	// No CSRF cookie/header at all.
	res := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "https://ops.example.test/api/tasks/csrf-guarded/cancel", nil)
	req.Host = "ops.example.test"
	req.Header.Set("Origin", "https://ops.example.test")
	mux.ServeHTTP(res, req)
	if res.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 without CSRF", res.Code)
	}
	record, _ := ledger.Get("csrf-guarded")
	if record.Status == tasks.StatusCanceled {
		t.Fatal("an unauthenticated request must not cancel anything")
	}

	// Cross-origin with a valid token.
	cookie := csrfCookie(t, mux)
	req2 := httptest.NewRequest(http.MethodPost, "https://ops.example.test/api/tasks/csrf-guarded/cancel", nil)
	req2.Host = "ops.example.test"
	req2.Header.Set("Origin", "https://evil.example.test")
	req2.Header.Set("X-CSRF-Token", cookie.Value)
	req2.AddCookie(cookie)
	res2 := httptest.NewRecorder()
	mux.ServeHTTP(res2, req2)
	if res2.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 for cross-origin write", res2.Code)
	}
}

func TestDashboardCancelErrorCodes(t *testing.T) {
	dashboard, _, ledger, _, mux := newAdminDashboard(t)
	canceler := &recordingCanceler{ledger: ledger}
	dashboard.SetTaskCanceler(canceler)
	cookie := csrfCookie(t, mux)

	// Unknown task -> 404.
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPost, "/api/tasks/no-such-task/cancel", nil, cookie))
	if res.Code != http.StatusNotFound {
		t.Fatalf("unknown task status = %d, want 404", res.Code)
	}

	// Upload in flight -> 409, and the record keeps its status.
	seedCancelableTask(t, ledger, "uploading-task")
	if _, err := ledger.Update("uploading-task", func(record *tasks.Record) {
		record.Status = tasks.StatusUploading
		record.Deliveries = []tasks.Delivery{{
			TargetID: "legacy:telegram", Required: true, Status: tasks.DeliveryUploading,
			Target: tasks.Target{Kind: tasks.PeerChannel, ID: 1},
		}}
	}); err != nil {
		t.Fatal(err)
	}
	res2 := httptest.NewRecorder()
	mux.ServeHTTP(res2, adminRequest(http.MethodPost, "/api/tasks/uploading-task/cancel", nil, cookie))
	if res2.Code != http.StatusConflict {
		t.Fatalf("in-flight upload status = %d, want 409", res2.Code)
	}

	// No canceler wired -> 503 rather than a silent 200.
	other, _, otherLedger, _, otherMux := newAdminDashboard(t)
	_ = other
	seedCancelableTask(t, otherLedger, "no-canceler")
	otherCookie := csrfCookie(t, otherMux)
	res3 := httptest.NewRecorder()
	otherMux.ServeHTTP(res3, adminRequest(http.MethodPost, "/api/tasks/no-canceler/cancel", nil, otherCookie))
	if res3.Code != http.StatusServiceUnavailable {
		t.Fatalf("missing service status = %d, want 503", res3.Code)
	}
}

// TestDashboardCancelIsNotAGet ensures the button's route cannot be triggered
// by a link or a prefetch.
func TestDashboardCancelRejectsGet(t *testing.T) {
	dashboard, _, ledger, _, mux := newAdminDashboard(t)
	dashboard.SetTaskCanceler(&recordingCanceler{ledger: ledger})
	seedCancelableTask(t, ledger, "get-guarded")
	cookie := csrfCookie(t, mux)
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodGet, "/api/tasks/get-guarded/cancel", nil, cookie))
	if res.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", res.Code)
	}
}

// TestDashboardCancelSurvivesLedgerReload makes sure the panel path and the
// worker agree on the durable state.
func TestDashboardCancelSurvivesLedgerReload(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "ledger.json")
	ledger, err := tasks.NewLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	seedCancelableTask(t, ledger, "reload-check")
	if _, err := ledger.Cancel("reload-check", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	reopened, err := tasks.NewLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	record, _ := reopened.Get("reload-check")
	if record.Status != tasks.StatusCanceled {
		t.Fatalf("status = %q after reload, want canceled", record.Status)
	}
	if !strings.Contains(record.Warning, "cancel") {
		t.Fatalf("warning = %q, want a cancel reason", record.Warning)
	}
}
