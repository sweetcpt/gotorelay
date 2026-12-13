package ops

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"gotobot/internal/scheduler/tasks"
)

func TestTikTokEndToEndSourceRulePlanningAndDeliveryView(t *testing.T) {
	dir := t.TempDir()
	registry := NewSourceRegistry(RegistryOptions{Path: filepath.Join(dir, "sources.json")})
	store, err := NewAccountStore(filepath.Join(dir, "accounts.json"))
	if err != nil {
		t.Fatalf("NewAccountStore: %v", err)
	}
	if err := store.UpsertTelegramTarget(TelegramTarget{
		ID: "tg-main", Platform: PlatformTelegram, DisplayName: "Main Channel",
		ChatID: -1001234567890, Enabled: true, Verification: TargetVerified,
	}); err != nil {
		t.Fatalf("UpsertTelegramTarget: %v", err)
	}
	if err := store.UpsertAccount(Account{
		ID: "bili-main", Platform: PlatformBilibili, DisplayName: "Bili Main",
		Purpose: AccountPurposeUpload, Enabled: true, Status: AccountReady,
	}); err != nil {
		t.Fatalf("UpsertAccount: %v", err)
	}
	if _, err := store.SetPlatformEnabled(PlatformTelegram, true); err != nil {
		t.Fatalf("SetPlatformEnabled tg: %v", err)
	}
	if _, err := store.SetPlatformEnabled(PlatformBilibili, true); err != nil {
		t.Fatalf("SetPlatformEnabled bili: %v", err)
	}

	ledger, err := tasks.NewLedger(filepath.Join(dir, "ledger.json"))
	if err != nil {
		t.Fatalf("NewLedger: %v", err)
	}

	// 1. Create TikTok source via registry with start_date.
	src, err := registry.Create(Source{
		Platform:    "tiktok",
		AccountID:   "demo_creator_1",
		DisplayName: "示例成员13",
		TargetURL:   "https://www.tiktok.com/@demo_creator_1",
		StartDate:   "20260108",
		Enabled:     true,
	})
	if err != nil {
		t.Fatalf("registry.Create: %v", err)
	}
	if src.StartDate != "20260108" {
		t.Fatalf("StartDate = %q, want 20260108", src.StartDate)
	}

	// 2. Configure multi-target delivery rule with BilibiliSeasonID, TitleTemplate, Tags.
	if err := store.UpsertRoomRule(RoomDeliveryRule{
		RoomKey:           "demo_creator_1",
		SourcePlatform:    PlatformTikTok,
		SourceDisplayName: "示例成员13",
		TelegramEnabled:   true,
		TelegramTargetIDs: []string{"tg-main"},
		BilibiliEnabled:   true,
		BilibiliAccountID: "bili-main",
		BilibiliSeasonID:  "9000011",
		TitleTemplate:     "【示例成员13】{text}",
		Tags:              []string{"示例成员13", "≒JOY", "TikTok"},
	}); err != nil {
		t.Fatalf("UpsertRoomRule: %v", err)
	}

	// 3. Plan deliveries via Manager -> verifies SeasonID, TitleTemplate, Tags, and multi-target.
	mgr := &Manager{roomRules: store}
	deliveries := mgr.roomRuleDeliveries(tasks.RouteSource{Site: "tiktok", Account: "demo_creator_1", ContentID: "123"})
	if len(deliveries) != 2 {
		t.Fatalf("expected 2 planned deliveries (tg + bili), got %d: %#v", len(deliveries), deliveries)
	}
	var biliFound, tgFound bool
	for _, d := range deliveries {
		if d.Platform == tasks.PlatformTelegram {
			tgFound = true
		}
		if d.Platform == tasks.PlatformBilibili {
			biliFound = true
			if d.SeasonID != "9000011" || d.AccountID != "bili-main" || d.TitleTemplate != "【示例成员13】{text}" || len(d.Tags) != 3 {
				t.Fatalf("unexpected Bilibili planned delivery: %#v", d)
			}
		}
	}
	if !tgFound || !biliFound {
		t.Fatalf("missing expected platforms: tg=%v bili=%v", tgFound, biliFound)
	}

	// 4. Verify DeliveryView exposes upload receipt and collection status separately.
	deliveries[1].Status = tasks.DeliveryDone
	deliveries[1].ExternalID = "BV1xx411c7mD"
	deliveries[1].CollectionStatus = "RETRY"
	deliveries[1].CollectionError = "index delay"
	deliveries[1].CollectionAttempts = 1
	retryAt := time.Now().UTC().Add(5 * time.Minute)
	deliveries[1].CollectionNextRetryAt = retryAt

	task := tasks.Task{
		ID: "tiktok-e2e-1", Kind: tasks.KindForward,
		Source:     tasks.RouteSource{Site: "tiktok", Account: "demo_creator_1", ContentID: "123"},
		Status:     tasks.StatusDone,
		Deliveries: deliveries,
	}
	if _, _, err := ledger.CreateOrGet(tasks.RecordForTask(task, "test", true)); err != nil {
		t.Fatalf("CreateOrGet: %v", err)
	}
	rec, _ := ledger.Get(task.ID)
	views := makeTaskView(rec, time.Now().UTC()).Deliveries
	if len(views) != 2 || views[1].SeasonID != "9000011" || views[1].CollectionStatus != "RETRY" || views[1].CollectionError != "index delay" || views[1].CollectionAttempts != 1 || views[1].CollectionNextRetryAt == nil {
		t.Fatalf("unexpected DeliveryView: %#v", views)
	}

	// 5. Verify sourceRegistryAPI accepts start_date via HTTP JSON.
	d, _, _, _, mux := newAdminDashboard(t)
	d.SetSourceRegistry(registry)
	cookie := csrfCookie(t, mux)
	body, _ := json.Marshal(map[string]any{
		"platform":     "tiktok",
		"account_id":   "demo_creator_2",
		"display_name": "示例成员10",
		"target_url":   "https://www.tiktok.com/@demo_creator_2",
		"start_date":   "20260108",
		"enabled":      true,
	})
	req := adminRequest(http.MethodPost, "/api/sources/registry", body, cookie)
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, req)
	if res.Code != http.StatusCreated && res.Code != http.StatusOK {
		t.Fatalf("sourceRegistryAPI status = %d, body = %s", res.Code, res.Body.String())
	}
	var created Source
	if err := json.NewDecoder(res.Body).Decode(&created); err != nil {
		t.Fatalf("decode created source: %v", err)
	}
	if created.StartDate != "20260108" || created.AccountID != "demo_creator_2" {
		t.Fatalf("created source via API missing start_date: %#v", created)
	}
}
