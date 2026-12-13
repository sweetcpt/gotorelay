package ops

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fixedStreamlinkProber struct {
	result StreamlinkProbeResult
	err    error
}

func (p fixedStreamlinkProber) Probe(context.Context, string) (StreamlinkProbeResult, error) {
	return p.result, p.err
}

func TestStreamlinkStorePersistsTargetsSettingsAndStatus(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	statusPath := filepath.Join(dir, "state.json")
	store, err := NewStreamlinkTargetStore(configPath, statusPath)
	if err != nil {
		t.Fatal(err)
	}
	var rawConfig map[string]interface{}
	data, err := os.ReadFile(configPath)
	if err != nil || json.Unmarshal(data, &rawConfig) != nil {
		t.Fatalf("read initial config: %v", err)
	}
	rawConfig["streamlink_path"] = "/opt/streamlink-recorder/venv/bin/streamlink"
	rawConfig["ffmpeg_path"] = "/usr/bin/ffmpeg"
	data, _ = json.Marshal(rawConfig)
	if err := os.WriteFile(configPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(false, 30, 4); err != nil {
		t.Fatal(err)
	}
	target, err := store.Upsert(StreamlinkTarget{
		ID:                      "demo-nico",
		DisplayName:             "示例丙 NicoNico",
		URL:                     "https://live.nicovideo.jp/watch/lv123",
		Quality:                 "best",
		Enabled:                 true,
		RecordOnce:              true,
		RemuxToMP4:              true,
		DeleteAfterDelivery:     true,
		RetryStreamsSeconds:     5,
		RetryOpenAttempts:       5,
		NiconicoTimeshiftOffset: "1h30m",
		AuthProfile:             "niconico-main",
	})
	if err != nil {
		t.Fatal(err)
	}
	if target.UpdatedAt.IsZero() {
		t.Fatal("target update timestamp was not written")
	}
	status := StreamlinkStatus{Version: 1, UpdatedAt: time.Now().UTC(), Targets: map[string]StreamlinkTargetStatus{
		"demo-nico": {TargetID: "demo-nico", State: "completed_once", CompletedRevision: target.UpdatedAt.Format(time.RFC3339Nano),
			SourceDisposition: "deleted", CleanupState: "deleted", CleanupAt: "2026-11-03T12:00:00Z", CleanupAttempts: 1},
	}}
	statusData, _ := json.Marshal(status)
	if err := os.WriteFile(statusPath, statusData, 0o600); err != nil {
		t.Fatal(err)
	}

	restarted, err := NewStreamlinkTargetStore(configPath, statusPath)
	if err != nil {
		t.Fatal(err)
	}
	view, err := restarted.Read()
	if err != nil {
		t.Fatal(err)
	}
	if view.Enabled || view.PollIntervalSeconds != 30 || view.MaxConcurrent != 4 || len(view.Targets) != 1 {
		t.Fatalf("restarted view = %#v", view)
	}
	data, err = os.ReadFile(configPath)
	if err != nil || !strings.Contains(string(data), "/opt/streamlink-recorder/venv/bin/streamlink") || !strings.Contains(string(data), "/usr/bin/ffmpeg") {
		t.Fatalf("runtime executable paths were not preserved: %v %s", err, data)
	}
	if got := view.Status.Targets["demo-nico"].CompletedRevision; got == "" {
		t.Fatal("completed revision was not read from runtime state")
	}
	cleanup := view.Status.Targets["demo-nico"]
	if cleanup.CleanupState != "deleted" || cleanup.SourceDisposition != "deleted" || cleanup.CleanupAt == "" || cleanup.CleanupAttempts != 1 {
		t.Fatalf("cleanup state was not read from runtime state: %#v", cleanup)
	}
}

func TestStreamlinkCleanupReceiptProjectionOmitsPrivateMediaIdentity(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	statusPath := filepath.Join(dir, "state.json")
	store, err := NewStreamlinkTargetStore(configPath, statusPath)
	if err != nil {
		t.Fatal(err)
	}
	status := map[string]any{
		"version": 2,
		"delivery_receipts": map[string]any{
			"streamlink:demo:item": map[string]any{
				"task_id": "stream-task-1", "cleanup_state": "deleted",
				"cleanup_at": "2026-11-03T12:00:00Z", "cleanup_attempts": 2,
				"media_path":      filepath.Join(dir, "private-recording.mp4"),
				"source_identity": map[string]any{"private": "identity-sentinel"},
			},
		},
	}
	data, _ := json.Marshal(status)
	if err := os.WriteFile(statusPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	receipts := store.CleanupReceipts()
	receipt, ok := receipts["stream-task-1"]
	if !ok || receipt.CleanupState != "deleted" || receipt.CleanupAt != "2026-11-03T12:00:00Z" || receipt.CleanupAttempts != 2 {
		t.Fatalf("cleanup receipt = %#v, found=%t", receipt, ok)
	}
	viewData, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(viewData), "private-recording.mp4") || strings.Contains(string(viewData), "identity-sentinel") {
		t.Fatalf("cleanup projection leaked path or file identity: %s", viewData)
	}
}

func TestStreamlinkStoreRejectsCredentialPathsAndInvalidRuntimeSettings(t *testing.T) {
	store, err := NewStreamlinkTargetStore(filepath.Join(t.TempDir(), "config.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.Upsert(StreamlinkTarget{ID: "nico", DisplayName: "Nico", URL: "https://live.nicovideo.jp/watch/lv1", Enabled: true, RetryStreamsSeconds: 5, RetryOpenAttempts: 5, AuthProfile: "../cookies"})
	if err == nil || !strings.Contains(err.Error(), "opaque profile name") {
		t.Fatalf("credential path accepted: %v", err)
	}
	if _, err := store.Update(true, 1, 99); err == nil {
		t.Fatal("invalid runtime settings were accepted")
	}
	if _, err := store.Upsert(StreamlinkTarget{ID: "nico2", DisplayName: "Nico", URL: "https://live.nicovideo.jp/watch/lv2", Enabled: true, RetryStreamsSeconds: 5, RetryOpenAttempts: 5, NiconicoTimeshiftOffset: "../../1h"}); err == nil {
		t.Fatal("invalid NicoNico timeshift offset was accepted")
	}
}

func TestDashboardStreamlinkCRUDSourceOptionsDeliveryAndGate(t *testing.T) {
	dashboard, _, _, _, mux := newAdminDashboard(t)
	dir := t.TempDir()
	accounts, err := NewAccountStore(filepath.Join(dir, "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := accounts.UpsertAccount(Account{ID: "bili-main", Platform: PlatformBilibili, DisplayName: "B站主账号", Purpose: AccountPurposeUpload, Enabled: true, Status: AccountReady}); err != nil {
		t.Fatal(err)
	}
	streamlink, err := NewStreamlinkTargetStore(filepath.Join(dir, "streamlink.json"), filepath.Join(dir, "streamlink-state.json"))
	if err != nil {
		t.Fatal(err)
	}
	peoplePath := filepath.Join(dir, "people.yaml")
	if err := os.WriteFile(peoplePath, []byte("targets: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	people, err := NewSourcesTargetsStore(peoplePath)
	if err != nil {
		t.Fatal(err)
	}
	dashboard.SetAccountStore(accounts)
	dashboard.SetSourcesTargetsStore(people)
	dashboard.SetStreamlinkTargetStore(streamlink)
	dashboard.SetStreamlinkProber(fixedStreamlinkProber{result: StreamlinkProbeResult{Handled: true, Message: "matched"}})
	cookie := csrfCookie(t, mux)

	payload := []byte(`{"id":"demo-nico","display_name":"示例丙 NicoNico","url":"https://live.nicovideo.jp/watch/lv123","quality":"best","enabled":true,"record_once":true,"remux_to_mp4":true,"delete_after_delivery":true,"retry_streams_seconds":5,"retry_open_attempts":5,"niconico_timeshift_offset":"1h"}`)
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPost, "/api/sources/streamlink/targets", payload, cookie))
	if res.Code != http.StatusCreated {
		t.Fatalf("create streamlink target = %d body=%s", res.Code, res.Body.String())
	}
	duplicatePayload := []byte(`{"id":"demo-nico","display_name":"Collision","url":"https://example.test/other","quality":"best","enabled":true,"retry_streams_seconds":5,"retry_open_attempts":5}`)
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPost, "/api/sources/streamlink/targets", duplicatePayload, cookie))
	if res.Code != http.StatusConflict {
		t.Fatalf("duplicate Streamlink target ID = %d body=%s", res.Code, res.Body.String())
	}
	targetsAfterConflict, err := streamlink.Targets()
	if err != nil || len(targetsAfterConflict) != 1 || targetsAfterConflict[0].URL != "https://live.nicovideo.jp/watch/lv123" {
		t.Fatalf("duplicate POST overwrote target: targets=%#v err=%v", targetsAfterConflict, err)
	}
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPut, "/api/sources/streamlink/targets/demo-nico", duplicatePayload, cookie))
	if res.Code != http.StatusConflict {
		t.Fatalf("Streamlink URL-changing edit = %d body=%s", res.Code, res.Body.String())
	}
	if _, err := people.UpsertPerson(Person{ID: "person-demo", DisplayName: "示例丙", Enabled: true, Bindings: []PersonSourceBinding{{ID: "binding-demo-nico", Platform: string(PlatformStreamlink), AccountID: "demo-nico", DisplayName: "示例丙 NicoNico", Enabled: true}}}); err != nil {
		t.Fatal(err)
	}

	res = httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/api/source-options?platform=streamlink", nil))
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "Streamlink 通用录制") || !strings.Contains(res.Body.String(), "示例丙 NicoNico") {
		t.Fatalf("source options = %d body=%s", res.Code, res.Body.String())
	}

	rule := []byte(`{"source_platform":"streamlink","room_key":"demo-nico","source_display_name":"示例丙 NicoNico","bilibili_enabled":true,"bilibili_account_id":"bili-main","title_template":"【{date}】{person} NicoNico 直播","tags":["示例丙","NicoNico"]}`)
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPost, "/api/delivery/rules", rule, cookie))
	if res.Code != http.StatusCreated {
		t.Fatalf("create delivery rule = %d body=%s", res.Code, res.Body.String())
	}
	if route, ok := accounts.DeliveryRouteSnapshot(PlatformStreamlink, "demo-nico"); !ok || len(route.Deliveries) != 1 || route.TitleTemplate == "" {
		t.Fatalf("runtime route = %#v found=%t", route, ok)
	}

	res = httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodDelete, "/api/sources/streamlink/targets/demo-nico", nil, cookie))
	if res.Code != http.StatusConflict {
		t.Fatalf("referenced target deletion = %d body=%s", res.Code, res.Body.String())
	}

	res = httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPut, "/api/sources/streamlink", []byte(`{"enabled":false,"poll_interval_seconds":30,"max_concurrent":2}`), cookie))
	if res.Code != http.StatusOK {
		t.Fatalf("disable Streamlink = %d body=%s", res.Code, res.Body.String())
	}
	if accounts.PlatformEnabled(PlatformStreamlink) {
		t.Fatal("source settings did not synchronize the persisted integration gate")
	}
	if route, ok := accounts.DeliveryRouteSnapshot(PlatformStreamlink, "demo-nico"); ok || len(route.Deliveries) != 0 {
		t.Fatalf("disabled Streamlink still routed = %#v found=%t", route, ok)
	}

	res = httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPost, "/api/sources/streamlink/targets/demo-nico/probe", []byte(`{}`), cookie))
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"handled":true`) {
		t.Fatalf("probe = %d body=%s", res.Code, res.Body.String())
	}
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodDelete, "/api/delivery/rules/streamlink/demo-nico", nil, cookie))
	if res.Code != http.StatusNoContent {
		t.Fatalf("delete Streamlink delivery rule = %d body=%s", res.Code, res.Body.String())
	}
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodDelete, "/api/sources/streamlink/targets/demo-nico", nil, cookie))
	if res.Code != http.StatusConflict || !strings.Contains(res.Body.String(), "person") {
		t.Fatalf("bound source deletion = %d body=%s", res.Code, res.Body.String())
	}
	if err := people.DeletePerson("person-demo"); err != nil {
		t.Fatal(err)
	}
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodDelete, "/api/sources/streamlink/targets/demo-nico", nil, cookie))
	if res.Code != http.StatusNoContent {
		t.Fatalf("delete unreferenced source = %d body=%s", res.Code, res.Body.String())
	}
}

func TestStreamlinkStoreBlocksDeletionWhileActiveOrPending(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	statusPath := filepath.Join(dir, "state.json")
	store, err := NewStreamlinkTargetStore(configPath, statusPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Upsert(StreamlinkTarget{ID: "live", DisplayName: "Live", URL: "https://example.test/live", Enabled: true, RetryStreamsSeconds: 5, RetryOpenAttempts: 5}); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(StreamlinkStatus{Version: 1, Targets: map[string]StreamlinkTargetStatus{"live": {TargetID: "live", State: "waiting_delivery"}}})
	if err := os.WriteFile(statusPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete("live"); err == nil || !strings.Contains(err.Error(), "pending delivery") {
		t.Fatalf("active/pending target deletion was not blocked: %v", err)
	}
}

func TestDashboardUIIncludesStreamlinkWithoutCredentialFilePicker(t *testing.T) {
	body := dashboardPageStart + "token" + dashboardPageEnd
	for _, want := range []string{"Streamlink 通用录制", "直播或频道 URL", "NicoNico Timeshift 起始偏移", "只录制一次", "完成后无损封装 MP4", "打开多平台交付规则"} {
		if !strings.Contains(body, want) {
			t.Fatalf("Streamlink UI missing %q", want)
		}
	}
	for _, forbidden := range []string{"field('Cookie 文件路径'", "field('Cookie/Token 文件路径'"} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("Streamlink UI exposes credential file input %q", forbidden)
		}
	}
}
