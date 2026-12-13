package tiktok

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gotobot/internal/collector"
	"gotobot/internal/security/cookiepool"
	"gotobot/internal/media/processrun"
)

func TestMediaDownloaderFallbackAndQuarantine(t *testing.T) {
	validPayload := strings.Repeat("MP4DATA", 300) // > 1024 bytes
	invalidPayload := "<html>403 Forbidden</html>"

	var server *httptest.Server
	var mode string
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/tikdownloader":
			if mode == "primary_ok" {
				_, _ = fmt.Fprintf(w, `{"status":"ok","data":"<a class=\"tik-button-dl\" href=\"%s/video-hd.mp4\">HD</a>"}`, server.URL)
				return
			}
			if mode == "primary_bad_media_secondary_ok" {
				_, _ = fmt.Fprintf(w, `{"status":"ok","data":"<a class=\"tik-button-dl\" href=\"%s/bad.mp4\">HD</a>"}`, server.URL)
				return
			}
			http.Error(w, "down", http.StatusBadGateway)
		case "/snaptik":
			if mode == "primary_bad_media_secondary_ok" {
				_, _ = fmt.Fprintf(w, `{"video":"%s/video-snap.mp4"}`, server.URL)
				return
			}
			http.Error(w, "down", http.StatusBadGateway)
		case "/video-hd.mp4", "/video-snap.mp4":
			_, _ = w.Write([]byte(validPayload))
		case "/bad.mp4":
			_, _ = w.Write([]byte(invalidPayload))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	validate := func(_ context.Context, path string) error {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(data), "<html>") || len(data) < 1024 {
			return errors.New("not a valid video stream")
		}
		return nil
	}

	dir := t.TempDir()

	// 1. Primary succeeds
	mode = "primary_ok"
	dl, err := NewMediaDownloader(MediaDownloaderConfig{
		HTTPClient:            server.Client(),
		YTDLPPath:             "yt-dlp",
		TikDownloaderEndpoint: server.URL + "/tikdownloader",
		SnapTikEndpoint:       server.URL + "/snaptik",
		ValidateMedia:         validate,
	})
	if err != nil {
		t.Fatalf("NewMediaDownloader: %v", err)
	}
	dest1 := filepath.Join(dir, "v1.mp4")
	if err := dl.Download(context.Background(), "https://www.tiktok.com/@c/video/1", dest1); err != nil {
		t.Fatalf("primary_ok failed: %v", err)
	}
	if _, err := os.Stat(dest1); err != nil {
		t.Fatalf("dest1 missing: %v", err)
	}

	// 2. Primary returns HTML -> quarantined -> SnapTik succeeds
	mode = "primary_bad_media_secondary_ok"
	dest2 := filepath.Join(dir, "v2.mp4")
	if err := dl.Download(context.Background(), "https://www.tiktok.com/@c/video/2", dest2); err != nil {
		t.Fatalf("secondary_ok failed: %v", err)
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "*.invalid.*"))
	if len(matches) == 0 {
		t.Fatal("expected invalid primary download to be quarantined")
	}

	// 3. Both resolvers fail -> yt-dlp succeeds
	mode = "all_resolvers_fail"
	dlYTDLP, err := NewMediaDownloader(MediaDownloaderConfig{
		HTTPClient:            server.Client(),
		YTDLPPath:             "yt-dlp",
		TikDownloaderEndpoint: server.URL + "/tikdownloader",
		SnapTikEndpoint:       server.URL + "/snaptik",
		ValidateMedia:         validate,
		Runner: func(_ context.Context, _ processrun.Options, _ string, args ...string) (processrun.Result, error) {
			for i, a := range args {
				if a == "--output" && i+1 < len(args) {
					out := strings.ReplaceAll(args[i+1], "%(ext)s", "mp4")
					if err := os.WriteFile(out, []byte(validPayload), 0o644); err != nil {
						return processrun.Result{}, err
					}
				}
			}
			return processrun.Result{}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewMediaDownloader ytdlp: %v", err)
	}
	dest3 := filepath.Join(dir, "v3.mp4")
	if err := dlYTDLP.Download(context.Background(), "https://www.tiktok.com/@c/video/3", dest3); err != nil {
		t.Fatalf("yt-dlp fallback failed: %v", err)
	}

	// 4. All 3 fail -> returns error
	dlFail, _ := NewMediaDownloader(MediaDownloaderConfig{
		HTTPClient:            server.Client(),
		YTDLPPath:             "yt-dlp",
		TikDownloaderEndpoint: server.URL + "/tikdownloader",
		SnapTikEndpoint:       server.URL + "/snaptik",
		ValidateMedia:         validate,
		Runner: func(_ context.Context, _ processrun.Options, _ string, _ ...string) (processrun.Result, error) {
			return processrun.Result{ExitCode: 1}, errors.New("yt-dlp failed")
		},
	})
	dest4 := filepath.Join(dir, "v4.mp4")
	if err := dlFail.Download(context.Background(), "https://www.tiktok.com/@c/video/4", dest4); err == nil {
		t.Fatal("expected error when all 3 download paths fail")
	}
}

func TestDirectOnlyNeverFallsBackToSubprocess(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "unavailable", 503) }))
	defer server.Close()
	calls := 0
	d, err := NewMediaDownloader(MediaDownloaderConfig{HTTPClient: server.Client(), Direct: collectors.NewMediaDownloader(server.Client(), 1024), DirectOnly: true, YTDLPPath: "yt-dlp", TikDownloaderEndpoint: server.URL + "/primary", SnapTikEndpoint: server.URL + "/secondary", Runner: func(context.Context, processrun.Options, string, ...string) (processrun.Result, error) {
		calls++
		return processrun.Result{}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err = d.Download(context.Background(), "https://www.tiktok.com/@creator/video/3", filepath.Join(t.TempDir(), "video.mp4")); err == nil || calls != 0 {
		t.Fatal("direct-only escaped", err, calls)
	}
}

func newTikTokCookiePoolForMedia(t *testing.T) (*cookiepool.Pool, cookiepool.Lease) {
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

func TestThirdPartyRateLimitDoesNotPolluteTikTokCookie(t *testing.T) {
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/primary":
			w.Header().Set("Retry-After", "900")
			http.Error(w, "slow down", http.StatusTooManyRequests)
		case "/secondary":
			http.Error(w, "down", http.StatusBadGateway)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	pool, lease := newTikTokCookiePoolForMedia(t)
	d, err := NewMediaDownloader(MediaDownloaderConfig{
		HTTPClient:            server.Client(),
		DirectOnly:            true,
		YTDLPPath:             "yt-dlp",
		TikDownloaderEndpoint: server.URL + "/primary",
		SnapTikEndpoint:       server.URL + "/secondary",
		CookiePool:            pool,
		CookieScope:           "download.tiktok",
	})
	if err != nil {
		t.Fatal(err)
	}
	downloadErr := d.Download(context.Background(), "https://www.tiktok.com/@creator/video/1", filepath.Join(t.TempDir(), "video.mp4"))
	if downloadErr == nil {
		t.Fatal("expected download failure after both resolvers failed")
	}
	if !strings.Contains(strings.ToLower(downloadErr.Error()), "throttled") {
		t.Fatalf("third-party throttling was lost from download diagnostics: %v", downloadErr)
	}
	state := pool.Metadata(lease.CookieID).ScopeStates["download.tiktok"]
	if state.Status != cookiepool.StatusReady || state.LastError != "" || !state.CooldownUntil.IsZero() {
		t.Fatalf("third-party 429 polluted the leased cookie: %#v", state)
	}
}

func TestYTDLPRateLimitReportsCookieCooldown(t *testing.T) {
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "down", http.StatusBadGateway)
	}))
	defer server.Close()

	pool, lease := newTikTokCookiePoolForMedia(t)
	d, err := NewMediaDownloader(MediaDownloaderConfig{
		HTTPClient:            server.Client(),
		YTDLPPath:             "yt-dlp",
		TikDownloaderEndpoint: server.URL + "/primary",
		SnapTikEndpoint:       server.URL + "/secondary",
		CookiePool:            pool,
		CookieScope:           "download.tiktok",
		Runner: func(context.Context, processrun.Options, string, ...string) (processrun.Result, error) {
			return processrun.Result{Stderr: "HTTP 429: Too Many Requests. Retry after 900 seconds"}, errors.New("exit status 1")
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	downloadErr := d.Download(context.Background(), "https://www.tiktok.com/@creator/video/1", filepath.Join(t.TempDir(), "video.mp4"))
	if downloadErr == nil {
		t.Fatal("expected download failure from yt-dlp")
	}
	state := pool.Metadata(lease.CookieID).ScopeStates["download.tiktok"]
	if state.Status != cookiepool.StatusCooling || !strings.EqualFold(state.LastError, cookiepool.OutcomeRateLimited) {
		t.Fatalf("yt-dlp 429 was not reported as rate limited: %#v", state)
	}
	if until := state.CooldownUntil; until.Before(time.Now().Add(14 * time.Minute)) {
		t.Fatalf("yt-dlp Retry-After was ignored: cooldown until %s", until)
	}
}

func newRealMP4Fixture(t *testing.T) []byte {
	t.Helper()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not available")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not available")
	}
	path := filepath.Join(t.TempDir(), "fixture.mp4")
	cmd := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc=duration=1:size=64x64:rate=5", "-c:v", "libx264", "-pix_fmt", "yuv420p", "-movflags", "+faststart", path)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("ffmpeg fixture unavailable: %v: %s", err, out)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) < 2048 {
		t.Skipf("fixture unexpectedly small: %d bytes", len(data))
	}
	return data
}

