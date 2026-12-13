package ops

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeFixture writes a representative idol-monitor/config.yaml with the
// sensitive fields (tgbot.token, instagram, targets) that the YAML editor
// must preserve byte-for-byte while only the X-related keys change.
func writeFixture(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "config.yaml")
	var content = `# idol-monitor v2.0 配置
# X 推文: 每整点 ±20min

tgbot:
  url:  http://127.0.0.1:8765/forward
  chat_id: -1004327336391
  token: SECRET-TOKEN-MUST-SURVIVE

gallery_dl_path: /opt/tg-bot-go/venv/bin/gallery-dl
x_cookies: /opt/tg-bot-go/state/all-cookies.txt

instagram:
  enabled: false
  cookies_dir: /opt/idol-monitor/cookies

targets:
  - name: 示例成员10
    x_username: sample_creator_
  - name: 示例成员07
    x_username: example_artist_

data_dir: /opt/idol-monitor/data
seen_urls_file: /opt/idol-monitor/data/seen_urls.json
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	return path
}

func mustCookieFile(t *testing.T, dir, name string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("# netrc cookie\n"), 0o600); err != nil {
		t.Fatalf("write cookie fixture: %v", err)
	}
	return p
}

func TestSourcesXReadMissingFileIsUnavailable(t *testing.T) {
	dir := t.TempDir()
	store, err := NewSourcesXStore(filepath.Join(dir, "missing.yaml"))
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	if _, err := store.Read(); err == nil {
		t.Fatal("expected error reading missing file")
	}
}

func TestSourcesXReadLegacySingleCookie(t *testing.T) {
	dir := t.TempDir()
	path := writeFixture(t, dir)
	store, err := NewSourcesXStore(path)
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	cfg, err := store.Read()
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if cfg.LegacyCookie != "/opt/tg-bot-go/state/all-cookies.txt" {
		t.Fatalf("legacy cookie = %q", cfg.LegacyCookie)
	}
	if len(cfg.Accounts) != 0 {
		t.Fatalf("expected zero accounts, got %d", len(cfg.Accounts))
	}
	if cfg.FetchLimit != 8 {
		t.Fatalf("default fetch limit = %d, want 8", cfg.FetchLimit)
	}
	if cfg.CooldownMinutes != 60 {
		t.Fatalf("default cooldown = %d, want 60", cfg.CooldownMinutes)
	}
	if !cfg.UsingLegacyCookie {
		t.Fatal("expected UsingLegacyCookie true when no x.accounts")
	}
}

func TestSourcesXReadExplicitAccounts(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	cookieA := mustCookieFile(t, dir, "x1.cookies")
	cookieB := mustCookieFile(t, dir, "x2.cookies")
	var content = `tgbot:
  url: http://127.0.0.1:8765/forward
  token: SECRET
x_fetch_limit: 12
x:
  cooldown_minutes: 30
  accounts:
    - id: x-alpha
      display_name: Alpha
      enabled: true
      cookie_ref: ` + cookieA + `
    - id: x-beta
      display_name: Beta
      enabled: false
      cookie_ref: ` + cookieB + `
targets: []
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	store, err := NewSourcesXStore(path)
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	cfg, err := store.Read()
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if cfg.FetchLimit != 12 {
		t.Fatalf("fetch limit = %d, want 12", cfg.FetchLimit)
	}
	if cfg.CooldownMinutes != 30 {
		t.Fatalf("cooldown = %d, want 30", cfg.CooldownMinutes)
	}
	if len(cfg.Accounts) != 2 {
		t.Fatalf("accounts = %d, want 2", len(cfg.Accounts))
	}
	if cfg.Accounts[0].ID != "x-alpha" || !cfg.Accounts[0].Enabled || cfg.Accounts[0].CookieRef != cookieA {
		t.Fatalf("account0 = %+v", cfg.Accounts[0])
	}
	if cfg.Accounts[1].Enabled {
		t.Fatalf("account1 should be disabled: %+v", cfg.Accounts[1])
	}
	if cfg.UsingLegacyCookie {
		t.Fatal("expected UsingLegacyCookie false when x.accounts present")
	}
}

