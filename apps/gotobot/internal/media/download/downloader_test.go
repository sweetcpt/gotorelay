package download

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gotobot/internal/config"
	"gotobot/internal/config/site"
	"gotobot/internal/scheduler/tasks"
	"gotobot/internal/security/cookiepool"
)

func TestTaskDirectoriesStayInsideConfiguredTempRoot(t *testing.T) {
	root := t.TempDir()
	d := New(config.Config{TempDir: root})
	for _, taskID := range []string{"../../outside", `C:\outside`, "/tmp/outside", "safe-id"} {
		for _, path := range []string{d.TaskTempDir(taskID), taskOutputDir(root, taskID, 2)} {
			rel, err := filepath.Rel(root, path)
			if err != nil {
				t.Fatal(err)
			}
			if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
				t.Fatalf("task ID %q escaped root: root=%q path=%q rel=%q", taskID, root, path, rel)
			}
		}
	}
}

type fakeTikTokMediaDownloader struct {
	source      string
	destination string
}

func (f *fakeTikTokMediaDownloader) Download(_ context.Context, sourceURL, destination string) error {
	f.source = sourceURL
	f.destination = destination
	return os.WriteFile(destination, []byte("shared-tiktok-chain"), 0o600)
}

func TestRunTikTokDownloaderUsesSharedMediaChainAndSafeFilename(t *testing.T) {
	root := t.TempDir()
	fake := &fakeTikTokMediaDownloader{}
	d := &Downloader{
		cfg:         config.Config{TempDir: root, CollectorMaxMediaBytes: 1024},
		tikTokMedia: fake,
	}
	task := tasks.Task{ID: `../../escape`, Kind: tasks.KindGet}
	strategy := site.Strategy{Tool: site.ToolTikTok, URL: "https://www.tiktok.com/@creator/video/123"}
	result, err := d.runTikTokDownloader(context.Background(), strategy, task)
	if err != nil {
		t.Fatalf("runTikTokDownloader: %v", err)
	}
	if fake.source != strategy.URL {
		t.Fatalf("source = %q, want %q", fake.source, strategy.URL)
	}
	if filepath.Base(fake.destination) != "source.mp4" {
		t.Fatalf("destination basename = %q", filepath.Base(fake.destination))
	}
	rel, err := filepath.Rel(root, fake.destination)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		t.Fatalf("destination escaped temp root: %q rel=%q err=%v", fake.destination, rel, err)
	}
	if len(result.Files) != 1 || result.Files[0].Size != int64(len("shared-tiktok-chain")) {
		t.Fatalf("result = %#v", result)
	}
}

func TestValidateTikTokVideoRequiresVideoStream(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "clip.mp4")
	if err := os.WriteFile(path, bytes.Repeat([]byte("v"), 2048), 0o600); err != nil {
		t.Fatal(err)
	}
	d := &Downloader{
		cfg: config.Config{FFprobePath: "fake-ffprobe"},
		tikTokProbeRunner: func(_ context.Context, name string, args ...string) (ExecResult, error) {
			if name != "fake-ffprobe" || len(args) == 0 || args[len(args)-1] != path {
				t.Fatalf("ffprobe invocation = %q %#v", name, args)
			}
			return ExecResult{Stdout: "video\n"}, nil
		},
	}
	if err := d.validateTikTokVideo(context.Background(), path); err != nil {
		t.Fatalf("video stream rejected: %v", err)
	}
	d.tikTokProbeRunner = func(context.Context, string, ...string) (ExecResult, error) {
		return ExecResult{Stdout: "audio\n"}, nil
	}
	if err := d.validateTikTokVideo(context.Background(), path); err == nil {
		t.Fatal("audio-only media was accepted as TikTok video")
	}
}

func TestCommandErrorDoesNotExposeExternalToolOutput(t *testing.T) {
	secret := `Authorization: Bearer super-secret https://cdn.example/video.m3u8?token=abc C:\\private\\cookies.txt`
	err := commandError("yt-dlp", errors.New("exit status 1"), ExecResult{Stderr: secret})
	if err == nil {
		t.Fatal("commandError returned nil")
	}
	for _, leaked := range []string{"super-secret", "token=abc", "cookies.txt", "cdn.example"} {
		if strings.Contains(err.Error(), leaked) {
			t.Fatalf("error leaked %q: %v", leaked, err)
		}
	}
}

func TestYTDLPCommandErrorClassifies403WithoutExposingOutput(t *testing.T) {
	secret := "HTTP Error 403: Forbidden Authorization: Bearer super-secret https://cdn.example/video?token=abc"
	err := commandError("yt-dlp", errors.New("exit status 1"), ExecResult{Stderr: secret})
	if err == nil || !strings.Contains(err.Error(), "HTTP 403") || !strings.Contains(err.Error(), "PO Token") {
		t.Fatalf("yt-dlp 403 error = %v", err)
	}
	for _, leaked := range []string{"super-secret", "token=abc", "cdn.example", "Authorization"} {
		if strings.Contains(err.Error(), leaked) {
			t.Fatalf("yt-dlp error leaked %q: %v", leaked, err)
		}
	}
}

