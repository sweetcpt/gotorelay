package ops

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gotobot/internal/scheduler/tasks"
)

func seedManagedTask(t *testing.T, ledger *tasks.Ledger, id string, statuses ...tasks.DeliveryStatus) {
	t.Helper()
	task := tasks.Task{
		ID:     id,
		Kind:   tasks.KindGet,
		URL:    "https://example.test/" + id,
		Target: tasks.Target{Kind: tasks.PeerChannel, ID: 1},
	}
	record := tasks.RecordForTask(task, "telegram", true)
	record.ManagedByTGBot = true
	record.ArtifactPaths = []string{"/tmp/tgbot-test/" + id + ".mp4"}
	record.Status = tasks.StatusFailed
	// RecordForTask may add a legacy delivery for the target; replace it so the
	// fixture describes exactly the deliveries this test names.
	record.Deliveries = nil
	for index, status := range statuses {
		record.Deliveries = append(record.Deliveries, tasks.Delivery{
			TargetID: "legacy:target" + string(rune('a'+index)),
			Required: index == 0,
			Status:   status,
			Target:   tasks.Target{Kind: tasks.PeerChannel, ID: int64(index + 1)},
		})
		if status == tasks.DeliveryDone || status == tasks.DeliverySuccess {
			// These positive fixtures model an observed upload; a bare Done flag is not its receipt.
			record.Deliveries[index].Attempts = 1
			record.Deliveries[index].UpdatedAt = time.Now().UTC()
		}
	}
	record.Task.Deliveries = record.Deliveries
	if _, _, err := ledger.CreateOrGet(record); err != nil {
		t.Fatal(err)
	}
}

func mediaRequest(t *testing.T, target string, body string, cookie *http.Cookie) *http.Request {
	t.Helper()
	req := adminRequest(http.MethodPost, target, []byte(body), cookie)
	return req
}

func TestReleaseRefusesWhileAnyDeliveryIsUnsettled(t *testing.T) {
	dashboard, _, ledger, _, mux := newAdminDashboard(t)
	_ = dashboard
	cookie := csrfCookie(t, mux)

	cases := []struct {
		name   string
		status tasks.DeliveryStatus
	}{
		{"pending", tasks.DeliveryPending},
		{"uploading", tasks.DeliveryUploading},
		{"uncertain", tasks.DeliveryUncertain},
		{"failed", tasks.DeliveryFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id := "release-" + tc.name
			seedManagedTask(t, ledger, id, tasks.DeliverySuccess, tc.status)
			res := httptest.NewRecorder()
			mux.ServeHTTP(res, mediaRequest(t, "/api/media/release", `{"task_id":"`+id+`","confirm":"`+id+`"}`, cookie))
			if res.Code != http.StatusConflict {
				t.Fatalf("status = %d, want 409 while a delivery is %s (body=%s)", res.Code, tc.status, res.Body.String())
			}
			record, _ := ledger.Get(id)
			if record.Status == tasks.StatusCleanupPending || !record.CleanupAfter.IsZero() {
				t.Fatal("a refused release must not make the artifact reclaimable")
			}
		})
	}
}

func TestReleaseRequiresConfirmationAndTaskId(t *testing.T) {
	_, _, ledger, _, mux := newAdminDashboard(t)
	cookie := csrfCookie(t, mux)
	seedManagedTask(t, ledger, "confirm-me", tasks.DeliverySuccess)

	res := httptest.NewRecorder()
	mux.ServeHTTP(res, mediaRequest(t, "/api/media/release", `{"task_id":"confirm-me","confirm":"wrong"}`, cookie))
	if res.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 for a mismatched confirmation", res.Code)
	}

	res2 := httptest.NewRecorder()
	mux.ServeHTTP(res2, mediaRequest(t, "/api/media/release", `{"task_id":"confirm-me"}`, cookie))
	if res2.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 without confirmation", res2.Code)
	}

	res3 := httptest.NewRecorder()
	mux.ServeHTTP(res3, mediaRequest(t, "/api/media/release", `{"confirm":"x"}`, cookie))
	if res3.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 without a task id", res3.Code)
	}
}

