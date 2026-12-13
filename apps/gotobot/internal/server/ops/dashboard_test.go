package ops

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gotobot/internal/scheduler/tasks"
)

type dashboardRetryer struct {
	calls int
	task  tasks.Task
	err   error
}

type dashboardTargetVerifier struct {
	target TelegramTarget
	err    error
}

func (v *dashboardTargetVerifier) VerifyTelegramTarget(_ context.Context, target TelegramTarget) error {
	v.target = target
	return v.err
}

func (r *dashboardRetryer) Retry(_ context.Context, task tasks.Task) error {
	r.calls++
	r.task = task
	return r.err
}

func newAdminDashboard(t *testing.T) (*Dashboard, *Manager, *tasks.Ledger, *dashboardRetryer, *http.ServeMux) {
	t.Helper()
	dir := t.TempDir()
	events, err := NewStore(filepath.Join(dir, "events.jsonl"), 10)
	if err != nil {
		t.Fatal(err)
	}
	manager, err := NewManager(filepath.Join(dir, "ops-targets.json"), filepath.Join(dir, "ops-routes.json"), filepath.Join(dir, "ops-audit.json"))
	if err != nil {
		t.Fatal(err)
	}
	ledger, err := tasks.NewLedger(filepath.Join(dir, "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	retryer := &dashboardRetryer{}
	dashboard := NewDashboard(events, "event-secret")
	dashboard.SetAdmin(manager, ledger, retryer)
	mux := http.NewServeMux()
	dashboard.Register(mux)
	return dashboard, manager, ledger, retryer, mux
}

func csrfCookie(t *testing.T, mux http.Handler) *http.Cookie {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "https://ops.example.test/", nil)
	req.Host = "ops.example.test"
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("dashboard page status = %d, body=%s", res.Code, res.Body.String())
	}
	for _, cookie := range res.Result().Cookies() {
		if cookie.Name == "ops_csrf" {
			return cookie
		}
	}
	t.Fatal("dashboard page did not issue a CSRF cookie")
	return nil
}

func adminRequest(method, target string, body []byte, cookie *http.Cookie) *http.Request {
	req := httptest.NewRequest(method, "https://ops.example.test"+target, bytes.NewReader(body))
	req.Host = "ops.example.test"
	req.Header.Set("Origin", "https://ops.example.test")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", cookie.Value)
	req.AddCookie(cookie)
	return req
}

func TestDashboardRejectsEventTokenForAdminWrite(t *testing.T) {
	_, manager, _, _, mux := newAdminDashboard(t)
	body := []byte(`{"id":"target","display_name":"Target","kind":"channel","telegram_id":1,"enabled":true}`)
	req := httptest.NewRequest(http.MethodPost, "/api/targets", bytes.NewReader(body))
	req.Header.Set("X-Ops-Token", "event-secret")
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, req)
	if res.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", res.Code, http.StatusForbidden)
	}
	if len(manager.Targets()) != 0 {
		t.Fatalf("event token created target: %#v", manager.Targets())
	}
}

func TestDashboardAllowsSameOriginCSRFTargetAndRouteCRUD(t *testing.T) {
	_, manager, _, _, mux := newAdminDashboard(t)
	cookie := csrfCookie(t, mux)
	target := []byte(`{"id":"target","display_name":"Primary","kind":"channel","telegram_id":44,"enabled":true}`)
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPost, "/api/targets", target, cookie))
	if res.Code != http.StatusCreated {
		t.Fatalf("create target = %d, body=%s", res.Code, res.Body.String())
	}

	updatedTarget := []byte(`{"display_name":"Primary updated","kind":"channel","telegram_id":44,"enabled":true}`)
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPut, "/api/targets/target", updatedTarget, cookie))
	if res.Code != http.StatusOK {
		t.Fatalf("update target = %d, body=%s", res.Code, res.Body.String())
	}

	route := []byte(`{"id":"route","name":"Artist","priority":10,"enabled":true,"match":{"account":"artist"},"destinations":[{"target_id":"target","required":true}]}`)
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPost, "/api/routes", route, cookie))
	if res.Code != http.StatusCreated {
		t.Fatalf("create route = %d, body=%s", res.Code, res.Body.String())
	}

	preview := []byte(`{"account":"artist"}`)
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPost, "/api/routes/preview", preview, cookie))
	if res.Code != http.StatusOK {
		t.Fatalf("preview route = %d, body=%s", res.Code, res.Body.String())
	}
	var previewBody Preview
	if err := json.NewDecoder(res.Body).Decode(&previewBody); err != nil {
		t.Fatal(err)
	}
	if !previewBody.Matched || previewBody.RuleID != "route" {
		t.Fatalf("preview = %#v", previewBody)
	}

	res = httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodDelete, "/api/routes/route", nil, cookie))
	if res.Code != http.StatusNoContent {
		t.Fatalf("delete route = %d, body=%s", res.Code, res.Body.String())
	}
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodDelete, "/api/targets/target", nil, cookie))
	if res.Code != http.StatusNoContent {
		t.Fatalf("delete target = %d, body=%s", res.Code, res.Body.String())
	}
	if len(manager.Targets()) != 0 || len(manager.Routes()) != 0 {
		t.Fatalf("state after CRUD targets=%#v routes=%#v", manager.Targets(), manager.Routes())
	}
}

