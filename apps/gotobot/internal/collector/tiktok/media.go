package tiktok

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gotobot/internal/collector"
	"gotobot/internal/media/processrun"
	"gotobot/internal/security/cookiepool"
)

const (
	defaultTikDownloaderEndpoint = "https://tikdownloader.io/api/ajaxSearch"
	defaultSnapTikEndpoint       = "https://snaptik.app/abc2.php"
	defaultTikTokMediaUserAgent  = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/132 Safari/537.36"
)

type MediaDownloaderConfig struct {
	DirectOnly            bool
	HTTPClient            *http.Client
	Direct                *collectors.MediaDownloader
	YTDLPPath             string
	YTDLPProxy            string
	CookieFile            string
	TikDownloaderEndpoint string
	SnapTikEndpoint       string
	UserAgent             string
	ResolveTimeout        time.Duration
	YTDLPTimeout          time.Duration
	MaxMediaBytes         int64
	Runner                func(context.Context, processrun.Options, string, ...string) (processrun.Result, error)
	ValidateMedia         func(context.Context, string) error
	CookiePool            *cookiepool.Pool
	CookieScope           string
}

// MediaDownloader preserves the proven TikTok download priority from the
// legacy monitor without importing its upload/state logic:
//
//	tikdownloader HD/MP4 -> direct Go HTTP download -> FFprobe -> atomic promote
//	snaptik video         -> direct Go HTTP download -> FFprobe -> atomic promote
//	yt-dlp best quality   -> final fallback          -> FFprobe -> atomic promote
//
// aria2 is deliberately not required. Invalid files are quarantined rather
// than overwriting or silently deleting existing assets.
type MediaDownloader struct {
	directOnly            bool
	client                *http.Client
	direct                *collectors.MediaDownloader
	ytdlpPath             string
	ytdlpProxy            string
	cookieFile            string
	tikDownloaderEndpoint string
	snapTikEndpoint       string
	userAgent             string
	resolveTimeout        time.Duration
	ytdlpTimeout          time.Duration
	maxMediaBytes         int64
	runner                func(context.Context, processrun.Options, string, ...string) (processrun.Result, error)
	validateMedia         func(context.Context, string) error
	cookiePool            *cookiepool.Pool
	cookieScope           string
}

func NewMediaDownloader(cfg MediaDownloaderConfig) (*MediaDownloader, error) {
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 45 * time.Second}
	}
	if cfg.Direct == nil {
		cfg.Direct = collectors.NewMediaDownloader(cfg.HTTPClient, cfg.MaxMediaBytes)
	}
	if !cfg.DirectOnly && strings.TrimSpace(cfg.YTDLPPath) == "" {
		return nil, errors.New("TikTok yt-dlp path is required")
	}
	if cfg.CookieFile != "" && !filepath.IsAbs(cfg.CookieFile) {
		return nil, errors.New("TikTok cookie path must be absolute")
	}
	if cfg.TikDownloaderEndpoint == "" {
		cfg.TikDownloaderEndpoint = defaultTikDownloaderEndpoint
	}
	if cfg.SnapTikEndpoint == "" {
		cfg.SnapTikEndpoint = defaultSnapTikEndpoint
	}
	for _, endpoint := range []string{cfg.TikDownloaderEndpoint, cfg.SnapTikEndpoint} {
		if !absoluteHTTPURL(endpoint) {
			return nil, errors.New("TikTok resolver endpoint must be HTTP(S)")
		}
	}
	if cfg.UserAgent == "" {
		cfg.UserAgent = defaultTikTokMediaUserAgent
	}
	if cfg.ResolveTimeout <= 0 {
		cfg.ResolveTimeout = 30 * time.Second
	}
	if cfg.YTDLPTimeout <= 0 {
		cfg.YTDLPTimeout = 15 * time.Minute
	}
	if cfg.Runner == nil {
		cfg.Runner = processrun.RunWithOptions
	}
	return &MediaDownloader{
		directOnly: cfg.DirectOnly, client: cfg.HTTPClient, direct: cfg.Direct,
		ytdlpPath: strings.TrimSpace(cfg.YTDLPPath), ytdlpProxy: strings.TrimSpace(cfg.YTDLPProxy),
		cookieFile: cfg.CookieFile, tikDownloaderEndpoint: cfg.TikDownloaderEndpoint,
		snapTikEndpoint: cfg.SnapTikEndpoint, userAgent: cfg.UserAgent,
		resolveTimeout: cfg.ResolveTimeout, ytdlpTimeout: cfg.YTDLPTimeout,
		maxMediaBytes: cfg.MaxMediaBytes, runner: cfg.Runner,
		validateMedia: cfg.ValidateMedia, cookiePool: cfg.CookiePool,
		cookieScope: strings.TrimSpace(cfg.CookieScope),
	}, nil
}

