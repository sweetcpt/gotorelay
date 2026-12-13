package cookiepool

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"gotobot/internal/config"
)

func TestValidateNetscapeCookieAcceptsAllSupportedMissAVDomains(t *testing.T) {
	for _, domain := range []string{"missav.ws", "missav.ai", "missav.com", "missav.live"} {
		raw := []byte("# Netscape HTTP Cookie File\n." + domain + "\tTRUE\t/\tTRUE\t4102444800\tSID\ttest\n")
		if err := ValidateNetscapeCookieForDomains(raw, MissAVDomains); err != nil {
			t.Fatalf("domain %s rejected: %v", domain, err)
		}
	}
	wrong := []byte("# Netscape HTTP Cookie File\n.example.com\tTRUE\t/\tTRUE\t4102444800\tSID\ttest\n")
	if err := ValidateNetscapeCookieForDomains(wrong, MissAVDomains); err == nil {
		t.Fatal("unrelated domain was accepted")
	}
	httpOnly := []byte("#HttpOnly_.missav.live\tTRUE\t/\tTRUE\t4102444800\tSID\thttp-only\n")
	if err := ValidateNetscapeCookieForDomains(httpOnly, MissAVDomains); err != nil {
		t.Fatalf("HttpOnly Netscape cookie rejected: %v", err)
	}
}

func TestValidateNetscapeCookieRejectsMixedDomains(t *testing.T) {
	raw := []byte("# Netscape HTTP Cookie File\n.x.com\tTRUE\t/\tTRUE\t4102444800\tct0\tx-value\n.evil.example\tTRUE\t/\tTRUE\t4102444800\tSID\tother-value\n")
	if err := ValidateNetscapeCookieForDomains(raw, []string{"x.com", "twitter.com"}); err == nil {
		t.Fatal("mixed-domain cookie file was accepted for X")
	}
}