func TestFFprobeValidatorRejectsTruncatedMP4(t *testing.T) {
	data := newRealMP4Fixture(t)
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe not available")
	}
	root := t.TempDir()
	good := filepath.Join(root, "good.mp4")
	truncated := filepath.Join(root, "truncated.mp4")
	if err := os.WriteFile(good, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(truncated, data[:len(data)/2], 0o600); err != nil {
		t.Fatal(err)
	}
	validate := NewFFprobeValidator(ffprobe, nil)
	if err := validate(context.Background(), good); err != nil {
		t.Fatalf("valid MP4 fixture was rejected: %v", err)
	}
	if err := validate(context.Background(), truncated); err == nil {
		t.Fatal("truncated MP4 was accepted by the ffprobe validator")
	}
}

func TestAutoArchiveRejectsTruncatedHTTPMedia(t *testing.T) {
	data := newRealMP4Fixture(t)
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe not available")
	}
	truncated := data[:len(data)/2]
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/primary":
			_, _ = fmt.Fprintf(w, `{"status":"ok","data":"<a class=\"tik-button-dl\" href=\"%s/media.mp4\">HD</a>"}`, server.URL)
		case "/secondary":
			http.Error(w, "down", http.StatusBadGateway)
		case "/media.mp4":
			w.Header().Set("Content-Type", "video/mp4")
			_, _ = w.Write(truncated)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	d, err := NewMediaDownloader(MediaDownloaderConfig{
		HTTPClient:            server.Client(),
		DirectOnly:            true,
		YTDLPPath:             "yt-dlp",
		TikDownloaderEndpoint: server.URL + "/primary",
		SnapTikEndpoint:       server.URL + "/secondary",
		ValidateMedia:         NewFFprobeValidator(ffprobe, nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	dest := filepath.Join(dir, "video.mp4")
	if err := d.Download(context.Background(), "https://www.tiktok.com/@creator/video/1", dest); err == nil {
		t.Fatal("truncated HTTP media was promoted")
	}
	if _, err := os.Stat(dest); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("destination exists after failed validation: %v", err)
	}
	if matches, _ := filepath.Glob(filepath.Join(dir, "*.invalid.*")); len(matches) == 0 {
		t.Fatal("invalid truncated media was not quarantined")
	}
}

func TestValidateAndPromoteEnforcesMaxMediaBytes(t *testing.T) {
	d, err := NewMediaDownloader(MediaDownloaderConfig{HTTPClient: &http.Client{}, YTDLPPath: "yt-dlp", DirectOnly: true, MaxMediaBytes: 128})
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	source := filepath.Join(root, "oversized.mp4")
	if err := os.WriteFile(source, bytes.Repeat([]byte("x"), 256), 0o600); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(root, "video.mp4")
	if err := d.validateAndPromote(context.Background(), source, dest); err == nil {
		t.Fatal("oversized media was promoted")
	}
	if _, err := os.Stat(dest); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("oversized media reached destination: %v", err)
	}
}