// ffprobe exits successfully and still reports a video stream for a partial
// MP4, so stdout alone cannot certify download integrity. These container and
// decoder diagnostics identify files that were cut short in transit.
var ffprobePartialMediaMarkers = []string{
	"partial file",
	"missing mandatory atoms",
	"broken header",
	"moov atom not found",
	"unexpected end of file",
	"invalid data found when processing input",
	"error splitting the input into nal units",
}

// NewFFprobeValidator returns a shared FFprobe video-stream validator used by
// both automatic collection and manual TikTok downloads.
func NewFFprobeValidator(ffprobePath string, runner func(context.Context, processrun.Options, string, ...string) (processrun.Result, error)) func(context.Context, string) error {
	bin := strings.TrimSpace(ffprobePath)
	if bin == "" {
		bin = "ffprobe"
	}
	if runner == nil {
		runner = processrun.RunWithOptions
	}
	return func(ctx context.Context, path string) error {
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() || info.Size() < 1024 {
			return errors.New("TikTok media validation failed: file missing or too small")
		}
		probeCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		result, err := runner(probeCtx, processrun.Options{MaxStdoutBytes: 8 * 1024, MaxStderrBytes: 16 * 1024},
			bin,
			"-v", "error",
			"-select_streams", "v:0",
			"-show_entries", "stream=codec_type",
			"-of", "default=noprint_wrappers=1:nokey=1",
			path,
		)
		if err != nil {
			return errors.New("TikTok media validation failed")
		}
		stderr := strings.ToLower(result.Stderr)
		for _, marker := range ffprobePartialMediaMarkers {
			if strings.Contains(stderr, marker) {
				return errors.New("TikTok media validation found a partial file")
			}
		}
		for _, field := range strings.Fields(result.Stdout) {
			if strings.EqualFold(strings.TrimSpace(field), "video") {
				return nil
			}
		}
		return errors.New("TikTok media validation found no video stream")
	}
}

