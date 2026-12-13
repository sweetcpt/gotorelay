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

	"gotobot/internal/delivery/qqlink"
)

func writeQQSettingsFixture(t *testing.T, root string) (string, string) {
	t.Helper()
	configPath := filepath.Join(root, "qq-link", "config.json")
	statusPath := filepath.Join(root, "qq-link", "gateway-status.json")
	if err := os.MkdirAll(filepath.Dir(configPath), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := qqlink.Config{
		Enabled: true, AppID: "app-old", Secret: "test-secret-do-not-return",
		TargetGroupNumber: "1127144368", Group: "test-openid-do-not-return",
		Rooms:     map[string][]string{"joylink": {"46"}},
		Baselines: map[string]string{"joylink:46": "1824701"},
		Groups: []qqlink.TargetConfig{{
			ID: "1127144368", GroupNumber: "1127144368", Group: "test-openid-do-not-return", Enabled: true,
			Rooms:     map[string][]string{"joylink": {"46"}},
			Baselines: map[string]string{"joylink:46": "1824701"},
		}},
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	status, err := json.Marshal(map[string]any{
		"connected": true, "heartbeat_ack_at": time.Now().UTC(),
		"active_allowed": true, "last_error": "diagnostic test-secret-do-not-return",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statusPath, status, 0o600); err != nil {
		t.Fatal(err)
	}
	return configPath, statusPath
}

func TestQQRoomAPIAddsOnlyRequestedSourceWithFreshBoundary(t *testing.T) {
	configPath, _ := writeQQSettingsFixture(t, t.TempDir())
	store, err := NewQQLinkSettingsStore(configPath, true)
	if err != nil {
		t.Fatal(err)
	}
	dashboard, _, _, _, mux := newAdminDashboard(t)
	dashboard.SetQQLinkSettingsStore(store)
	cookie := csrfCookie(t, mux)
	r := adminRequest(http.MethodPut, "/api/integrations/qq-link/room", []byte(`{"platform":"melink","room":"43","group_ids":["1127144368"]}`), cookie)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var view QQLinkSettingsView
	if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if !view.RestartRequired {
		t.Fatal("change must require restart")
	}
	var raw map[string]any
	data, _ := os.ReadFile(configPath)
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	groups := raw["groups"].([]any)
	g := groups[0].(map[string]any)
	rooms := g["source_rooms"].(map[string]any)
	if len(rooms["joylink"].([]any)) != 1 || len(rooms["melink"].([]any)) != 1 {
		t.Fatal("original or new room missing")
	}
	cutoffs, ok := g["source_not_before"].(map[string]any)
	if !ok || cutoffs["melink:43"] == nil {
		t.Fatal("new room cutoff missing")
	}
	if raw["client_secret"] != "test-secret-do-not-return" || g["group_openid"] != "test-openid-do-not-return" {
		t.Fatal("private fields changed")
	}
}

func TestQQRoomAPIRejectsUnauthenticatedWrite(t *testing.T) {
	configPath, _ := writeQQSettingsFixture(t, t.TempDir())
	store, err := NewQQLinkSettingsStore(configPath, true)
	if err != nil {
		t.Fatal(err)
	}
	d, _, _, _, mux := newAdminDashboard(t)
	d.SetQQLinkSettingsStore(store)
	before, _ := os.ReadFile(configPath)
	r := httptest.NewRequest(http.MethodPut, "/api/integrations/qq-link/room", strings.NewReader(`{"platform":"melink","room":"43","group_ids":["1127144368"]}`))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized && w.Code != http.StatusForbidden {
		t.Fatalf("status=%d", w.Code)
	}
	after, _ := os.ReadFile(configPath)
	if string(after) != string(before) {
		t.Fatal("unauthenticated write modified config")
	}
}

func TestQQRoomUpdateRejectsInvalidOrLastRoomWithoutChangingConfig(t *testing.T) {
	configPath, _ := writeQQSettingsFixture(t, t.TempDir())
	store, err := NewQQLinkSettingsStore(configPath, true)
	if err != nil {
		t.Fatal(err)
	}
	original, _ := os.ReadFile(configPath)
	for _, req := range []QQLinkRoomUpdate{
		{Platform: "joylink", Room: "46"},
		{Platform: "joylink", Room: "46", GroupIDs: []string{}},
		{Platform: "joylink", Room: "46", GroupIDs: []string{"unknown"}},
	} {
		if _, err := store.UpdateRoom(req); err == nil {
			t.Fatalf("invalid request accepted: %#v", req)
		}
		after, _ := os.ReadFile(configPath)
		if string(after) != string(original) {
			t.Fatal("failed update modified config")
		}
	}
}

func TestQQRoomUpdatePreservesDisabledGroups(t *testing.T) {
	configPath, _ := writeQQSettingsFixture(t, t.TempDir())
	var cfg qqlink.Config
	data, _ := os.ReadFile(configPath)
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	cfg.Groups = append(cfg.Groups, qqlink.TargetConfig{ID: "123456", GroupNumber: "123456", Group: "other", Enabled: false, Rooms: map[string][]string{"melink": {"43"}}})
	data, _ = json.Marshal(cfg)
	if err := os.WriteFile(configPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	store, err := NewQQLinkSettingsStore(configPath, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateRoom(QQLinkRoomUpdate{Platform: "melink", Room: "43", GroupIDs: []string{"1127144368"}}); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(configPath)
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Groups[1].Rooms["melink"]) != 1 || cfg.Groups[1].Rooms["melink"][0] != "43" {
		t.Fatal("disabled group source changed")
	}
}

func TestQQLinkSettingsAPIIsRedactedAndWritesExistingStartupConfig(t *testing.T) {
	root := t.TempDir()
	configPath, _ := writeQQSettingsFixture(t, root)
	store, err := NewQQLinkSettingsStore(configPath, true)
	if err != nil {
		t.Fatal(err)
	}
	dashboard, _, _, _, mux := newAdminDashboard(t)
	dashboard.SetQQLinkSettingsStore(store)
	cookie := csrfCookie(t, mux)

	get := adminRequest(http.MethodGet, "/api/integrations/qq-link", nil, cookie)
	getResponse := httptest.NewRecorder()
	mux.ServeHTTP(getResponse, get)
	if getResponse.Code != http.StatusOK {
		t.Fatalf("GET status = %d, body=%s", getResponse.Code, getResponse.Body.String())
	}
	var initial QQLinkSettingsView
	if err := json.Unmarshal(getResponse.Body.Bytes(), &initial); err != nil {
		t.Fatal(err)
	}
	if !initial.SecretConfigured || initial.RestartRequired || initial.Runtime.State != "connected" || len(initial.Targets) != 1 || !initial.Targets[0].Bound {
		t.Fatalf("initial QQ settings view = %#v", initial)
	}
	if strings.Contains(getResponse.Body.String(), "test-secret-do-not-return") || strings.Contains(getResponse.Body.String(), "test-openid-do-not-return") {
		t.Fatalf("QQ settings response exposed a credential or group binding: %s", getResponse.Body.String())
	}

	body, err := json.Marshal(QQLinkSettingsUpdate{
		Enabled: boolPointer(true), AppID: stringPointer("app-new"),
		Targets: []QQLinkTargetUpdate{{ID: "1127144368", Enabled: boolPointer(true)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	put := adminRequest(http.MethodPut, "/api/integrations/qq-link", body, cookie)
	putResponse := httptest.NewRecorder()
	mux.ServeHTTP(putResponse, put)
	if putResponse.Code != http.StatusOK {
		t.Fatalf("PUT status = %d, body=%s", putResponse.Code, putResponse.Body.String())
	}
	var updated QQLinkSettingsView
	if err := json.Unmarshal(putResponse.Body.Bytes(), &updated); err != nil {
		t.Fatal(err)
	}
	if !updated.RestartRequired || updated.AppID != "app-new" {
		t.Fatalf("updated settings view = %#v", updated)
	}
	if strings.Contains(putResponse.Body.String(), "test-secret-do-not-return") || strings.Contains(putResponse.Body.String(), "test-openid-do-not-return") {
		t.Fatalf("QQ settings response exposed a credential or group binding: %s", putResponse.Body.String())
	}
	var saved qqlink.Config
	savedBytes, err := os.ReadFile(configPath)
	if err != nil || json.Unmarshal(savedBytes, &saved) != nil {
		t.Fatalf("read saved QQ config: %v", err)
	}
	if saved.Secret != "test-secret-do-not-return" || saved.Groups[0].Group != "test-openid-do-not-return" || saved.AppID != "app-new" {
		t.Fatalf("save did not preserve private runtime fields: %#v", saved)
	}
	store.MarkRuntimeLoaded()
	afterRestart, err := store.Read()
	if err != nil || afterRestart.RestartRequired {
		t.Fatalf("accepted startup snapshot should clear restart_required: view=%#v err=%v", afterRestart, err)
	}
	replacementBody, _ := json.Marshal(QQLinkSettingsUpdate{ClientSecret: "replacement-secret-value"})
	replacementRequest := adminRequest(http.MethodPut, "/api/integrations/qq-link", replacementBody, cookie)
	replacementResponse := httptest.NewRecorder()
	mux.ServeHTTP(replacementResponse, replacementRequest)
	if replacementResponse.Code != http.StatusOK {
		t.Fatalf("secret replacement status = %d, body=%s", replacementResponse.Code, replacementResponse.Body.String())
	}
	if strings.Contains(replacementResponse.Body.String(), "replacement-secret-value") {
		t.Fatalf("secret replacement response echoed the secret: %s", replacementResponse.Body.String())
	}
	savedBytes, err = os.ReadFile(configPath)
	if err != nil || json.Unmarshal(savedBytes, &saved) != nil || saved.Secret != "replacement-secret-value" {
		t.Fatalf("secret replacement was not persisted safely: %v", err)
	}
}

func TestQQLinkGatewayFutureHeartbeatIsUnknown(t *testing.T) {
	root := t.TempDir()
	configPath, statusPath := writeQQSettingsFixture(t, root)
	futureStatus, err := json.Marshal(map[string]any{
		"connected": true, "heartbeat_ack_at": time.Now().UTC().Add(10 * time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statusPath, futureStatus, 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := NewQQLinkSettingsStore(configPath, true)
	if err != nil {
		t.Fatal(err)
	}
	view, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if view.Runtime.State != "unknown" {
		t.Fatalf("future-dated heartbeat claimed runtime state %q", view.Runtime.State)
	}
}

func boolPointer(value bool) *bool       { return &value }
func stringPointer(value string) *string { return &value }