func TestAbandonThenReleaseMakesMediaReclaimable(t *testing.T) {
	_, manager, ledger, _, mux := newAdminDashboard(t)
	cookie := csrfCookie(t, mux)
	seedManagedTask(t, ledger, "abandon-me", tasks.DeliverySuccess, tasks.DeliveryFailed, tasks.DeliveryPending)

	// Release is refused until the unfinished targets are abandoned.
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, mediaRequest(t, "/api/media/release", `{"task_id":"abandon-me","confirm":"abandon-me"}`, cookie))
	if res.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409 before abandoning", res.Code)
	}

	for _, target := range []string{"legacy:targetb", "legacy:targetc"} {
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, mediaRequest(t, "/api/media/abandon",
			`{"task_id":"abandon-me","target_id":"`+target+`","reason":"channel retired"}`, cookie))
		if res.Code != http.StatusOK {
			t.Fatalf("abandon %s status = %d (body=%s)", target, res.Code, res.Body.String())
		}
	}

	record, _ := ledger.Get("abandon-me")
	if record.PendingDeliveryCount() != 0 || record.FailedDeliveryCount() != 0 {
		t.Fatalf("abandon did not settle the targets: pending=%d failed=%d",
			record.PendingDeliveryCount(), record.FailedDeliveryCount())
	}

	res2 := httptest.NewRecorder()
	mux.ServeHTTP(res2, mediaRequest(t, "/api/media/release", `{"task_id":"abandon-me","confirm":"abandon-me"}`, cookie))
	if res2.Code != http.StatusOK {
		t.Fatalf("release status = %d (body=%s)", res2.Code, res2.Body.String())
	}
	// The response must distinguish "approved, awaiting cleanup" from
	// "deleted", and confirm the audit entry was actually written.
	var releasePayload struct {
		Task          TaskView `json:"task"`
		AuditRecorded bool     `json:"audit_recorded"`
	}
	if err := json.Unmarshal(res2.Body.Bytes(), &releasePayload); err != nil {
		t.Fatalf("release response is not the documented envelope: %v", err)
	}
	if !releasePayload.AuditRecorded {
		t.Fatal("audit_recorded must be true on a successful release")
	}
	if releasePayload.Task.Release == nil || releasePayload.Task.Release.State != "approved_awaiting_cleanup" {
		t.Fatalf("release view = %#v, want approved_awaiting_cleanup", releasePayload.Task.Release)
	}
	released, _ := ledger.Get("abandon-me")
	if released.Status != tasks.StatusCleanupPending {
		t.Fatalf("status = %q, want cleanup_pending", released.Status)
	}
	if released.CleanupAfter.IsZero() || released.CleanupAfter.After(time.Now().UTC()) {
		t.Fatal("release must set a due cleanup deadline")
	}

	// Both actions must be auditable.
	actions := map[string]bool{}
	for _, entry := range manager.Audit() {
		actions[entry.Action] = true
	}
	if !actions["media.abandon"] || !actions["media.release"] {
		t.Fatalf("missing audit entries: %#v", actions)
	}
}