func (d *MediaDownloader) Download(ctx context.Context, sourceURL, destination string) error {
	if d == nil || d.direct == nil || d.client == nil {
		return errors.New("TikTok media downloader is not configured")
	}
	if !absoluteHTTPURL(sourceURL) {
		return errors.New("TikTok source URL must be HTTP(S)")
	}
	destination = filepath.Clean(strings.TrimSpace(destination))
	if !filepath.IsAbs(destination) {
		return errors.New("TikTok media destination must be absolute")
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
		return fmt.Errorf("create TikTok media directory: %w", err)
	}
	if _, err := os.Stat(destination); err == nil {
		if d.validateMedia != nil {
			if valErr := d.validateMedia(ctx, destination); valErr == nil {
				return nil
			}
			quarantine := quarantineInvalidFile(destination)
			log.Printf("[tiktok-download] existing destination failed validation, quarantined at %s", quarantine)
		}
	}

	lease, err := d.acquireCookie(ctx)
	if err != nil {
		return err
	}
	cookiePath := d.cookieFile
	if lease.Path != "" {
		cookiePath = lease.Path
	}
	// Third-party resolvers and the CDN download never receive the leased
	// TikTok cookie. Keep their failures for download/retry diagnostics only;
	// they are not evidence about the health of that cookie.
	var resolverErr error
	var thirdPartyThrottled bool
	recordDiagnostic := func(err error) {
		if err == nil {
			return
		}
		resolverErr = errors.Join(resolverErr, err)
		if cookiepool.ClassifyFailure(err.Error()) == cookiepool.OutcomeRateLimited {
			thirdPartyThrottled = true
		}
	}
	resolvers := []struct {
		name    string
		resolve func(context.Context, string) (string, error)
		referer string
	}{
		{name: "tikdownloader", resolve: d.resolveTikDownloader, referer: endpointOrigin(d.tikDownloaderEndpoint)},
		{name: "snaptik", resolve: d.resolveSnapTik, referer: endpointOrigin(d.snapTikEndpoint)},
	}
	for idx, candidate := range resolvers {
		log.Printf("[tiktok-download] [%d/3] trying %s for %s", idx+1, candidate.name, sourceURL)
		directURL, err := candidate.resolve(ctx, sourceURL)
		if err != nil {
			log.Printf("[tiktok-download] %s resolve failed: %v", candidate.name, err)
			recordDiagnostic(err)
			continue
		}
		if directURL == "" {
			log.Printf("[tiktok-download] %s returned empty URL", candidate.name)
			continue
		}
		headers := http.Header{
			"User-Agent": []string{d.userAgent},
			"Referer":    []string{candidate.referer},
		}
		tempPath, tempErr := newTempDownloadPath(destination)
		if tempErr != nil {
			recordDiagnostic(tempErr)
			continue
		}
		if err := d.direct.DownloadWithHeaders(ctx, directURL, tempPath, headers); err == nil {
			if err := d.validateAndPromote(ctx, tempPath, destination); err == nil {
				log.Printf("[tiktok-download] %s succeeded for %s", candidate.name, sourceURL)
				return nil
			} else {
				log.Printf("[tiktok-download] %s validation failed: %v", candidate.name, err)
				recordDiagnostic(err)
				continue
			}
		} else {
			_ = os.Remove(tempPath)
			log.Printf("[tiktok-download] %s direct download failed: %v", candidate.name, err)
			recordDiagnostic(err)
		}
	}

	if d.directOnly {
		// No subprocess ran, so there is no leased-cookie evidence to report.
		// The raw resolver diagnostics stay in the logs and the throttling
		// signal stays in the returned error for download/retry decisions.
		if thirdPartyThrottled {
			return errors.New("guarded TikTok direct resolution or download failed; third-party resolver throttled; subprocess fallback disabled")
		}
		return errors.New("guarded TikTok direct resolution or download failed; subprocess fallback disabled")
	}

	log.Printf("[tiktok-download] [3/3] falling back to yt-dlp for %s", sourceURL)
	tempPath, tempErr := newTempDownloadPath(destination)
	if tempErr != nil {
		return tempErr
	}
	if err := d.downloadYTDLP(ctx, sourceURL, tempPath, cookiePath); err != nil {
		_ = os.Remove(tempPath)
		log.Printf("[tiktok-download] yt-dlp fallback failed: %v", err)
		// Only the yt-dlp attempt used the leased cookie; classify its own
		// bounded diagnostic instead of the third-party resolver failures.
		d.reportCookie(ctx, lease, cookiepool.ClassifyFailure(err.Error()), cookiepool.RetryAfterFromText(err.Error()))
		if resolverErr != nil {
			return fmt.Errorf("TikTok download failed (stage=yt-dlp fallback after resolver/direct failure): %w", err)
		}
		return err
	}
	if err := d.validateAndPromote(ctx, tempPath, destination); err != nil {
		log.Printf("[tiktok-download] yt-dlp output validation failed: %v", err)
		d.reportCookie(ctx, lease, cookiepool.ClassifyFailure(err.Error()), cookiepool.RetryAfterFromText(err.Error()))
		return errors.New("TikTok yt-dlp output failed media validation")
	}
	log.Printf("[tiktok-download] yt-dlp succeeded for %s", sourceURL)
	d.reportCookie(ctx, lease, cookiepool.OutcomeSuccess, 0)
	return nil
}

func (d *MediaDownloader) validateAndPromote(ctx context.Context, tempPath, destination string) error {
	if d != nil && d.maxMediaBytes > 0 {
		info, err := os.Stat(tempPath)
		if err != nil || !info.Mode().IsRegular() {
			_ = os.Remove(tempPath)
			return errors.New("TikTok media validation failed: no regular file to promote")
		}
		if info.Size() > d.maxMediaBytes {
			_ = os.Remove(tempPath)
			return errors.New("TikTok media exceeds configured maximum size")
		}
	}
	if d != nil && d.validateMedia != nil {
		if err := d.validateMedia(ctx, tempPath); err != nil {
			quarantine := quarantineInvalidFile(tempPath)
			if quarantine != "" {
				log.Printf("[tiktok-download] invalid media quarantined at %s", quarantine)
			}
			return err
		}
	}
	if err := os.Rename(tempPath, destination); err != nil {
		_ = os.Remove(tempPath)
		return fmt.Errorf("promote TikTok media atomically: %w", err)
	}
	return nil
}

func newTempDownloadPath(destination string) (string, error) {
	f, err := os.CreateTemp(filepath.Dir(destination), "."+filepath.Base(destination)+".*.part")
	if err != nil {
		return "", fmt.Errorf("create TikTok temp file: %w", err)
	}
	path := f.Name()
	_ = f.Close()
	_ = os.Remove(path)
	return path, nil
}

func quarantineInvalidFile(path string) string {
	if _, err := os.Stat(path); err != nil {
		return ""
	}
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".invalid.*")
	if err != nil {
		return ""
	}
	quarantine := f.Name()
	_ = f.Close()
	_ = os.Remove(quarantine)
	if err := os.Rename(path, quarantine); err != nil {
		return ""
	}
	return quarantine
}

