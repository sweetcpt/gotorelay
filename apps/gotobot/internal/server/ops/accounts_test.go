package ops

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"gotobot/internal/scheduler/tasks"
)

func TestAccountStorePersistsCredentialReferenceWithoutExposingIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ops-accounts.json")
	store, err := NewAccountStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertAccount(Account{
		ID:            "bili-main",
		Platform:      PlatformBilibili,
		DisplayName:   "Bilibili Main",
		Purpose:       AccountPurposeUpload,
		Enabled:       true,
		Status:        AccountReady,
		CredentialRef: "credential://bili-main",
	}); err != nil {
		t.Fatal(err)
	}

	accounts := store.Accounts()
	if len(accounts) != 1 || accounts[0].CredentialRef != "" {
		t.Fatalf("safe accounts = %#v", accounts)
	}
	body, err := json.Marshal(accounts)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) == "" || strings.Contains(string(body), "credential://") || strings.Contains(string(body), "CredentialRef") {
		t.Fatalf("safe account JSON exposed credential reference: %s", body)
	}

	reloaded, err := NewAccountStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := reloaded.Accounts(); len(got) != 1 || got[0].ID != "bili-main" || got[0].CredentialRef != "" {
		t.Fatalf("reloaded safe accounts = %#v", got)
	}
}