func TestDashboardAccountsAPIRequiresCSRFAndNeverReturnsCredentialReferences(t *testing.T) {
	dashboard, _, _, _, mux := newAdminDashboard(t)
	accounts, err := NewAccountStore(filepath.Join(t.TempDir(), "ops-accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	dashboard.SetAccountStore(accounts)
	cookie := csrfCookie(t, mux)

	account := []byte(`{"id":"bili-main","platform":"bilibili","display_name":"Bilibili Main","purpose":"upload","enabled":true,"status":"ready"}`)
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPost, "/api/accounts", account, cookie))
	if res.Code != http.StatusCreated {
		t.Fatalf("create account = %d, body=%s", res.Code, res.Body.String())
	}

	res = httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/api/accounts", nil))
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "bili-main") {
		t.Fatalf("list accounts = %d, body=%s", res.Code, res.Body.String())
	}
	for _, forbidden := range []string{"credential_ref", "cookie", "token"} {
		if strings.Contains(strings.ToLower(res.Body.String()), forbidden) {
			t.Fatalf("account API exposed %q: %s", forbidden, res.Body.String())
		}
	}

	// A target is only an address until the bot proves it can post there. The
	// separate no-media verification call is the authority to enable it.
	target := []byte(`{"id":"tg-main","chat_id":1001,"display_name":"≒JOY 录播频道","enabled":true}`)
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPost, "/api/accounts/targets", target, cookie))
	if res.Code != http.StatusCreated {
		t.Fatalf("create target = %d, body=%s", res.Code, res.Body.String())
	}
	if !strings.Contains(res.Body.String(), `"verification":"pending_verification"`) || !strings.Contains(res.Body.String(), `"enabled":false`) {
		t.Fatalf("new target must stay pending and disabled: %s", res.Body.String())
	}
	if !strings.Contains(res.Body.String(), "≒JOY 录播频道") {
		t.Fatalf("display name was not stored: %s", res.Body.String())
	}
}

func TestTargetRegistrationStillRequiresAdminWrite(t *testing.T) {
	// Removing the verification stub must not weaken the actual auth gate.
	_, _, _, _, mux := newAdminDashboard(t)
	target := []byte(`{"id":"tg-evil","chat_id":9,"display_name":"x","enabled":true}`)

	res := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/accounts/targets", bytes.NewReader(target))
	req.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(res, req)

	if res.Code == http.StatusCreated {
		t.Fatalf("unauthenticated target registration was accepted: %s", res.Body.String())
	}
}

