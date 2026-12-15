package ops

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"gotobot/internal/scheduler/tasks"
	"gotobot/internal/security/cookiepool"
	"gotobot/internal/store"
)

const testYouTubeNetscapeCookie = "# Netscape HTTP Cookie File\n.youtube.com\tTRUE\t/\tTRUE\t4102444800\tSID\ttest-youtube-secret\n"

func TestInstagramPoolDisablesUncoordinatedCookieEndpoints(t *testing.T) {
	dir := t.TempDir()
	general := filepath.Join(dir, "general.txt")
	if err := os.WriteFile(general, []byte(testInstagramNetscapeCookie), 0o600); err != nil {
		t.Fatal(err)
	}
	manager, err := NewCookieManager(CookieManagerConfig{
		InstagramPoolActive: true, InstagramCookiesDir: dir, GeneralCookies: general, GalleryDLPath: "not-a-real-extractor",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Upload("instagram", "foo", []byte(testInstagramNetscapeCookie)); err == nil || !strings.Contains(err.Error(), "共享会话池") {
		t.Fatalf("upload should identify the shared-pool restriction, got %v", err)
	}
	result, err := manager.Check(t.Context(), "general", "", "https://www.instagram.com/")
	if err != nil || result.Status != "unavailable" {
		t.Fatalf("expected Instagram probe to be blocked: %+v %v", result, err)
	}
}

func TestCookieManagerListsAllConfiguredSitesAndLegacySlots(t *testing.T) {
	root := t.TempDir()
	general := filepath.Join(root, "all-cookies.txt")
	tiktok := filepath.Join(root, "tiktok-cookies.txt")
	currentInstagram := filepath.Join(root, "ins-cookies")
	legacyInstagram := filepath.Join(root, "legacy-ins")
	if err := os.MkdirAll(currentInstagram, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(legacyInstagram, 0o700); err != nil {
		t.Fatal(err)
	}
	for path, raw := range map[string]string{
		general: testInstagramNetscapeCookie,
		tiktok:  "# Netscape HTTP Cookie File\n.tiktok.com\tTRUE\t/\tTRUE\t4102444800\tsid\ttiktok-secret\n",
		filepath.Join(currentInstagram, "ins1.cookies"): testInstagramNetscapeCookie,
		filepath.Join(legacyInstagram, "ins2.cookies"):  testInstagramNetscapeCookie,
	} {
		if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	legacyConfig := filepath.Join(root, "idol-monitor.yaml")
	legacyYAML := "x_cookies: " + general + "\ninstagram:\n  cookies_dir: " + legacyInstagram + "\n"
	if err := os.WriteFile(legacyConfig, []byte(legacyYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	manager, err := NewCookieManager(CookieManagerConfig{
		GeneralCookies:      general,
		InstagramCookiesDir: currentInstagram,
		YouTubeCookies:      filepath.Join(root, "youtube-cookies.txt"),
		TikTokCookies:       tiktok,
		LegacyConfigFile:    legacyConfig,
	})
	if err != nil {
		t.Fatal(err)
	}
	entries, err := manager.List()
	if err != nil {
		t.Fatal(err)
	}
	for _, wantID := range []string{"general", "tiktok", "instagram:ins1", "legacy-instagram:ins2"} {
		if !hasCookieEntry(entries, wantID) {
			t.Fatalf("cookie entry %q missing from %#v", wantID, entries)
		}
	}
	generalEntry := cookieEntryByID(entries, "general")
	if !strings.Contains(strings.Join(generalEntry.SharedBy, ","), "X") || !strings.Contains(strings.Join(generalEntry.SharedBy, ","), "Bilibili") {
		t.Fatalf("shared general cookie users = %#v", generalEntry.SharedBy)
	}
	metadata, _ := json.Marshal(entries)
	if strings.Contains(string(metadata), "test-youtube-secret") || strings.Contains(string(metadata), "tiktok-secret") {
		t.Fatalf("cookie content leaked into API metadata: %s", metadata)
	}
}

func TestCookieManagerUploadsAndReplacesDedicatedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "youtube-cookies.txt")
	manager, err := NewCookieManager(CookieManagerConfig{YouTubeCookies: path})
	if err != nil {
		t.Fatal(err)
	}
	entry, err := manager.Upload("youtube", "", []byte(testYouTubeNetscapeCookie))
	if err != nil {
		t.Fatal(err)
	}
	if !entry.Present || !entry.FormatValid || entry.ID != "youtube" || entry.FileName != "youtube-cookies.txt" {
		t.Fatalf("uploaded entry = %#v", entry)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != testYouTubeNetscapeCookie {
		t.Fatalf("uploaded YouTube cookie = %q, err=%v", data, err)
	}
}

func TestCookieManagerRejectsMixedSiteFileForAnOrdinaryAccount(t *testing.T) {
	manager, err := NewCookieManager(CookieManagerConfig{GeneralCookies: filepath.Join(t.TempDir(), "general.txt")})
	if err != nil {
		t.Fatal(err)
	}
	mixed := []byte("# Netscape HTTP Cookie File\n.x.com\tTRUE\t/\tTRUE\t4102444800\tct0\tx-secret\n.bilibili.com\tTRUE\t/\tTRUE\t4102444800\tSESSDATA\tbili-secret\n")
	if _, err := manager.Upload("x", "account-one", mixed); err == nil || !strings.Contains(err.Error(), "outside the selected site") {
		t.Fatalf("mixed X/Bilibili file was accepted for one account: %v", err)
	}
}

func TestCookieManagerAcFunAccountUsesItsOwnSiteFile(t *testing.T) {
	root := t.TempDir()
	general := filepath.Join(root, "legacy-all-cookies.txt")
	manager, err := NewCookieManager(CookieManagerConfig{GeneralCookies: general})
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte("# Netscape HTTP Cookie File\n.member.acfun.cn\tTRUE\t/\tTRUE\t4102444800\tsid\tacfun-account-secret\n")
	entry, err := manager.Upload("acfun", "creator-one", raw)
	if err != nil || entry.TargetID != "acfun" || entry.SlotID != "creator-one" || !entry.FormatValid {
		t.Fatalf("AcFun cookie entry=%#v err=%v", entry, err)
	}
	path := filepath.Join(root, "acfun-cookies", "creator-one.cookies")
	if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, raw) {
		t.Fatalf("AcFun account cookie path/content mismatch: err=%v", err)
	}
	if _, err := os.Stat(general); !os.IsNotExist(err) {
		t.Fatalf("AcFun account import touched the legacy shared cookie: err=%v", err)
	}
	if _, err := manager.Upload("general", "", raw); err == nil {
		t.Fatal("new upload to legacy cross-site cookie target was allowed")
	}
}

func TestCookieManagerAcceptsSupportedMissAVDomains(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missav-cookies.txt")
	manager, err := NewCookieManager(CookieManagerConfig{GeneralCookies: filepath.Join(filepath.Dir(path), "all-cookies.txt")})
	if err != nil {
		t.Fatal(err)
	}
	for _, domain := range cookiepool.MissAVDomains {
		raw := []byte("# Netscape HTTP Cookie File\n." + domain + "\tTRUE\t/\tTRUE\t4102444800\tSID\ttest-missav\n")
		slot := "slot-" + strings.ReplaceAll(domain, ".", "-")
		if _, err := manager.Upload("missav", slot, raw); err != nil {
			t.Fatalf("MissAV %s cookie rejected: %v", domain, err)
		}
	}
}

func TestCookieManagerDoesNotListUnconfiguredPlaceholderEntries(t *testing.T) {
	manager, err := NewCookieManager(CookieManagerConfig{YouTubeCookies: filepath.Join(t.TempDir(), "youtube-cookies.txt")})
	if err != nil {
		t.Fatal(err)
	}
	entries, err := manager.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("unconfigured placeholders = %#v", entries)
	}
}

func TestCookieManagerPersistsUsageSelectionAndCleansItOnDelete(t *testing.T) {
	root := t.TempDir()
	manager, err := NewCookieManager(CookieManagerConfig{GeneralCookies: filepath.Join(root, "all-cookies.txt")})
	if err != nil {
		t.Fatal(err)
	}
	xCookie := []byte("# Netscape HTTP Cookie File\n.x.com\tTRUE\t/\tTRUE\t4102444800\tSID\tselection-test\n")
	if _, err := manager.Upload("x", "one", xCookie); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Upload("x", "two", xCookie); err != nil {
		t.Fatal(err)
	}
	pool, err := cookiepool.New(filepath.Join(root, "cookie-usage.json"), []cookiepool.Scope{{ID: "download.x", Label: "下载 · X", Domains: []string{"x.com"}}}, manager.CookieFiles)
	if err != nil {
		t.Fatal(err)
	}
	manager.SetCookiePool(pool)
	if err := manager.SetCookieUsage("x", "one", []string{"download.x"}); err != nil {
		t.Fatal(err)
	}
	entries, err := manager.List()
	if err != nil {
		t.Fatal(err)
	}
	if got := cookieEntryByID(entries, "x:one").UsageScopes; len(got) != 1 || got[0] != "download.x" {
		t.Fatalf("saved usage = %#v", got)
	}
	if err := manager.Delete("x", "one"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Acquire(nil, "download.x"); err == nil {
		t.Fatal("deleted Cookie remained selectable")
	}
}

func TestDashboardCookieUsageAPISavesMultiSelectionAndListsScopes(t *testing.T) {
	dashboard, _, _, _, mux := newAdminDashboard(t)
	root := t.TempDir()
	manager, err := NewCookieManager(CookieManagerConfig{GeneralCookies: filepath.Join(root, "all-cookies.txt")})
	if err != nil {
		t.Fatal(err)
	}
	xCookie := []byte("# Netscape HTTP Cookie File\n.x.com\tTRUE\t/\tTRUE\t4102444800\tSID\tapi-test\n")
	if _, err := manager.Upload("x", "one", xCookie); err != nil {
		t.Fatal(err)
	}
	pool, err := cookiepool.New(filepath.Join(root, "cookie-usage.json"), []cookiepool.Scope{{ID: "download.x", Label: "下载 · X", Group: "下载", Domains: []string{"x.com"}}}, manager.CookieFiles)
	if err != nil {
		t.Fatal(err)
	}
	manager.SetCookiePool(pool)
	dashboard.SetCookieManager(manager)
	csrf := csrfCookie(t, mux)

	res := httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodGet, "/api/cookies/scopes", nil, csrf))
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "download.x") {
		t.Fatalf("cookie scopes = %d %s", res.Code, res.Body.String())
	}

	res = httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPut, "/api/cookies/x/usage?slot=one", []byte(`{"scopes":["download.x"]}`), csrf))
	if res.Code != http.StatusOK {
		t.Fatalf("save cookie usage = %d %s", res.Code, res.Body.String())
	}
	entries, err := manager.List()
	if err != nil {
		t.Fatal(err)
	}
	if got := cookieEntryByID(entries, "x:one").UsageScopes; len(got) != 1 || got[0] != "download.x" {
		t.Fatalf("API usage selection = %#v", got)
	}

	res = httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPost, "/api/cookies/x/usage/recover?slot=one&scope=download.x", nil, csrf))
	if res.Code != http.StatusOK {
		t.Fatalf("recover cookie usage = %d %s", res.Code, res.Body.String())
	}
}

