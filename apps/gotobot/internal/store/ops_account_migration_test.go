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
	legacy := `{"schema_version":4,"accounts":{"bili-main":{"id":"bili-main","platform":"bilibili","display_name":"Bili","purpose":"upload","enabled":true,"status":"ready","credential_ref":"secretref:bili-main"}},"telegram_targets":{"tg-main":{"id":"tg-main","platform":"telegram","chat_id":-100123,"display_name":"main","enabled":true,"verification":"verified","admin_alert":true}},"openlist_targets":{"open-main":{"id":"open-main","display_name":"OpenList","base_url":"https://files.example.invalid","mount_path":"/media","account_id":"open-main","verify_mode":"auto","enabled":true}},"room_rules":{"room-1":{"room_key":"room-1","source_platform":"showroom","telegram_enabled":true,"telegram_target_ids":["tg-main"],"openlist_target_ids":["open-main"],"tags":["live","idol"],"version":1},"instagram:creator":{"room_key":"creator","source_platform":"instagram","telegram_enabled":false,"version":2}},"notification_rules":{"notice-main":{"id":"notice-main","name":"notice","enabled":true,"event_types":["collector.live_start"],"target_ids":["tg-main"]}},"integrations":{"telegram":{"platform":"telegram","enabled":false}},"failures":[{"id":"failure-1","room_key":"room-1","platform":"bilibili","account_id":"bili-main","account_display_name":"Bili","stage":"upload","error_code":"upload_failed","notification_status":"pending","occurred_at":"2026-12-14T12:00:00Z","current":true}]}`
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
	if len(state.RoomRules) != 2 {
		t.Fatalf("room rule relations not projected: %#v", state.RoomRules)
	}
	var showroomRule *OpsRoomRuleRow
	var instagramRule *OpsRoomRuleRow
	for i := range state.RoomRules {
		if state.RoomRules[i].SourcePlatform == "showroom" {
			showroomRule = &state.RoomRules[i]
		}
		if state.RoomRules[i].SourcePlatform == "instagram" {
			instagramRule = &state.RoomRules[i]
		}
	}
	if showroomRule == nil || len(showroomRule.TelegramTargetIDs) != 1 || len(showroomRule.OpenListTargetIDs) != 1 || len(showroomRule.Tags) != 2 {
		t.Fatalf("showroom rule relations not projected: %#v", state.RoomRules)
	}
	if instagramRule == nil || instagramRule.RoomKey != "creator" {
		t.Fatalf("namespaced source rule identity not preserved: %#v", state.RoomRules)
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

func TestProjectLegacyOpsAccountsPreservesSameHandleAcrossPlatformsAndSwitches(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "gotorelay.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	path := filepath.Join(t.TempDir(), "ops-accounts.json")
	legacy := `{"schema_version":4,"room_rules":{
		"alice":{"room_key":"alice","source_platform":"showroom","telegram_enabled":true,"telegram_target_ids":["tg-1"],"tags":["sr"]},
		"x:alice":{"room_key":"alice","source_platform":"x","telegram_enabled":false,"bilibili_enabled":true,"tags":["x-tag"]},
		"instagram:alice":{"room_key":"alice","source_platform":"instagram","telegram_enabled":true,"openlist_enabled":true,"tags":["ig-tag"]}
	},"integrations":{"telegram":{"platform":"telegram","enabled":true},"bilibili":{"platform":"bilibili","enabled":false},"acfun":{"platform":"acfun","enabled":false}}}`
	if err := os.WriteFile(path, []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := db.StageLegacy(ctx, []LegacySource{{Kind: LegacyOpsAccounts, Path: path}}); err != nil {
		t.Fatal(err)
	}
	if count, err := db.ProjectLegacyOpsAccounts(ctx); err != nil || count != 1 {
		t.Fatalf("first projection count=%d err=%v", count, err)
	}
	// Repeat projection is idempotent.
	if count, err := db.ProjectLegacyOpsAccounts(ctx); err != nil || count != 1 {
		t.Fatalf("second projection count=%d err=%v", count, err)
	}
	state, err := db.LoadOpsAccountState()
	if err != nil {
		t.Fatal(err)
	}
	if len(state.RoomRules) != 3 {
		t.Fatalf("expected 3 rules across platforms, got %d: %#v", len(state.RoomRules), state.RoomRules)
	}
	byPlatform := map[string]OpsRoomRuleRow{}
	for _, r := range state.RoomRules {
		byPlatform[r.SourcePlatform] = r
	}
	if byPlatform["showroom"].RoomKey != "alice" || !byPlatform["showroom"].TelegramEnabled || len(byPlatform["showroom"].Tags) != 1 || byPlatform["showroom"].Tags[0] != "sr" {
		t.Fatalf("showroom rule corrupted: %#v", byPlatform["showroom"])
	}
	if byPlatform["x"].RoomKey != "alice" || byPlatform["x"].TelegramEnabled || !byPlatform["x"].BilibiliEnabled || len(byPlatform["x"].Tags) != 1 || byPlatform["x"].Tags[0] != "x-tag" {
		t.Fatalf("x rule corrupted: %#v", byPlatform["x"])
	}
	if byPlatform["instagram"].RoomKey != "alice" || !byPlatform["instagram"].OpenListEnabled || len(byPlatform["instagram"].Tags) != 1 || byPlatform["instagram"].Tags[0] != "ig-tag" {
		t.Fatalf("instagram rule corrupted: %#v", byPlatform["instagram"])
	}
	// Re-persisting via runtime ReplaceOpsAccountState keeps all 3 rules and integration switches intact.
	if err := db.ReplaceOpsAccountState(state); err != nil {
		t.Fatalf("runtime replace failed: %v", err)
	}
	reloaded, err := db.LoadOpsAccountState()
	if err != nil || len(reloaded.RoomRules) != 3 || len(reloaded.Integrations) != 3 {
		t.Fatalf("reloaded rules=%d integrations=%d err=%v", len(reloaded.RoomRules), len(reloaded.Integrations), err)
	}
}