func TestDashboardAccountsPageSeparatesAccountsFromDelivery(t *testing.T) {
	dashboard, _, _, _, mux := newAdminDashboard(t)
	accounts, err := NewAccountStore(filepath.Join(t.TempDir(), "ops-accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	dashboard.SetAccountStore(accounts)
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/accounts", nil))
	if res.Code != http.StatusOK {
		t.Fatalf("accounts page = %d, body=%s", res.Code, res.Body.String())
	}
	body := res.Body.String()
	for _, label := range []string{"Cookie 管理", "采集 / 下载 Cookie 账号", "网站", "全部站点", "用途", "Bilibili / AcFun 投稿账号（Y2A）", "Instagram", "TikTok", "Bilibili", "AcFun", "MissAV"} {
		if !strings.Contains(body, label) {
			t.Fatalf("accounts page missing %q: %s", label, body)
		}
	}
	for _, legacy := range []string{"账号库", "下载账号可轮换", "登记新账号", "失败与提醒"} {
		if strings.Contains(body, legacy) {
			t.Fatalf("legacy account library remains on Cookie page: %q", legacy)
		}
	}
	if strings.Contains(body, "{path:'/p3', label:'P3 统一交付'") || strings.Contains(body, "{path:'/targets', label:'Telegram 目标'") {
		t.Fatalf("legacy setting pages remain in main navigation: %s", body)
	}
}

func TestDashboardAccountsFailuresAPIOnlyReturnsSafeFailureFields(t *testing.T) {
	dashboard, _, _, _, mux := newAdminDashboard(t)
	accounts, err := NewAccountStore(filepath.Join(t.TempDir(), "ops-accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := accounts.UpsertAccount(Account{ID: "bili-main", Platform: PlatformBilibili, DisplayName: "Bili Main", Purpose: AccountPurposeUpload, Enabled: true, Status: AccountReady}); err != nil {
		t.Fatal(err)
	}
	if err := accounts.RecordFixedUploadFailure("room_demo_28", PlatformBilibili, "bili-main", "upload", "upload_failed", time.Date(2026, 7, 19, 12, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	dashboard.SetAccountStore(accounts)

	res := httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/api/accounts/failures", nil))
	if res.Code != http.StatusOK {
		t.Fatalf("list failures = %d, body=%s", res.Code, res.Body.String())
	}
	for _, required := range []string{"room_demo_28", "upload_failed", "pending"} {
		if !strings.Contains(res.Body.String(), required) {
			t.Fatalf("failure API missing %q: %s", required, res.Body.String())
		}
	}
	for _, forbidden := range []string{"cookie", "token", "credential_ref", "media_path", "filename"} {
		if strings.Contains(strings.ToLower(res.Body.String()), forbidden) {
			t.Fatalf("failure API exposed %q: %s", forbidden, res.Body.String())
		}
	}
}

func TestDashboardAccountsRecoveryRequiresCSRF(t *testing.T) {
	dashboard, _, _, _, mux := newAdminDashboard(t)
	accounts, err := NewAccountStore(filepath.Join(t.TempDir(), "ops-accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := accounts.UpsertAccount(Account{ID: "x-main", Platform: PlatformX, DisplayName: "X Main", Purpose: AccountPurposeDownload, Enabled: true, Status: AccountReady}); err != nil {
		t.Fatal(err)
	}
	if _, err := accounts.RecordDownloadFailure("x-main", "rate_limited", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	dashboard.SetAccountStore(accounts)
	cookie := csrfCookie(t, mux)

	res := httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPut, "/api/accounts/x-main/recover", []byte(`{}`), cookie))
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"status":"ready"`) {
		t.Fatalf("recover account = %d, body=%s", res.Code, res.Body.String())
	}
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequest(http.MethodPut, "/api/accounts/x-main/recover", nil))
	if res.Code != http.StatusForbidden {
		t.Fatalf("recovery without CSRF = %d, body=%s", res.Code, res.Body.String())
	}
}

func TestDashboardAccountCookieImportRequiresCSRFAndNeverEchoesContent(t *testing.T) {
	dashboard, _, _, _, mux := newAdminDashboard(t)
	accounts, err := NewAccountStoreWithCredentials(filepath.Join(t.TempDir(), "ops-accounts.json"), filepath.Join(t.TempDir(), "credentials"))
	if err != nil {
		t.Fatal(err)
	}
	if err := accounts.UpsertAccount(Account{ID: "bili-main", Platform: PlatformBilibili, DisplayName: "Bili Main", Purpose: AccountPurposeUpload, Enabled: true, Status: AccountUnavailable}); err != nil {
		t.Fatal(err)
	}
	dashboard.SetAccountStore(accounts)
	cookie := csrfCookie(t, mux)
	secret := []byte(`{"cookie_info":{"cookies":[]},"sso":[],"token_info":{"access_token":"test-only-access-token","expires_in":3600,"mid":12345,"refresh_token":"test-only-refresh-token"}}`)
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPost, "/api/accounts/bili-main/cookie", secret, cookie))
	if res.Code != http.StatusOK || strings.Contains(res.Body.String(), "test-only-access-token") || strings.Contains(res.Body.String(), "test-only-refresh-token") || strings.Contains(res.Body.String(), "credential_ref") || !strings.Contains(res.Body.String(), `"credential_present":true`) {
		t.Fatalf("cookie import = %d, body=%s", res.Code, res.Body.String())
	}
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequest(http.MethodPost, "/api/accounts/bili-main/cookie", bytes.NewReader(secret)))
	if res.Code != http.StatusForbidden {
		t.Fatalf("cookie import without CSRF = %d, body=%s", res.Code, res.Body.String())
	}
}

func TestDashboardAccountsAPIOnlyRequiresAccountStore(t *testing.T) {
	events, err := NewStore(filepath.Join(t.TempDir(), "events.jsonl"), 10)
	if err != nil {
		t.Fatal(err)
	}
	accounts, err := NewAccountStore(filepath.Join(t.TempDir(), "ops-accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	dashboard := NewDashboard(events, "")
	dashboard.SetAccountStore(accounts)
	mux := http.NewServeMux()
	dashboard.Register(mux)
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/api/accounts", nil))
	if res.Code != http.StatusOK || strings.TrimSpace(res.Body.String()) != "[]" {
		t.Fatalf("standalone account list = %d, body=%s", res.Code, res.Body.String())
	}
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/api/accounts/failures", nil))
	if res.Code != http.StatusOK || strings.TrimSpace(res.Body.String()) != "[]" {
		t.Fatalf("standalone failure list = %d, body=%s", res.Code, res.Body.String())
	}
}

func TestDashboardTelegramTargetVerificationUsesInjectedNoMediaSender(t *testing.T) {
	dashboard, _, _, _, mux := newAdminDashboard(t)
	accounts, err := NewAccountStore(filepath.Join(t.TempDir(), "ops-accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := accounts.UpsertTelegramTarget(TelegramTarget{ID: "tg-main", ChatID: 1001, DisplayName: "Primary", Verification: TargetPending}); err != nil {
		t.Fatal(err)
	}
	verifier := &dashboardTargetVerifier{}
	dashboard.SetAccountStore(accounts)
	dashboard.SetTelegramTargetVerifier(verifier)
	cookie := csrfCookie(t, mux)
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPost, "/api/accounts/targets/tg-main/verify", []byte(`{}`), cookie))
	if res.Code != http.StatusOK || verifier.target.ID != "tg-main" || !strings.Contains(res.Body.String(), `"verification":"verified"`) || !strings.Contains(res.Body.String(), `"enabled":true`) {
		t.Fatalf("verify target = %d, sender=%#v, body=%s", res.Code, verifier.target, res.Body.String())
	}
}

func TestDashboardTelegramVerificationFailurePersistsDisabledState(t *testing.T) {
	dashboard, _, _, _, mux := newAdminDashboard(t)
	path := filepath.Join(t.TempDir(), "targets.json")
	store, err := NewAccountStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertTelegramTarget(TelegramTarget{ID: "target-err", ChatID: 1002, DisplayName: "Isolated", Verification: TargetPending}); err != nil {
		t.Fatal(err)
	}
	dashboard.SetAccountStore(store)
	dashboard.SetTelegramTargetVerifier(&dashboardTargetVerifier{err: errors.New("verification sender rejected target")})
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPost, "/api/accounts/targets/target-err/verify", []byte(`{}`), csrfCookie(t, mux)))
	if res.Code != http.StatusBadGateway {
		t.Fatalf("verify failure status=%d", res.Code)
	}
	loaded, err := NewAccountStore(path)
	if err != nil {
		t.Fatal(err)
	}
	target := findTelegramTarget(loaded.TelegramTargets(), "target-err")
	if target.Verification != TargetFailed || target.Enabled || target.LastFailure == "" {
		t.Fatalf("failed verification was not persisted: %+v", target)
	}
}

func TestDashboardRetryEnqueueFailureRestoresWholeLedgerRecord(t *testing.T) {
	_, _, ledger, retryer, mux := newAdminDashboard(t)
	target := tasks.Target{Kind: tasks.PeerChannel, ID: 444}
	task := tasks.Task{ID: "retry-fail-queue", Kind: tasks.KindGet, Target: target, URL: "https://example.test/retry", Deliveries: []tasks.Delivery{{TargetID: "target", Target: target, Required: true, Status: tasks.DeliveryFailed, Error: "prior upload failure"}}}
	if _, _, err := ledger.CreateOrGet(tasks.RecordForTask(task, "telegram", true)); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Update(task.ID, func(r *tasks.Record) {
		r.Status = tasks.StatusFailed
		r.Error = "prior upload failure"
		r.Deliveries[0].Status = tasks.DeliveryFailed
		r.Deliveries[0].Error = "prior upload failure"
		r.ArtifactPaths = []string{"/tmp/retained.mp4"}
		r.CleanupAfter = time.Now().UTC().Add(time.Hour)
	}); err != nil {
		t.Fatal(err)
	}
	before, _ := ledger.Get(task.ID)
	retryer.err = errors.New("queue unavailable")
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPost, "/api/tasks/"+task.ID+"/retry", nil, csrfCookie(t, mux)))
	if res.Code != http.StatusInternalServerError {
		t.Fatalf("retry response = %d: %s", res.Code, res.Body.String())
	}
	after, _ := ledger.Get(task.ID)
	if after.Status != before.Status || after.RetryCount != before.RetryCount || after.Error != before.Error || len(after.Deliveries) != 1 || after.Deliveries[0].Status != before.Deliveries[0].Status || after.Deliveries[0].Error != before.Deliveries[0].Error {
		t.Fatalf("enqueue failure altered durable retry state: before=%+v after=%+v", before, after)
	}
}

func TestDashboardActiveTaskQuickFilter(t *testing.T) {
	_, _, ledger, _, mux := newAdminDashboard(t)
	for _, sample := range []struct {
		id     string
		status tasks.Status
	}{
		{"active-pending", tasks.StatusPending},
		{"active-downloading", tasks.StatusDownloading},
		{"active-uploading", tasks.StatusUploading},
		{"inactive-failed", tasks.StatusFailed},
		{"inactive-done", tasks.StatusDone},
	} {
		record := tasks.RecordForTask(tasks.Task{ID: sample.id, Kind: tasks.KindGet, Target: tasks.Target{Kind: tasks.PeerChannel, ID: 5}, Source: tasks.RouteSource{Site: "example.test", ContentID: sample.id}}, "test", true)
		record.DedupeKey = sample.id
		if _, _, err := ledger.CreateOrGet(record); err != nil {
			t.Fatal(err)
		}
		if _, err := ledger.Update(sample.id, func(r *tasks.Record) { r.Status = sample.status }); err != nil {
			t.Fatal(err)
		}
	}
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/api/tasks?active_only=true", nil))
	if res.Code != http.StatusOK {
		t.Fatalf("active task filter status %d: %s", res.Code, res.Body.String())
	}
	var result []TaskView
	if err := json.NewDecoder(res.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	if len(result) != 3 {
		t.Fatalf("expected 3 active tasks, got %+v", result)
	}
	for _, task := range result {
		if task.Status != tasks.StatusPending && task.Status != tasks.StatusDownloading && task.Status != tasks.StatusUploading {
			t.Fatalf("inactive task included: %+v", task)
		}
	}
}

func TestDashboardFiltersAndRetriesRetainedTaskWithoutPaths(t *testing.T) {
	_, manager, ledger, retryer, mux := newAdminDashboard(t)
	artifact := `C:\private\clips\video.mp4`
	target := tasks.Target{Kind: tasks.PeerChannel, ID: 44, Title: "Route target"}
	task := tasks.Task{
		ID:         "retry-task",
		Kind:       tasks.KindGet,
		Target:     target,
		Source:     tasks.RouteSource{Site: "example.test", Account: "artist", ContentID: "video-1"},
		MediaPaths: []string{artifact},
		Deliveries: []tasks.Delivery{{TargetID: "route-target", DisplayName: "Route target", Target: target, Required: true, Status: tasks.DeliveryFailed, Error: "open " + artifact}},
	}
	if _, _, err := ledger.CreateOrGet(tasks.RecordForTask(task, "telegram", true)); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Update(task.ID, func(record *tasks.Record) {
		record.Status = tasks.StatusFailed
		record.Error = "open " + artifact
		record.ArtifactPaths = []string{artifact}
		record.CleanupAfter = time.Now().UTC().Add(time.Hour)
		record.Deliveries[0].Status = tasks.DeliveryFailed
		record.Deliveries[0].Error = "open " + artifact
	}); err != nil {
		t.Fatal(err)
	}

	query := url.Values{
		"status":      {"failed"},
		"source":      {"artist"},
		"target":      {"route-target"},
		"q":           {"retry-task"},
		"retryable":   {"true"},
		"failed_only": {"true"},
	}
	req := httptest.NewRequest(http.MethodGet, "/api/tasks?"+query.Encode(), nil)
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("list tasks = %d, body=%s", res.Code, res.Body.String())
	}
	if bytes.Contains(res.Body.Bytes(), []byte(artifact)) {
		t.Fatalf("ops task list leaked local path: %s", res.Body.String())
	}
	var listed []TaskView
	if err := json.NewDecoder(res.Body).Decode(&listed); err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || !listed[0].Retryable || listed[0].Source.Account != "artist" {
		t.Fatalf("listed tasks = %#v", listed)
	}
	if !listed[0].MediaRetained || listed[0].CleanupAt.IsZero() {
		t.Fatalf("task retention summary missing: %#v", listed[0])
	}

	cookie := csrfCookie(t, mux)
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPost, "/api/tasks/retry-task/retry", nil, cookie))
	if res.Code != http.StatusAccepted {
		t.Fatalf("retry status = %d, body=%s", res.Code, res.Body.String())
	}
	if retryer.calls != 1 || len(retryer.task.MediaPaths) != 1 || retryer.task.Deliveries[0].Status != tasks.DeliveryPending {
		t.Fatalf("retry task = %#v, calls=%d", retryer.task, retryer.calls)
	}
	if len(manager.Audit()) == 0 {
		t.Fatal("retry action was not audited")
	}
}

func TestDashboardEventsRedactPathsAndMedia(t *testing.T) {
	dashboard, _, _, _, mux := newAdminDashboard(t)
	path := `C:\private\recordings\secret.mp4`
	if err := dashboard.store.Add(Event{Source: "worker", Subject: "task-1", Stage: "telegram", Status: "failed", Media: path, Message: "open " + path}); err != nil {
		t.Fatal(err)
	}
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/api/events", nil))
	if res.Code != http.StatusOK || strings.Contains(res.Body.String(), path) || strings.Contains(res.Body.String(), `"media"`) || !strings.Contains(res.Body.String(), "[本地路径已隐藏]") {
		t.Fatalf("safe events = %d, body=%s", res.Code, res.Body.String())
	}
}

func TestDashboardPageHasNamedViewsAndNoUnsafeHTMLInjection(t *testing.T) {
	dashboard, _, _, _, mux := newAdminDashboard(t)
	_ = dashboard
	for _, path := range []string{"/", "/tasks", "/sources", "/sources/showroom", "/sources/streamlink", "/delivery", "/history"} {
		req := httptest.NewRequest(http.MethodGet, "https://ops.example.test"+path, nil)
		req.Host = "ops.example.test"
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, req)
		if res.Code != http.StatusOK {
			t.Fatalf("page %s status = %d", path, res.Code)
		}
		if path != "/" && path != "/sources/showroom" {
			continue
		}
		body := res.Body.String()
		for _, label := range []string{"运行工作台", "任务中心", "录制记录", "内容来源", "人物", "交付管理", "通知中心", "历史记录", "平台连接", "账号管理", "系统状态"} {
			if !strings.Contains(body, label) {
				t.Fatalf("dashboard missing view label %q", label)
			}
		}
		if strings.Contains(body, "innerHTML") || !strings.Contains(body, "textContent") {
			t.Fatalf("dashboard renderer is not safe DOM text rendering: %s", body)
		}
	}
}

func TestDashboardPageEmbedsXRendererInsideMainScript(t *testing.T) {
	dashboard, _, _, _, mux := newAdminDashboard(t)
	_ = dashboard
	res := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "https://ops.example.test/sources/x", nil)
	req.Host = "ops.example.test"
	mux.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("X page status = %d, body=%s", res.Code, res.Body.String())
	}
	body := res.Body.String()
	renderer := strings.Index(body, "async function renderXSource")
	scriptEnd := strings.Index(body, "</script>")
	htmlEnd := strings.Index(body, "</html>")
	if renderer < 0 || scriptEnd < 0 || htmlEnd < 0 {
		t.Fatalf("X renderer or document boundary missing: renderer=%d scriptEnd=%d htmlEnd=%d", renderer, scriptEnd, htmlEnd)
	}
	if renderer > scriptEnd || renderer > htmlEnd {
		t.Fatalf("X renderer is outside the executable document script: renderer=%d scriptEnd=%d htmlEnd=%d", renderer, scriptEnd, htmlEnd)
	}
	iife := strings.Index(body, ";\n(function () {")
	if iife < 0 || iife > renderer {
		t.Fatalf("X renderer is not inside the main IIFE: iife=%d renderer=%d", iife, renderer)
	}
}

func TestShowroomDashboardReadOnlySafeOverview(t *testing.T) {
	dashboard, _, _, _, mux := newAdminDashboard(t)
	path := writeShowroomFixture(t, `{"schema_version":1,"updated_at":"2026-07-19T12:00:00Z","today":{"date":"2026-07-19","timezone":"Asia/Singapore","coverage":"complete","downloaded":2,"failed":1},"rooms":[{"room_key":"room_demo_28","display_name":"Demo","state":"idle","last_download_at":"2026-07-19T11:55:00Z","last_result":"downloaded","path":"C:/secret.mp4","filename":"secret-name.mp4","token":"secret-token","cookie":"secret-cookie","raw_error":"secret-error","downloads":[{"finished_at":"2026-07-19T11:55:00Z","result":"downloaded","path":"C:/nested-secret.mp4","filename":"nested-secret-name.mp4"}],"events":[{"at":"2026-07-19T11:54:00Z","kind":"recording_started","token":"nested-secret-token"},{"at":"2026-07-19T11:53:00Z","kind":"private-secret-kind"}]},{"room_key":"rt_idle","display_name":"Idle Room","state":"idle"}],"recent_downloads":[{"room_key":"room_demo_28","finished_at":"2026-07-19T11:55:00Z","result":"downloaded","url":"https://secret-url"}]}`)
	dashboard.SetShowroomReader(NewShowroomReader(path, func() time.Time { return time.Date(2026, 7, 19, 12, 0, 0, 0, time.UTC) }))

	res := httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/api/showroom/overview", nil))
	if res.Code != http.StatusOK {
		t.Fatalf("showroom overview GET = %d, body=%s", res.Code, res.Body.String())
	}
	for _, secret := range []string{"secret.mp4", "secret-name.mp4", "secret-token", "secret-cookie", "secret-error", "secret-url"} {
		if strings.Contains(res.Body.String(), secret) {
			t.Fatalf("showroom overview leaked sensitive field %q: %s", secret, res.Body.String())
		}
	}
	var overview ShowroomOverview
	if err := json.NewDecoder(res.Body).Decode(&overview); err != nil {
		t.Fatal(err)
	}
	if overview.Status != "ready" || overview.Today.Downloaded != 2 || len(overview.Rooms) != 2 {
		t.Fatalf("showroom overview = %#v", overview)
	}
	if overview.Rooms[0].RoomKey != "room_demo_28" || overview.Rooms[0].LastResult != "downloaded" || overview.Rooms[1].RoomKey != "rt_idle" || overview.Rooms[1].State != "idle" {
		t.Fatalf("showroom rooms = %#v", overview.Rooms)
	}
	if len(overview.Rooms[0].Downloads) != 1 || overview.Rooms[0].Downloads[0].Result != "downloaded" || overview.Rooms[0].Downloads[0].FinishedAt.IsZero() {
		t.Fatalf("showroom downloads = %#v", overview.Rooms[0].Downloads)
	}
	if len(overview.Rooms[0].Events) != 1 || overview.Rooms[0].Events[0].Kind != "recording_started" || overview.Rooms[0].Events[0].At.IsZero() {
		t.Fatalf("showroom events = %#v", overview.Rooms[0].Events)
	}
	if !overview.Rooms[1].LastDownloadAt.IsZero() || overview.Rooms[1].LastResult != "" {
		t.Fatalf("idle room leaked zero/download data = %#v", overview.Rooms[1])
	}

	page := httptest.NewRecorder()
	mux.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/sources/showroom", nil))
	if page.Code != http.StatusOK {
		t.Fatalf("showroom page GET = %d, body=%s", page.Code, page.Body.String())
	}
	body := page.Body.String()
	if !strings.Contains(body, "showroom-card") {
		t.Fatalf("showroom page missing room card marker: %s", body)
	}
	for _, marker := range []string{"showroom-room-details", "下载记录", "运行日志"} {
		if !strings.Contains(body, marker) {
			t.Fatalf("showroom page missing expandable room detail marker %q: %s", marker, body)
		}
	}
	if !strings.Contains(body, "—") || strings.Contains(body, "1/1/1") {
		t.Fatalf("showroom page renders invalid unavailable date: %s", body)
	}

	res = httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequest(http.MethodPost, "/api/showroom/overview", strings.NewReader(`{}`)))
	if res.Code != http.StatusMethodNotAllowed {
		t.Fatalf("showroom overview POST = %d, want %d", res.Code, http.StatusMethodNotAllowed)
	}
}

func TestShowroomDashboardRoomDownloadCountUsesRoomDownloads(t *testing.T) {
	if !strings.Contains(dashboardPageEnd, "room.downloads") {
		t.Fatal("showroom renderer does not reference per-room downloads")
	}
	if strings.Contains(dashboardPageEnd, "recent.filter(function(item) { return item.room_key === room.room_key; }).length") {
		t.Fatal("showroom renderer still counts room downloads from recent records")
	}
}

func TestDashboardRoomRuleWarningUsesCaseInsensitiveRoomKeys(t *testing.T) {
	for _, marker := range []string{"String(rule.room_key||'').trim().toLowerCase()", "String(room.room_key||'').trim().toLowerCase()"} {
		if !strings.Contains(dashboardPageEnd, marker) {
			t.Fatalf("dashboard room-rule warning is missing normalized key comparison %q", marker)
		}
	}
}

func TestForwardTaskShowsExplicitSourceInPanel(t *testing.T) {
	// A forward task has no URL, so without explicit source metadata the panel
	// rendered every Showroom recording as "未知来源".
	task := tasks.Task{
		ID:         "showroom-1",
		Kind:       tasks.KindForward,
		Target:     tasks.Target{Kind: tasks.PeerChannel, Username: "ikonoijoy_showroom", ID: 1},
		MediaPaths: []string{"/opt/showroom-recorder/config/videos/ROOM_DEMO_18_20260726_224905.mp4"},
		Source: tasks.RouteSource{
			Site:      "showroom",
			Account:   "ROOM_DEMO_18",
			ContentID: "20260726_224905",
		},
	}
	view := makeTaskView(tasks.RecordForTask(task, "forward", false), time.Now().UTC())

	if view.Source.Site != "showroom" {
		t.Fatalf("source site = %q, want showroom", view.Source.Site)
	}
	if view.Source.Account != "room_demo_18" {
		t.Fatalf("source account = %q, want the normalised room key", view.Source.Account)
	}
	if view.Source.ContentID != "20260726_224905" {
		t.Fatalf("source content id = %q", view.Source.ContentID)
	}
	if len(view.Deliveries) != 1 || view.Deliveries[0].DisplayName != "@ikonoijoy_showroom" {
		t.Fatalf("delivery display name = %#v", view.Deliveries)
	}
}

func TestForwardTaskWithoutSourceStaysUnknown(t *testing.T) {
	// Documents the old behaviour so a regression is visible.
	task := tasks.Task{
		ID:         "showroom-2",
		Kind:       tasks.KindForward,
		Target:     tasks.Target{Kind: tasks.PeerChannel, ID: 1},
		MediaPaths: []string{"/opt/showroom-recorder/config/videos/x.mp4"},
	}
	view := makeTaskView(tasks.RecordForTask(task, "forward", false), time.Now().UTC())
	if view.Source.Site != "" {
		t.Fatalf("expected an empty site without explicit source, got %q", view.Source.Site)
	}
}

func TestDashboardPeopleCRUDPersistsStableBindingsAndLegacyProjection(t *testing.T) {
	dashboard, _, _, _, mux := newAdminDashboard(t)
	path := filepath.Join(t.TempDir(), "idol-monitor.yaml")
	if err := os.WriteFile(path, []byte("targets: []\ntgbot:\n  token: SECRET\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := NewSourcesTargetsStore(path)
	if err != nil {
		t.Fatal(err)
	}
	dashboard.SetSourcesTargetsStore(store)
	cookie := csrfCookie(t, mux)
	body := []byte(`{"id":"person-sample","display_name":"Sample Creator","enabled":true,"bindings":[{"id":"binding-x-sample","platform":"x","account_id":"x-user-123","handle":"sample_creator_","enabled":true},{"id":"binding-youtube-sample","platform":"youtube","account_id":"UC123","handle":"@sample","enabled":true}]}`)
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPost, "/api/people", body, cookie))
	if res.Code != http.StatusCreated {
		t.Fatalf("create person = %d, body=%s", res.Code, res.Body.String())
	}
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodGet, "/api/people/person-sample", nil, cookie))
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "x-user-123") || !strings.Contains(res.Body.String(), "UC123") {
		t.Fatalf("read person = %d, body=%s", res.Code, res.Body.String())
	}
	update := []byte(`{"display_name":"Sample Creator","enabled":false,"bindings":[{"id":"binding-x-sample","platform":"x","account_id":"x-user-123","handle":"sample_new_handle","enabled":true}]}`)
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPut, "/api/people/person-sample", update, cookie))
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"enabled":false`) {
		t.Fatalf("update person = %d, body=%s", res.Code, res.Body.String())
	}
	reloaded, err := NewSourcesTargetsStore(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := reloaded.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.People) != 1 || cfg.People[0].Enabled || cfg.People[0].Bindings[0].AccountID != "x-user-123" || cfg.People[0].Bindings[0].Handle != "sample_new_handle" {
		t.Fatalf("people after restart = %#v", cfg.People)
	}
	if len(cfg.Targets) != 0 {
		// Disabled people are deliberately omitted from the active legacy monitor list.
		t.Fatalf("legacy target after disable = %#v", cfg.Targets)
	}
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodDelete, "/api/people/person-sample", nil, cookie))
	if res.Code != http.StatusNoContent {
		t.Fatalf("delete person = %d, body=%s", res.Code, res.Body.String())
	}
}

func TestDashboardNotificationTargetAndRuleAPICloseRuntimeLoop(t *testing.T) {
	dashboard, _, _, _, mux := newAdminDashboard(t)
	path := filepath.Join(t.TempDir(), "ops-accounts.json")
	store, err := NewAccountStore(path)
	if err != nil {
		t.Fatal(err)
	}
	dashboard.SetAccountStore(store)
	verifier := &dashboardTargetVerifier{}
	dashboard.SetTelegramTargetVerifier(verifier)
	cookie := csrfCookie(t, mux)

	res := httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPost, "/api/accounts/targets", []byte(`{"id":"notify-main","platform":"telegram","display_name":"Main log","chat_id":-100123,"admin_alert":true}`), cookie))
	if res.Code != http.StatusCreated || !strings.Contains(res.Body.String(), "pending_verification") {
		t.Fatalf("create notification target = %d, body=%s", res.Code, res.Body.String())
	}
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPost, "/api/accounts/targets/notify-main/verify", nil, cookie))
	if res.Code != http.StatusOK || verifier.target.ID != "notify-main" || !strings.Contains(res.Body.String(), `"enabled":true`) {
		t.Fatalf("verify notification target = %d, body=%s target=%#v", res.Code, res.Body.String(), verifier.target)
	}
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPut, "/api/accounts/targets/notify-main", []byte(`{"display_name":"Renamed log","chat_id":-100123,"admin_alert":false}`), cookie))
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "Renamed log") || !strings.Contains(res.Body.String(), `"verification":"verified"`) {
		t.Fatalf("edit notification target = %d, body=%s", res.Code, res.Body.String())
	}
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPost, "/api/notifications/rules", []byte(`{"id":"recording-complete","name":"Recording complete","enabled":true,"event_types":["recording.completed"],"target_ids":["notify-main"]}`), cookie))
	if res.Code != http.StatusCreated {
		t.Fatalf("create notification rule = %d, body=%s", res.Code, res.Body.String())
	}
	if got := store.NotificationTargets("recording.completed"); len(got) != 1 || got[0].DisplayName != "Renamed log" {
		t.Fatalf("runtime notification targets = %#v", got)
	}
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPut, "/api/accounts/targets/notify-main/enabled", []byte(`{"enabled":false}`), cookie))
	if res.Code != http.StatusOK || len(store.NotificationTargets("recording.completed")) != 0 {
		t.Fatalf("disable target = %d, body=%s runtime=%#v", res.Code, res.Body.String(), store.NotificationTargets("recording.completed"))
	}
	reloaded, err := NewAccountStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded.NotificationRules()) != 1 || len(reloaded.NotificationTargets("recording.completed")) != 0 {
		t.Fatalf("notification state after restart rules=%#v targets=%#v", reloaded.NotificationRules(), reloaded.NotificationTargets("recording.completed"))
	}
}