// TestAbandonResponseCarriesOperatorDecision proves the panel can show the
// durable abandon record: who, why, and when — plus the artifact evidence.
func TestAbandonResponseCarriesOperatorDecision(t *testing.T) {
	_, _, ledger, _, mux := newAdminDashboard(t)
	cookie := csrfCookie(t, mux)
	seedManagedTask(t, ledger, "evidence", tasks.DeliverySuccess, tasks.DeliveryFailed)

	res := httptest.NewRecorder()
	mux.ServeHTTP(res, mediaRequest(t, "/api/media/abandon",
		`{"task_id":"evidence","target_id":"legacy:targetb","reason":"channel retired"}`, cookie))
	if res.Code != http.StatusOK {
		t.Fatalf("abandon status = %d (body=%s)", res.Code, res.Body.String())
	}
	var payload struct {
		Task          TaskView `json:"task"`
		AuditRecorded bool     `json:"audit_recorded"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &payload); err != nil {
		t.Fatalf("abandon response is not the documented envelope: %v", err)
	}
	if !payload.AuditRecorded {
		t.Fatal("audit_recorded must be true on a successful abandon")
	}
	var abandoned *DeliveryView
	for index := range payload.Task.Deliveries {
		if payload.Task.Deliveries[index].TargetID == "legacy:targetb" {
			abandoned = &payload.Task.Deliveries[index]
		}
	}
	if abandoned == nil || abandoned.Abandon == nil {
		t.Fatalf("abandon decision missing from the delivery view: %#v", payload.Task.Deliveries)
	}
	if abandoned.Abandon.Reason != "channel retired" || abandoned.Abandon.By == "" || abandoned.Abandon.At.IsZero() {
		t.Fatalf("abandon audit view = %#v", abandoned.Abandon)
	}
	record, _ := ledger.Get("evidence")
	for _, delivery := range record.Deliveries {
		if delivery.TargetID == "legacy:targetb" && delivery.Abandon == nil {
			t.Fatal("the durable abandon record is missing from the ledger")
		}
	}
}

func TestAbandonRefusesDeliveredTarget(t *testing.T) {
	_, _, ledger, _, mux := newAdminDashboard(t)
	cookie := csrfCookie(t, mux)
	seedManagedTask(t, ledger, "already-sent", tasks.DeliverySuccess)

	res := httptest.NewRecorder()
	mux.ServeHTTP(res, mediaRequest(t, "/api/media/abandon",
		`{"task_id":"already-sent","target_id":"legacy:targeta","reason":"no longer needed"}`, cookie))
	if res.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409; abandoning a delivered target rewrites history", res.Code)
	}
}

// TestAbandonRequiresReason pins the audit requirement: an abandon without a
// reason cannot be audited, so the API refuses it before touching the ledger.
func TestAbandonRequiresReason(t *testing.T) {
	_, _, ledger, _, mux := newAdminDashboard(t)
	cookie := csrfCookie(t, mux)
	seedManagedTask(t, ledger, "needs-reason", tasks.DeliverySuccess, tasks.DeliveryFailed)

	res := httptest.NewRecorder()
	mux.ServeHTTP(res, mediaRequest(t, "/api/media/abandon",
		`{"task_id":"needs-reason","target_id":"legacy:targetb"}`, cookie))
	if res.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; an abandon without a reason is not auditable", res.Code)
	}
	record, _ := ledger.Get("needs-reason")
	if record.FailedDeliveryCount() != 1 {
		t.Fatal("a refused abandon must not change the delivery state")
	}
}

func TestReleaseRefusesUnmanagedArtifacts(t *testing.T) {
	_, _, ledger, _, mux := newAdminDashboard(t)
	cookie := csrfCookie(t, mux)
	task := tasks.Task{ID: "foreign", Kind: tasks.KindForward, URL: "https://example.test/f", Target: tasks.Target{Kind: tasks.PeerChannel, ID: 1}}
	record := tasks.RecordForTask(task, "telegram", false)
	record.ArtifactPaths = []string{"/recordings/recorder-owned.mp4"}
	record.Deliveries = []tasks.Delivery{{TargetID: "legacy:telegram", Required: true, Status: tasks.DeliverySuccess, Target: tasks.Target{Kind: tasks.PeerChannel, ID: 1}}}
	record.Task.Deliveries = record.Deliveries
	if _, _, err := ledger.CreateOrGet(record); err != nil {
		t.Fatal(err)
	}

	res := httptest.NewRecorder()
	mux.ServeHTTP(res, mediaRequest(t, "/api/media/release", `{"task_id":"foreign","confirm":"foreign"}`, cookie))
	if res.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409 for recorder-owned media", res.Code)
	}
}

func TestMediaReleaseRejectsGetAndMissingCSRF(t *testing.T) {
	_, _, ledger, _, mux := newAdminDashboard(t)
	seedManagedTask(t, ledger, "method-guard", tasks.DeliverySuccess)
	cookie := csrfCookie(t, mux)

	res := httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodGet, "/api/media/release", nil, cookie))
	if res.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", res.Code)
	}

	req := httptest.NewRequest(http.MethodPost, "https://ops.example.test/api/media/release", strings.NewReader(`{"task_id":"method-guard","confirm":"method-guard"}`))
	req.Host = "ops.example.test"
	req.Header.Set("Origin", "https://ops.example.test")
	res2 := httptest.NewRecorder()
	mux.ServeHTTP(res2, req)
	if res2.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 without CSRF", res2.Code)
	}
}

func TestDiskStatusReportsUnknownInsteadOfGuessing(t *testing.T) {
	dashboard, _, ledger, _, mux := newAdminDashboard(t)
	dashboard.SetDiskProbePath(t.TempDir())
	seedManagedTask(t, ledger, "paused-one", tasks.DeliverySuccess)
	if _, err := ledger.Update("paused-one", func(record *tasks.Record) {
		record.Status = tasks.StatusPending
		record.Warning = "磁盘空间不足(剩余 3.0 GB)，暂停新下载，稍后自动重试"
	}); err != nil {
		t.Fatal(err)
	}
	cookie := csrfCookie(t, mux)

	res := httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodGet, "/api/system/disk", nil, cookie))
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d (body=%s)", res.Code, res.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(res.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["paused_tasks"].(float64) != 1 {
		t.Fatalf("paused_tasks = %v, want 1", payload["paused_tasks"])
	}
	thresholds := payload["thresholds"].(map[string]any)
	if thresholds["pause"].(float64) != float64(int64(5)<<30) {
		t.Fatalf("pause threshold = %v", thresholds["pause"])
	}
	// Windows has no statfs: the panel must say "unknown", not 0 bytes.
	if payload["known"] == false && payload["state"] != "unknown" {
		t.Fatalf("state = %v with unknown disk", payload["state"])
	}
}
