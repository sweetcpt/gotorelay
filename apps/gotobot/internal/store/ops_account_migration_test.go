package store

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestProjectLegacyOpsAccountsNormalizesAllSettings(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "gotorelay.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	path := filepath.Join(t.TempDir(), "ops-accounts.json")
	legacy := `{"schema_version":4,"accounts":{"bili-main":{"id":"bili-main","platform":"bilibili","display_name":"Bili","purpose":"upload","enabled":true,"status":"ready","credential_ref":"secretref:bili-main"}},"telegram_targets":{"tg-main":{"id":"tg-main","platform":"telegram","chat_id":-100123,"display_name":"main","enabled":true,"verification":"verified","admin_alert":true}},"openlist_targets":{"open-main":{"id":"open-main","display_name":"OpenList","base_url":"https://files.example.invalid","mount_path":"/media","account_id":"open-main","verify_mode":"auto","enabled":true}},"room_rules":{"room-1":{"room_key":"room-1","source_platform":"showroom","telegram_enabled":true,"telegram_target_ids":["tg-main"],"openlist_target_ids":["open-main"],"tags":["live","idol"],"version":1}},"notification_rules":{"notice-main":{"id":"notice-main","name":"notice","enabled":true,"event_types":["collector.live_start"],"target_ids":["tg-main"]}},"integrations":{"telegram":{"platform":"telegram","enabled":false}},"failures":[{"id":"failure-1","room_key":"room-1","platform":"bilibili","account_id":"bili-main","account_display_name":"Bili","stage":"upload","error_code":"upload_failed","notification_status":"pending","occurred_at":"2026-12-14T12:00:00Z","current":true}]}`
	if err := os.WriteFile(path, []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := db.StageLegacy(ctx, []LegacySource{{Kind: LegacyOpsAccounts, Path: path}}); err != nil {
		t.Fatal(err)
	}
	count, err := db.ProjectLegacyOpsAccounts(ctx)
	if err != nil || count != 1 {
		t.Fatalf("projection count=%d err=%v", count, err)
	}
	state, err := db.LoadOpsAccountState()
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Accounts) != 1 || state.Accounts[0].CredentialRef != "secretref:bili-main" || len(state.TelegramTargets) != 1 || len(state.OpenListTargets) != 1 {
		t.Fatalf("account/target rows not projected: %#v", state)
	}
	if len(state.RoomRules) != 1 || len(state.RoomRules[0].TelegramTargetIDs) != 1 || len(state.RoomRules[0].OpenListTargetIDs) != 1 || len(state.RoomRules[0].Tags) != 2 {
		t.Fatalf("room rule relations not projected: %#v", state.RoomRules)
	}
	if len(state.NotificationRules) != 1 || len(state.NotificationRules[0].EventTypes) != 1 || len(state.NotificationRules[0].TargetIDs) != 1 || len(state.Integrations) != 1 || state.Integrations[0].Enabled || len(state.Failures) != 1 {
		t.Fatalf("notification/integration/failure state not projected: %#v", state)
	}
	if count, err := db.ProjectLegacyOpsAccounts(ctx); err != nil || count != 1 {
		t.Fatalf("repeat projection count=%d err=%v", count, err)
	}
}

func TestProjectLegacyOpsAccountsRollsBackInvalidIdentity(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "gotorelay.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	path := filepath.Join(t.TempDir(), "ops-accounts.json")
	if err := os.WriteFile(path, []byte(`{"schema_version":4,"accounts":{"wrong":{"id":"other","platform":"bilibili"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := db.StageLegacy(ctx, []LegacySource{{Kind: LegacyOpsAccounts, Path: path}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ProjectLegacyOpsAccounts(ctx); err == nil {
		t.Fatal("mismatched account identity accepted")
	}
	state, err := db.LoadOpsAccountState()
	if err != nil || len(state.Accounts) != 0 {
		t.Fatalf("partial account projection: %#v err=%v", state, err)
	}
}