func TestAccountStoreValidatesVerifiedTargetsAndFixedUploadAccounts(t *testing.T) {
	store, err := NewAccountStore(filepath.Join(t.TempDir(), "ops-accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertAccount(Account{ID: "bili-main", Platform: PlatformBilibili, DisplayName: "Bilibili Main", Purpose: AccountPurposeUpload, Enabled: true, Status: AccountReady}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertTelegramTarget(TelegramTarget{ID: "tg-main", ChatID: 1001, DisplayName: "Primary", Enabled: true, Verification: TargetVerified}); err != nil {
		t.Fatal(err)
	}
	rule := RoomDeliveryRule{RoomKey: "room_demo_28", TelegramEnabled: true, TelegramTargetIDs: []string{"tg-main"}, BilibiliEnabled: true, BilibiliAccountID: "bili-main"}
	if err := store.UpsertRoomRule(rule); err != nil {
		t.Fatal(err)
	}
	if got, ok := store.RoomRule("room_demo_28"); !ok || got.BilibiliAccountID != "bili-main" || len(got.TelegramTargetIDs) != 1 {
		t.Fatalf("stored room rule = %#v, found=%t", got, ok)
	}

	if err := store.UpsertRoomRule(RoomDeliveryRule{RoomKey: "rt_bad", BilibiliEnabled: true, BilibiliAccountID: "tg-main"}); err == nil {
		t.Fatal("accepted a non-Bilibili fixed upload account")
	}
	if err := store.UpsertTelegramTarget(TelegramTarget{ID: "tg-pending", ChatID: 1002, DisplayName: "Pending", Enabled: true, Verification: TargetPending}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertRoomRule(RoomDeliveryRule{RoomKey: "rt_pending", TelegramEnabled: true, TelegramTargetIDs: []string{"tg-pending"}}); err == nil {
		t.Fatal("accepted an unverified Telegram target")
	}
}

func TestAccountStoreSelectsOnlyEligibleDownloadAccount(t *testing.T) {
	store, err := NewAccountStore(filepath.Join(t.TempDir(), "ops-accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 7, 19, 12, 0, 0, 0, time.UTC)
	for _, account := range []Account{
		{ID: "x-cooling", Platform: PlatformX, DisplayName: "Cooling", Purpose: AccountPurposeDownload, Enabled: true, Status: AccountCoolingDown, CooldownUntil: now.Add(time.Minute)},
		{ID: "x-ready", Platform: PlatformX, DisplayName: "Ready", Purpose: AccountPurposeDownload, Enabled: true, Status: AccountReady},
		{ID: "x-upload", Platform: PlatformX, DisplayName: "Upload", Purpose: AccountPurposeUpload, Enabled: true, Status: AccountReady},
	} {
		if err := store.UpsertAccount(account); err != nil {
			t.Fatal(err)
		}
	}
	got, ok := store.SelectDownloadAccount(PlatformX, now)
	if !ok || got.ID != "x-ready" {
		t.Fatalf("selected account = %#v, found=%t", got, ok)
	}
}

func TestAccountStoreDefaultsNewAccountsToUnavailableAndBothPurposes(t *testing.T) {
	store, err := NewAccountStore(filepath.Join(t.TempDir(), "ops-accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertAccount(Account{ID: "ins-main", Platform: PlatformInstagram, DisplayName: "Instagram Main"}); err != nil {
		t.Fatal(err)
	}
	got := store.Accounts()
	if len(got) != 1 || got[0].Status != AccountUnavailable || got[0].Purpose != AccountPurposeBoth {
		t.Fatalf("defaulted account = %#v", got)
	}
}

func TestAccountStoreAppliesBoundedDownloadCooldownAndRecordsFixedUploadFailure(t *testing.T) {
	store, err := NewAccountStore(filepath.Join(t.TempDir(), "ops-accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 7, 19, 12, 0, 0, 0, time.UTC)
	if err := store.UpsertAccount(Account{ID: "x-main", Platform: PlatformX, DisplayName: "X Main", Purpose: AccountPurposeDownload, Enabled: true, Status: AccountReady}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertAccount(Account{ID: "bili-main", Platform: PlatformBilibili, DisplayName: "Bili Main", Purpose: AccountPurposeUpload, Enabled: true, Status: AccountReady}); err != nil {
		t.Fatal(err)
	}
	first, err := store.RecordDownloadFailure("x-main", "rate_limited", now)
	if err != nil || first.Status != AccountCoolingDown || !first.CooldownUntil.Equal(now.Add(15*time.Minute)) {
		t.Fatalf("first cooldown = %#v, err=%v", first, err)
	}
	second, err := store.RecordDownloadFailure("x-main", "rate_limited", now.Add(16*time.Minute))
	if err != nil || !second.CooldownUntil.Equal(now.Add(16*time.Minute+30*time.Minute)) {
		t.Fatalf("second cooldown = %#v, err=%v", second, err)
	}
	if err := store.RecordFixedUploadFailure("room_demo_28", PlatformBilibili, "bili-main", "upload", "upload_failed", now); err != nil {
		t.Fatal(err)
	}
	if selected, found := store.SelectDownloadAccount(PlatformX, now.Add(30*time.Minute)); found || selected.ID != "" {
		t.Fatalf("failed download account was selected: %#v", selected)
	}
	failures := store.Failures()
	if len(failures) != 1 || failures[0].RoomKey != "room_demo_28" || failures[0].AccountDisplayName != "Bili Main" || failures[0].NotificationStatus != "pending" {
		t.Fatalf("failures = %#v", failures)
	}
}

func TestAccountStoreManualRecoveryClearsDownloadCooldown(t *testing.T) {
	store, err := NewAccountStore(filepath.Join(t.TempDir(), "ops-accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertAccount(Account{ID: "x-main", Platform: PlatformX, DisplayName: "X Main", Purpose: AccountPurposeDownload, Enabled: true, Status: AccountReady}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 7, 19, 12, 0, 0, 0, time.UTC)
	if _, err := store.RecordDownloadFailure("x-main", "rate_limited", now); err != nil {
		t.Fatal(err)
	}
	recovered, err := store.RecoverAccount("x-main", now.Add(time.Minute))
	if err != nil || recovered.Status != AccountReady || !recovered.CooldownUntil.IsZero() {
		t.Fatalf("recovered account = %#v, err=%v", recovered, err)
	}
	if selected, found := store.SelectDownloadAccount(PlatformX, now.Add(time.Minute)); !found || selected.ID != "x-main" {
		t.Fatalf("recovered account not selectable: %#v, found=%t", selected, found)
	}
}

func TestAccountStoreFreezesRoomDeliverySnapshotWithFixedUploadAccounts(t *testing.T) {
	store, err := NewAccountStore(filepath.Join(t.TempDir(), "ops-accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, account := range []Account{
		{ID: "bili-main", Platform: PlatformBilibili, DisplayName: "Bili Main", Purpose: AccountPurposeUpload, Enabled: true, Status: AccountReady},
		{ID: "acfun-main", Platform: PlatformAcfun, DisplayName: "AcFun Main", Purpose: AccountPurposeUpload, Enabled: true, Status: AccountReady},
	} {
		if err := store.UpsertAccount(account); err != nil {
			t.Fatal(err)
		}
	}
	for _, target := range []TelegramTarget{
		{ID: "tg-one", ChatID: 1001, DisplayName: "One", Enabled: true, Verification: TargetVerified},
		{ID: "tg-two", ChatID: 1002, DisplayName: "Two", Enabled: true, Verification: TargetVerified},
	} {
		if err := store.UpsertTelegramTarget(target); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.UpsertRoomRule(RoomDeliveryRule{RoomKey: "room_demo_28", TelegramEnabled: true, TelegramTargetIDs: []string{"tg-one", "tg-two"}, BilibiliEnabled: true, BilibiliAccountID: "bili-main", AcfunEnabled: true, AcfunAccountID: "acfun-main"}); err != nil {
		t.Fatal(err)
	}
	route, found := store.RoomRouteSnapshot("room_demo_28")
	if !found || len(route.Deliveries) != 4 {
		t.Fatalf("room route = %#v, found=%t", route, found)
	}
	if route.Deliveries[0].ID != "telegram:tg-one" || route.Deliveries[1].ID != "telegram:tg-two" || route.Deliveries[2].ID != "bilibili:bili-main" || route.Deliveries[3].ID != "acfun:acfun-main" {
		t.Fatalf("delivery IDs = %#v", route.Deliveries)
	}
	if got := route.Deliveries[2].DependsOn; len(got) != 2 || got[0] != "telegram:tg-one" || got[1] != "telegram:tg-two" {
		t.Fatalf("Bilibili dependencies = %#v", got)
	}
	manager := &Manager{}
	manager.SetRoomRules(store)
	priority := []tasks.Platform{
		tasks.PlatformBilibili, tasks.PlatformTelegram, tasks.PlatformAcfun,
	}
	manager.SetUploadPriority(priority)
	preferred, err := manager.Plan(tasks.Task{Source: tasks.RouteSource{Site: "showroom", Account: "room_demo_28"}})
	if err != nil || len(preferred.Deliveries) != 4 {
		t.Fatalf("planned deliveries: %#v, err=%v", preferred.Deliveries, err)
	}
	if len(preferred.Deliveries[2].DependsOn) != 0 || len(preferred.Deliveries[3].DependsOn) != 2 {
		t.Fatalf("Bilibili should be ready before Telegram while AcFun keeps its dependency: %#v", preferred.Deliveries)
	}
	indices := tasks.PrioritizedDeliveryIndices(preferred.Deliveries, priority)
	if preferred.Deliveries[indices[0]].Platform != tasks.PlatformBilibili {
		t.Fatalf("Bilibili was not selected first: %v", indices)
	}
	if len(route.Deliveries[2].DependsOn) != 2 {
		t.Fatal("an existing route snapshot changed")
	}
}

func TestUnifiedRouteProviderPrefersRoomRuleAndFallsBackToP3Config(t *testing.T) {
	dir := t.TempDir()
	legacy, err := NewP3ConfigStore(filepath.Join(dir, "p3.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := legacy.SetGlobal(P3RouteConfig{TitleTemplate: "legacy-title"}); err != nil {
		t.Fatal(err)
	}
	accounts, err := NewAccountStore(filepath.Join(dir, "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	provider := NewUnifiedRouteProvider(legacy, accounts)
	if fallback := provider.RouteSnapshot("", "unknown-room"); fallback.TitleTemplate != "legacy-title" {
		t.Fatalf("fallback route = %#v", fallback)
	}
	if err := accounts.UpsertAccount(Account{ID: "bili-main", Platform: PlatformBilibili, DisplayName: "Bili Main", Purpose: AccountPurposeUpload, Enabled: true, Status: AccountReady}); err != nil {
		t.Fatal(err)
	}
	if err := accounts.UpsertRoomRule(RoomDeliveryRule{RoomKey: "room_demo_28", BilibiliEnabled: true, BilibiliAccountID: "bili-main"}); err != nil {
		t.Fatal(err)
	}
	route := provider.RouteSnapshot("", "room_demo_28")
	if route.TitleTemplate != "" || len(route.Deliveries) != 1 || route.Deliveries[0].ID != "bilibili:bili-main" {
		t.Fatalf("unified room route = %#v", route)
	}
}

func TestAccountStoreImportsCookieJSONIntoRestrictedDirectoryWithoutMetadataLeak(t *testing.T) {
	dir := t.TempDir()
	metadataPath := filepath.Join(dir, "ops-accounts.json")
	credentialDir := filepath.Join(dir, "credentials")
	store, err := NewAccountStoreWithCredentials(metadataPath, credentialDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertAccount(Account{ID: "bili-main", Platform: PlatformBilibili, DisplayName: "Bili Main", Purpose: AccountPurposeUpload, Enabled: true, Status: AccountUnavailable}); err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"cookie_info":{"cookies":[]},"sso":[],"token_info":{"access_token":"test-access-token","expires_in":3600,"mid":12345,"refresh_token":"test-refresh-token"}}`)
	imported, err := store.ImportCookieJSON("bili-main", raw)
	if err != nil || imported.CredentialRef != "" || imported.Status != AccountUnavailable {
		t.Fatalf("imported account = %#v, err=%v", imported, err)
	}
	credentialPath := filepath.Join(credentialDir, "bili-main.cookie.json")
	data, err := os.ReadFile(credentialPath)
	if err != nil || string(data) != string(raw) {
		t.Fatalf("credential file data=%q err=%v", data, err)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(credentialPath)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("credential mode=%v err=%v", info.Mode(), err)
		}
	}
	metadata, err := os.ReadFile(metadataPath)
	if err != nil || strings.Contains(string(metadata), "test-access-token") || strings.Contains(string(metadata), "test-refresh-token") {
		t.Fatalf("metadata leaked credential: %s, err=%v", metadata, err)
	}
}

func TestAccountStoreRejectsBrowserCookiesForBilibiliUploadAccount(t *testing.T) {
	dir := t.TempDir()
	credentialDir := filepath.Join(dir, "credentials")
	store, err := NewAccountStoreWithCredentials(filepath.Join(dir, "accounts.json"), credentialDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertAccount(Account{ID: "bili-main", Platform: PlatformBilibili, DisplayName: "Bili", Purpose: AccountPurposeUpload, Status: AccountUnavailable}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(credentialDir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(credentialDir, "bili-main.cookie.json")
	original := []byte(`{"cookie_info":{"cookies":[]},"sso":[],"token_info":{"access_token":"existing-token","expires_in":3600,"mid":12345,"refresh_token":"existing-refresh"}}`)
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string][]byte{
		"browser cookie list":   []byte(`[{"name":"SESSDATA","value":"browser-session"}]`),
		"incomplete login info": []byte(`{"token_info":{"access_token":"incomplete"}}`),
	} {
		if _, err := store.ImportCookieJSON("bili-main", raw); err == nil {
			t.Errorf("%s was accepted as native biliup LoginInfo", name)
		}
		got, err := os.ReadFile(path)
		if err != nil || string(got) != string(original) {
			t.Fatalf("%s changed existing credential: err=%v", name, err)
		}
	}
}

func TestAccountStoreKeepsAcFunCookieJSONImportContract(t *testing.T) {
	dir := t.TempDir()
	store, err := NewAccountStoreWithCredentials(filepath.Join(dir, "accounts.json"), filepath.Join(dir, "credentials"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertAccount(Account{ID: "ac-main", Platform: PlatformAcfun, DisplayName: "AcFun", Purpose: AccountPurposeUpload, Status: AccountUnavailable}); err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"cookie":"test-only-acfun-cookie"}`)
	if _, err := store.ImportCookieJSON("ac-main", raw); err != nil {
		t.Fatalf("existing AcFun cookie JSON contract rejected: %v", err)
	}
}

func TestAccountStoreOnlyEnablesTelegramTargetAfterSuccessfulVerification(t *testing.T) {
	store, err := NewAccountStore(filepath.Join(t.TempDir(), "ops-accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertTelegramTarget(TelegramTarget{ID: "tg-main", ChatID: 1001, DisplayName: "Primary", Verification: TargetPending}); err != nil {
		t.Fatal(err)
	}
	verified, err := store.MarkTelegramTargetVerified("tg-main", time.Date(2026, 7, 19, 12, 0, 0, 0, time.UTC))
	if err != nil || !verified.Enabled || verified.Verification != TargetVerified || verified.VerifiedAt.IsZero() {
		t.Fatalf("verified target = %#v, err=%v", verified, err)
	}
}

func TestRoomRuleLookupIsCaseInsensitive(t *testing.T) {
	// Rules are stored with the operator's key casing (ROOM_DEMO_18) but
	// routing normalises the source account to lower case. An exact-only
	// lookup meant a configured rule never took effect.
	store, err := NewAccountStore(filepath.Join(t.TempDir(), "ops-accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertTelegramTarget(TelegramTarget{ID: "tg", ChatID: -1001, DisplayName: "频道", Enabled: true, Verification: TargetVerified}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertRoomRule(RoomDeliveryRule{RoomKey: "ROOM_DEMO_18", TelegramEnabled: true, TelegramTargetIDs: []string{"tg"}}); err != nil {
		t.Fatal(err)
	}

	for _, probe := range []string{"ROOM_DEMO_18", "room_demo_18", "  room_demo_18  "} {
		rule, found := store.RoomRule(probe)
		if !found {
			t.Fatalf("lookup %q did not find the rule", probe)
		}
		if rule.RoomKey != "ROOM_DEMO_18" {
			t.Fatalf("stored casing should be preserved, got %q", rule.RoomKey)
		}
	}
	if _, found := store.RoomRule("OTHER_ROOM"); found {
		t.Fatal("unrelated room must not match")
	}
}

func TestAccountStorePersistsNotificationRulesAndRuntimeIntegrationGates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ops-accounts.json")
	store, err := NewAccountStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertAccount(Account{ID: "x-main", Platform: PlatformX, DisplayName: "X main", Purpose: AccountPurposeDownload, Enabled: true, Status: AccountReady}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertTelegramTarget(TelegramTarget{ID: "log-channel", Platform: PlatformTelegram, ChatID: -100123, DisplayName: "Log channel", Enabled: true, Verification: TargetVerified}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertNotificationRule(NotificationRule{ID: "recording-events", Name: "Recording events", Enabled: true, EventTypes: []string{"recording.completed"}, TargetIDs: []string{"log-channel"}}); err != nil {
		t.Fatal(err)
	}
	if got := store.NotificationTargets("recording.completed"); len(got) != 1 || got[0].ID != "log-channel" {
		t.Fatalf("notification runtime targets = %#v", got)
	}
	if selected, ok := store.SelectDownloadAccount(PlatformX, time.Now()); !ok || selected.ID != "x-main" {
		t.Fatalf("download account before disable = %#v, found=%t", selected, ok)
	}
	if _, err := store.SetPlatformEnabled(PlatformTelegram, false); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SetPlatformEnabled(PlatformX, false); err != nil {
		t.Fatal(err)
	}
	if got := store.NotificationTargets("recording.completed"); len(got) != 0 {
		t.Fatalf("disabled Telegram returned notification targets: %#v", got)
	}
	if selected, ok := store.SelectDownloadAccount(PlatformX, time.Now()); ok || selected.ID != "" {
		t.Fatalf("disabled X selected download account: %#v, found=%t", selected, ok)
	}

	reloaded, err := NewAccountStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.PlatformEnabled(PlatformTelegram) || reloaded.PlatformEnabled(PlatformX) {
		t.Fatalf("integration gates did not persist: %#v", reloaded.IntegrationSettings())
	}
	if got := reloaded.NotificationRules(); len(got) != 1 || got[0].TargetIDs[0] != "log-channel" {
		t.Fatalf("notification rules after restart = %#v", got)
	}
	if err := reloaded.DeleteTelegramTarget("log-channel"); err == nil || !strings.Contains(err.Error(), "notification rule") {
		t.Fatalf("referenced target deletion error = %v", err)
	}
	if err := reloaded.DeleteNotificationRule("recording-events"); err != nil {
		t.Fatal(err)
	}
	if err := reloaded.DeleteTelegramTarget("log-channel"); err != nil {
		t.Fatal(err)
	}
}

func TestAccountStorePlatformGatesRemoveDisabledRoomDeliveries(t *testing.T) {
	store, err := NewAccountStore(filepath.Join(t.TempDir(), "ops-accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertTelegramTarget(TelegramTarget{ID: "tg", Platform: PlatformTelegram, ChatID: 1001, DisplayName: "Telegram", Enabled: true, Verification: TargetVerified}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertAccount(Account{ID: "bili", Platform: PlatformBilibili, DisplayName: "Bili", Purpose: AccountPurposeUpload, Enabled: true, Status: AccountReady}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertRoomRule(RoomDeliveryRule{RoomKey: "room", TelegramEnabled: true, TelegramTargetIDs: []string{"tg"}, BilibiliEnabled: true, BilibiliAccountID: "bili"}); err != nil {
		t.Fatal(err)
	}
	if route, ok := store.RoomRouteSnapshot("room"); !ok || len(route.Deliveries) != 2 {
		t.Fatalf("route before disable = %#v, found=%t", route, ok)
	}
	if _, err := store.SetPlatformEnabled(PlatformTelegram, false); err != nil {
		t.Fatal(err)
	}
	if route, _ := store.RoomRouteSnapshot("room"); len(route.Deliveries) != 1 || route.Deliveries[0].Platform != tasks.PlatformBilibili || len(route.Deliveries[0].DependsOn) != 0 {
		t.Fatalf("route after Telegram disable = %#v", route)
	}
	if _, err := store.SetPlatformEnabled(PlatformBilibili, false); err != nil {
		t.Fatal(err)
	}
	if route, _ := store.RoomRouteSnapshot("room"); len(route.Deliveries) != 0 {
		t.Fatalf("route after all disables = %#v", route)
	}
}

// TestAccountStoreBilibiliOnlyP3RouteUsesOptionalDelivery pins the real
// AccountStore route semantics for a Telegram-disabled room.
//
// The route that reaches the P3 recording state machine is Bilibili-only and
// the Bilibili delivery is Optional, with no dependency left to wait for. That
// shape is legitimate, so the state machine must cope with a route that has no
// required obligation at all. This test exists to stop a future "fix" that
// makes Bilibili required just to satisfy a completion test: changing Required
// here would change what the route means for every room.
func TestAccountStoreBilibiliOnlyP3RouteUsesOptionalDelivery(t *testing.T) {
	store, err := NewAccountStore(filepath.Join(t.TempDir(), "ops-accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertTelegramTarget(TelegramTarget{
		ID: "tg", Platform: PlatformTelegram, ChatID: 1001, DisplayName: "Telegram",
		Enabled: true, Verification: TargetVerified,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertAccount(Account{
		ID: "bili", Platform: PlatformBilibili, DisplayName: "Bili",
		Purpose: AccountPurposeUpload, Enabled: true, Status: AccountReady,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertRoomRule(RoomDeliveryRule{
		RoomKey: "room_demo_28", TelegramEnabled: true, TelegramTargetIDs: []string{"tg"},
		BilibiliEnabled: true, BilibiliAccountID: "bili",
	}); err != nil {
		t.Fatal(err)
	}

	before, found := store.RoomRouteSnapshot("room_demo_28")
	if !found || len(before.Deliveries) != 2 {
		t.Fatalf("route before disable = %#v, found=%t", before, found)
	}
	if !before.Deliveries[0].Required {
		t.Fatalf("the Telegram delivery should be the required one: %#v", before.Deliveries[0])
	}

	if _, err := store.SetPlatformEnabled(PlatformTelegram, false); err != nil {
		t.Fatal(err)
	}

	route, found := store.RoomRouteSnapshot("room_demo_28")
	if !found {
		t.Fatal("room route disappeared after disabling Telegram")
	}
	if len(route.Deliveries) != 1 {
		t.Fatalf("deliveries after Telegram disable = %#v", route.Deliveries)
	}
	delivery := route.Deliveries[0]
	if delivery.Platform != tasks.PlatformBilibili {
		t.Fatalf("platform = %s, want %s", delivery.Platform, tasks.PlatformBilibili)
	}
	if delivery.Required {
		t.Fatal("the Bilibili-only route must stay optional: making it required changes route semantics")
	}
	if len(delivery.DependsOn) != 0 {
		t.Fatalf("depends_on = %#v, want empty (Telegram is gone)", delivery.DependsOn)
	}
}

func TestUnifiedRouteProviderFiltersLegacyP3RouteByIntegrationSettings(t *testing.T) {
	dir := t.TempDir()
	legacy, err := NewP3ConfigStore(filepath.Join(dir, "p3.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := legacy.UpsertAccount(P3Account{ID: "bili-main", DisplayName: "Bili", Enabled: true, Status: P3AccountActive}); err != nil {
		t.Fatal(err)
	}
	if err := legacy.SetGlobal(P3RouteConfig{BilibiliAccounts: []string{"bili-main"}}); err != nil {
		t.Fatal(err)
	}
	accounts, err := NewAccountStore(filepath.Join(dir, "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	provider := NewUnifiedRouteProvider(legacy, accounts)
	before := provider.RouteSnapshot("", "unconfigured-room")
	if len(before.Deliveries) < 2 {
		t.Fatalf("legacy route before gates = %#v", before)
	}
	if _, err := accounts.SetPlatformEnabled(PlatformTelegram, false); err != nil {
		t.Fatal(err)
	}
	if _, err := accounts.SetPlatformEnabled(PlatformBilibili, false); err != nil {
		t.Fatal(err)
	}
	after := provider.RouteSnapshot("", "unconfigured-room")
	for _, delivery := range after.Deliveries {
		if delivery.Platform == tasks.PlatformTelegram || delivery.Platform == tasks.PlatformBilibili {
			t.Fatalf("disabled platform remained in legacy route: %#v", after)
		}
	}
}

func TestAccountStoreCredentialReferenceIsRuntimeOnly(t *testing.T) {
	store, err := NewAccountStoreWithCredentials(filepath.Join(t.TempDir(), "accounts.json"), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertAccount(Account{ID: "ac-main", Platform: PlatformAcfun, DisplayName: "AcFun", Purpose: AccountPurposeUpload, Enabled: true, Status: AccountReady}); err != nil {
		t.Fatal(err)
	}
	secretFile := filepath.Join(t.TempDir(), "acfun.json")
	if err := os.WriteFile(secretFile, []byte(`{"cookie":"secret"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	updated, err := store.SetCredentialReference("ac-main", "file:"+secretFile)
	if err != nil {
		t.Fatal(err)
	}
	if !updated.CredentialPresent || updated.CredentialRef != "" {
		t.Fatalf("safe account = %#v", updated)
	}
	ref, ok := store.CredentialReference("ac-main")
	if !ok || ref != "file:"+secretFile {
		t.Fatalf("ref=%q ok=%v", ref, ok)
	}
	if _, err := store.SetCredentialReference("ac-main", "plaintext-secret"); err == nil {
		t.Fatal("plaintext credential ref accepted")
	}
	body, err := json.Marshal(store.Accounts())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), secretFile) || strings.Contains(string(body), "credential_ref") {
		t.Fatalf("public accounts leaked ref: %s", body)
	}
}
