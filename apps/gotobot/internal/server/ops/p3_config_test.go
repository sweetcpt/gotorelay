package ops

import (
	"path/filepath"
	"testing"
	"time"
)

func TestP3ConfigInheritanceAndAccountMetadataNeverStoresCookie(t *testing.T) {
	path := filepath.Join(t.TempDir(), "p3-config.json")
	store, err := NewP3ConfigStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertAccount(P3Account{ID: "bili-main", DisplayName: "主账号", Enabled: true, Status: P3AccountWaiting, Cookie: "must-not-persist"}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetGlobal(P3RouteConfig{Mode: "serial", TitleTemplate: "{room_name}", BilibiliAccounts: []string{"bili-main"}}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetGroup("group-a", P3RouteConfig{Mode: "parallel", Tags: []string{"showroom"}}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetRoom("room_demo_28", P3RouteConfig{TitleTemplate: "{room_key}", BilibiliAccounts: []string{"bili-main", "bili-second"}}); err != nil {
		t.Fatal(err)
	}
	effective, err := store.Effective("group-a", "room_demo_28")
	if err != nil {
		t.Fatal(err)
	}
	if effective.Mode != "parallel" || effective.TitleTemplate != "{room_key}" || len(effective.BilibiliAccounts) != 2 || len(effective.Tags) != 1 {
		t.Fatalf("effective=%#v", effective)
	}
	reloaded, err := NewP3ConfigStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Accounts()[0].Cookie != "" {
		t.Fatalf("cookie persisted: %#v", reloaded.Accounts())
	}
}

func TestP3QRCodeExpiryMarksAccountExpired(t *testing.T) {
	store, err := NewP3ConfigStore(filepath.Join(t.TempDir(), "p3-config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertAccount(P3Account{ID: "bili-main", DisplayName: "主账号"}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 7, 19, 3, 0, 0, 0, time.UTC)
	account, err := store.BeginQR("bili-main", now)
	if err != nil || account.Status != P3AccountWaiting {
		t.Fatalf("begin qr account=%#v err=%v", account, err)
	}
	if expired := store.ExpireQR(now.Add(6 * time.Minute)); len(expired) != 1 || expired[0] != "bili-main" {
		t.Fatalf("expired=%#v", expired)
	}
	if got := store.Accounts()[0].Status; got != P3AccountExpired {
		t.Fatalf("status=%s", got)
	}
}
