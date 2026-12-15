package ops

import (
	"testing"
	"time"

	"gotobot/internal/store"
)

func TestSQLiteAccountStorePersistsNormalizedRulesAndFailureState(t *testing.T) {
	db, err := store.Open(t.Context(), t.TempDir()+"/gotorelay.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	credentialDir := t.TempDir() + "/credentials"
	accounts, err := NewSQLiteAccountStore(db, credentialDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := accounts.UpsertAccount(Account{ID: "bili-main", Platform: PlatformBilibili, DisplayName: "Bili main", Purpose: AccountPurposeUpload, Enabled: true, Status: AccountReady, CredentialRef: "secretref:bili-main"}); err != nil {
		t.Fatal(err)
	}
	if err := accounts.UpsertTelegramTarget(TelegramTarget{ID: "tg-main", ChatID: -100123, DisplayName: "main", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := accounts.MarkTelegramTargetVerified("tg-main", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if err := accounts.UpsertOpenListTarget(OpenListTarget{ID: "open-main", DisplayName: "OpenList", BaseURL: "https://files.example.invalid", MountPath: "/media", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := accounts.UpsertNotificationRule(NotificationRule{ID: "notice-main", Name: "notice", Enabled: true, EventTypes: []string{"collector.live_start"}, TargetIDs: []string{"tg-main"}}); err != nil {
		t.Fatal(err)
	}
	if err := accounts.UpsertRoomRule(RoomDeliveryRule{RoomKey: "room-1", SourcePlatform: PlatformShowroom, TelegramEnabled: true, TelegramTargetIDs: []string{"tg-main"}, OpenListTargetIDs: []string{"open-main"}, Tags: []string{"地下偶像", "live"}}); err != nil {
		t.Fatal(err)
	}
	if err := accounts.UpsertRoomRule(RoomDeliveryRule{RoomKey: "creator", SourcePlatform: PlatformInstagram}); err != nil {
		t.Fatal(err)
	}
	if _, err := accounts.SetPlatformEnabled(PlatformTelegram, false); err != nil {
		t.Fatal(err)
	}
	if err := accounts.RecordFixedUploadFailure("room-1", PlatformBilibili, "bili-main", "upload", "upload_failed", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}

	reloaded, err := NewSQLiteAccountStore(db, credentialDir)
	if err != nil {
		t.Fatal(err)
	}
	if ref, ok := reloaded.CredentialReference("bili-main"); !ok || ref != "secretref:bili-main" {
		t.Fatalf("credential reference lost: %q %v", ref, ok)
	}
	if targets := reloaded.TelegramTargets(); len(targets) != 1 || targets[0].Verification != TargetVerified {
		t.Fatalf("Telegram targets not restored: %#v", targets)
	}
	rules := reloaded.RoomRules()
	if len(rules) != 2 {
		t.Fatalf("normalized room rules not restored: %#v", rules)
	}
	var showroomRule *RoomDeliveryRule
	for i := range rules {
		if rules[i].SourcePlatform == PlatformShowroom {
			showroomRule = &rules[i]
		}
	}
	if showroomRule == nil || len(showroomRule.TelegramTargetIDs) != 1 || len(showroomRule.OpenListTargetIDs) != 1 || len(showroomRule.Tags) != 2 {
		t.Fatalf("normalized room rule children not restored: %#v", rules)
	}
	if rule, ok := reloaded.DeliveryRule(PlatformInstagram, "creator"); !ok || rule.RoomKey != "creator" {
		t.Fatalf("namespaced source rule lookup failed: %#v %v", rule, ok)
	}
	if rules := reloaded.NotificationRules(); len(rules) != 1 || len(rules[0].EventTypes) != 1 || len(rules[0].TargetIDs) != 1 {
		t.Fatalf("notification rule children not restored: %#v", rules)
	}
	settings := reloaded.IntegrationSettings()
	telegramDisabled := false
	for _, setting := range settings {
		if setting.Platform == PlatformTelegram && !setting.Enabled {
			telegramDisabled = true
		}
	}
	if !telegramDisabled {
		t.Fatalf("integration gate not restored: %#v", settings)
	}
	if failures := reloaded.Failures(); len(failures) != 1 || failures[0].ErrorCode != "upload_failed" {
		t.Fatalf("delivery failure history not restored: %#v", failures)
	}
	if accounts := reloaded.Accounts(); len(accounts) != 1 || accounts[0].Status != AccountFailed {
		t.Fatalf("account failure state not restored: %#v", accounts)
	}
}
