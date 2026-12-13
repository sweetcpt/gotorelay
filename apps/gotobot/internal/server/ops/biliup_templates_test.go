package ops

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
	"gotobot/internal/scheduler/tasks"
)

func TestRoomDeliveryRuleBilibiliTemplatePersistenceAndValidation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "accounts.json")
	store, err := NewAccountStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertAccount(Account{
		ID:          "bili-main",
		Platform:    PlatformBilibili,
		DisplayName: "B站主号",
		Purpose:     AccountPurposeUpload,
		Enabled:     true,
		Status:      AccountReady,
	}); err != nil {
		t.Fatal(err)
	}

	valid := RoomDeliveryRule{
		SourcePlatform:    PlatformShowroom,
		RoomKey:           "room_tpl",
		BilibiliEnabled:   true,
		BilibiliAccountID: "bili-main",
		BilibiliSeasonID:  "9000011",
		BilibiliPartition: 20,
		BilibiliCopyright: 2,
		BilibiliDTime:     8 * 3600,
		BilibiliLine:      "TX",
		BilibiliSubmit:    "WEB",
		BilibiliDynamic:   "新录播上线",
		BilibiliNoReprint: true,
		TitleTemplate:     "【{person}】{site} {date}",
		Description:       "简介内容",
		Tags:              []string{"TagA", "TagB"},
	}
	if err := store.UpsertRoomRule(valid); err != nil {
		t.Fatalf("UpsertRoomRule(valid) error: %v", err)
	}

	reloaded, err := NewAccountStore(path)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := reloaded.DeliveryRule(PlatformShowroom, "room_tpl")
	if !ok {
		t.Fatal("reloaded rule missing")
	}
	if got.BilibiliPartition != 20 || got.BilibiliCopyright != 2 || got.BilibiliDTime != 28800 ||
		got.BilibiliLine != "tx" || got.BilibiliSubmit != "web" || got.BilibiliDynamic != "新录播上线" ||
		!got.BilibiliNoReprint || got.BilibiliSeasonID != "9000011" {
		t.Fatalf("reloaded Bilibili template fields mismatch: %#v", got)
	}

	route, ok := reloaded.DeliveryRouteSnapshot(PlatformShowroom, "room_tpl")
	if !ok || route.Partition != 20 || route.Copyright != 2 {
		t.Fatalf("route snapshot = %#v ok=%t", route, ok)
	}

	for _, tc := range []struct {
		name   string
		mutate func(*RoomDeliveryRule)
	}{
		{"invalid partition", func(r *RoomDeliveryRule) { r.BilibiliPartition = -1 }},
		{"invalid copyright", func(r *RoomDeliveryRule) { r.BilibiliCopyright = 5 }},
		{"too short dtime", func(r *RoomDeliveryRule) { r.BilibiliDTime = 120 }},
		{"invalid line", func(r *RoomDeliveryRule) { r.BilibiliLine = "unknown_cdn" }},
		{"invalid submit", func(r *RoomDeliveryRule) { r.BilibiliSubmit = "unknown_api" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := valid
			tc.mutate(&bad)
			if err := reloaded.UpsertRoomRule(bad); err == nil {
				t.Fatalf("expected validation failure for %s", tc.name)
			}
		})
	}
}