func TestCookieManagerExposesIndependentPlatformFilesWithGeneralFallback(t *testing.T) {
	root := t.TempDir()
	general := filepath.Join(root, "all-cookies.txt")
	if err := os.WriteFile(general, []byte(testInstagramNetscapeCookie), 0o600); err != nil {
		t.Fatal(err)
	}
	manager, err := NewCookieManager(CookieManagerConfig{GeneralCookies: general})
	if err != nil {
		t.Fatal(err)
	}
	entries, err := manager.List()
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"x", "bilibili", "missav"} {
		if !hasCookieEntry(entries, target) {
			t.Fatalf("independent platform target %q missing from %#v", target, entries)
		}
	}
	xCookie := "# Netscape HTTP Cookie File\n.x.com\tTRUE\t/\tTRUE\t4102444800\tsid\tx-value\n"
	if _, err := manager.Upload("x", "", []byte(xCookie)); err != nil {
		t.Fatalf("uploading X cookie: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "x-cookies.txt")); err != nil {
		t.Fatalf("independent X cookie file was not created: %v", err)
	}
	if data, err := os.ReadFile(general); err != nil || string(data) != testInstagramNetscapeCookie {
		t.Fatalf("general fallback cookie was unexpectedly changed: err=%v data=%q", err, data)
	}
}