func (d *MediaDownloader) resolveTikDownloader(ctx context.Context, sourceURL string) (string, error) {
	values := url.Values{"q": {sourceURL}, "lang": {"zh-cn"}}
	extraHeaders := map[string]string{
		"Origin":           "https://tikdownloader.io",
		"X-Requested-With": "XMLHttpRequest",
		"Accept":           "application/json, text/javascript, */*; q=0.01",
	}
	data, err := d.postForm(ctx, d.tikDownloaderEndpoint, "https://tikdownloader.io/zh-cn", values, extraHeaders)
	if err != nil {
		return "", err
	}
	var response struct {
		Status string `json:"status"`
		Data   string `json:"data"`
	}
	if json.Unmarshal(data, &response) != nil || !strings.EqualFold(strings.TrimSpace(response.Status), "ok") {
		return "", errors.New("TikTok primary resolver returned an invalid response")
	}
	return selectTikDownloaderURL(response.Data)
}

func (d *MediaDownloader) resolveSnapTik(ctx context.Context, sourceURL string) (string, error) {
	values := url.Values{"url": {sourceURL}, "lang": {"en"}, "type": {"json"}}
	data, err := d.postForm(ctx, d.snapTikEndpoint, "https://snaptik.app/", values, nil)
	if err != nil {
		return "", err
	}
	var response struct {
		Video string `json:"video"`
	}
	if json.Unmarshal(data, &response) != nil || !absoluteHTTPURL(response.Video) {
		return "", errors.New("TikTok secondary resolver returned an invalid response")
	}
	return strings.TrimSpace(response.Video), nil
}

func (d *MediaDownloader) postForm(ctx context.Context, endpoint, referer string, values url.Values, extraHeaders map[string]string) ([]byte, error) {
	requestCtx, cancel := context.WithTimeout(ctx, d.resolveTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(requestCtx, http.MethodPost, endpoint, strings.NewReader(values.Encode()))
	if err != nil {
		return nil, errors.New("build TikTok resolver request")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", d.userAgent)
	req.Header.Set("Referer", referer)
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return nil, errors.New("TikTok resolver request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if resp.StatusCode == http.StatusTooManyRequests {
			// Carry a numeric Retry-After into the error text so the cookie pool
			// can honour the server's cooldown instead of the default ladder.
			if seconds, err := strconv.ParseInt(strings.TrimSpace(resp.Header.Get("Retry-After")), 10, 64); err == nil && seconds > 0 {
				return nil, fmt.Errorf("TikTok resolver returned HTTP 429 (retry after %d)", seconds)
			}
		}
		return nil, fmt.Errorf("TikTok resolver returned HTTP %d", resp.StatusCode)
	}
	const maxResolverBytes = int64(2 * 1024 * 1024)
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResolverBytes+1))
	if err != nil {
		return nil, errors.New("read TikTok resolver response")
	}
	if int64(len(data)) > maxResolverBytes {
		return nil, errors.New("TikTok resolver response is too large")
	}
	return data, nil
}

var (
	anchorPattern = regexp.MustCompile(`(?is)<a\b[^>]*>.*?</a>`)
	hrefPattern   = regexp.MustCompile(`(?is)\bhref\s*=\s*["']([^"']+)["']`)
	classPattern  = regexp.MustCompile(`(?is)\bclass\s*=\s*["']([^"']+)["']`)
	tagPattern    = regexp.MustCompile(`(?is)<[^>]+>`)
)

func selectTikDownloaderURL(fragment string) (string, error) {
	var hdURL, mp4URL string
	for _, anchor := range anchorPattern.FindAllString(fragment, -1) {
		classMatch := classPattern.FindStringSubmatch(anchor)
		if len(classMatch) != 2 || !containsHTMLClass(classMatch[1], "tik-button-dl") {
			continue
		}
		hrefMatch := hrefPattern.FindStringSubmatch(anchor)
		if len(hrefMatch) != 2 {
			continue
		}
		href := html.UnescapeString(strings.TrimSpace(hrefMatch[1]))
		if !absoluteHTTPURL(href) {
			continue
		}
		text := strings.ToUpper(strings.TrimSpace(html.UnescapeString(tagPattern.ReplaceAllString(anchor, " "))))
		if hdURL == "" && strings.Contains(text, "HD") {
			hdURL = href
		}
		if mp4URL == "" && strings.Contains(text, "MP4") {
			mp4URL = href
		}
	}
	if hdURL != "" {
		return hdURL, nil
	}
	if mp4URL != "" {
		return mp4URL, nil
	}
	return "", errors.New("TikTok primary resolver returned no HD/MP4 URL")
}