func TestDashboardIntegrationAPIWritesAllAvailableConfigLayersAndPersists(t *testing.T) {
	dashboard, _, _, _, mux := newAdminDashboard(t)
	dir := t.TempDir()
	accountPath := filepath.Join(dir, "ops-accounts.json")
	accounts, err := NewAccountStore(accountPath)
	if err != nil {
		t.Fatal(err)
	}
	dashboard.SetAccountStore(accounts)
	yamlPath := filepath.Join(dir, "idol-monitor.yaml")
	if err := os.WriteFile(yamlPath, []byte("x:\n  enabled: true\ninstagram:\n  enabled: true\nyoutube:\n  enabled: true\ntargets: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	xStore, _ := NewSourcesStoreForPlatform(yamlPath, "x")
	instagramStore, _ := NewSourcesStoreForPlatform(yamlPath, "instagram")
	youtubeStore, _ := NewSourcesStoreForPlatform(yamlPath, "youtube")
	dashboard.SetSourcesXStore(xStore)
	dashboard.SetSourcesInstagramStore(instagramStore)
	dashboard.SetSourcesYoutubeStore(youtubeStore)
	showroomPath := filepath.Join(dir, "showroom.json")
	if err := os.WriteFile(showroomPath, []byte(`{"tg_upload":true,"bilibili_upload":true,"acfun_upload":true,"biliup":{"rooms":["room-a"]},"acfun":{"rooms":["room-a"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	showroomStore, _ := NewShowroomBilibiliStore(showroomPath)
	dashboard.SetShowroomBilibiliStore(showroomStore)
	cookie := csrfCookie(t, mux)

	for _, platform := range []string{"x", "instagram", "youtube", "telegram", "bilibili", "acfun", "showroom"} {
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, adminRequest(http.MethodPut, "/api/integrations/"+platform, []byte(`{"enabled":false}`), cookie))
		if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"enabled":false`) {
			t.Fatalf("disable %s = %d, body=%s", platform, res.Code, res.Body.String())
		}
	}
	for platform, source := range map[AccountPlatform]*SourcesXStore{PlatformX: xStore, PlatformInstagram: instagramStore, PlatformYouTube: youtubeStore} {
		cfg, err := source.Read()
		if err != nil || cfg.Enabled {
			t.Fatalf("source %s after disable = %#v, err=%v", platform, cfg, err)
		}
	}
	showroomBody, err := os.ReadFile(showroomPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{`"tg_upload": false`, `"bilibili_upload": false`, `"acfun_upload": false`, `"room-a"`} {
		if !strings.Contains(string(showroomBody), marker) {
			t.Fatalf("showroom config missing %q: %s", marker, showroomBody)
		}
	}
	reloaded, err := NewAccountStore(accountPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, platform := range []AccountPlatform{PlatformX, PlatformInstagram, PlatformYouTube, PlatformTelegram, PlatformBilibili, PlatformAcfun, PlatformShowroom} {
		if reloaded.PlatformEnabled(platform) {
			t.Fatalf("platform %s was re-enabled after restart", platform)
		}
	}
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodGet, "/api/integrations", nil, cookie))
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"platform":"showroom"`) {
		t.Fatalf("list integrations = %d, body=%s", res.Code, res.Body.String())
	}
}

func TestDashboardTelegramTargetEditInvalidatesVerificationWhenChatChanges(t *testing.T) {
	dashboard, _, _, _, mux := newAdminDashboard(t)
	store, err := NewAccountStore(filepath.Join(t.TempDir(), "ops-accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	dashboard.SetAccountStore(store)
	verifier := &dashboardTargetVerifier{}
	dashboard.SetTelegramTargetVerifier(verifier)
	cookie := csrfCookie(t, mux)

	res := httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPost, "/api/accounts/targets", []byte(`{"id":"tg-edit","display_name":"Main","chat_id":-1001,"admin_alert":true}`), cookie))
	if res.Code != http.StatusCreated {
		t.Fatalf("create target = %d, body=%s", res.Code, res.Body.String())
	}
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPost, "/api/accounts/targets/tg-edit/verify", nil, cookie))
	if res.Code != http.StatusOK {
		t.Fatalf("verify target = %d, body=%s", res.Code, res.Body.String())
	}

	// The UI intentionally omits admin_alert from the delivery editor. A metadata
	// edit must preserve it, while changing ChatID must force re-verification.
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPut, "/api/accounts/targets/tg-edit", []byte(`{"display_name":"Moved","chat_id":-2002}`), cookie))
	if res.Code != http.StatusOK {
		t.Fatalf("edit target = %d, body=%s", res.Code, res.Body.String())
	}
	var target TelegramTarget
	if err := json.NewDecoder(res.Body).Decode(&target); err != nil {
		t.Fatal(err)
	}
	if target.ChatID != -2002 || target.DisplayName != "Moved" || target.Verification != TargetPending || target.Enabled || !target.AdminAlert || !target.VerifiedAt.IsZero() {
		t.Fatalf("target after address edit = %#v", target)
	}

	res = httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPut, "/api/accounts/targets/tg-edit/enabled", []byte(`{"enabled":true}`), cookie))
	if res.Code != http.StatusBadRequest {
		t.Fatalf("pending target enable = %d, want 400; body=%s", res.Code, res.Body.String())
	}
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPost, "/api/accounts/targets/tg-edit/verify", nil, cookie))
	if res.Code != http.StatusOK || verifier.target.ChatID != -2002 {
		t.Fatalf("reverify target = %d body=%s verifier=%#v", res.Code, res.Body.String(), verifier.target)
	}
}

func TestDashboardRepeatedTelegramTargetCreateKeepsOneStableID(t *testing.T) {
	dashboard, _, _, _, mux := newAdminDashboard(t)
	store, err := NewAccountStore(filepath.Join(t.TempDir(), "ops-accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	dashboard.SetAccountStore(store)
	cookie := csrfCookie(t, mux)
	payload := []byte(`{"id":"tg-repeat","display_name":"Repeat","chat_id":-10042}`)
	for attempt := 0; attempt < 2; attempt++ {
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, adminRequest(http.MethodPost, "/api/accounts/targets", payload, cookie))
		if res.Code != http.StatusCreated {
			t.Fatalf("create attempt %d = %d, body=%s", attempt+1, res.Code, res.Body.String())
		}
	}
	targets := store.TelegramTargets()
	if len(targets) != 1 || targets[0].ID != "tg-repeat" || targets[0].ChatID != -10042 {
		t.Fatalf("repeated request unexpectedly duplicated or changed target: %+v", targets)
	}
}

func TestDashboardOverviewUsesFullLedgerSummaryAndReportsRouteAuthority(t *testing.T) {
	_, manager, ledger, _, mux := newAdminDashboard(t)
	if err := manager.SetRouteAuthority("account_store_first"); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for _, record := range []tasks.Record{
		{ID: "today-done", Entry: "test", Status: tasks.StatusDone, CreatedAt: now, UpdatedAt: now},
		{ID: "today-failed", Entry: "test", Status: tasks.StatusFailed, ArtifactPaths: []string{"/tmp/retryable.mp4"}, CreatedAt: now, UpdatedAt: now},
		{ID: "cleanup", Entry: "test", Status: tasks.StatusCleanupPending, ArtifactPaths: []string{"/tmp/cleanup.mp4"}, CreatedAt: now.Add(-24 * time.Hour), UpdatedAt: now},
	} {
		if _, _, err := ledger.CreateOrGet(record); err != nil {
			t.Fatal(err)
		}
	}
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/api/overview", nil))
	if res.Code != http.StatusOK {
		t.Fatalf("overview = %d, body=%s", res.Code, res.Body.String())
	}
	var body struct {
		RouteAuthority RouteAuthority `json:"route_authority"`
		TaskSummary    map[string]int `json:"task_summary"`
		Tasks          map[string]int `json:"tasks"`
	}
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body.RouteAuthority != RouteAccountFirst {
		t.Fatalf("route authority = %q", body.RouteAuthority)
	}
	if body.TaskSummary["today_done"] != 1 || body.TaskSummary["today_failed"] != 1 || body.TaskSummary["cleanup_pending"] != 1 || body.TaskSummary["retryable"] != 1 || body.TaskSummary["media_retained"] != 2 {
		t.Fatalf("task summary = %#v", body.TaskSummary)
	}
	if body.Tasks[string(tasks.StatusDone)] != 1 || body.Tasks[string(tasks.StatusFailed)] != 1 || body.Tasks[string(tasks.StatusCleanupPending)] != 1 {
		t.Fatalf("task counts = %#v", body.Tasks)
	}
}

func TestDashboardIntegrationAPIRejectsNativeCollectorPseudoToggleWithoutMutation(t *testing.T) {
	dashboard, _, _, _, mux := newAdminDashboard(t)
	accounts, err := NewAccountStore(filepath.Join(t.TempDir(), "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	dashboard.SetAccountStore(accounts)
	cookie := csrfCookie(t, mux)
	before := accounts.PlatformEnabled(PlatformMELink)
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPut, "/api/integrations/melink", []byte(`{"enabled":false}`), cookie))
	if res.Code != http.StatusNotFound {
		t.Fatalf("native collector integration toggle = %d, want 404; body=%s", res.Code, res.Body.String())
	}
	if after := accounts.PlatformEnabled(PlatformMELink); after != before {
		t.Fatalf("native collector gate mutated from %t to %t even though it does not control runtime", before, after)
	}
}