func TestCookieManagerSupportsNamedPlatformCookiesAndExactDelete(t *testing.T) {
	root := t.TempDir()
	general := filepath.Join(root, "all-cookies.txt")
	if err := os.WriteFile(general, []byte(testInstagramNetscapeCookie), 0o600); err != nil {
		t.Fatal(err)
	}
	manager, err := NewCookieManager(CookieManagerConfig{GeneralCookies: general})
	if err != nil {
		t.Fatal(err)
	}
	xCookie := "# Netscape HTTP Cookie File\n.x.com\tTRUE\t/\tTRUE\t4102444800\tsid\tnamed-x-secret\n"
	entry, err := manager.Upload("x", "backup", []byte(xCookie))
	if err != nil {
		t.Fatalf("named X upload = %v", err)
	}
	if entry.ID != "x:backup" || entry.Name != "backup" || entry.FileName != "backup.cookies" || !entry.CanDelete {
		t.Fatalf("named X entry = %#v", entry)
	}
	namedPath := filepath.Join(root, "x-cookies", "backup.cookies")
	if data, err := os.ReadFile(namedPath); err != nil || string(data) != xCookie {
		t.Fatalf("named X cookie file = %q, err=%v", data, err)
	}
	entries, err := manager.List()
	if err != nil || !hasCookieEntry(entries, "x:backup") {
		t.Fatalf("named X entry missing after upload: err=%v entries=%#v", err, entries)
	}
	if err := manager.Delete("x", "backup"); err != nil {
		t.Fatalf("delete named X cookie = %v", err)
	}
	if _, err := os.Stat(namedPath); !os.IsNotExist(err) {
		t.Fatalf("named X cookie still exists, stat err=%v", err)
	}
	if err := manager.Delete("x", "backup"); err == nil {
		t.Fatal("deleting the same named X cookie twice unexpectedly succeeded")
	}
}

func TestCookieManagerReplacesSelectedCookieWithRecoverableBackup(t *testing.T) {
	root := t.TempDir()
	instagramDir := filepath.Join(root, "ins-cookies")
	manager, err := NewCookieManager(CookieManagerConfig{
		InstagramCookiesDir: instagramDir,
		YouTubeCookies:      filepath.Join(root, "youtube-cookies.txt"),
	})
	if err != nil {
		t.Fatal(err)
	}
	firstInstagram := testInstagramNetscapeCookie
	secondInstagram := strings.Replace(firstInstagram, "test-secret-session", "instagram-replacement", 1)
	if _, err := manager.Upload("instagram", "ins1", []byte(firstInstagram)); err != nil {
		t.Fatalf("first Instagram upload = %v", err)
	}
	entry, err := manager.Upload("instagram", "ins1", []byte(secondInstagram))
	if err != nil || entry.BackupFileName == "" {
		t.Fatalf("replace Instagram upload entry=%#v error=%v", entry, err)
	}
	instagramData, err := os.ReadFile(filepath.Join(instagramDir, "ins1.cookies"))
	if err != nil || string(instagramData) != secondInstagram {
		t.Fatalf("Instagram replacement not saved: data=%q err=%v", instagramData, err)
	}
	instagramBackup, err := os.ReadFile(filepath.Join(instagramDir, entry.BackupFileName))
	if err != nil || string(instagramBackup) != firstInstagram {
		t.Fatalf("Instagram recoverable backup mismatch: err=%v", err)
	}

	firstYouTube := testYouTubeNetscapeCookie
	secondYouTube := strings.Replace(firstYouTube, "test-youtube-secret", "youtube-replacement", 1)
	if _, err := manager.Upload("youtube", "main", []byte(firstYouTube)); err != nil {
		t.Fatalf("first YouTube upload = %v", err)
	}
	entry, err = manager.Upload("youtube", "main", []byte(secondYouTube))
	if err != nil || entry.BackupFileName == "" {
		t.Fatalf("replace YouTube upload entry=%#v error=%v", entry, err)
	}
	youtubeData, err := os.ReadFile(filepath.Join(root, "youtube-cookies", "main.cookies"))
	if err != nil || string(youtubeData) != secondYouTube {
		t.Fatalf("YouTube replacement not saved: data=%q err=%v", youtubeData, err)
	}
	youtubeBackup, err := os.ReadFile(filepath.Join(root, "youtube-cookies", entry.BackupFileName))
	if err != nil || string(youtubeBackup) != firstYouTube {
		t.Fatalf("YouTube recoverable backup mismatch: err=%v", err)
	}
}

type fakeCookieCommandRunner struct {
	path          string
	args          []string
	exitCode      int
	stdout        string
	stderr        string
	err           error
	inputPath     string
	inputArgs     []string
	input         []byte
	inputExitCode int
	inputOutput   string
	inputError    error
}

func (r *fakeCookieCommandRunner) Run(_ context.Context, path string, args ...string) (int, string, string, error) {
	r.path = path
	r.args = append([]string(nil), args...)
	return r.exitCode, r.stdout, r.stderr, r.err
}