func containsHTMLClass(raw, wanted string) bool {
	for _, value := range strings.Fields(raw) {
		if value == wanted {
			return true
		}
	}
	return false
}

func (d *MediaDownloader) downloadYTDLP(ctx context.Context, sourceURL, destination, cookiePath string) error {
	if strings.TrimSpace(d.ytdlpPath) == "" {
		return errors.New("TikTok yt-dlp fallback is unavailable")
	}
	if !filepath.IsAbs(destination) {
		return errors.New("TikTok media destination must be absolute")
	}
	tmpDir, err := os.MkdirTemp(filepath.Dir(destination), ".tiktok-ytdlp-*")
	if err != nil {
		return errors.New("create TikTok yt-dlp temporary directory")
	}
	defer os.RemoveAll(tmpDir)
	outputTemplate := filepath.Join(tmpDir, "source.%(ext)s")
	args := []string{"--no-playlist", "--no-warnings", "--no-progress", "--format", "bestvideo*+bestaudio/best", "--merge-output-format", "mp4", "--output", outputTemplate}
	if cookiePath != "" {
		args = append(args, "--cookies", filepath.Clean(cookiePath))
	}
	if d.ytdlpProxy != "" {
		args = append(args, "--proxy", d.ytdlpProxy)
	}
	args = append(args, sourceURL)
	commandCtx, cancel := context.WithTimeout(ctx, d.ytdlpTimeout)
	defer cancel()
	if result, runErr := d.runner(commandCtx, processrun.Options{MaxStdoutBytes: 8 * 1024, MaxStderrBytes: 32 * 1024}, d.ytdlpPath, args...); runErr != nil {
		// The subprocess ran with the leased cookie file. Read only a bounded
		// outcome from its output; raw stderr may hold signed URLs or cookies.
		diagnostic := result.Stderr + "\n" + result.Stdout + "\n" + runErr.Error()
		if cookiepool.ClassifyFailure(diagnostic) == cookiepool.OutcomeRateLimited {
			retryAfter := cookiepool.RetryAfterFromText(diagnostic)
			if retryAfter > 0 {
				return fmt.Errorf("TikTok yt-dlp fallback rate limited (retry after %s)", retryAfter)
			}
			return errors.New("TikTok yt-dlp fallback rate limited")
		}
		return errors.New("TikTok yt-dlp fallback failed")
	}
	entries, err := os.ReadDir(tmpDir)
	if err != nil {
		return errors.New("inspect TikTok yt-dlp output")
	}
	var sourcePath string
	var sourceSize int64
	for _, entry := range entries {
		if entry.IsDir() || strings.HasSuffix(entry.Name(), ".part") || strings.HasSuffix(entry.Name(), ".ytdl") {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 {
			continue
		}
		if sourcePath != "" {
			return errors.New("TikTok yt-dlp produced ambiguous output")
		}
		sourcePath = filepath.Join(tmpDir, entry.Name())
		sourceSize = info.Size()
	}
	if sourcePath == "" {
		return errors.New("TikTok yt-dlp produced no media")
	}
	if d.maxMediaBytes > 0 && sourceSize > d.maxMediaBytes {
		return errors.New("TikTok media exceeds configured maximum size")
	}
	if err := os.Rename(sourcePath, destination); err != nil {
		return errors.New("publish TikTok yt-dlp media atomically")
	}
	return nil
}

func (d *MediaDownloader) acquireCookie(ctx context.Context) (cookiepool.Lease, error) {
	if d == nil || d.cookiePool == nil || d.cookieScope == "" || (!d.cookiePool.HasAssignments(d.cookieScope) && !d.cookiePool.HasExplicitScope(d.cookieScope)) {
		return cookiepool.Lease{}, nil
	}
	return d.cookiePool.Acquire(ctx, d.cookieScope)
}

func (d *MediaDownloader) reportCookie(ctx context.Context, lease cookiepool.Lease, outcome string, retryAfter time.Duration) {
	if d == nil || d.cookiePool == nil || lease.CookieID == "" {
		return
	}
	_ = d.cookiePool.Report(ctx, lease, outcome, retryAfter)
}

func endpointOrigin(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return ""
	}
	return parsed.Scheme + "://" + parsed.Host + "/"
}

func absoluteHTTPURL(raw string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && parsed.User == nil && parsed.Host != "" && (parsed.Scheme == "http" || parsed.Scheme == "https")
}