func TestShowroomDeliveryConfigStoreSyncsBilibiliTemplateFields(t *testing.T) {
	dir := t.TempDir()
	showroomPath := filepath.Join(dir, "config.json")
	biliPath := filepath.Join(dir, "custom-bilibili.yaml")
	if err := os.WriteFile(showroomPath, []byte(`{"biliup":{"rooms":[]},"acfun":{"rooms":[]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(biliPath, []byte("users:\n  bili-main:\n    credential: KEEP\nstreamers: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := NewShowroomDeliveryConfigStore(showroomPath, biliPath, "")
	if err != nil {
		t.Fatal(err)
	}
	err = store.ApplyRule(RoomDeliveryRule{
		SourcePlatform:    PlatformShowroom,
		RoomKey:           "room_bili",
		BilibiliEnabled:   true,
		BilibiliAccountID: "bili-main",
		BilibiliPartition: 20,
		BilibiliCopyright: 2,
		BilibiliDTime:     14400,
		BilibiliLine:      "tx",
		BilibiliSubmit:    "web",
		BilibiliDynamic:   "动态测试",
		BilibiliNoReprint: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	projected, err := os.ReadFile(showroomPath)
	if err != nil {
		t.Fatal(err)
	}
	var projectedConfig map[string]any
	if err := json.Unmarshal(projected, &projectedConfig); err != nil {
		t.Fatal(err)
	}
	if got := mapValue(projectedConfig["biliup"])["rules_file"]; got != biliPath {
		t.Fatalf("Showroom rules_file = %v, want the configured Bilibili YAML", got)
	}
	raw, err := os.ReadFile(biliPath)
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err := yaml.Unmarshal(raw, &root); err != nil {
		t.Fatal(err)
	}
	entry := mapValue(mapValue(root["streamers"])["room_bili"])
	if _, hasDTime := entry["dtime"]; hasDTime {
		t.Fatalf("biliup yaml must not persist relative delay in dtime: %#v", entry)
	}
	if entry["tid"] != 20 || entry["copyright"] != 2 || entry["delay_seconds"] != 14400 || entry["line"] != "tx" || entry["submit"] != "web" || entry["dynamic"] != "动态测试" || entry["no_reprint"] != 1 {
		t.Fatalf("unexpected biliup yaml entry: %#v", entry)
	}
}

func TestShowroomDeliveryConfigStoreClearsResetFieldsAndPreservesContext(t *testing.T) {
	dir := t.TempDir()
	showroomPath := filepath.Join(dir, "config.json")
	biliPath := filepath.Join(dir, "biliup_config.yaml")
	acfunPath := filepath.Join(dir, "rules.json")
	if err := os.WriteFile(showroomPath, []byte(`{"biliup":{"rooms":["room_bili","other_room"]},"acfun":{"rooms":[]}}`), 0o640); err != nil {
		t.Fatal(err)
	}
	initialYAML := strings.Join([]string{
		"custom_global: keep-global",
		"users:",
		"  bili-main:",
		"    credential: KEEP_SECRET",
		"streamers:",
		"  other_room:",
		"    tid: 17",
		"    dtime: 1700099999",
		"    custom_other: preserve-other",
		"  room_bili:",
		"    user: bili-main",
		"    filepath:",
		"      - videos/*room_bili*.mp4",
		"    source: https://www.showroom-live.com/r/room_bili",
		"    cover: custom-cover.jpg",
		"    custom_entry: preserve-entry",
		"    tid: 20",
		"    copyright: 2",
		"    dtime: 0",
		"    line: tx",
		"    submit: web",
		"    dynamic: 旧动态",
		"    no_reprint: 1",
		"",
	}, "\n")
	if err := os.WriteFile(biliPath, []byte(initialYAML), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(acfunPath, []byte(`{"other_room":{"title_tpl":"KEEP"}}`), 0o640); err != nil {
		t.Fatal(err)
	}
	initialInfo, err := os.Stat(biliPath)
	if err != nil {
		t.Fatal(err)
	}

	store, err := NewShowroomDeliveryConfigStore(showroomPath, biliPath, acfunPath)
	if err != nil {
		t.Fatal(err)
	}
	// Reset all 7 template fields back to their defaults.
	if err := store.ApplyRule(RoomDeliveryRule{
		SourcePlatform:    PlatformShowroom,
		RoomKey:           "room_bili",
		BilibiliEnabled:   true,
		BilibiliAccountID: "bili-main",
		BilibiliPartition: 0,
		BilibiliCopyright: 0,
		BilibiliDTime:     0,
		BilibiliLine:      "",
		BilibiliSubmit:    "",
		BilibiliDynamic:   "",
		BilibiliNoReprint: false,
	}); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(biliPath)
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err := yaml.Unmarshal(raw, &root); err != nil {
		t.Fatal(err)
	}
	if root["custom_global"] != "keep-global" {
		t.Fatalf("lost unknown top-level field: %#v", root)
	}
	if mapValue(mapValue(root["users"])["bili-main"])["credential"] != "KEEP_SECRET" {
		t.Fatalf("lost credentials in users: %#v", root["users"])
	}
	other := mapValue(mapValue(root["streamers"])["other_room"])
	if other["tid"] != 17 || other["dtime"] != 1700099999 || other["custom_other"] != "preserve-other" {
		t.Fatalf("mutated other room: %#v", other)
	}
	entry := mapValue(mapValue(root["streamers"])["room_bili"])
	for _, clearedKey := range []string{"tid", "copyright", "dtime", "delay_seconds", "line", "submit", "dynamic", "no_reprint"} {
		if val, exists := entry[clearedKey]; exists {
			t.Fatalf("expected cleared key %q to be removed, got %#v in %#v", clearedKey, val, entry)
		}
	}
	if entry["cover"] != "custom-cover.jpg" || entry["custom_entry"] != "preserve-entry" || entry["user"] != "bili-main" {
		t.Fatalf("lost preserved entry fields: %#v", entry)
	}
	afterInfo, err := os.Stat(biliPath)
	if err != nil {
		t.Fatal(err)
	}
	if afterInfo.Mode().Perm() != initialInfo.Mode().Perm() {
		t.Fatalf("file mode changed from %v to %v", initialInfo.Mode().Perm(), afterInfo.Mode().Perm())
	}
}

func TestRoomDeliveryRuleAndApplyRuleScheduleBounds(t *testing.T) {
	dir := t.TempDir()
	accPath := filepath.Join(dir, "accounts.json")
	store, err := NewAccountStore(accPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertAccount(Account{
		ID:          "bili-main",
		Platform:    PlatformBilibili,
		DisplayName: "B站主号",
		Purpose:     AccountPurposeUpload,
		Enabled:     true,
		Status:      AccountReady,
	}); err != nil {
		t.Fatal(err)
	}
	for _, validDelay := range []int{0, 4 * 3600, 15 * 86400} {
		if err := store.UpsertRoomRule(RoomDeliveryRule{
			SourcePlatform:    PlatformShowroom,
			RoomKey:           "room_bounds",
			BilibiliEnabled:   true,
			BilibiliAccountID: "bili-main",
			BilibiliDTime:     validDelay,
		}); err != nil {
			t.Fatalf("expected valid delay %d to pass, got %v", validDelay, err)
		}
		got, ok := store.DeliveryRule(PlatformShowroom, "room_bounds")
		if !ok || got.BilibiliDTime != validDelay {
			t.Fatalf("stored delay mismatch = %#v ok=%t want=%d", got, ok, validDelay)
		}
		route, ok := store.DeliveryRouteSnapshot(PlatformShowroom, "room_bounds")
		if !ok || route.BilibiliDTime != validDelay {
			t.Fatalf("frozen route delay mismatch = %#v ok=%t want=%d", route, ok, validDelay)
		}
	}
	for _, badDelay := range []int{-1, 1, 4*3600 - 1, 15*86400 + 1} {
		if err := store.UpsertRoomRule(RoomDeliveryRule{
			SourcePlatform:    PlatformShowroom,
			RoomKey:           "room_bounds",
			BilibiliEnabled:   true,
			BilibiliAccountID: "bili-main",
			BilibiliDTime:     badDelay,
		}); err == nil {
			t.Fatalf("expected invalid delay %d to fail", badDelay)
		}
	}
}

func TestShowroomDeliveryConfigStoreApplyRuleTransactionalRestore(t *testing.T) {
	dir := t.TempDir()
	showroomPath := filepath.Join(dir, "config.json")
	biliPath := filepath.Join(dir, "biliup_config.yaml")
	acfunPath := filepath.Join(dir, "rules.json")
	origShowroom := []byte(`{"biliup":{"rooms":[]},"acfun":{"rooms":[]}}`)
	origBili := []byte("users:\n  bili-main:\n    credential: KEEP\nstreamers: {}\n")
	origAcfun := []byte(`{"other":{"title_tpl":"KEEP"}}`)
	if err := os.WriteFile(showroomPath, origShowroom, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(biliPath, origBili, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(acfunPath, origAcfun, 0o640); err != nil {
		t.Fatal(err)
	}
	showroomModeBefore, _ := os.Stat(showroomPath)
	biliModeBefore, _ := os.Stat(biliPath)

	store, err := NewShowroomDeliveryConfigStore(showroomPath, biliPath, acfunPath)
	if err != nil {
		t.Fatal(err)
	}
	store.writeFile = func(path string, data []byte, mode os.FileMode) error {
		if path == acfunPath {
			return os.ErrPermission
		}
		return atomicWriteMode(path, data, mode)
	}

	err = store.ApplyRule(RoomDeliveryRule{
		SourcePlatform:    PlatformShowroom,
		RoomKey:           "room_tx",
		BilibiliEnabled:   true,
		BilibiliAccountID: "bili-main",
		BilibiliPartition: 20,
		BilibiliDTime:     14400,
		TitleTemplate:     "新标题",
	})
	if err == nil {
		t.Fatal("expected ApplyRule failure when acfun write fails")
	}
	gotShowroom, _ := os.ReadFile(showroomPath)
	gotBili, _ := os.ReadFile(biliPath)
	gotAcfun, _ := os.ReadFile(acfunPath)
	if !bytes.Equal(gotShowroom, origShowroom) {
		t.Fatalf("showroom config not restored: %s", gotShowroom)
	}
	if !bytes.Equal(gotBili, origBili) {
		t.Fatalf("biliup config not restored: %s", gotBili)
	}
	if !bytes.Equal(gotAcfun, origAcfun) {
		t.Fatalf("acfun rules changed despite write failure: %s", gotAcfun)
	}
	showroomModeAfter, _ := os.Stat(showroomPath)
	biliModeAfter, _ := os.Stat(biliPath)
	if showroomModeAfter.Mode().Perm() != showroomModeBefore.Mode().Perm() ||
		biliModeAfter.Mode().Perm() != biliModeBefore.Mode().Perm() {
		t.Fatalf("file mode altered during transactional rollback")
	}

	// Also verify invalid template values fail before touching any file.
	store.writeFile = nil
	if err := store.ApplyRule(RoomDeliveryRule{
		SourcePlatform:  PlatformShowroom,
		RoomKey:         "room_tx",
		BilibiliEnabled: true,
		BilibiliDTime:   120,
	}); err == nil {
		t.Fatal("expected ApplyRule to reject invalid delay 120")
	}
	gotBili, _ = os.ReadFile(biliPath)
	if !bytes.Equal(gotBili, origBili) {
		t.Fatalf("invalid ApplyRule modified biliup config: %s", gotBili)
	}
}

func TestDashboardShowroomRuleSaveFreezeAndResetEffectiveConfig(t *testing.T) {
	dir := t.TempDir()
	showroomPath := filepath.Join(dir, "config.json")
	biliPath := filepath.Join(dir, "biliup_config.yaml")
	acfunPath := filepath.Join(dir, "rules.json")
	if err := os.WriteFile(showroomPath, []byte(`{"biliup":{"rooms":[]},"acfun":{"rooms":[]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(biliPath, []byte("users:\n  bili-main:\n    credential: KEEP\nstreamers: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(acfunPath, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	accounts, err := NewAccountStore(filepath.Join(dir, "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := accounts.UpsertAccount(Account{
		ID:          "bili-main",
		Platform:    PlatformBilibili,
		DisplayName: "B站主号",
		Purpose:     AccountPurposeUpload,
		Enabled:     true,
		Status:      AccountReady,
	}); err != nil {
		t.Fatal(err)
	}
	deliveryStore, err := NewShowroomDeliveryConfigStore(showroomPath, biliPath, acfunPath)
	if err != nil {
		t.Fatal(err)
	}
	dashboard, _, _, _, mux := newAdminDashboard(t)
	dashboard.SetAccountStore(accounts)
	dashboard.SetShowroomDeliveryConfigStore(deliveryStore)
	cookie := csrfCookie(t, mux)

	setPayload := []byte(`{"source_platform":"showroom","room_key":"room_flow","bilibili_enabled":true,"bilibili_account_id":"bili-main","bilibili_partition":20,"bilibili_copyright":1,"bilibili_dtime":14400,"bilibili_line":"tx","bilibili_submit":"web","bilibili_dynamic":"开播录播","bilibili_no_reprint":true}`)
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPut, "/api/delivery/rules/showroom/room_flow", setPayload, cookie))
	if res.Code != http.StatusOK {
		t.Fatalf("PUT set rule = %d (%s)", res.Code, res.Body.String())
	}
	// Stored rule & frozen route keep relative delay 14400.
	stored, ok := accounts.DeliveryRule(PlatformShowroom, "room_flow")
	if !ok || stored.BilibiliDTime != 14400 {
		t.Fatalf("stored rule mismatch: %#v ok=%t", stored, ok)
	}
	route, ok := accounts.DeliveryRouteSnapshot(PlatformShowroom, "room_flow")
	if !ok || route.BilibiliDTime != 14400 || route.Partition != 20 || route.Copyright != 1 ||
		route.BilibiliLine != "tx" || route.BilibiliSubmit != "web" || route.BilibiliDynamic != "开播录播" || !route.BilibiliNoReprint {
		t.Fatalf("frozen route mismatch: %#v ok=%t", route, ok)
	}

	// Reset rule back to defaults via PUT API.
	resetPayload := []byte(`{"source_platform":"showroom","room_key":"room_flow","bilibili_enabled":true,"bilibili_account_id":"bili-main","bilibili_partition":0,"bilibili_copyright":0,"bilibili_dtime":0,"bilibili_line":"","bilibili_submit":"","bilibili_dynamic":"","bilibili_no_reprint":false}`)
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPut, "/api/delivery/rules/showroom/room_flow", resetPayload, cookie))
	if res.Code != http.StatusOK {
		t.Fatalf("PUT reset rule = %d (%s)", res.Code, res.Body.String())
	}

	// Effective frozen route & YAML config reflect cleared defaults.
	resetRoute, ok := accounts.DeliveryRouteSnapshot(PlatformShowroom, "room_flow")
	if !ok || resetRoute.BilibiliDTime != 0 || resetRoute.Partition != 0 || resetRoute.Copyright != 0 ||
		resetRoute.BilibiliLine != "" || resetRoute.BilibiliSubmit != "" || resetRoute.BilibiliDynamic != "" || resetRoute.BilibiliNoReprint {
		t.Fatalf("reset frozen route still holds stale fields: %#v", resetRoute)
	}
	rawYAML, err := os.ReadFile(biliPath)
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err := yaml.Unmarshal(rawYAML, &root); err != nil {
		t.Fatal(err)
	}
	entry := mapValue(mapValue(root["streamers"])["room_flow"])
	for _, clearedKey := range []string{"tid", "copyright", "dtime", "delay_seconds", "line", "submit", "dynamic", "no_reprint"} {
		if val, exists := entry[clearedKey]; exists {
			t.Fatalf("effective YAML still contains cleared key %q=%#v", clearedKey, val)
		}
	}
	// Earlier frozen route snapshot remains immutable!
	if route.BilibiliDTime != 14400 || route.Partition != 20 {
		t.Fatalf("previously frozen route mutated: %#v", route)
	}
}

func TestDashboardShowroomSaveRejectsLegacyIncompatibleOptionsBeforeMutation(t *testing.T) {
	dir := t.TempDir()
	showroomPath := filepath.Join(dir, "config.json")
	biliPath := filepath.Join(dir, "biliup_config.yaml")
	accounts, _ := NewAccountStore(filepath.Join(dir, "accounts.json"))
	_ = accounts.UpsertAccount(Account{ID: "bili-main", Platform: PlatformBilibili, DisplayName: "Bili", Purpose: AccountPurposeUpload, Enabled: true, Status: AccountReady})
	_ = os.WriteFile(showroomPath, []byte(`{"biliup":{"rooms":[]}}`), 0o600)
	initial := []byte("users:\n  bili-main:\n    credential: KEEP\nstreamers: {}\n")
	_ = os.WriteFile(biliPath, initial, 0o600)
	deliveryStore, _ := NewShowroomDeliveryConfigStore(showroomPath, biliPath, "")
	dashboard, _, _, _, mux := newAdminDashboard(t)
	dashboard.SetAccountStore(accounts)
	dashboard.SetShowroomDeliveryConfigStore(deliveryStore)
	cookie := csrfCookie(t, mux)
	valid := []byte(`{"source_platform":"showroom","room_key":"room_valid","bilibili_enabled":true,"bilibili_account_id":"bili-main","bilibili_line":"tx","bilibili_submit":"web"}`)
	validRes := httptest.NewRecorder()
	mux.ServeHTTP(validRes, adminRequest(http.MethodPut, "/api/delivery/rules/showroom/room_valid", valid, cookie))
	if validRes.Code != http.StatusOK {
		t.Fatalf("valid legacy options rejected: %d %s", validRes.Code, validRes.Body.String())
	}
	initial, _ = os.ReadFile(biliPath)
	for _, options := range []string{`"bilibili_line":"alia"`, `"bilibili_submit":"app"`, `"bilibili_submit":"b-cut-android"`} {
		body := []byte(`{"source_platform":"showroom","room_key":"room_bad","bilibili_enabled":false,"bilibili_account_id":"bili-main",` + options + `}`)
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, adminRequest(http.MethodPut, "/api/delivery/rules/showroom/room_bad", body, cookie))
		if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), "legacy Bilibili backend") {
			t.Fatalf("expected legacy backend rejection for %s, got %d %s", options, res.Code, res.Body.String())
		}
		if _, ok := accounts.DeliveryRule(PlatformShowroom, "room_bad"); ok {
			t.Fatal("invalid rule persisted")
		}
		got, _ := os.ReadFile(biliPath)
		if !bytes.Equal(got, initial) {
			t.Fatalf("runtime config mutated: %s", got)
		}
	}
}