func (r *fakeCookieCommandRunner) RunInput(_ context.Context, path string, input []byte, args ...string) (int, string, string, error) {
	r.inputPath = path
	r.input = append([]byte(nil), input...)
	r.inputArgs = append([]string(nil), args...)
	return r.inputExitCode, r.inputOutput, "", r.inputError
}

func TestCookieManagerPersistsLoginHealthAndInvalidatesItOnCredentialReplacement(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "youtube-cookies.txt")
	healthPath := filepath.Join(root, "state", "cookie-health.json")
	runner := &fakeCookieCommandRunner{stdout: `{"_type":"playlist","id":"LL","entries":[]}`}
	config := CookieManagerConfig{
		YouTubeCookies:  path,
		HealthStatePath: healthPath,
		YTDLPPath:       "yt-dlp",
		Runner:          runner,
	}
	manager, err := NewCookieManager(config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Upload("youtube", "", []byte(testYouTubeNetscapeCookie)); err != nil {
		t.Fatal(err)
	}
	result, err := manager.CheckLogin(t.Context(), "youtube", "")
	if err != nil || result.Status != "valid" {
		t.Fatalf("login check = %#v, err=%v", result, err)
	}

	manager, err = NewCookieManager(config)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := manager.List()
	if err != nil {
		t.Fatal(err)
	}
	entry := cookieEntryByID(entries, "youtube")
	if entry.LoginStatus != "valid" || entry.LoginCheckedAt.IsZero() {
		t.Fatalf("persisted login health = %#v", entry)
	}
	health, err := os.ReadFile(healthPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(health), "test-youtube-secret") {
		t.Fatalf("login health state contains credential material: %s", health)
	}

	if _, err := manager.Upload("youtube", "", []byte("not a Netscape cookie")); err == nil {
		t.Fatal("invalid replacement was accepted")
	}
	entries, err = manager.List()
	if err != nil || cookieEntryByID(entries, "youtube").LoginStatus != "valid" {
		t.Fatalf("invalid replacement changed the working credential or health: entries=%#v err=%v", entries, err)
	}

	replacement := strings.Replace(testYouTubeNetscapeCookie, "test-youtube-secret", "replacement-secret", 1)
	if _, err := manager.Upload("youtube", "", []byte(replacement)); err != nil {
		t.Fatal(err)
	}
	entries, err = manager.List()
	if err != nil {
		t.Fatal(err)
	}
	entry = cookieEntryByID(entries, "youtube")
	if entry.LoginStatus != "unverified" || !entry.LoginCheckedAt.IsZero() {
		t.Fatalf("replacement retained stale login health: %#v", entry)
	}
}

func TestCookieManagerSerializesConcurrentCredentialReplacements(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "youtube-cookies.txt")
	manager, err := NewCookieManager(CookieManagerConfig{YouTubeCookies: path})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Upload("youtube", "shared", []byte(testYouTubeNetscapeCookie)); err != nil {
		t.Fatal(err)
	}
	const replacements = 10
	var group sync.WaitGroup
	errors := make(chan error, replacements)
	for index := 0; index < replacements; index++ {
		group.Add(1)
		go func(index int) {
			defer group.Done()
			raw := strings.Replace(testYouTubeNetscapeCookie, "test-youtube-secret", fmt.Sprintf("replacement-%d", index), 1)
			_, uploadErr := manager.Upload("youtube", "shared", []byte(raw))
			errors <- uploadErr
		}(index)
	}
	group.Wait()
	close(errors)
	for uploadErr := range errors {
		if uploadErr != nil {
			t.Fatal(uploadErr)
		}
	}
	active := filepath.Join(root, "youtube-cookies", "shared.cookies")
	data, err := os.ReadFile(active)
	if err != nil || validateNetscapeCookieForDomains(data, []string{"youtube.com", "google.com"}) != nil {
		t.Fatalf("concurrent replacement left an invalid active file: err=%v", err)
	}
	if !strings.Contains(string(data), "replacement-") {
		t.Fatalf("concurrent replacement did not install one complete credential snapshot: %q", data)
	}
	backups, err := filepath.Glob(active + ".bak.*_cookie_update*")
	if err != nil || len(backups) != replacements {
		t.Fatalf("recoverable concurrent replacement backups=%d err=%v, want %d", len(backups), err, replacements)
	}
	for _, backup := range backups {
		backupBytes, readErr := os.ReadFile(backup)
		if readErr != nil || validateNetscapeCookieForDomains(backupBytes, []string{"youtube.com", "google.com"}) != nil {
			t.Fatalf("replacement backup is incomplete: %q err=%v", filepath.Base(backup), readErr)
		}
	}
}

