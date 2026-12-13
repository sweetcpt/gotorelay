package ops

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestShowroomBilibiliConfigAPIChangesOnlyEnabledFlag(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	original := []byte(`{"bilibili_upload":true,"biliup":{"rooms":["room-a"]},"acfun":{"rooms":[]}}`)
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := NewShowroomBilibiliStore(path)
	if err != nil {
		t.Fatal(err)
	}
	dashboard, _, _, _, mux := newAdminDashboard(t)
	dashboard.SetShowroomBilibiliStore(store)
	cookie := csrfCookie(t, mux)
	res := httptest.NewRecorder()
	req := adminRequest(http.MethodPut, "/api/integrations/showroom-bilibili", []byte(`{"enabled":false}`), cookie)
	mux.ServeHTTP(res, req)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"enabled":false`) || !strings.Contains(res.Body.String(), `"room_count":1`) {
		t.Fatalf("update = %d, body=%s", res.Code, res.Body.String())
	}
	updated, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(updated, []byte(`"biliup"`)) || !bytes.Contains(updated, []byte(`"room-a"`)) || !bytes.Contains(updated, []byte(`"acfun"`)) || !bytes.Contains(updated, []byte(`"bilibili_upload": false`)) {
		t.Fatalf("unexpected config rewrite: %s", updated)
	}
	backups, err := filepath.Glob(path + ".bak.*_platform_toggle*")
	if err != nil || len(backups) != 1 {
		t.Fatalf("platform toggle recovery backup=%v err=%v", backups, err)
	}
	backup, err := os.ReadFile(backups[0])
	if err != nil || !bytes.Equal(backup, original) {
		t.Fatalf("platform toggle backup did not preserve the original config: err=%v", err)
	}
}

func TestShowroomPlatformConfigReadsAndPreservesObjectFlags(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	original := []byte(`{
  "bilibili_upload":{"enabled":true,"account":"bili-main"},
  "acfun_upload":{"enabled":true,"account":"acfun-main"},
  "tg_upload":{"enabled":true,"chat":"alerts"},
  "biliup":{"rooms":["room-a"]},
  "acfun":{"rooms":["room-b"]},
  "unrelated":{"secret_ref":"do-not-change"}
}`)
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := NewShowroomBilibiliStore(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, platform := range []AccountPlatform{PlatformTelegram, PlatformBilibili, PlatformAcfun} {
		cfg, err := store.ReadPlatform(platform)
		if err != nil {
			t.Fatalf("read %s: %v", platform, err)
		}
		if !cfg.Enabled {
			t.Fatalf("%s object-form flag was not read as enabled", platform)
		}
		if _, err := store.SetPlatformEnabled(platform, false); err != nil {
			t.Fatalf("disable %s: %v", platform, err)
		}
	}
	updated, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, marker := range [][]byte{
		[]byte(`"account": "bili-main"`),
		[]byte(`"account": "acfun-main"`),
		[]byte(`"chat": "alerts"`),
		[]byte(`"secret_ref": "do-not-change"`),
	} {
		if !bytes.Contains(updated, marker) {
			t.Fatalf("object-form config lost %s: %s", marker, updated)
		}
	}
	for _, platform := range []AccountPlatform{PlatformTelegram, PlatformBilibili, PlatformAcfun} {
		cfg, err := store.ReadPlatform(platform)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Enabled {
			t.Fatalf("%s did not persist disabled state", platform)
		}
	}
}

func TestShowroomRecorderRoomConfigAddIsIdempotentAndRecoverable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	original := []byte(`{"rooms":["ROOM_A"],"bilibili_upload":true,"biliup":{"rooms":["ROOM_A"],"token":"preserve"},"other":{"value":7}}`)
	if err := os.WriteFile(path, original, 0o640); err != nil {
		t.Fatal(err)
	}
	initialInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewShowroomBilibiliStore(path)
	if err != nil {
		t.Fatal(err)
	}
	rooms, err := store.ReadRecorderRooms()
	if err != nil || len(rooms) != 1 || rooms[0] != "ROOM_A" {
		t.Fatalf("read recorder rooms=%#v err=%v", rooms, err)
	}

	result, err := store.AddRecorderRoom("room_a")
	if err != nil || !result.AlreadyPresent || result.RestartRequired {
		t.Fatalf("duplicate add result=%#v err=%v", result, err)
	}
	unchanged, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(unchanged, original) {
		t.Fatalf("duplicate add changed config: err=%v", err)
	}

	result, err = store.AddRecorderRoom("ROOM_DEMO_28")
	if err != nil || !result.Added || !result.RestartRequired || result.BackupFile == "" {
		t.Fatalf("new room result=%#v err=%v", result, err)
	}
	updated, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(updated, []byte(`"ROOM_DEMO_28"`)) || !bytes.Contains(updated, []byte(`"token": "preserve"`)) || !bytes.Contains(updated, []byte(`"value": 7`)) {
		t.Fatalf("room add did not preserve recorder config: %s", updated)
	}
	backup, err := os.ReadFile(filepath.Join(filepath.Dir(path), result.BackupFile))
	if err != nil || !bytes.Equal(backup, original) {
		t.Fatalf("recoverable config backup mismatch: err=%v", err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != initialInfo.Mode().Perm() {
		t.Fatalf("config mode changed: mode=%v err=%v", info.Mode().Perm(), err)
	}
}

func TestShowroomRecorderRoomConfigRejectsUnknownSchemaWithoutWriting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	original := []byte(`{"biliup":{"rooms":["room-a"]}}`)
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := NewShowroomBilibiliStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddRecorderRoom("room-b"); err == nil {
		t.Fatal("room add accepted a config without the recorder's top-level rooms list")
	}
	updated, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(updated, original) {
		t.Fatalf("rejected room add changed config: err=%v", err)
	}
}

func TestShowroomRecorderRoomConfigAPIWritesOnlyWithAdminCSRF(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"rooms":["ROOM_A"],"biliup":{"rooms":["ROOM_A"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := NewShowroomBilibiliStore(path)
	if err != nil {
		t.Fatal(err)
	}
	dashboard, _, _, _, mux := newAdminDashboard(t)
	dashboard.SetShowroomBilibiliStore(store)
	cookie := csrfCookie(t, mux)
	res := httptest.NewRecorder()
	req := adminRequest(http.MethodPost, "/api/showroom/rooms", []byte(`{"room_key":"ROOM_DEMO_28"}`), cookie)
	mux.ServeHTTP(res, req)
	if res.Code != http.StatusCreated || !strings.Contains(res.Body.String(), `"restart_required":true`) || !strings.Contains(res.Body.String(), `"backup_file"`) {
		t.Fatalf("add room API = %d, body=%s", res.Code, res.Body.String())
	}
	res = httptest.NewRecorder()
	get := adminRequest(http.MethodGet, "/api/showroom/rooms", nil, cookie)
	mux.ServeHTTP(res, get)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"ROOM_DEMO_28"`) {
		t.Fatalf("list room config API = %d, body=%s", res.Code, res.Body.String())
	}
}

func TestShowroomPlatformConfigRejectsMalformedRoomBlock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"bilibili_upload":true,"biliup":"not-an-object"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := NewShowroomBilibiliStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ReadPlatform(PlatformBilibili); err == nil {
		t.Fatal("expected error when biliup room config block is malformed")
	}
}