func TestValidateInstagramDownloadOutputKeepsCompleteMixedCarousel(t *testing.T) {
	root := t.TempDir()
	for name, body := range map[string]string{
		"001.jpg": "image-one",
		"002.jpg": "image-two",
		"003.mp4": "video-three",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := validateInstagramDownloadOutput(root); err != nil {
		t.Fatalf("complete mixed carousel was rejected: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "004.webp"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := validateInstagramDownloadOutput(root); err == nil {
		t.Fatal("empty Instagram media file was accepted")
	}
}

func TestInstagramDownloadCookieOffWhenMultipleSessionsAssigned(t *testing.T) {
	root := t.TempDir()
	first := filepath.Join(root, "one.cookies")
	second := filepath.Join(root, "two.cookies")
	for _, path := range []string{first, second} {
		if err := os.WriteFile(path, []byte("# Netscape HTTP Cookie File\n.instagram.com\tTRUE\t/\tTRUE\t4102444800\tsessionid\ttest\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	files := []cookiepool.File{{ID: "instagram:one", Path: first, Present: true}, {ID: "instagram:two", Path: second, Present: true}}
	pool, err := cookiepool.New(filepath.Join(root, "cookie-usage.json"), []cookiepool.Scope{{ID: "download.instagram", Domains: []string{"instagram.com"}}}, func() ([]cookiepool.File, error) { return files, nil })
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"instagram:one", "instagram:two"} {
		if err := pool.SetScopes(id, []string{"download.instagram"}); err != nil {
			t.Fatal(err)
		}
	}
	d := New(config.Config{})
	d.SetCookiePool(pool)
	lease, err := d.acquireCookieLease(context.Background(), site.Strategy{URL: "https://www.instagram.com/p/post/"})
	if err != nil {
		t.Fatalf("multiple Instagram sessions must not fail; cookie stays off: %v", err)
	}
	if lease.CookieID != "" {
		t.Fatalf("cookie must stay OFF with multiple sessions, got %q", lease.CookieID)
	}
}

func TestInstagramDownloadUsesCookieWhenExactlyOneSession(t *testing.T) {
	root := t.TempDir()
	only := filepath.Join(root, "only.cookies")
	if err := os.WriteFile(only, []byte("# Netscape HTTP Cookie File\n.instagram.com\tTRUE\t/\tTRUE\t4102444800\tsessionid\ttest\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	files := []cookiepool.File{{ID: "instagram:only", Path: only, Present: true}}
	pool, err := cookiepool.New(filepath.Join(root, "cookie-usage.json"), []cookiepool.Scope{{ID: "download.instagram", Domains: []string{"instagram.com"}}}, func() ([]cookiepool.File, error) { return files, nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.SetScopes("instagram:only", []string{"download.instagram"}); err != nil {
		t.Fatal(err)
	}
	d := New(config.Config{})
	d.SetCookiePool(pool)
	lease, err := d.acquireCookieLease(context.Background(), site.Strategy{URL: "https://www.instagram.com/p/post/"})
	if err != nil {
		t.Fatal(err)
	}
	if lease.CookieID != "instagram:only" {
		t.Fatalf("unique session must be used, got %q", lease.CookieID)
	}
}

func TestDownloaderAcquiresCookieFromTheConfiguredUsageScope(t *testing.T) {
	for _, test := range []struct{ name, domain, url string }{
		{"x", "x.com", "https://x.com/creator/1"},
		{"acfun", "acfun.cn", "https://www.acfun.cn/v/ac123"},
	} {
		t.Run(test.name, func(t *testing.T) {
			assertCookieRotation(t, test.name, test.domain, test.url)
		})
	}
}

func assertCookieRotation(t *testing.T, name, domain, url string) {
	t.Helper()
	scope := "download." + name
	root := t.TempDir()
	first := filepath.Join(root, "one.cookies")
	second := filepath.Join(root, "two.cookies")
	for _, path := range []string{first, second} {
		if err := os.WriteFile(path, []byte("# Netscape HTTP Cookie File\n."+domain+"\tTRUE\t/\tTRUE\t4102444800\tSID\ttest\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	files := []cookiepool.File{{ID: name + ":one", Path: first, Present: true}, {ID: name + ":two", Path: second, Present: true}}
	pool, err := cookiepool.New(filepath.Join(root, "cookie-usage.json"), []cookiepool.Scope{{ID: scope, Domains: []string{domain}}}, func() ([]cookiepool.File, error) { return files, nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.SetScopes(name+":one", []string{scope}); err != nil {
		t.Fatal(err)
	}
	if err := pool.SetScopes(name+":two", []string{scope}); err != nil {
		t.Fatal(err)
	}
	d := New(config.Config{TempDir: root})
	d.SetCookiePool(pool)
	firstLease, err := d.acquireCookieLease(context.Background(), site.Strategy{URL: url})
	if err != nil {
		t.Fatal(err)
	}
	secondLease, err := d.acquireCookieLease(context.Background(), site.Strategy{URL: url})
	if err != nil {
		t.Fatal(err)
	}
	if firstLease.CookieID == secondLease.CookieID || firstLease.ScopeID != scope || secondLease.ScopeID != scope {
		t.Fatalf("download leases = %#v %#v", firstLease, secondLease)
	}
}

func TestAcFunWithoutAssignedCookiesCanDownloadAnonymously(t *testing.T) {
	root := t.TempDir()
	cookie := filepath.Join(root, "acfun-cookies.txt")
	if err := os.WriteFile(cookie, []byte("# Netscape HTTP Cookie File\n.acfun.cn\tTRUE\t/\tTRUE\t4102444800\tSID\ttest\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const scope = "download.acfun"
	pool, err := cookiepool.New(filepath.Join(root, "usage.json"), []cookiepool.Scope{{ID: scope, Domains: []string{"acfun.cn"}}}, func() ([]cookiepool.File, error) {
		return []cookiepool.File{{ID: "acfun:one", Path: cookie, Present: true}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	d := New(config.Config{GeneralCookies: filepath.Join(root, "general-cookies.txt")})
	d.SetCookiePool(pool)
	if got := d.acfunFallbackCookie(); got != cookie {
		t.Fatalf("unconfigured scope should keep the standalone file, got %q", got)
	}
	for _, scopes := range [][]string{{scope}, nil} {
		if err := pool.SetScopes("acfun:one", scopes); err != nil {
			t.Fatal(err)
		}
	}
	if !pool.HasExplicitScope(scope) || pool.HasAssignments(scope) {
		t.Fatal("fixture must have an explicitly empty scope")
	}
	if got := d.acfunFallbackCookie(); got != "" {
		t.Fatal("explicit opt-out reused the standalone cookie")
	}
	if got := cookieScopeForURL("https://www.acfun.cn/v/ac123?source=youtube.com"); got != scope {
		t.Fatalf("AcFun scope misidentified: %q", got)
	}
	lease, err := d.acquireCookieLease(t.Context(), site.Strategy{URL: "https://www.acfun.cn/v/ac123"})
	if err != nil || lease.Path != "" {
		t.Fatalf("explicitly empty scope should allow anonymous downloads: %v", err)
	}
}

func TestMissAVURLRecognizesSupportedDomainsAndRejectsLookalikes(t *testing.T) {
	for _, rawURL := range []string{
		"https://missav.ws/v/abc",
		"https://www.missav.ai/v/abc",
		"https://missav.com/v/abc",
		"https://cdn.missav.live/v/abc",
	} {
		if !isMissAVURL(rawURL) {
			t.Fatalf("supported MissAV URL rejected: %s", rawURL)
		}
	}
	for _, rawURL := range []string{"https://notmissav.com/v/abc", "https://missav.example/v/abc"} {
		if isMissAVURL(rawURL) {
			t.Fatalf("unrelated MissAV lookalike accepted: %s", rawURL)
		}
	}
}

func TestPreferredSiteCookieUsesIndependentFileThenGeneralFallback(t *testing.T) {
	root := t.TempDir()
	general := filepath.Join(root, "all-cookies.txt")
	if err := os.WriteFile(general, []byte("general"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := preferredSiteCookie(general, "x-cookies.txt"); got != general {
		t.Fatalf("missing site cookie should fall back to general: %q", got)
	}
	independent := filepath.Join(root, "x-cookies.txt")
	if err := os.WriteFile(independent, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := preferredSiteCookie(general, "x-cookies.txt"); got != independent {
		t.Fatalf("site cookie should take precedence: %q", got)
	}
}

func TestPreferredSiteCookieUsesNewestNamedCookie(t *testing.T) {
	root := t.TempDir()
	general := filepath.Join(root, "all-cookies.txt")
	if err := os.WriteFile(general, []byte("general"), 0o600); err != nil {
		t.Fatal(err)
	}
	namedDir := filepath.Join(root, "x-cookies")
	if err := os.MkdirAll(namedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	named := filepath.Join(namedDir, "main.cookies")
	if err := os.WriteFile(named, []byte("named"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := preferredSiteCookie(general, "x-cookies.txt"); got != named {
		t.Fatalf("newest named site cookie should take precedence: %q", got)
	}
}