func TestCookieManagerListsInstagramSharedPoolAccountsAndReplacesThroughLockedHelper(t *testing.T) {
	root := t.TempDir()
	cookieDir := filepath.Join(root, "instagram-cookies")
	if err := os.MkdirAll(cookieDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cookiePath := filepath.Join(cookieDir, "primary.cookies")
	if err := os.WriteFile(cookiePath, []byte(testInstagramNetscapeCookie), 0o600); err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(root, "state", "instagram-pool-state.json")
	manifestPath := filepath.Join(root, "instagram-pool.json")
	manifest, err := json.Marshal(map[string]any{
		"cookie_dir":        cookieDir,
		"state_file":        statePath,
		"resume_generation": 0,
		"accounts":          []map[string]any{{"id": "primary", "cookie": "primary.cookies", "resume_generation": 0}},
		"bindings":          map[string]string{"profile": "primary"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, manifest, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(t.Context(), filepath.Join(root, "gotorelay.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.MigratePlatformSessionRuntime(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.EnsurePlatformSession(t.Context(), "instagram_shared", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := db.EnsurePlatformAccount(t.Context(), "instagram_shared", "primary", strings.Repeat("a", 64), 0); err != nil {
		t.Fatal(err)
	}
	runner := &fakeCookieCommandRunner{stdout: `{"status":"valid"}`, inputOutput: `{"backup_file_name":"primary.cookies.bak.1_cookie_update"}`}
	manager, err := NewCookieManager(CookieManagerConfig{
		InstagramPoolActive:   true,
		InstagramPoolManifest: manifestPath,
		InstagramPoolScript:   "instagram_pool.py",
		InstagramPoolPython:   "python",
		InstagramPoolStore:    db,
		HealthStatePath:       filepath.Join(root, "cookie-health.json"),
		Runner:                runner,
	})
	if err != nil {
		t.Fatal(err)
	}
	usage, err := cookiepool.New(filepath.Join(root, "usage.json"), []cookiepool.Scope{{ID: "download.instagram", Domains: []string{"instagram.com"}}}, manager.CookieFiles)
	if err != nil {
		t.Fatal(err)
	}
	manager.SetCookiePool(usage)
	files, err := manager.CookieFiles()
	if err != nil || len(files) != 0 {
		t.Fatalf("Instagram shared-pool files must stay out of the generic CookiePool: files=%#v err=%v", files, err)
	}
	if err := manager.SetCookieUsage("instagram", "primary", []string{"download.instagram"}); err == nil {
		t.Fatal("shared-pool source bindings were added to the unrelated generic cookie pool")
	}
	entries, err := manager.List()
	if err != nil {
		t.Fatal(err)
	}
	entry := cookieEntryByID(entries, "instagram:primary")
	if !entry.PoolManaged || entry.PoolStatus != "ready" || !entry.CanReplace || entry.CanDelete || !entry.FormatValid || !strings.Contains(strings.Join(entry.PoolBindings, ","), "profile") || len(entry.UsageScopes) != 0 {
		t.Fatalf("shared-pool account metadata = %#v", entry)
	}
	metadata, _ := json.Marshal(entries)
	if strings.Contains(string(metadata), "test-secret-session") || strings.Contains(string(metadata), "cookie_dir") {
		t.Fatalf("shared-pool metadata leaked private paths or cookie contents: %s", metadata)
	}

	result, err := manager.CheckLogin(t.Context(), "instagram", "primary")
	if err != nil || result.Status != "valid" || !containsCookieArg(runner.args, "--cookie-admin") || !containsCookieArg(runner.args, "check-cookie") {
		t.Fatalf("shared-pool login check = %#v args=%#v err=%v", result, runner.args, err)
	}

	updated := strings.Replace(testInstagramNetscapeCookie, "test-secret-session", "replacement-session", 1)
	replaced, err := manager.Upload("instagram", "primary", []byte(updated))
	if err != nil || replaced.BackupFileName != "primary.cookies.bak.1_cookie_update" || string(runner.input) != updated {
		t.Fatalf("shared-pool replacement = %#v input=%q err=%v", replaced, runner.input, err)
	}
	if runner.inputPath != "python" || !containsCookieArg(runner.inputArgs, "--cookie-admin") || !containsCookieArg(runner.inputArgs, "replace") || containsCookieArg(runner.inputArgs, "replacement-session") {
		t.Fatalf("shared-pool replacement was not piped through the helper: path=%q args=%#v", runner.inputPath, runner.inputArgs)
	}
	entries, err = manager.List()
	if err != nil || cookieEntryByID(entries, "instagram:primary").LoginStatus != "unverified" {
		t.Fatalf("shared-pool replacement retained login health: entries=%#v err=%v", entries, err)
	}
}

func TestCookieManagerUsesSQLitePoolPauseBeforeCookieProbe(t *testing.T) {
	root := t.TempDir()
	cookieDir := filepath.Join(root, "cookies")
	if err := os.MkdirAll(cookieDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cookieDir, "a.cookies"), []byte(testInstagramNetscapeCookie), 0o600); err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(root, "state", "pool-state.json")
	manifestPath := filepath.Join(root, "pool.json")
	manifest, _ := json.Marshal(map[string]any{"cookie_dir": cookieDir, "state_file": statePath, "resume_generation": 1, "accounts": []map[string]any{{"id": "a", "cookie": "a.cookies", "resume_generation": 1}}, "bindings": map[string]string{"profile": "a"}})
	if err := os.WriteFile(manifestPath, manifest, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(t.Context(), filepath.Join(root, "gotorelay.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.MigratePlatformSessionRuntime(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.EnsurePlatformSession(t.Context(), "instagram_shared", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := db.EnsurePlatformAccount(t.Context(), "instagram_shared", "a", strings.Repeat("a", 64), 1); err != nil {
		t.Fatal(err)
	}
	if err := db.PausePlatformSession(t.Context(), "instagram_shared", 1, "rate_limited"); err != nil {
		t.Fatal(err)
	}
	runner := &fakeCookieCommandRunner{stdout: `{"status":"valid"}`}
	manager, err := NewCookieManager(CookieManagerConfig{InstagramPoolActive: true, InstagramPoolManifest: manifestPath, InstagramPoolScript: "instagram_pool.py", InstagramPoolPython: "python", InstagramPoolStore: db, Runner: runner})
	if err != nil {
		t.Fatal(err)
	}
	entries, err := manager.List()
	if err != nil || cookieEntryByID(entries, "instagram:a").PoolStatus != "paused" {
		t.Fatalf("SQLite pause not reflected in Cookie UI: entries=%#v err=%v", entries, err)
	}
	result, err := manager.CheckLogin(t.Context(), "instagram", "a")
	if err != nil || result.Status != "pool_paused" || runner.args != nil {
		t.Fatalf("SQLite pause did not block Cookie probe: result=%#v args=%#v err=%v", result, runner.args, err)
	}
}

func TestCookieManagerRejectsConflictingOrUnsafeInstagramPoolManifestDirectory(t *testing.T) {
	root := t.TempDir()
	cookieDir := filepath.Join(root, "cookies")
	if err := os.Mkdir(cookieDir, 0o700); err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(root, "pool.json")
	writeManifest := func(directory string) {
		t.Helper()
		data, err := json.Marshal(map[string]any{"cookie_dir": directory, "state_file": filepath.Join(root, "state"), "accounts": []map[string]string{{"id": "a", "cookie": "a.cookies"}}, "bindings": map[string]string{"profile": "a"}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(manifestPath, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	base := CookieManagerConfig{InstagramPoolActive: true, InstagramPoolManifest: manifestPath, InstagramPoolScript: "instagram_pool.py", InstagramPoolPython: "python", HealthStatePath: filepath.Join(root, "health.json")}
	writeManifest(cookieDir)
	conflicting := base
	conflicting.InstagramCookiesDir = filepath.Join(root, "other")
	if _, err := NewCookieManager(conflicting); err == nil {
		t.Fatal("explicit Instagram directory conflicting with the pool manifest was accepted")
	}
	writeManifest(filepath.Join(root, "missing"))
	if _, err := NewCookieManager(base); err == nil {
		t.Fatal("manifest referencing a missing cookie directory was accepted")
	}
	writeManifest(cookieDir + string(os.PathSeparator) + ".." + string(os.PathSeparator) + "cookies")
	if _, err := NewCookieManager(base); err == nil {
		t.Fatal("manifest directory containing traversal components was accepted")
	}
}

func TestDashboardCookieLoginCheckReturnsPersistedRedactedHealth(t *testing.T) {
	dashboard, _, _, _, mux := newAdminDashboard(t)
	root := t.TempDir()
	runner := &fakeCookieCommandRunner{stdout: `{"_type":"playlist","id":"LL","entries":[]}`}
	manager, err := NewCookieManager(CookieManagerConfig{
		YouTubeCookies:  filepath.Join(root, "youtube.txt"),
		HealthStatePath: filepath.Join(root, "cookie-health.json"),
		YTDLPPath:       "yt-dlp",
		Runner:          runner,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Upload("youtube", "", []byte(testYouTubeNetscapeCookie)); err != nil {
		t.Fatal(err)
	}
	dashboard.SetCookieManager(manager)
	csrf := csrfCookie(t, mux)
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPost, "/api/cookies/youtube/login-check", nil, csrf))
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"status":"valid"`) {
		t.Fatalf("cookie login check API = %d %s", res.Code, res.Body.String())
	}
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodGet, "/api/cookies", nil, csrf))
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"login_status":"valid"`) || strings.Contains(res.Body.String(), "test-youtube-secret") || strings.Contains(res.Body.String(), "credential_version") {
		t.Fatalf("persisted cookie status API = %d %s", res.Code, res.Body.String())
	}
}

func TestCookieManagerChecksCookieWithToolWithoutReturningSecretOutput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "youtube-cookies.txt")
	runner := &fakeCookieCommandRunner{}
	manager, err := NewCookieManager(CookieManagerConfig{YouTubeCookies: path, YTDLPPath: "yt-dlp", Runner: runner})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Upload("youtube", "", []byte(testYouTubeNetscapeCookie)); err != nil {
		t.Fatal(err)
	}
	result, err := manager.Check(context.Background(), "youtube", "", "https://www.youtube.com/watch?v=abc123def45")
	if err != nil || result.Status != "inconclusive" || result.Message == "" {
		t.Fatalf("cookie check = %#v, err=%v", result, err)
	}
	for i, arg := range runner.args {
		if arg == "--cookies" {
			if runner.args[i+1] == path {
				t.Fatal("check exposed the production cookie file to the downloader")
			}
			if _, err := os.Stat(runner.args[i+1]); !os.IsNotExist(err) {
				t.Fatal("temporary check cookie was not removed")
			}
		}
	}
	if runner.path != "yt-dlp" || !containsCookieArg(runner.args, "--cookies") || containsCookieArg(runner.args, "test-youtube-secret") {
		t.Fatalf("cookie check command = %q %#v", runner.path, runner.args)
	}
}

func TestDashboardCookieAPIListsUploadsAndChecksAnyConfiguredSite(t *testing.T) {
	dashboard, _, _, _, mux := newAdminDashboard(t)
	path := filepath.Join(t.TempDir(), "youtube-cookies.txt")
	manager, err := NewCookieManager(CookieManagerConfig{YouTubeCookies: path, YTDLPPath: "yt-dlp", Runner: &fakeCookieCommandRunner{}})
	if err != nil {
		t.Fatal(err)
	}
	dashboard.SetCookieManager(manager)
	csrf := csrfCookie(t, mux)

	res := httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodGet, "/api/cookies", nil, csrf))
	if res.Code != http.StatusOK || strings.TrimSpace(res.Body.String()) != "[]" {
		t.Fatalf("cookie list = %d %s", res.Code, res.Body.String())
	}

	request := adminRequest(http.MethodPost, "/api/cookies/youtube", []byte(testYouTubeNetscapeCookie), csrf)
	request.Header.Set("Content-Type", "text/plain")
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, request)
	if res.Code != http.StatusOK || !bytes.Contains(res.Body.Bytes(), []byte(`"present":true`)) {
		t.Fatalf("cookie upload = %d %s", res.Code, res.Body.String())
	}

	request = adminRequest(http.MethodPost, "/api/cookies/youtube/check", []byte(`{"url":"https://www.youtube.com/watch?v=abc123def45"}`), csrf)
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, request)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"status":"inconclusive"`) {
		t.Fatalf("cookie check = %d %s", res.Code, res.Body.String())
	}

	request = adminRequest(http.MethodPost, "/api/cookies/youtube?slot=backup", []byte(testYouTubeNetscapeCookie), csrf)
	request.Header.Set("Content-Type", "text/plain")
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, request)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"id":"youtube:backup"`) {
		t.Fatalf("named cookie upload = %d %s", res.Code, res.Body.String())
	}
	request = adminRequest(http.MethodPost, "/api/cookies/youtube?slot=backup", []byte(testYouTubeNetscapeCookie), csrf)
	request.Header.Set("Content-Type", "text/plain")
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, request)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"backup_file_name"`) {
		t.Fatalf("duplicate named cookie upload = %d %s", res.Code, res.Body.String())
	}
	request = adminRequest(http.MethodDelete, "/api/cookies/youtube/delete?slot=backup", nil, csrf)
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, request)
	if res.Code != http.StatusOK {
		t.Fatalf("named cookie delete = %d %s", res.Code, res.Body.String())
	}
}

func TestCookieUploadPurposeFailureRestoresPreviousAccountFileAndAssignment(t *testing.T) {
	dashboard, _, _, _, mux := newAdminDashboard(t)
	root := t.TempDir()
	general := filepath.Join(root, "legacy.txt")
	manager, err := NewCookieManager(CookieManagerConfig{GeneralCookies: general})
	if err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(root, "usage.json")
	pool, err := cookiepool.New(statePath, []cookiepool.Scope{
		{ID: "download.x", Domains: []string{"x.com", "twitter.com"}},
		{ID: "download.bilibili", Domains: []string{"bilibili.com", "b23.tv"}},
	}, manager.CookieFiles)
	if err != nil {
		t.Fatal(err)
	}
	manager.SetCookiePool(pool)
	dashboard.SetCookieManager(manager)
	csrf := csrfCookie(t, mux)
	original := []byte("# Netscape HTTP Cookie File\n.x.com\tTRUE\t/\tTRUE\t4102444800\tct0\toriginal-secret\n")
	entry, err := manager.Upload("x", "main", original)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.SetCookieUsage("x", "main", []string{"download.x"}); err != nil {
		t.Fatal(err)
	}
	validReplacement := []byte("# Netscape HTTP Cookie File\n.x.com\tTRUE\t/\tTRUE\t4102444800\tct0\tselected-account-secret\n")
	request := adminRequest(http.MethodPost, "/api/cookies/x?slot=main&scope=download.x", validReplacement, csrf)
	request.Header.Set("Content-Type", "text/plain")
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"backup_file_name"`) {
		t.Fatalf("valid scoped replacement status=%d body=%s", response.Code, response.Body.String())
	}

	replacement := []byte("# Netscape HTTP Cookie File\n.x.com\tTRUE\t/\tTRUE\t4102444800\tct0\treplacement-secret\n")
	request = adminRequest(http.MethodPost, "/api/cookies/x?slot=main&scope=download.bilibili", replacement, csrf)
	request.Header.Set("Content-Type", "text/plain")
	response = httptest.NewRecorder()
	mux.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("incompatible usage assignment status=%d body=%s", response.Code, response.Body.String())
	}
	activePath := filepath.Join(root, "x-cookies", "main.cookies")
	active, err := os.ReadFile(activePath)
	if err != nil || !bytes.Equal(active, validReplacement) {
		t.Fatalf("previous X cookie was not restored: err=%v", err)
	}
	metadata := pool.Metadata(entry.ID)
	if len(metadata.SelectedScopes) != 1 || metadata.SelectedScopes[0] != "download.x" {
		t.Fatalf("previous usage assignment was not preserved: %#v", metadata)
	}
	if _, err := os.Stat(filepath.Join(root, "x-cookies", "new-account.cookies")); !os.IsNotExist(err) {
		t.Fatalf("failed new-account assignment left a cookie file: %v", err)
	}

	request = adminRequest(http.MethodPost, "/api/cookies/x?slot=new-account&scope=download.bilibili", replacement, csrf)
	request.Header.Set("Content-Type", "text/plain")
	response = httptest.NewRecorder()
	mux.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("new incompatible account status=%d body=%s", response.Code, response.Body.String())
	}
	if _, err := os.Stat(filepath.Join(root, "x-cookies", "new-account.cookies")); !os.IsNotExist(err) {
		t.Fatalf("failed new-account assignment left a cookie file: %v", err)
	}
}

