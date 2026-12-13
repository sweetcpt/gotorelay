package ops

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gotobot/internal/collector"
	"gotobot/internal/scheduler/tasks"

	"gopkg.in/yaml.v3"
)

func TestGenericDeliveryRulePersistsReadableSourceAndNaming(t *testing.T) {
	path := filepath.Join(t.TempDir(), "accounts.json")
	store, err := NewAccountStore(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, account := range []Account{
		{ID: "bili-main", Platform: PlatformBilibili, DisplayName: "B站主账号", Purpose: AccountPurposeUpload, Enabled: true, Status: AccountReady},
		{ID: "acfun-main", Platform: PlatformAcfun, DisplayName: "AcFun主账号", Purpose: AccountPurposeUpload, Enabled: true, Status: AccountReady},
	} {
		if err := store.UpsertAccount(account); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.UpsertTelegramTarget(TelegramTarget{ID: "tg-main", Platform: PlatformTelegram, ChatID: 1001, DisplayName: "主频道", Enabled: true, Verification: TargetVerified}); err != nil {
		t.Fatal(err)
	}
	rule := RoomDeliveryRule{SourcePlatform: PlatformX, RoomKey: "sample_creator", PersonID: "person-sample", SourceDisplayName: "示例成员10 X", TelegramEnabled: true, TelegramTargetIDs: []string{"tg-main"}, BilibiliEnabled: true, BilibiliAccountID: "bili-main", AcfunEnabled: true, AcfunAccountID: "acfun-main", TitleTemplate: "【{date}】{person} X 更新", Description: "人物独立简介", Tags: []string{"示例成员10", "X"}}
	if err := store.UpsertRoomRule(rule); err != nil {
		t.Fatal(err)
	}
	got, ok := store.DeliveryRule(PlatformX, "sample_creator")
	if !ok || got.SourceDisplayName != "示例成员10 X" || got.PersonID != "person-sample" || got.TitleTemplate != rule.TitleTemplate || len(got.Tags) != 2 {
		t.Fatalf("rule=%#v found=%t", got, ok)
	}
	route, ok := store.DeliveryRouteSnapshot(PlatformX, "sample_creator")
	if !ok || route.TitleTemplate != rule.TitleTemplate || route.Description != rule.Description || len(route.Deliveries) != 3 {
		t.Fatalf("route=%#v found=%t", route, ok)
	}
	manager, err := NewManager(filepath.Join(t.TempDir(), "targets.json"), filepath.Join(t.TempDir(), "routes.json"), filepath.Join(t.TempDir(), "audit.json"))
	if err != nil {
		t.Fatal(err)
	}
	manager.SetRoomRules(store)
	planned, err := manager.Plan(tasks.Task{ID: "x-task", Source: tasks.RouteSource{Site: "x", Account: "sample_creator"}})
	if err != nil || len(planned.Deliveries) != 3 || planned.Deliveries[0].DisplayName != "主频道" {
		t.Fatalf("planned X delivery = %#v, err=%v", planned.Deliveries, err)
	}
	if _, err := store.SetPlatformEnabled(PlatformX, false); err != nil {
		t.Fatal(err)
	}
	disabledPlan, err := manager.Plan(tasks.Task{ID: "x-disabled", Source: tasks.RouteSource{Site: "x", Account: "sample_creator"}})
	if err != nil || len(disabledPlan.Deliveries) != 0 {
		t.Fatalf("disabled source still planned deliveries = %#v, err=%v", disabledPlan.Deliveries, err)
	}
	provider := NewUnifiedRouteProvider(nil, store)
	if route := provider.SourceRouteSnapshot(PlatformX, "", "sample_creator"); len(route.Deliveries) != 0 {
		t.Fatalf("disabled X source returned P3 deliveries: %#v", route.Deliveries)
	}
	if _, err := store.SetPlatformEnabled(PlatformX, true); err != nil {
		t.Fatal(err)
	}

	reloaded, err := NewAccountStore(path)
	if err != nil {
		t.Fatal(err)
	}
	after, ok := reloaded.DeliveryRule(PlatformX, "sample_creator")
	if !ok || after.PersonID != rule.PersonID || after.Tags[0] != "示例成员10" {
		t.Fatalf("after restart=%#v", after)
	}
}

func TestShowroomDeliveryConfigStoreWritesRealUploaderNaming(t *testing.T) {
	dir := t.TempDir()
	showroomPath := filepath.Join(dir, "config.json")
	biliPath := filepath.Join(dir, "biliup_config.yaml")
	acfunPath := filepath.Join(dir, "rules.json")
	if err := os.WriteFile(showroomPath, []byte(`{"secret":"KEEP","biliup":{"rooms":[]},"acfun":{"rooms":[]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(biliPath, []byte("users:\n  bili-main:\n    credential: KEEP\nstreamers: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(acfunPath, []byte(`{"other":{"title_tpl":"KEEP"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := NewShowroomDeliveryConfigStore(showroomPath, biliPath, acfunPath)
	if err != nil {
		t.Fatal(err)
	}
	rule := RoomDeliveryRule{SourcePlatform: PlatformShowroom, RoomKey: "room_a", BilibiliEnabled: true, BilibiliAccountID: "bili-main", AcfunEnabled: true, TitleTemplate: "{person} 第{date}场", Description: "独立简介", Tags: []string{"偶像", "直播"}}
	if err := store.ApplyRule(rule); err != nil {
		t.Fatal(err)
	}
	var showroom map[string]interface{}
	raw, _ := os.ReadFile(showroomPath)
	if err := json.Unmarshal(raw, &showroom); err != nil {
		t.Fatal(err)
	}
	if showroom["secret"] != "KEEP" || len(interfaceStringSlice(mapValue(showroom["biliup"])["rooms"])) != 1 {
		t.Fatalf("showroom=%#v", showroom)
	}
	var bili map[string]interface{}
	raw, _ = os.ReadFile(biliPath)
	if err := yaml.Unmarshal(raw, &bili); err != nil {
		t.Fatal(err)
	}
	entry := mapValue(mapValue(bili["streamers"])["room_a"])
	if entry["title"] != rule.TitleTemplate || entry["desc"] != rule.Description || entry["user"] != "bili-main" {
		t.Fatalf("bili entry=%#v", entry)
	}
	if !strings.Contains(string(raw), "credential") || !strings.Contains(string(raw), "KEEP") {
		t.Fatalf("credential metadata lost: %s", raw)
	}
	var acfun map[string]map[string]interface{}
	raw, _ = os.ReadFile(acfunPath)
	if err := json.Unmarshal(raw, &acfun); err != nil {
		t.Fatal(err)
	}
	if acfun["room_a"]["title_tpl"] != rule.TitleTemplate || acfun["other"]["title_tpl"] != "KEEP" {
		t.Fatalf("acfun=%#v", acfun)
	}
}

func TestSourceOptionsExposeAliasesAndSelectableShowroomRooms(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(configPath, []byte("targets: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	targets, _ := NewSourcesTargetsStore(configPath)
	_, err := targets.UpsertPerson(Person{ID: "person-one", DisplayName: "示例成员10", Enabled: true, Bindings: []PersonSourceBinding{{ID: "binding-x-one", Platform: "x", AccountID: "sample_creator", Handle: "sample_creator", DisplayName: "示例成员10官方 X", Enabled: true}}})
	if err != nil {
		t.Fatal(err)
	}
	showroomPath := writeShowroomFixture(t, `{"schema_version":1,"updated_at":"2026-07-31T00:00:00Z","rooms":{"room_a":{"display_name":"示例成员10 Showroom","status":"idle"}}}`)
	d := NewDashboard(nil, "")
	d.SetSourcesTargetsStore(targets)
	d.SetShowroomReader(NewShowroomReader(showroomPath, func() time.Time { return time.Date(2026, 7, 31, 0, 1, 0, 0, time.UTC) }))
	options, err := d.sourceOptions()
	if err != nil {
		t.Fatal(err)
	}
	if len(options) != 2 {
		t.Fatalf("options=%#v", options)
	}
	var sawX, sawRoom bool
	for _, option := range options {
		if option.Platform == PlatformX {
			sawX = option.PlatformLabel == "X（Twitter）" && option.DisplayName == "示例成员10官方 X" && option.PersonID == "person-one" && option.PersonDisplayName == "示例成员10"
		}
		if option.Platform == PlatformShowroom {
			sawRoom = option.PlatformLabel == "Showroom" && option.AccountID == "room_a"
		}
	}
	if !sawX || !sawRoom {
		t.Fatalf("aliases/options missing: %#v", options)
	}
}

func TestDashboardUIUsesReadableIdentityAndNoCredentialPathField(t *testing.T) {
	body := dashboardPageStart + "token" + dashboardPageEnd
	for _, want := range []string{"平台别名", "source-options", "多平台交付规则", "标题模板", "登录凭据", "preserve_accounts"} {
		if !strings.Contains(body, want) {
			t.Fatalf("UI missing %q", want)
		}
	}
	for _, forbidden := range []string{"field('Cookie 文件路径'", "field('Cookie/Token 文件路径'"} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("UI still exposes credential path field %q", forbidden)
		}
	}
}

func TestDashboardSourceOptionsAndDeliveryRuleAPIRoundTrip(t *testing.T) {
	dashboard, _, _, _, mux := newAdminDashboard(t)
	dir := t.TempDir()
	accounts, err := NewAccountStore(filepath.Join(dir, "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := accounts.UpsertAccount(Account{ID: "bili-main", Platform: PlatformBilibili, DisplayName: "B站主账号", Purpose: AccountPurposeUpload, Enabled: true, Status: AccountReady}); err != nil {
		t.Fatal(err)
	}
	if err := accounts.UpsertTelegramTarget(TelegramTarget{ID: "tg-main", Platform: PlatformTelegram, ChatID: 1001, DisplayName: "主频道", Enabled: true, Verification: TargetVerified}); err != nil {
		t.Fatal(err)
	}
	peoplePath := filepath.Join(dir, "idol.yaml")
	if err := os.WriteFile(peoplePath, []byte("targets: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	people, _ := NewSourcesTargetsStore(peoplePath)
	if _, err := people.UpsertPerson(Person{ID: "person-one", DisplayName: "示例成员10", Enabled: true, Bindings: []PersonSourceBinding{{ID: "binding-x-one", Platform: "x", AccountID: "sample_creator", Handle: "sample_creator", DisplayName: "示例成员10官方 X", Enabled: true}}}); err != nil {
		t.Fatal(err)
	}
	dashboard.SetAccountStore(accounts)
	dashboard.SetSourcesTargetsStore(people)
	cookie := csrfCookie(t, mux)

	res := httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/api/source-options?platform=x", nil))
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "X（Twitter）") || !strings.Contains(res.Body.String(), "示例成员10官方 X") {
		t.Fatalf("source options = %d, body=%s", res.Code, res.Body.String())
	}

	payload := []byte(`{"source_platform":"x","room_key":"sample_creator","person_id":"person-one","source_display_name":"示例成员10官方 X","telegram_enabled":true,"telegram_target_ids":["tg-main"],"bilibili_enabled":true,"bilibili_account_id":"bili-main","title_template":"{person} X 更新","description":"个人简介","tags":["示例成员10","X"]}`)
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPost, "/api/delivery/rules", payload, cookie))
	if res.Code != http.StatusCreated || !strings.Contains(res.Body.String(), `"source_platform":"x"`) || !strings.Contains(res.Body.String(), `"title_template":"{person} X 更新"`) {
		t.Fatalf("create delivery rule = %d, body=%s", res.Code, res.Body.String())
	}
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/api/delivery/rules/x/sample_creator", nil))
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "person-one") {
		t.Fatalf("get delivery rule = %d, body=%s", res.Code, res.Body.String())
	}
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodDelete, "/api/delivery/rules/x/sample_creator", nil, cookie))
	if res.Code != http.StatusNoContent {
		t.Fatalf("delete delivery rule = %d, body=%s", res.Code, res.Body.String())
	}
}

func TestDeliveryRuleBindsUnboundRegistrySourceToSelectedPerson(t *testing.T) {
	dashboard, _, _, _, mux := newAdminDashboard(t)
	dir := t.TempDir()
	accounts, err := NewAccountStore(filepath.Join(dir, "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	peoplePath := filepath.Join(dir, "idol.yaml")
	if err := os.WriteFile(peoplePath, []byte("targets: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	people, err := NewSourcesTargetsStore(peoplePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := people.UpsertPerson(Person{ID: "person-sample", DisplayName: "示例成员10", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	registry := NewSourceRegistry(RegistryOptions{IDGenerator: func() string { return "source-melink-43" }})
	source, err := registry.Create(Source{Platform: "melink", AccountID: "43", RoomID: "43", DisplayName: "示例成员10", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	dashboard.SetAccountStore(accounts)
	dashboard.SetSourcesTargetsStore(people)
	dashboard.SetSourceRegistry(registry)
	cookie := csrfCookie(t, mux)

	res := httptest.NewRecorder()
	payload := []byte(`{"source_platform":"melink","room_key":"43","person_id":"person-sample","source_display_name":"示例成员10","telegram_enabled":false}`)
	mux.ServeHTTP(res, adminRequest(http.MethodPost, "/api/delivery/rules", payload, cookie))
	if res.Code != http.StatusCreated {
		t.Fatalf("create delivery rule = %d, body=%s", res.Code, res.Body.String())
	}
	stored, found := accounts.DeliveryRule(PlatformMELink, "43")
	if !found || stored.PersonID != "person-sample" {
		t.Fatalf("stored delivery rule = %#v, found=%t", stored, found)
	}
	person, found, err := people.Person("person-sample")
	if err != nil || !found {
		t.Fatalf("read bound person found=%t err=%v", found, err)
	}
	if len(person.Bindings) != 1 || person.Bindings[0].SourceID != source.ID {
		t.Fatalf("person bindings = %#v, want source %q", person.Bindings, source.ID)
	}
}

func TestDeliveryRuleRejectsRegistrySourceOwnedByAnotherPerson(t *testing.T) {
	dashboard, _, _, _, mux := newAdminDashboard(t)
	dir := t.TempDir()
	accounts, err := NewAccountStore(filepath.Join(dir, "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	peoplePath := filepath.Join(dir, "idol.yaml")
	if err := os.WriteFile(peoplePath, []byte("targets: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	people, err := NewSourcesTargetsStore(peoplePath)
	if err != nil {
		t.Fatal(err)
	}
	registry := NewSourceRegistry(RegistryOptions{IDGenerator: func() string { return "source-melink-43" }})
	source, err := registry.Create(Source{Platform: "melink", AccountID: "43", RoomID: "43", DisplayName: "示例成员10", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	owner := Person{ID: "person-owner", DisplayName: "已有归属", Enabled: true, Bindings: []PersonSourceBinding{{ID: "binding-owner", SourceID: source.ID, Platform: source.Platform, AccountID: source.AccountID, Handle: source.RoomID, DisplayName: source.DisplayName, Enabled: true}}}
	if _, err := people.UpsertPerson(owner); err != nil {
		t.Fatal(err)
	}
	if _, err := people.UpsertPerson(Person{ID: "person-other", DisplayName: "另一个人物", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	dashboard.SetAccountStore(accounts)
	dashboard.SetSourcesTargetsStore(people)
	dashboard.SetSourceRegistry(registry)
	cookie := csrfCookie(t, mux)

	res := httptest.NewRecorder()
	payload := []byte(`{"source_platform":"melink","room_key":"43","person_id":"person-other","source_display_name":"示例成员10","telegram_enabled":false}`)
	mux.ServeHTTP(res, adminRequest(http.MethodPost, "/api/delivery/rules", payload, cookie))
	if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), "already bound") {
		t.Fatalf("reassign bound source = %d, body=%s", res.Code, res.Body.String())
	}
	if _, found := accounts.DeliveryRule(PlatformMELink, "43"); found {
		t.Fatal("delivery rule was saved even though source belongs to another person")
	}
}

func TestSourceOptionsExposeConfiguredTikTokCollectorsWithoutCredentials(t *testing.T) {
	state, err := collectors.NewStateStore(filepath.Join(t.TempDir(), "collector-state.json"))
	if err != nil {
		t.Fatal(err)
	}
	runtime := collectors.NewRuntime(state, collectors.RetryPolicy{}, time.Now,
		collectors.RuntimeSchedule{Collector: dashboardTestCollector{key: "melink:artist-a"}},
		collectors.RuntimeSchedule{Collector: dashboardTestCollector{key: "joylink:artist-b"}},
		collectors.RuntimeSchedule{Collector: dashboardTestCollector{key: "tiktok:creator-c"}},
		collectors.RuntimeSchedule{Collector: dashboardTestCollector{key: "tiktoklive:creator-d"}},
	)
	dashboard := NewDashboard(nil, "")
	dashboard.SetCollectorRuntime(runtime)
	options, err := dashboard.sourceOptions()
	if err != nil {
		t.Fatal(err)
	}
	if len(options) != 2 {
		t.Fatalf("native options = %#v", options)
	}
	wanted := map[AccountPlatform]string{
		PlatformTikTok:     "creator-c",
		PlatformTikTokLive: "creator-d",
	}
	for _, option := range options {
		accountID, ok := wanted[option.Platform]
		if !ok || option.AccountID != accountID || option.Handle != string(option.Platform)+":"+accountID || !option.Enabled || option.Bound {
			t.Fatalf("unexpected native option: %#v", option)
		}
		delete(wanted, option.Platform)
	}
	if len(wanted) != 0 {
		t.Fatalf("missing native options: %#v", wanted)
	}
}