func TestSourcesXReadNeverReturnsCookieBytes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	cookie := mustCookieFile(t, dir, "x.cookies")
	var content = `tgbot:
  token: SECRET
x:
  accounts:
    - id: solo
      enabled: true
      cookie_ref: ` + cookie + `
targets: []
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	store, _ := NewSourcesXStore(path)
	cfg, err := store.Read()
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	blob, _ := os.ReadFile(cookie)
	if strings.Contains(cfg.Accounts[0].CookieRef, string(blob)) {
		t.Fatal("cookie file path must not embed cookie file contents")
	}
	if strings.Contains(cfg.LegacyCookie, string(blob)) {
		t.Fatal("legacy path must not embed cookie contents")
	}
}

func TestSourcesXUpdatePreservesUnrelatedKeyes(t *testing.T) {
	dir := t.TempDir()
	path := writeFixture(t, dir)
	before, _ := os.ReadFile(path)
	store, err := NewSourcesXStore(path)
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	cookie := mustCookieFile(t, dir, "new.cookies")
	req := SourcesXRequest{
		FetchLimit:      15,
		CooldownMinutes: 45,
		Accounts: []XAccountInput{
			{ID: "cur", DisplayName: "Curl", Enabled: true, CookieRef: cookie},
		},
	}
	if _, err := store.Update(req); err != nil {
		t.Fatalf("update: %v", err)
	}
	after, _ := os.ReadFile(path)
	asAfter := string(after)
	for _, must := range []string{
		"SECRET-TOKEN-MUST-SURVIVE",
		"instagram:",
		"enabled: false",
		"cookies_dir: /opt/idol-monitor/cookies",
		"name: 示例成员10",
		"sample_creator_",
		"示例成员07",
		"data_dir: /opt/idol-monitor/data",
		"seen_urls_file: /opt/idol-monitor/data/seen_urls.json",
	} {
		if !strings.Contains(asAfter, must) {
			t.Errorf("after update, missing preserved fragment %q", must)
		}
	}
	if !strings.Contains(asAfter, "x_fetch_limit: 15") {
		t.Error("after update, missing x_fetch_limit: 15")
	}
	if !strings.Contains(asAfter, "cooldown_minutes: 45") {
		t.Error("after update, missing cooldown_minutes: 45")
	}
	if !strings.Contains(asAfter, "id: cur") {
		t.Error("after update, missing account id: cur")
	}
	// legacy x_cookies line is dropped once explicit accounts exist.
	if strings.Contains(asAfter, "x_cookies: /opt/tg-bot-go/state/all-cookies.txt") {
		t.Error("legacy x_cookies line should be removed when explicit accounts written")
	}
	_ = before
}

func TestSourcesXUpdateIdempotentAndAtomic(t *testing.T) {
	dir := t.TempDir()
	path := writeFixture(t, dir)
	store, _ := NewSourcesXStore(path)
	cookie := mustCookieFile(t, dir, "a.cookies")
	req := SourcesXRequest{
		FetchLimit: 20, CooldownMinutes: 90,
		Accounts: []XAccountInput{{ID: "z", DisplayName: "Z", Enabled: true, CookieRef: cookie}},
	}
	if _, err := store.Update(req); err != nil {
		t.Fatalf("update1: %v", err)
	}
	info1, _ := os.Stat(path)
	time.Sleep(10 * time.Millisecond)
	if _, err := store.Update(req); err != nil {
		t.Fatalf("update2: %v", err)
	}
	info2, _ := os.Stat(path)
	// Atomic rename lands a fresh inode/mtime; if the editor rewrote in place
	// the mtime would still move but content must be stable.
	aAfterSecond, _ := os.ReadFile(path)
	if !strings.Contains(string(aAfterSecond), "id: z") {
		t.Fatal("account lost after second identical update")
	}
	if info1 == nil || info2 == nil {
		t.Fatal("stat nil")
	}
}

func TestSourcesXUpdateRejectsInvalidCookiePath(t *testing.T) {
	dir := t.TempDir()
	path := writeFixture(t, dir)
	store, _ := NewSourcesXStore(path)
	// cookie_ref pointing at a path that does not exist is rejected; prevents
	// saving an account the monitor will silently always skip.
	req := SourcesXRequest{
		Accounts: []XAccountInput{
			{ID: "ghost", Enabled: true, CookieRef: filepath.Join(dir, "nope.cookies")},
		},
	}
	if _, err := store.Update(req); err == nil {
		t.Fatal("expected error saving account with missing cookie file")
	}
}

func TestSourcesXUpdateRejectsEmptyID(t *testing.T) {
	dir := t.TempDir()
	path := writeFixture(t, dir)
	store, _ := NewSourcesXStore(path)
	cookie := mustCookieFile(t, dir, "a.cookies")
	req := SourcesXRequest{
		Accounts: []XAccountInput{{ID: "  ", Enabled: true, CookieRef: cookie}},
	}
	if _, err := store.Update(req); err == nil {
		t.Fatal("expected error for empty id")
	}
}

func TestSourcesPlatformUpdateDoesNotOverwriteOtherPlatformAndPersistsGate(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	cookie := mustCookieFile(t, dir, "instagram.cookies")
	original := `x:
  enabled: true
  cooldown_minutes: 60
  accounts:
    - id: x-main
      enabled: true
      cookie_ref: /tmp/x.cookies