func containsCookieArg(args []string, want string) bool {
	for _, arg := range args {
		if arg == want {
			return true
		}
	}
	return false
}

func hasCookieEntry(entries []CookieEntry, id string) bool {
	for _, entry := range entries {
		if entry.ID == id {
			return true
		}
	}
	return false
}

func cookieEntryByID(entries []CookieEntry, id string) CookieEntry {
	for _, entry := range entries {
		if entry.ID == id {
			return entry
		}
	}
	return CookieEntry{}
}

func TestCookieCheckConservativelyClassifiesProviderResponses(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"Sign in to confirm you’re not a bot", "login_required"},
		{"WARNING: The provided account cookies are no longer valid", "login_required"},
		{"HTTP Error 429", "rate_limited"},
		{"HTTP Error 403", "inconclusive"},
		{"", "inconclusive"},
	} {
		if got, _ := classifyCookieCheck(0, "", tc.raw, nil); got != tc.want {
			t.Errorf("classifyCookieCheck(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestCookieCheckPromptsForConcreteXAndTikTokTargets(t *testing.T) {
	runner := &fakeCookieCommandRunner{}
	manager, err := NewCookieManager(CookieManagerConfig{GeneralCookies: filepath.Join(t.TempDir(), "general.txt"), GalleryDLPath: "gallery-dl", YTDLPPath: "yt-dlp", Runner: runner})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ target, domain string }{{"x", "x.com"}, {"tiktok", "tiktok.com"}} {
		raw := []byte("# Netscape HTTP Cookie File\n." + tc.domain + "\tTRUE\t/\tTRUE\t4102444800\tSID\tfixture\n")
		if _, err := manager.Upload(tc.target, "main", raw); err != nil {
			t.Fatal(err)
		}
		result, err := manager.Check(t.Context(), tc.target, "main", "")
		if err != nil || result.Status != "target_required" || runner.path != "" {
			t.Fatalf("default %s check made a homepage request or returned an unexpected result: %q, %v", tc.target, result.Status, err)
		}
	}
	runner.stdout = "gotorelay-format:format-123\n"
	result, err := manager.Check(t.Context(), "tiktok", "main", "https://www.tiktok.com/@creator/video/1234567")
	if err != nil || result.Status != "reachable" || !containsCookieArg(runner.args, "--simulate") {
		t.Fatalf("TikTok video evidence = %q, %v", result.Status, err)
	}
}

func TestCookieCheckYouTubeUsesSimulationAndFormatEvidence(t *testing.T) {
	runner := &fakeCookieCommandRunner{}
	manager, err := NewCookieManager(CookieManagerConfig{YouTubeCookies: filepath.Join(t.TempDir(), "youtube.txt"), YTDLPPath: "yt-dlp", Runner: runner})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Upload("youtube", "main", []byte(testYouTubeNetscapeCookie)); err != nil {
		t.Fatal(err)
	}
	prompt, err := manager.Check(t.Context(), "youtube", "main", "")
	if err != nil || prompt.Status != "target_required" || runner.path != "" {
		t.Fatalf("missing video prompt: %q %v", prompt.Status, err)
	}
	const video = "https://www.youtube.com/watch?v=abc123def45"
	empty, err := manager.Check(t.Context(), "youtube", "main", video)
	if err != nil || empty.Status != "inconclusive" || !containsCookieArg(runner.args, "--simulate") ||
		containsCookieArg(runner.args, "--test") || containsCookieArg(runner.args, "--output") {
		t.Fatalf("empty format result or unexpected download flags: %q %v", empty.Status, err)
	}
	runner.stdout = "gotorelay-format:NA\n"
	missing, err := manager.Check(t.Context(), "youtube", "main", video)
	if err != nil || missing.Status != "inconclusive" {
		t.Fatalf("missing format: %q %v", missing.Status, err)
	}
	runner.stdout = "gotorelay-format:137+140\n"
	ok, err := manager.Check(t.Context(), "youtube", "main", video)
	if err != nil || ok.Status != "reachable" || !containsCookieArg(runner.args, "gotorelay-format:%(format_id)s") {
		t.Fatalf("valid format probe: %q %v", ok.Status, err)
	}
}

func TestCookieCheckReusesHistoryAndRemembersManualSuccess(t *testing.T) {
	root := t.TempDir()
	runner := &fakeCookieCommandRunner{stdout: "gotorelay-format:137\n"}
	cfg := CookieManagerConfig{
		YouTubeCookies: filepath.Join(root, "youtube.txt"), CheckTargetsFile: filepath.Join(root, "check-targets.json"),
		YTDLPPath: "yt-dlp", Runner: runner,
	}
	m, err := NewCookieManager(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Upload("youtube", "main", []byte(testYouTubeNetscapeCookie)); err != nil {
		t.Fatal(err)
	}
	const historical = "https://www.youtube.com/watch?v=historic123"
	const manual = "https://www.youtube.com/watch?v=abc123def45"
	m.recentCheckURL = func(platform string) string {
		if platform != "youtube" {
			t.Fatalf("unexpected history platform: %s", platform)
		}
		return historical
	}
	for _, tc := range []struct{ input, want, source string }{
		{"", historical, "history"},
		{manual, manual, "manual"},
		{"", manual, "saved"},
	} {
		result, err := m.Check(t.Context(), "youtube", "main", tc.input)
		if err != nil || result.Status != "reachable" || result.SampleSource != tc.source || runner.args[len(runner.args)-1] != tc.want {
			t.Fatalf("sample = %#v, error %v, wanted source %s", result, err, tc.source)
		}
	}
	reloaded, err := NewCookieManager(cfg)
	if err != nil {
		t.Fatal(err)
	}
	result, err := reloaded.Check(t.Context(), "youtube", "main", "")
	if err != nil || result.SampleSource != "saved" || runner.args[len(runner.args)-1] != manual {
		t.Fatalf("manual sample not retained after restart: %#v, %v", result, err)
	}
}

func TestRecentCookieVideoUsesCompletedMatchingSource(t *testing.T) {
	records := []tasks.Record{
		{Status: tasks.StatusDone, Task: tasks.Task{URL: "https://www.youtube.com/watch?v=historic123"}},
		{Status: tasks.StatusCleaned, Task: tasks.Task{Source: tasks.RouteSource{Site: "youtube", ContentID: "abc123def45"}}},
		{Status: tasks.StatusDone, Task: tasks.Task{
			URL:    "https://www.tiktok.com/share/video/12345678901/?_r=1",
			Source: tasks.RouteSource{Site: "tiktok", Account: "creator", ContentID: "12345678901"},
		}},
		{Status: tasks.StatusDone, Task: tasks.Task{URL: "https://www.bilibili.com/video/BV1abcdefgh9"}},
		{Status: tasks.StatusFailed, Task: tasks.Task{URL: "https://www.youtube.com/watch?v=12345678901"}},
	}
	walk := func(visit func(tasks.Record) bool) error {
		for _, record := range records {
			if !visit(record) {
				break
			}
		}
		return nil
	}
	if got := recentCookieVideoURL(walk, "youtube"); got != "https://www.youtube.com/watch?v=abc123def45" {
		t.Fatalf("history fallback chose %q", got)
	}
	if got := recentCookieVideoURL(walk, "tiktok"); got != "https://www.tiktok.com/@creator/video/12345678901" {
		t.Fatalf("TikTok history URL was not canonicalized: %q", got)
	}
	records = []tasks.Record{
		{Status: tasks.StatusFailed, Task: tasks.Task{
			URL: "https://www.youtube.com/watch?v=failedvideo", Source: tasks.RouteSource{Site: "youtube"},
		}},
	}
	if got := recentCookieVideoURL(walk, "youtube"); got != "https://www.youtube.com/watch?v=failedvideo" {
		t.Fatalf("terminal failed record was not used as a probe sample: %q", got)
	}
}
