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
	"gotobot/internal/security/cookiepool"
	"gotobot/internal/config/site"
	"gotobot/internal/scheduler/tasks"
)

func newTikTokCookiePool(t *testing.T) (*cookiepool.Pool, cookiepool.Lease) {
	t.Helper()
	root := t.TempDir()
	cookie := filepath.Join(root, "tiktok.cookies")
	if err := os.WriteFile(cookie, []byte("# Netscape HTTP Cookie File\n.tiktok.com\tTRUE\t/\tTRUE\t4102444800\tsession\tvalue\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	files := []cookiepool.File{{ID: "tt:one", Path: cookie, Present: true}}
	pool, err := cookiepool.New(filepath.Join(root, "cookie-usage.json"), []cookiepool.Scope{{ID: "download.tiktok", Domains: []string{"tiktok.com"}}}, func() ([]cookiepool.File, error) { return files, nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.SetScopes("tt:one", []string{"download.tiktok"}); err != nil {
		t.Fatal(err)
	}
	return pool, cookiepool.Lease{ScopeID: "download.tiktok", CookieID: "tt:one", Path: cookie}
}

func TestTikTokCookieFailureSurvivesExpiredDownloadContext(t *testing.T) {
	pool, lease := newTikTokCookiePool(t)
	d := New(config.Config{})
	d.SetCookiePool(pool)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	d.reportCookieFailure(ctx, lease, ExecResult{Stderr: "HTTP 429 Too Many Requests"}, errors.New("rate limited"))
	state := pool.Metadata(lease.CookieID).ScopeStates["download.tiktok"]
	if state.Status != cookiepool.StatusCooling && state.Status != cookiepool.StatusDisabled {
		t.Fatalf("rate-limited cookie state was lost after context expiry: %#v", state)
	}
	if !strings.EqualFold(state.LastError, cookiepool.OutcomeRateLimited) {
		t.Fatalf("last error = %q, want %q", state.LastError, cookiepool.OutcomeRateLimited)
	}
}

func TestTikTokCookieSuccessSurvivesExpiredDownloadContext(t *testing.T) {
	pool, lease := newTikTokCookiePool(t)
	d := New(config.Config{})
	d.SetCookiePool(pool)
	d.reportCookieFailure(context.Background(), lease, ExecResult{}, errors.New("temporary failure"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	d.reportCookieSuccess(ctx, lease)
	state := pool.Metadata(lease.CookieID).ScopeStates["download.tiktok"]
	if state.Status != cookiepool.StatusReady || state.LastError != "" {
		t.Fatalf("cookie recovery state was lost after context expiry: %#v", state)
	}
}

func TestValidateTikTokVideoChecksFileBeforeProbing(t *testing.T) {
	root := t.TempDir()
	small := filepath.Join(root, "small.mp4")
	if err := os.WriteFile(small, []byte("tiny"), 0o600); err != nil {
		t.Fatal(err)
	}
	valid := filepath.Join(root, "valid.mp4")
	if err := os.WriteFile(valid, bytes.Repeat([]byte("v"), 2048), 0o600); err != nil {
		t.Fatal(err)
	}
	d := &Downloader{
		cfg: config.Config{FFprobePath: "fake-ffprobe"},
		tikTokProbeRunner: func(context.Context, string, ...string) (ExecResult, error) {
			return ExecResult{Stdout: "video\n"}, nil
		},
	}
	for _, path := range []string{small, filepath.Join(root, "missing.mp4"), root} {
		if err := d.validateTikTokVideo(context.Background(), path); err == nil {
			t.Fatalf("invalid TikTok media %q was accepted before probing", path)
		}
	}
	if err := d.validateTikTokVideo(context.Background(), valid); err != nil {
		t.Fatalf("valid TikTok media was rejected: %v", err)
	}
}

func TestIsTikTokURLMatchesHostNotSubstring(t *testing.T) {
	for _, raw := range []string{
		"https://www.tiktok.com/@creator/video/123",
		"https://tiktok.com/@creator/video/123",
		"https://vm.tiktok.com/abc123/",
		"https://VT.TIKTOK.COM/abc",
	} {
		if !isTikTokURL(raw) {
			t.Fatalf("TikTok host was not recognized: %s", raw)
		}
	}
	for _, raw := range []string{
		"https://example.com/post?ref=https://www.tiktok.com/@creator/video/123",
		"https://not-tiktok.com.evil.example/video/1",
		"https://tiktok.com.evil.example/video/1",
		"https://mytiktok.com/video/1",
	} {
		if isTikTokURL(raw) {
			t.Fatalf("lookalike URL was classified as TikTok: %s", raw)
		}
		if got := cookieScopeForURL(raw); got != "" {
			t.Fatalf("lookalike URL got TikTok cookie scope %q: %s", got, raw)
		}
	}
}

func TestDownloadRejectsLookalikeTikTokURL(t *testing.T) {
	d := New(config.Config{TempDir: t.TempDir()})
	task := tasks.Task{ID: "lookalike", Kind: tasks.KindGet, URL: "https://example.com/post?ref=https://www.tiktok.com/@creator/video/123"}
	_, err := d.Download(context.Background(), task)
	if err == nil || !strings.Contains(err.Error(), "TikTok URL rejected") {
		t.Fatalf("lookalike TikTok URL was not rejected: %v", err)
	}
}

type deadlineTikTokMediaDownloader struct{}

func (deadlineTikTokMediaDownloader) Download(context.Context, string, string) error {
	return context.DeadlineExceeded
}

func TestRunTikTokDownloaderClassifiesTimeout(t *testing.T) {
	root := t.TempDir()
	d := &Downloader{
		cfg:         config.Config{TempDir: root, CollectorMaxMediaBytes: 1024},
		tikTokMedia: deadlineTikTokMediaDownloader{},
	}
	task := tasks.Task{ID: "timeout", Kind: tasks.KindGet}
	strategy := site.Strategy{Tool: site.ToolTikTok, URL: "https://www.tiktok.com/@creator/video/123"}
	_, err := d.runTikTokDownloader(context.Background(), strategy, task)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("timeout error was not classified: %v", err)
	}
}