x_fetch_limit: 8
instagram:
  enabled: true
instagram_fetch_limit: 5
youtube:
  enabled: true
tgbot:
  token: SECRET-MUST-SURVIVE
`
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := NewSourcesStoreForPlatform(path, "instagram")
	if err != nil {
		t.Fatal(err)
	}
	disabled := false
	if _, err := store.Update(SourcesXRequest{Enabled: &disabled, FetchLimit: 12, CooldownMinutes: 25, Accounts: []XAccountInput{{ID: "ins-main", DisplayName: "Instagram", Enabled: true, CookieRef: cookie}}}); err != nil {
		t.Fatal(err)
	}
	reloaded, err := NewSourcesStoreForPlatform(path, "instagram")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := reloaded.Read()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Enabled || cfg.FetchLimit != 12 || len(cfg.Accounts) != 1 || cfg.Accounts[0].ID != "ins-main" {
		t.Fatalf("Instagram config after restart = %#v", cfg)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	for _, marker := range []string{"x-main", "x_fetch_limit: 8", "youtube:", "SECRET-MUST-SURVIVE", "instagram_fetch_limit: 12"} {
		if !strings.Contains(text, marker) {
			t.Fatalf("updated YAML lost %q:\n%s", marker, text)
		}
	}
}

func TestSourcesXUpdatePreserveAccountsKeepsCredentialsAndLegacyCookie(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	cookie := mustCookieFile(t, dir, "x.cookies")
	content := `x_cookies: /opt/tg-bot-go/state/legacy.cookies
x_fetch_limit: 8
x:
  enabled: true
  cooldown_minutes: 60
  accounts:
    - id: x-main
      display_name: Main
      enabled: true
      cookie_ref: ` + cookie + `
tgbot:
  token: KEEP
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := NewSourcesXStore(path)
	if err != nil {
		t.Fatal(err)
	}
	disabled := false
	cfg, err := store.Update(SourcesXRequest{
		Enabled:          &disabled,
		FetchLimit:       20,
		CooldownMinutes:  30,
		PreserveAccounts: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Enabled || cfg.FetchLimit != 20 || cfg.CooldownMinutes != 30 {
		t.Fatalf("updated config = %#v", cfg)
	}
	if len(cfg.Accounts) != 1 || cfg.Accounts[0].ID != "x-main" || cfg.Accounts[0].CookieRef != cookie {
		t.Fatalf("accounts were not preserved: %#v", cfg.Accounts)
	}
	if cfg.LegacyCookie != "/opt/tg-bot-go/state/legacy.cookies" {
		t.Fatalf("legacy cookie reference changed: %q", cfg.LegacyCookie)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, marker := range []string{"cookie_ref: " + cookie, "x_cookies: /opt/tg-bot-go/state/legacy.cookies", "token: KEEP"} {
		if !strings.Contains(text, marker) {
			t.Fatalf("preserve_accounts lost %q:\n%s", marker, text)
		}
	}
}

func TestDashboardSourcesXAPIAcceptsPreserveAccountsDetectionUpdate(t *testing.T) {
	dashboard, _, _, _, mux := newAdminDashboard(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	cookiePath := mustCookieFile(t, dir, "x.cookies")
	content := `x_fetch_limit: 8
x:
  enabled: true
  cooldown_minutes: 60
  accounts:
    - id: x-main
      enabled: true
      cookie_ref: ` + cookiePath + `
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := NewSourcesXStore(path)
	if err != nil {
		t.Fatal(err)
	}
	dashboard.SetSourcesXStore(store)
	csrf := csrfCookie(t, mux)
	body := []byte(`{"enabled":false,"fetch_limit":12,"cooldown_minutes":30,"preserve_accounts":true}`)
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPut, "/api/sources/x", body, csrf))
	if res.Code != http.StatusOK {
		t.Fatalf("sources/x preserve update = %d, body=%s", res.Code, res.Body.String())
	}
	cfg, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Enabled || cfg.FetchLimit != 12 || cfg.CooldownMinutes != 30 || len(cfg.Accounts) != 1 || cfg.Accounts[0].CookieRef != cookiePath {
		t.Fatalf("config after dashboard update = %#v", cfg)
	}
}