func TestBiliupOptionsFollowConfiguredShowroomBackend(t *testing.T) {
	for _, tc := range []struct {
		backend    string
		wantLegacy bool
	}{{"", true}, {"gotobot", false}} {
		dir := t.TempDir()
		path := filepath.Join(dir, "config.json")
		contents := `{"biliup":{"rooms":[]}}`
		if tc.backend != "" {
			contents = `{"biliup":{"backend":"` + tc.backend + `","rooms":[]}}`
		}
		if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
		store, _ := NewShowroomDeliveryConfigStore(path, filepath.Join(dir, "bili.yaml"), "")
		dashboard, _, _, _, mux := newAdminDashboard(t)
		dashboard.SetShowroomDeliveryConfigStore(store)
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/api/delivery/biliup-options", nil))
		var got biliupOptionsResponse
		if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if tc.wantLegacy {
			if got.Backend != "legacy" || len(got.Submits) != 4 || len(got.LegacySubmits) != 2 {
				t.Fatalf("legacy options = %#v", got)
			}
			for _, line := range got.LegacyLines {
				if line.Value == "alia" {
					t.Fatal("legacy options exposed unsupported alia")
				}
			}
			foundCLIAlia := false
			for _, line := range got.Lines {
				foundCLIAlia = foundCLIAlia || line.Value == "alia"
			}
			if !foundCLIAlia {
				t.Fatal("non-Showroom CLI options lost alia")
			}
		} else if got.Backend != "gotobot" || len(got.Submits) != 4 || len(got.LegacySubmits) != 2 {
			t.Fatalf("gotobot options = %#v", got)
		}
	}
}