func TestParseNetscapeCookieFilePreservesHostOnlyAndHttpOnlyFields(t *testing.T) {
	raw := []byte("# Netscape HTTP Cookie File\n#HttpOnly_.bilibili.com\tTRUE\t/\tTRUE\t4102444800\tSESSDATA\tsecret\nmember.bilibili.com\tFALSE\t/member\tFALSE\t0\tcsrf\tvalue\n")
	cookies, err := ParseNetscapeCookieFile(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(cookies) != 2 || cookies[0].Domain != ".bilibili.com" || !cookies[0].HTTPOnly || cookies[0].Path != "/" || !cookies[0].Secure || cookies[0].Expires != 4102444800 || cookies[0].Name != "SESSDATA" || cookies[0].Value != "secret" {
		t.Fatalf("first parsed cookie=%#v", cookies[0])
	}
	if cookies[1].Domain != "member.bilibili.com" || cookies[1].IncludeSubdomains || cookies[1].Path != "/member" || cookies[1].Secure || cookies[1].Expires != 0 {
		t.Fatalf("second parsed cookie=%#v", cookies[1])
	}
}

func TestSetScopesRestoresMemoryStateWhenPersistenceFails(t *testing.T) {
	root := t.TempDir()
	cookiePath := filepath.Join(root, "x.cookies")
	if err := os.WriteFile(cookiePath, []byte("# Netscape HTTP Cookie File\n.x.com\tTRUE\t/\tTRUE\t4102444800\tct0\tunit-test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pool, err := New(filepath.Join(root, "usage.json"), []Scope{
		{ID: "download.x", Domains: []string{"x.com"}},
		{ID: "legacy.x", Domains: []string{"x.com"}},
	}, func() ([]File, error) {
		return []File{{ID: "x:main", Path: cookiePath, Domains: []string{"x.com"}, Present: true}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.SetScopes("x:main", []string{"download.x"}); err != nil {
		t.Fatal(err)
	}
	pool.path = filepath.Join(cookiePath, "state.json") // parent is a regular file, so durable save fails
	if err := pool.SetScopes("x:main", []string{"legacy.x"}); err == nil {
		t.Fatal("scope assignment unexpectedly persisted through a file parent")
	}
	metadata := pool.Metadata("x:main")
	if len(metadata.SelectedScopes) != 1 || metadata.SelectedScopes[0] != "download.x" {
		t.Fatalf("failed persistence left an in-memory assignment: %#v", metadata)
	}
}

func TestBuildScopesAndDefaultMigrationExposeConcreteConsumers(t *testing.T) {
	root := t.TempDir()
	cookiePath := filepath.Join(root, "x.cookies")
	cfg := config.Config{
		IdolMonitorConfigFile: "idol-monitor.yaml",
		CollectorSources:      []config.CollectorSourceConfig{{Platform: "x", AccountID: "creator", CookieRef: cookiePath}},
	}
	scopes := BuildScopes(cfg)
	if !hasScope(scopes, "download.missav") || !hasScope(scopes, "legacy.x") || !hasScope(scopes, "collector:x:creator") {
		t.Fatalf("scope catalog = %#v", scopes)
	}
	files := []File{
		{ID: "general", TargetID: "general", Path: filepath.Join(root, "general.txt"), Present: true},
		{ID: "x:one", TargetID: "x", Path: filepath.Join(root, "x-one.cookies"), Present: true},
		{ID: "x:old", TargetID: "legacy-x", Path: filepath.Join(root, "old-x.cookies"), Present: true},
		{ID: "x:source", TargetID: "x", Path: cookiePath, Present: true},
	}
	assignments := DefaultMigration(cfg, files, scopes)
	if got := assignments["general"]; !contains(got, "download.x") || !contains(got, "download.missav") {
		t.Fatalf("general migration = %#v", got)
	}
	if got := assignments["x:old"]; len(got) != 1 || got[0] != "legacy.x" {
		t.Fatalf("legacy migration = %#v", got)
	}
	if got := assignments["x:source"]; !contains(got, "collector:x:creator") || !contains(got, "download.x") {
		t.Fatalf("collector migration = %#v", got)
	}
}

func hasScope(scopes []Scope, id string) bool {
	for _, scope := range scopes {
		if scope.ID == id {
			return true
		}
	}
	return false
}

func TestPoolRotatesPerScopeAndPersistsAssignments(t *testing.T) {
	root := t.TempDir()
	first := filepath.Join(root, "first.cookies")
	second := filepath.Join(root, "second.cookies")
	for path := range map[string]struct{}{first: {}, second: {}} {
		if err := os.WriteFile(path, []byte("# Netscape HTTP Cookie File\n.x.com\tTRUE\t/\tTRUE\t4102444800\tSID\ttest\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	files := []File{{ID: "x:first", Path: first, Present: true}, {ID: "x:second", Path: second, Present: true}}
	resolver := func() ([]File, error) { return append([]File(nil), files...), nil }
	scopes := []Scope{{ID: "download.x", Label: "下载 · X", Domains: []string{"x.com"}}, {ID: "collector:x:creator", Label: "原生来源 · X · creator", Domains: []string{"x.com"}}}
	statePath := filepath.Join(root, "cookie-usage.json")
	pool, err := New(statePath, scopes, resolver)
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.SetScopes("x:first", []string{"download.x", "collector:x:creator"}); err != nil {
		t.Fatal(err)
	}
	if err := pool.SetScopes("x:second", []string{"download.x", "collector:x:creator"}); err != nil {
		t.Fatal(err)
	}

	lease1, err := pool.Acquire(context.Background(), "download.x")
	if err != nil {
		t.Fatal(err)
	}
	lease2, err := pool.Acquire(context.Background(), "download.x")
	if err != nil {
		t.Fatal(err)
	}
	if got := []string{lease1.CookieID, lease2.CookieID}; !reflect.DeepEqual(got, []string{"x:first", "x:second"}) {
		t.Fatalf("download rotation = %#v", got)
	}
	collectorLease, err := pool.Acquire(context.Background(), "collector:x:creator")
	if err != nil {
		t.Fatal(err)
	}
	if collectorLease.CookieID != "x:first" {
		t.Fatalf("collector cursor shared with download scope: %q", collectorLease.CookieID)
	}

	reloaded, err := New(statePath, scopes, resolver)
	if err != nil {
		t.Fatal(err)
	}
	next, err := reloaded.Acquire(context.Background(), "download.x")
	if err != nil {
		t.Fatal(err)
	}
	if next.CookieID != "x:first" {
		t.Fatalf("persisted cursor = %q, want x:first", next.CookieID)
	}
}

func TestPoolRejectsIncompatibleScopeAndSkipsCoolingCookie(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "instagram.cookies")
	if err := os.WriteFile(path, []byte("# Netscape HTTP Cookie File\n.instagram.com\tTRUE\t/\tTRUE\t4102444800\tSID\ttest\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	files := []File{{ID: "instagram:one", Path: path, Present: true}}
	now := time.Date(2026, 8, 14, 0, 0, 0, 0, time.UTC)
	pool, err := New(filepath.Join(root, "state.json"), []Scope{{ID: "download.x", Domains: []string{"x.com"}}, {ID: "download.instagram", Domains: []string{"instagram.com"}}}, func() ([]File, error) { return files, nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.SetScopes("instagram:one", []string{"download.x"}); err == nil {
		t.Fatal("incompatible X scope was accepted")
	}
	if err := pool.SetScopes("instagram:one", []string{"download.instagram"}); err != nil {
		t.Fatal(err)
	}
	pool.now = func() time.Time { return now }
	lease, err := pool.Acquire(context.Background(), "download.instagram")
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.Report(context.Background(), lease, OutcomeRateLimited, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Acquire(context.Background(), "download.instagram"); err == nil {
		t.Fatal("cooling Cookie was selected")
	}
	if err := pool.Recover("download.instagram", "instagram:one"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Acquire(context.Background(), "download.instagram"); err != nil {
		t.Fatalf("recovered Cookie was not selected: %v", err)
	}
}

func TestPoolRateLimitEscalationAuthIsolationAndExplicitEmptySelection(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "x.cookies")
	secret := []byte("# Netscape HTTP Cookie File\n.x.com\tTRUE\t/\tTRUE\t4102444800\tSID\tprivate-secret\n")
	if err := os.WriteFile(path, secret, 0o600); err != nil {
		t.Fatal(err)
	}
	files := []File{{ID: "x:one", Path: path, Present: true}}
	scopes := []Scope{{ID: "download.x", Domains: []string{"x.com"}}, {ID: "collector:x:creator", Domains: []string{"x.com"}}}
	statePath := filepath.Join(root, "cookie-usage.json")
	pool, err := New(statePath, scopes, func() ([]File, error) { return files, nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.SetScopes("x:one", []string{"download.x", "collector:x:creator"}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 8, 15, 0, 0, 0, 0, time.UTC)
	pool.now = func() time.Time { return now }
	var alerts []string
	pool.SetAlertFunc(func(_ context.Context, event, _ string) error {
		alerts = append(alerts, event)
		return nil
	})
	lease, err := pool.Acquire(context.Background(), "download.x")
	if err != nil {
		t.Fatal(err)
	}
	for _, retryAfter := range []time.Duration{0, 0, 2 * time.Hour, 0, 0} {
		if err := pool.Report(context.Background(), lease, OutcomeRateLimited, retryAfter); err != nil {
			t.Fatal(err)
		}
	}
	state := pool.state.Scopes["download.x"].Cookies["x:one"]
	if state.FailureStreak != 5 || state.AlertLevel != 4 || !state.CooldownUntil.Equal(now.Add(60*time.Minute)) {
		t.Fatalf("rate-limit state = %#v", state)
	}
	if len(alerts) != 4 {
		t.Fatalf("rate-limit alerts = %#v", alerts)
	}
	if err := pool.Report(context.Background(), lease, OutcomeSuccess, 0); err != nil {
		t.Fatal(err)
	}
	if got := pool.state.Scopes["download.x"].Cookies["x:one"]; got.Status != StatusReady || got.FailureStreak != 0 || got.AlertLevel != 0 {
		t.Fatalf("success reset state = %#v", got)
	}
	collectorLease, err := pool.Acquire(context.Background(), "collector:x:creator")
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.Report(context.Background(), collectorLease, OutcomeAuthRequired, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Acquire(context.Background(), "collector:x:creator"); err == nil {
		t.Fatal("auth-disabled cookie remained selectable in the same scope")
	}
	if _, err := pool.Acquire(context.Background(), "download.x"); err != nil {
		t.Fatalf("auth failure leaked across scopes: %v", err)
	}
	if err := pool.SetScopes("x:one", nil); err != nil {
		t.Fatal(err)
	}
	if !pool.HasExplicitScope("download.x") || pool.HasAssignments("download.x") {
		t.Fatalf("explicit empty selection not persisted")
	}
	if _, err := pool.Acquire(context.Background(), "download.x"); err == nil {
		t.Fatal("empty usage selection fell back to an unbound cookie")
	}
	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var persisted map[string]any
	if err := json.Unmarshal(raw, &persisted); err != nil {
		t.Fatal(err)
	}
	if string(raw) == "" || strings.Contains(string(raw), path) || strings.Contains(string(raw), string(secret)) || strings.Contains(string(raw), "private-secret") {
		t.Fatalf("cookie usage registry leaked sensitive data: %s", raw)
	}
}

func TestClassifyFailureRecognizesInstagramRiskAndGraphQLChange(t *testing.T) {
	cases := map[string]string{
		"challenge_required (403)":                OutcomeRiskStop,
		"checkpoint_required":                     OutcomeRiskStop,
		"GraphQL query failed: unexpected schema": OutcomeSourceChanged,
		"login_required":                          OutcomeAuthRequired,
		"HTTP 429 Too Many Requests":              OutcomeRateLimited,
	}
	for raw, want := range cases {
		if got := ClassifyFailure(raw); got != want {
			t.Fatalf("ClassifyFailure(%q) = %q, want %q", raw, got, want)
		}
	}
}