func TestBiliupLegacyDTimeMigrationRequiresVerifiedMarkerAndIsIdempotent(t *testing.T) {
	rule := RoomDeliveryRule{SourcePlatform: PlatformShowroom, RoomKey: "room", BilibiliEnabled: true, BilibiliDTime: 14400}
	for _, raw := range []string{
		"streamers:\n  room:\n    dtime: 2000000000\n",
		"streamers:\n  room:\n    dtime: 2000000000\n    dtime_source: showroom-v0.2.3-relative\n",
		"streamers:\n  room:\n    dtime: 14400\n    delay_seconds: 28800\n    dtime_source: showroom-v0.2.3-relative\n",
		"streamers:\n  room:\n    dtime: bad\n    dtime_source: showroom-v0.2.3-relative\n",
		"streamers:\n  room:\n    dtime: 14400\n    dtime_source: unknown\n",
		"streamers:\n  room:\n    dtime_source: showroom-v0.2.3-relative\n",
		"streamers:\n  room:\n    dtime: 0\n    delay_seconds: 14400\n",
		"streamers:\n  room:\n    dtime: 0\n    dtime_source: showroom-v0.2.3-relative\n",
	} {
		if _, err := updateBiliupYAML([]byte(raw), rule); err == nil {
			t.Fatalf("accepted ambiguous legacy YAML: %s", raw)
		}
	}
	migrated, err := updateBiliupYAML([]byte("streamers:\n  room:\n    dtime: 14400\n    dtime_source: showroom-v0.2.3-relative\n"), rule)
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err := yaml.Unmarshal(migrated, &root); err != nil {
		t.Fatal(err)
	}
	entry := mapValue(mapValue(root["streamers"])["room"])
	if entry["delay_seconds"] != 14400 {
		t.Fatalf("migration lost delay: %#v", entry)
	}
	if _, ok := entry["dtime"]; ok {
		t.Fatalf("legacy dtime remains: %#v", entry)
	}
	if _, ok := entry["dtime_source"]; ok {
		t.Fatalf("migration marker remains: %#v", entry)
	}
	if _, err := updateBiliupYAML(migrated, rule); err != nil {
		t.Fatalf("rerun not idempotent: %v", err)
	}
	rule.BilibiliDTime = 0
	zero, err := updateBiliupYAML([]byte("streamers:\n  room:\n    dtime: 0\n"), rule)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(zero), "delay_seconds") {
		t.Fatalf("immediate zero became a delay: %s", zero)
	}
}

func TestShowroomProjectionUsesItsBackendSnapshotAndNormalizesAuto(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	biliPath := filepath.Join(dir, "bili.yaml")
	if err := os.WriteFile(configPath, []byte(`{"biliup":{"backend":"gotobot","rooms":[]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(biliPath, []byte("users: {}\nstreamers: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := NewShowroomDeliveryConfigStore(configPath, biliPath, "")
	if err != nil {
		t.Fatal(err)
	}
	rule := RoomDeliveryRule{SourcePlatform: PlatformShowroom, RoomKey: "room", BilibiliEnabled: true, BilibiliLine: "alia", BilibiliSubmit: "app"}
	if err := store.ApplyRule(rule); err != nil {
		t.Fatalf("gotobot runtime snapshot rejected CLI options: %v", err)
	}
	raw, _ := os.ReadFile(biliPath)
	if !strings.Contains(string(raw), "line: alia") || !strings.Contains(string(raw), "submit: app") {
		t.Fatalf("gotobot projection lost CLI options: %s", raw)
	}
	if err := os.WriteFile(configPath, []byte(`{"biliup":{"backend":"legacy","rooms":[]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	showroomBefore, _ := os.ReadFile(configPath)
	biliBefore, _ := os.ReadFile(biliPath)
	if err := store.ApplyRule(rule); err == nil {
		t.Fatal("runtime legacy snapshot accepted incompatible CLI options")
	}
	showroomAfter, _ := os.ReadFile(configPath)
	biliAfter, _ := os.ReadFile(biliPath)
	if !bytes.Equal(showroomBefore, showroomAfter) || !bytes.Equal(biliBefore, biliAfter) {
		t.Fatal("runtime backend mismatch partially projected config")
	}
	auto := rule
	auto.RoomKey = "auto"
	auto.BilibiliLine = "AUTO"
	auto.BilibiliSubmit = "web"
	if _, err := store.NormalizeRuleBackend(auto); err != nil {
		t.Fatalf("legacy auto should normalize: %v", err)
	}
	normalized, err := store.NormalizeRuleBackend(auto)
	if err != nil || normalized.BilibiliLine != "" {
		t.Fatalf("legacy AUTO normalization = %#v err=%v", normalized, err)
	}
}

func TestDashboardBiliupOptionsAndFormatPreviewAPI(t *testing.T) {
	_, _, ledger, _, mux := newAdminDashboard(t)
	cookie := csrfCookie(t, mux)

	res := httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/api/delivery/biliup-options", nil))
	if res.Code != http.StatusOK {
		t.Fatalf("GET biliup-options = %d (%s)", res.Code, res.Body.String())
	}
	var opts biliupOptionsResponse
	if err := json.Unmarshal(res.Body.Bytes(), &opts); err != nil {
		t.Fatal(err)
	}
	if opts.Backend != "unavailable" || opts.TitleLimit != 80 || opts.DescLimit != 2000 || len(opts.Partitions) == 0 || len(opts.Lines) == 0 || len(opts.Submits) == 0 || len(opts.LegacyLines) == 0 || len(opts.LegacySubmits) == 0 {
		t.Fatalf("unexpected biliup options: %#v", opts)
	}

	// CSRF is required on POST /api/delivery/format-preview.
	unauth := httptest.NewRecorder()
	mux.ServeHTTP(unauth, httptest.NewRequest(http.MethodPost, "/api/delivery/format-preview", bytes.NewBufferString(`{"title":"x"}`)))
	if unauth.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without CSRF, got %d", unauth.Code)
	}

	body := map[string]any{
		"title":       strings.Repeat("标", 85),
		"description": "第一段\r\n\r\nhttps://example.test/src\r\n源视频: https://example.test/src",
		"tags":        []string{"A", "A", "B", strings.Repeat("长", 25)},
		"source_url":  "https://example.test/src",
		"partition":   20,
		"copyright":   2,
		"dtime":       28800,
		"line":        "tx",
		"submit":      "web",
		"no_reprint":  true,
	}
	payload, _ := json.Marshal(body)
	previewRes := httptest.NewRecorder()
	mux.ServeHTTP(previewRes, adminRequest(http.MethodPost, "/api/delivery/format-preview", payload, cookie))
	if previewRes.Code != http.StatusOK {
		t.Fatalf("POST format-preview = %d (%s)", previewRes.Code, previewRes.Body.String())
	}
	var preview biliupFormatPreviewResponse
	if err := json.Unmarshal(previewRes.Body.Bytes(), &preview); err != nil {
		t.Fatal(err)
	}
	if preview.TitleRunes != 80 || preview.TagCount != 3 || len(preview.Warnings) < 2 {
		t.Fatalf("unexpected preview: %#v", preview)
	}
	joined := strings.Join(preview.CLIArgsPreview, " ")
	if strings.Contains(joined, ".json") || !strings.Contains(joined, "<user-cookie>") || !strings.Contains(joined, "--submit web") || !strings.Contains(joined, "--line tx") {
		t.Fatalf("unsafe or incomplete cli preview: %q", joined)
	}

	// Verify TaskView carries Bilibili publication state & diagnostic hint.
	task := tasks.Task{
		ID:     "task-bili-diag",
		Kind:   tasks.KindGet,
		URL:    "https://example.test/1",
		Target: tasks.Target{Kind: tasks.PeerChannel, ID: 1},
	}
	rec := tasks.RecordForTask(task, "telegram", true)
	rec.Status = tasks.StatusFailed
	rec.Deliveries = []tasks.Delivery{{
		TargetID:  "bilibili:bili-main",
		Platform:  tasks.PlatformBilibili,
		Status:    tasks.DeliveryFailed,
		Error:     "bilibili投稿返回 603（系统检测到异常行为）",
		UpdatedAt: time.Now().UTC(),
	}}
	if _, _, err := ledger.CreateOrGet(rec); err != nil {
		t.Fatal(err)
	}
	taskRes := httptest.NewRecorder()
	mux.ServeHTTP(taskRes, httptest.NewRequest(http.MethodGet, "/api/tasks/task-bili-diag", nil))
	if taskRes.Code != http.StatusOK {
		t.Fatalf("GET task = %d", taskRes.Code)
	}
	var tv TaskView
	if err := json.Unmarshal(taskRes.Body.Bytes(), &tv); err != nil {
		t.Fatal(err)
	}
	if len(tv.Deliveries) != 1 || tv.Deliveries[0].DiagnosticCode != "603" || tv.Deliveries[0].DiagnosticHint == "" || tv.Deliveries[0].BilibiliPublicationState != "unverified" {
		t.Fatalf("missing diagnostic fields on DeliveryView: %#v", tv.Deliveries)
	}
}

func TestRoomRuleBilibiliTemplatePropagatesToPlannedDeliveries(t *testing.T) {
	store, err := NewAccountStore(filepath.Join(t.TempDir(), "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertAccount(Account{
		ID:          "bili-main",
		Platform:    PlatformBilibili,
		DisplayName: "B站主号",
		Purpose:     AccountPurposeUpload,
		Enabled:     true,
		Status:      AccountReady,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertRoomRule(RoomDeliveryRule{
		SourcePlatform:    PlatformX,
		RoomKey:           "creator-x",
		BilibiliEnabled:   true,
		BilibiliAccountID: "bili-main",
		BilibiliPartition: 20,
		BilibiliCopyright: 2,
		BilibiliDTime:     14400,
		BilibiliLine:      "tx",
		BilibiliSubmit:    "web",
		BilibiliDynamic:   "同步动态",
		BilibiliNoReprint: true,
	}); err != nil {
		t.Fatal(err)
	}
	mgr := &Manager{roomRules: store}
	deliveries := mgr.roomRuleDeliveries(tasks.RouteSource{Site: "x", Account: "creator-x", ContentID: "99"})
	if len(deliveries) != 1 {
		t.Fatalf("planned deliveries = %#v", deliveries)
	}
	d := deliveries[0]
	if d.Partition != 20 || d.Copyright != 2 || d.BilibiliDTime != 14400 ||
		d.BilibiliLine != "tx" || d.BilibiliSubmit != "web" || d.BilibiliDynamic != "同步动态" || !d.BilibiliNoReprint {
		t.Fatalf("planned delivery dropped Bilibili template fields: %#v", d)
	}
}
