package download

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gotobot/internal/collector"
	collectortiktok "gotobot/internal/collector/tiktok"
	"gotobot/internal/config"
	"gotobot/internal/config/site"
	instagrammedia "gotobot/internal/media/instagram"
	"gotobot/internal/media/missav"
	"gotobot/internal/scheduler/tasks"
	"gotobot/internal/security/cookiepool"
)

type FileResult struct {
	Path string
	Size int64
}

type Result struct {
	Files       []FileResult
	ExternalURL string
	Instagram   *InstagramMetadata
}

// InstagramMetadata carries structured metadata returned by the public
// Instagram resolver so delivery captions no longer depend on temp filenames.
type InstagramMetadata struct {
	URL        string
	Kind       string
	Username   string
	IsStory    bool
	Caption    string
	TakenAt    int64
	TimeSource string
}

type tikTokMediaDownloader interface {
	Download(context.Context, string, string) error
}

type Downloader struct {
	scopedReady          bool
	cfg                  config.Config
	instagramGate        *instagramSessionGate
	tikTokMedia          tikTokMediaDownloader
	tikTokProbeRunner    func(context.Context, string, ...string) (ExecResult, error)
	cookiePool           *cookiepool.Pool
	instagramPoolRuntime *InstagramPoolRuntime
	instagramNative      *instagrammedia.Client
}

// SetInstagramPoolRuntime supplies one SQLite-backed request owner shared by
// download and discovery. Configure before any worker starts.
func (d *Downloader) SetInstagramPoolRuntime(pool *InstagramPoolRuntime) error {
	if d == nil || pool == nil || d.cfg.InstagramPoolManifest == "" ||
		filepath.Clean(d.cfg.InstagramPoolManifest) != pool.ManifestPath() {
		return errors.New("Instagram shared pool runtime does not match manifest")
	}
	d.instagramPoolRuntime = pool
	return nil
}

func New(cfg config.Config) *Downloader {
	d := &Downloader{cfg: cfg, instagramNative: instagrammedia.NewClient("", cfg.CollectorMaxMediaBytes)}
	gate, err := newInstagramSessionGate(
		cfg.InstagramSessionStateFile,
		cfg.InstagramSessionID,
		cfg.InstagramRequestSleepMin,
		cfg.InstagramRequestSleepMax,
	)
	if err != nil {
		log.Printf("[Instagram] session gate unavailable: %v", err)
	} else {
		d.instagramGate = gate
	}
	return d
}

func (d *Downloader) SetCookiePool(pool *cookiepool.Pool) {
	if d == nil {
		return
	}
	d.cookiePool = pool
}

func (d *Downloader) TaskTempDir(taskID string) string {
	return taskOutputDir(d.cfg.TempDir, taskID, 0)
}

func (d *Downloader) Download(ctx context.Context, task tasks.Task) (Result, error) {
	switch task.Kind {
	case tasks.KindGet:
		if task.MCPScoped || task.ProducerID == site.MCPMediaProducer {
			media, err := site.ParseMCPMedia(task.URL)
			if err != nil {
				return Result{}, errors.New("guarded media URL rejected")
			}
			if media.Platform == "tiktok" {
				return d.downloadURL(ctx, site.Strategy{Tool: site.ToolTikTok, URL: media.URL}, task, 0)
			}
			return d.downloadScoped(ctx, task, media)
		}
		strategy := site.ResolveGet(task.URL)
		if strategy.Tool == site.ToolTikTok && !isTikTokURL(task.URL) {
			return Result{}, errors.New("TikTok URL rejected: host is not tiktok.com")
		}
		return d.downloadURL(ctx, strategy, task, 0)
	default:
		return Result{}, fmt.Errorf("unsupported task kind: %s", task.Kind)
	}
}

func (d *Downloader) DownloadTagItem(ctx context.Context, task tasks.Task, itemIndex int) (Result, error) {
	if task.Kind != tasks.KindTag {
		return Result{}, fmt.Errorf("task %s is not a tag task", task.ID)
	}
	strategy, err := site.ResolveTag(task.Site, task.Tag)
	if err != nil {
		return Result{}, err
	}
	return d.downloadURL(ctx, strategy, task, itemIndex)
}

func (d *Downloader) downloadURL(ctx context.Context, strategy site.Strategy, task tasks.Task, itemIndex int) (Result, error) {
	if parsed, err := url.Parse(strategy.URL); err == nil && isInstagramHost(parsed.Hostname()) {
		if !isInstagramURL(strategy.URL) {
			return Result{}, errors.New("instagram downloads require an HTTPS URL without user information")
		}
		// Use the host, even if an unrelated extractor's domain occurs in a query.
		strategy = site.Strategy{Tool: site.ToolGalleryDL, URL: strategy.URL}
	}
	// A single worker goroutine drains the queue, so a downloader that hangs on
	// a stalled connection blocks every later task until the process restarts.
	// command_timeout previously only covered the MissAV helper and TikTok.
	if d.cfg.CommandTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, d.cfg.CommandTimeout)
		defer cancel()
	}
	if useNativePublicInstagram(task, strategy.URL) ||
		(d.cfg.InstagramPoolManifest == "" && isCookieFreePublicInstagram(task, strategy.URL)) {
		return d.runNativePublicInstagram(ctx, strategy.URL, task)
	}
	lease, err := d.acquireCookieLease(ctx, strategy)
	if err != nil {
		return Result{}, err
	}
	switch strategy.Tool {
	case site.ToolGalleryDL:
		return d.runGalleryDLWithLease(ctx, strategy, task, itemIndex, lease)
	case site.ToolYTDLP:
		return d.runYTDLPWithLease(ctx, strategy, task, lease)
	case site.ToolMissAV:
		return d.runMissAVHelperWithLease(ctx, strategy, task, lease)
	case site.ToolTikTok:
		return d.runTikTokDownloaderWithLease(ctx, strategy, task, lease)
	default:
		return Result{}, fmt.Errorf("unsupported tool: %s", strategy.Tool)
	}
}

func (d *Downloader) runGalleryDL(ctx context.Context, strategy site.Strategy, task tasks.Task, itemIndex int) (Result, error) {
	return d.runGalleryDLWithLease(ctx, strategy, task, itemIndex, cookiepool.Lease{})
}

func (d *Downloader) runGalleryDLWithLease(ctx context.Context, strategy site.Strategy, task tasks.Task, itemIndex int, lease cookiepool.Lease) (Result, error) {
	outputDir := taskOutputDir(d.cfg.TempDir, task.ID, itemIndex)
	if err := os.MkdirAll(outputDir, 0o755); err != nil {
		return Result{}, err
	}
	args := []string{"-D", outputDir}
	if template := galleryDLFilenameTemplate(strategy.URL); template != "" {
		args = append(args, "--filename", template)
	}
	if task.Kind == tasks.KindTag && d.cfg.ArchiveEnabled() {
		args = append(args, "--download-archive", d.cfg.ArchiveFile)
	}

	isIns := isInstagramURL(strategy.URL)
	usesPool := isIns && d.cfg.InstagramPoolManifest != ""
	if usesPool && d.instagramPoolRuntime == nil {
		return Result{}, errors.New("Instagram SQLite shared pool runtime is not configured")
	}
	if isIns {
		sleepMin, sleepMax := d.cfg.InstagramRequestSleepMin, d.cfg.InstagramRequestSleepMax
		if !usesPool {
			if d.instagramGate == nil {
				return Result{}, errors.New("instagram session gate is not configured")
			}
			if err := d.instagramGate.acquire(ctx); err != nil {
				return Result{}, err
			}
			defer func() {
				if err := d.instagramGate.complete(); err != nil {
					log.Printf("[Instagram] session throttle state update failed: %v", err)
				}
				d.instagramGate.release()
			}()
			sleepMin, sleepMax = d.instagramGate.requestSleepMin, d.instagramGate.requestSleepMax
		}
		args = append(args,
			"--config-ignore", "--no-input",
			"-o", fmt.Sprintf("sleep-request=%g-%g", sleepMin.Seconds(), sleepMax.Seconds()),
			"-o", "retries=0",
			"-o", "extractor.cookies-update=false",
			"-o", "extractor.instagram.user-cache=disk",
			"-o", "extractor.instagram.videos=merged",
			"-o", "extractor.instagram.static-videos=false",
		)
	}
	if lease.Path != "" {
		args = append(args, "--cookies", lease.Path)
	}
	if isIns && !usesPool && lease.Path == "" {
		return Result{}, errors.New("instagram fixed cookie session is not assigned")
	}
	if lease.Path == "" && !isIns {
		if cookies := strings.TrimSpace(d.cfg.GeneralCookies); cookies != "" {
			args = append(args, "--cookies", cookies)
		}
	}
	if isTwitterURL(strategy.URL) {
		// Force original image quality for X/Twitter
		args = append(args, "-o", "image-size=orig")
	}
	if itemIndex > 0 {
		r := strconv.Itoa(itemIndex) + "-" + strconv.Itoa(itemIndex)
		args = append(args, "--range", r)
	}
	args = append(args, strategy.Args...)
	// "--" stops option parsing so a crafted URL can never be read as a flag.
	args = append(args, "--", strategy.URL)

	log.Printf("[Downloader] executing gallery-dl for task %s", task.ID)

	executable := d.cfg.GalleryDLPath
	if usesPool {
		source := strings.ToLower(strings.TrimSpace(task.RoutingSource().Account))
		if source == "" {
			source = "manual-download"
		}
		_, runErr := d.instagramPoolRuntime.Run(ctx, InstagramPoolRequest{
			Source: source, Operation: "download:" + task.ID + ":" + strconv.Itoa(itemIndex),
		}, executable, args...)
		if runErr != nil {
			return Result{}, runErr
		}
		if err := validateInstagramDownloadOutput(outputDir); err != nil {
			return Result{}, err
		}
		return Result{Files: []FileResult{{Path: outputDir}}}, nil
	}
	out, err := runCommand(ctx, executable, args...)
	if err != nil {
		if usesPool {
			return Result{}, commandError("instagram pool", err, out)
		}
		d.reportCookieFailure(ctx, lease, out, err)
		if isIns {
			combined := out.Stdout + "\n" + out.Stderr + "\n" + safeErrorText(err)
			_ = d.instagramGate.pause(cookiepool.ClassifyFailure(combined))
		}
		return Result{}, commandError("gallery-dl", err, out)
	}
	if isIns {
		if err := validateInstagramDownloadOutput(outputDir); err != nil {
			d.reportCookieFailure(ctx, lease, ExecResult{}, err)
			return Result{}, err
		}
	}
	d.reportCookieSuccess(ctx, lease)
	return Result{Files: []FileResult{{Path: outputDir}}}, nil
}

func validateInstagramDownloadOutput(outputDir string) error {
	entries, err := os.ReadDir(outputDir)
	if err != nil {
		return fmt.Errorf("read instagram download output: %w", err)
	}
	mediaFiles := 0
	for _, entry := range entries {
		if entry.IsDir() {
			return errors.New("instagram download produced an unexpected nested directory")
		}
		ext := strings.ToLower(filepath.Ext(entry.Name()))
		switch ext {
		case ".jpg", ".jpeg", ".png", ".webp", ".mp4", ".m4v", ".mov", ".webm":
		default:
			return fmt.Errorf("instagram download produced unsupported media type %q", ext)
		}
		info, err := entry.Info()
		if err != nil {
			return fmt.Errorf("stat instagram media: %w", err)
		}
		if !info.Mode().IsRegular() || info.Size() <= 0 {
			return errors.New("instagram download produced an empty or non-regular media file")
		}
		mediaFiles++
	}
	if mediaFiles == 0 {
		return errors.New("instagram download produced no media files")
	}
	return nil
}

func (d *Downloader) runYTDLP(ctx context.Context, strategy site.Strategy, task tasks.Task) (Result, error) {
	return d.runYTDLPWithLease(ctx, strategy, task, cookiepool.Lease{})
}

func (d *Downloader) runYTDLPWithLease(ctx context.Context, strategy site.Strategy, task tasks.Task, lease cookiepool.Lease) (Result, error) {
	outputDir := taskOutputDir(d.cfg.TempDir, task.ID, 0)
	if err := os.MkdirAll(outputDir, 0o755); err != nil {
		return Result{}, err
	}
	template := filepath.Join(outputDir, "%(title).200B.%(ext)s")
	args := []string{
		"--output", template,
		"--concurrent-fragments", "1",
		"--format", "bestvideo*+bestaudio/best",
	}
	if task.Kind == tasks.KindTag && d.cfg.ArchiveEnabled() {
		args = append(args, "--download-archive", d.cfg.ArchiveFile)
	}
	for _, dir := range d.cfg.YTDLPPluginDirs {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			continue
		}
		args = append(args, "--plugin-dirs", dir)
	}
	for key, value := range strategy.Headers {
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if key == "" || value == "" {
			continue
		}
		args = append(args, "--add-header", key+": "+value)
	}
	var cookies string
	if lease.Path != "" {
		cookies = lease.Path
	} else if isAcFunURL(strategy.URL) {
		cookies = d.acfunFallbackCookie()
	} else if isYouTubeURL(strategy.URL) {
		// Use the dedicated YouTube cookies file; retain the legacy general
		// fallback for installations that have not split the files yet.
		cookies = preferredConfiguredSiteCookie(d.cfg.YouTubeCookies, d.cfg.GeneralCookies, "youtube-cookies.txt")
	} else if isBilibiliURL(strategy.URL) {
		cookies = preferredSiteCookie(d.cfg.GeneralCookies, "bilibili-cookies.txt")
		args = append(args, "--add-header", "Referer: https://www.bilibili.com")
	} else if isTikTokURL(strategy.URL) {
		// TikTok: use dedicated cookies for yt-dlp fallback
		cookies = preferredConfiguredSiteCookie(d.cfg.TikTokCookies, d.cfg.GeneralCookies, "tiktok-cookies.txt")
	} else {
		cookies = strings.TrimSpace(d.cfg.GeneralCookies)
	}

	if cookies != "" {
		args = append(args, "--cookies", cookies)
	}
	if rt := strings.TrimSpace(d.cfg.YouTubeJSRuntime); rt != "" {
		// Ensure absolute path for node to avoid 'runtime not found' errors
		nodePath := "/usr/bin/node"
		if path := strings.TrimSpace(d.cfg.YouTubeJSRuntimePath); path != "" {
			nodePath = path
		}
		args = append(args, "--js-runtimes", rt+":"+nodePath)
	}
	args = append(args, strategy.Args...)
	// "--" stops option parsing so a crafted URL can never be read as a flag.
	args = append(args, "--", strategy.URL)

	binPath := EffectiveYTDLPPath(d.cfg.YTDLPPath)

	log.Printf("[Downloader] executing yt-dlp for task %s", task.ID)

	out, err := runCommand(ctx, binPath, args...)
	if err != nil {
		d.reportCookieFailure(ctx, lease, out, err)
		return Result{}, commandError("yt-dlp", err, out)
	}
	d.reportCookieSuccess(ctx, lease)
	return Result{Files: []FileResult{{Path: outputDir}}}, nil
}

// EffectiveYTDLPPath keeps the existing VPS virtual environment preference.
func EffectiveYTDLPPath(configured string) string {
	const venv = "/opt/tg-bot-go/venv/bin/yt-dlp"
	if info, err := os.Stat(venv); err == nil && info.Mode().IsRegular() {
		return venv
	}
	return strings.TrimSpace(configured)
}

func isYouTubeURL(rawURL string) bool {
	lowered := strings.ToLower(rawURL)
	return strings.Contains(lowered, "youtube.com") || strings.Contains(lowered, "youtu.be")
}

func preferredSiteCookie(generalPath, siteFileName string) string {
	generalPath = strings.TrimSpace(generalPath)
	if generalPath == "" {
		return ""
	}
	independent := filepath.Join(filepath.Dir(generalPath), siteFileName)
	if named := newestNamedCookie(independent); named != "" {
		return named
	}
	if info, err := os.Stat(independent); err == nil && info.Mode().IsRegular() {
		return independent
	}
	return generalPath
}

func preferredConfiguredSiteCookie(configuredPath, generalPath, defaultFileName string) string {
	configuredPath = strings.TrimSpace(configuredPath)
	if configuredPath == "" {
		return preferredSiteCookie(generalPath, defaultFileName)
	}
	if named := newestNamedCookie(configuredPath); named != "" {
		return named
	}
	if info, err := os.Stat(configuredPath); err == nil && info.Mode().IsRegular() {
		return configuredPath
	}
	return preferredSiteCookie(generalPath, filepath.Base(configuredPath))
}

func newestNamedCookie(siteFilePath string) string {
	name := strings.TrimSpace(siteFilePath)
	if name == "" {
		return ""
	}
	dir := strings.TrimSuffix(name, filepath.Ext(name))
	items, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	var selected string
	var selectedTime time.Time
	for _, item := range items {
		if item.IsDir() || !strings.HasSuffix(item.Name(), ".cookies") {
			continue
		}
		info, err := item.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if selected == "" || info.ModTime().After(selectedTime) || (info.ModTime().Equal(selectedTime) && item.Name() > filepath.Base(selected)) {
			selected = filepath.Join(dir, item.Name())
			selectedTime = info.ModTime()
		}
	}
	return selected
}

func isBilibiliURL(rawURL string) bool {
	lowered := strings.ToLower(rawURL)
	return strings.Contains(lowered, "bilibili.com") || strings.Contains(lowered, "b23.tv")
}

func isTwitterURL(rawURL string) bool {
	lowered := strings.ToLower(rawURL)
	return strings.Contains(lowered, "twitter.com") || strings.Contains(lowered, "x.com")
}

func isInstagramURL(rawURL string) bool {
	parsed, err := url.Parse(rawURL)
	if err != nil || !strings.EqualFold(parsed.Scheme, "https") || parsed.User != nil {
		return false
	}
	return isInstagramHost(parsed.Hostname())
}

func isInstagramHost(host string) bool {
	host = strings.ToLower(host)
	return host == "instagram.com" || strings.HasSuffix(host, ".instagram.com")
}

func isTikTokURL(rawURL string) bool {
	raw := strings.TrimSpace(rawURL)
	if raw == "" {
		return false
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.User != nil {
		return false
	}
	host := strings.ToLower(parsed.Hostname())
	return host == "tiktok.com" || strings.HasSuffix(host, ".tiktok.com")
}

func galleryDLFilenameTemplate(rawURL string) string {
	lowered := strings.ToLower(rawURL)
	if strings.Contains(lowered, "instagram.com") {
		return "{username}_{date:%Y%m%d_%H%M%S}_{media_id}_{num}.{extension}"
	}
	if strings.Contains(lowered, "twitter.com") || strings.Contains(lowered, "x.com") {
		return "{username}_{status_id}_{num}.{extension}"
	}
	return ""
}

func (d *Downloader) runMissAVHelper(ctx context.Context, strategy site.Strategy, task tasks.Task) (Result, error) {
	return d.runMissAVHelperWithLease(ctx, strategy, task, cookiepool.Lease{})
}

func (d *Downloader) runMissAVHelperWithLease(ctx context.Context, strategy site.Strategy, task tasks.Task, lease cookiepool.Lease) (Result, error) {
	capture, err := missav.Resolve(ctx, missav.Options{
		URL:               strategy.URL,
		BrowserScriptPath: d.cfg.MissAVBrowserScript,
		BrowserRunner:     d.cfg.MissAVBrowserRunner,
		CookiesPath:       cookiePathOrFallback(lease, preferredSiteCookie(d.cfg.GeneralCookies, "missav-cookies.txt")),
		Timeout:           d.cfg.CommandTimeout,
	})
	if err != nil {
		d.reportCookieFailure(ctx, lease, ExecResult{}, err)
		return Result{}, err
	}
	if strings.TrimSpace(capture.M3U8URL) == "" {
		d.reportCookieFailure(ctx, lease, ExecResult{}, errors.New("missav resolve returned empty m3u8_url"))
		return Result{}, fmt.Errorf("missav resolve returned empty m3u8_url")
	}

	// For MissAV, we MUST download it locally because Telegram servers often fail
	// to fetch the m3u8/video directly (WEBPAGE_CURL_FAILED).
	m3u8Strategy := site.Strategy{
		Tool: site.ToolYTDLP,
		URL:  capture.M3U8URL,
		Headers: map[string]string{
			"Referer":    capture.Referer,
			"User-Agent": capture.UserAgent,
		},
	}
	// Copy any other custom headers if present
	for k, v := range capture.Headers {
		if _, ok := m3u8Strategy.Headers[k]; !ok {
			m3u8Strategy.Headers[k] = v
		}
	}

	log.Printf("[MissAV] stream resolved; downloading via yt-dlp for task %s", task.ID)
	return d.runYTDLPWithLease(ctx, m3u8Strategy, task, lease)
}

func (d *Downloader) runTikTokDownloader(ctx context.Context, strategy site.Strategy, task tasks.Task) (Result, error) {
	return d.runTikTokDownloaderWithLease(ctx, strategy, task, cookiepool.Lease{})
}

func (d *Downloader) runTikTokDownloaderWithLease(ctx context.Context, strategy site.Strategy, task tasks.Task, lease cookiepool.Lease) (Result, error) {
	outputDir := taskOutputDir(d.cfg.TempDir, task.ID, 0)
	if err := os.MkdirAll(outputDir, 0o755); err != nil {
		return Result{}, err
	}
	destination, err := filepath.Abs(filepath.Join(outputDir, "source.mp4"))
	if err != nil {
		return Result{}, errors.New("resolve TikTok output path")
	}
	mediaDownloader := d.tikTokMedia
	if task.MCPScoped || task.ProducerID == site.MCPMediaProducer {
		mediaDownloader, err = d.guardedTikTokDownloader()
		if err != nil {
			return Result{}, errors.New("guarded media downloader unavailable")
		}
	}
	if mediaDownloader == nil {
		direct := collectors.NewMediaDownloader(nil, d.cfg.CollectorMaxMediaBytes)
		tikTokCookieFile := cookiePathOrFallback(lease, preferredConfiguredSiteCookie(d.cfg.TikTokCookies, d.cfg.GeneralCookies, "tiktok-cookies.txt"))
		configured, err := collectortiktok.NewMediaDownloader(collectortiktok.MediaDownloaderConfig{
			Direct:        direct,
			YTDLPPath:     strings.TrimSpace(d.cfg.YTDLPPath),
			YTDLPProxy:    strings.TrimSpace(d.cfg.Proxy),
			CookieFile:    tikTokCookieFile,
			YTDLPTimeout:  d.cfg.CommandTimeout,
			MaxMediaBytes: d.cfg.CollectorMaxMediaBytes,
			ValidateMedia: d.validateTikTokVideo,
		})
		if err != nil {
			return Result{}, errors.New("TikTok media downloader is unavailable")
		}
		mediaDownloader = configured
	}
	if err := mediaDownloader.Download(ctx, strategy.URL, destination); err != nil {
		d.reportCookieFailure(ctx, lease, ExecResult{}, err)
		return Result{}, tiktokDownloadError(err)
	}
	info, err := os.Stat(destination)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 {
		d.reportCookieFailure(ctx, lease, ExecResult{}, errors.New("TikTok media download produced no regular file"))
		return Result{}, errors.New("TikTok media download produced no regular file")
	}
	d.reportCookieSuccess(ctx, lease)
	return Result{Files: []FileResult{{Path: destination, Size: info.Size()}}}, nil
}

const minTikTokMediaBytes = 1024

func (d *Downloader) validateTikTokVideo(ctx context.Context, path string) error {
	info, err := os.Stat(strings.TrimSpace(path))
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("TikTok media validation failed: file missing or not regular")
	}
	if info.Size() < minTikTokMediaBytes {
		return errors.New("TikTok media validation failed: file too small")
	}
	ffprobePath := strings.TrimSpace(d.cfg.FFprobePath)
	if ffprobePath == "" {
		ffprobePath = "ffprobe"
	}
	runner := d.tikTokProbeRunner
	if runner == nil {
		runner = runCommand
	}
	probeCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	result, err := runner(probeCtx, ffprobePath,
		"-v", "error",
		"-select_streams", "v:0",
		"-show_entries", "stream=codec_type",
		"-of", "default=noprint_wrappers=1:nokey=1",
		path,
	)
	if err != nil {
		return errors.New("TikTok media validation failed")
	}
	for _, field := range strings.Fields(result.Stdout) {
		if strings.EqualFold(strings.TrimSpace(field), "video") {
			return nil
		}
	}
	return errors.New("TikTok media validation found no video stream")
}

func (d *Downloader) acquireCookieLease(ctx context.Context, strategy site.Strategy) (cookiepool.Lease, error) {
	if d == nil || d.cookiePool == nil {
		return cookiepool.Lease{}, nil
	}
	scopeID := cookieScopeForURL(strategy.URL)
	if scopeID == "" {
		return cookiepool.Lease{}, nil
	}
	if scopeID == "download.instagram" {
		if d.cfg.InstagramPoolManifest != "" {
			return cookiepool.Lease{}, nil
		}
		// Cookie is OFF by default for Instagram downloads: the native public
		// resolver handles them cookie-free. Only fall back to a session when
		// EXACTLY ONE healthy session is assigned; multiple sessions must never
		// be selected silently (account-switch / risk exposure).
		lease, ok, err := d.cookiePool.AcquireSingleIfUnique(ctx, scopeID)
		if err != nil {
			return cookiepool.Lease{}, err
		}
		if !ok {
			return cookiepool.Lease{}, nil
		}
		return lease, nil
	}
	if scopeID == "download.acfun" && !d.cookiePool.HasAssignments(scopeID) {
		return cookiepool.Lease{}, nil
	}
	return d.cookiePool.Acquire(ctx, scopeID)
}

func cookieScopeForURL(rawURL string) string {
	switch {
	case isAcFunURL(rawURL):
		return "download.acfun"
	case isMissAVURL(rawURL):
		return "download.missav"
	case isInstagramURL(rawURL):
		return "download.instagram"
	case isTwitterURL(rawURL):
		return "download.x"
	case isYouTubeURL(rawURL):
		return "download.youtube"
	case isBilibiliURL(rawURL):
		return "download.bilibili"
	case isTikTokURL(rawURL):
		return "download.tiktok"
	default:
		return ""
	}
}

func (d *Downloader) acfunFallbackCookie() string {
	if d.cookiePool != nil && d.cookiePool.HasExplicitScope("download.acfun") {
		return ""
	}
	path := strings.TrimSpace(d.cfg.GeneralCookies)
	if path == "" {
		return ""
	}
	dedicated := filepath.Join(filepath.Dir(path), "acfun-cookies.txt")
	if named := newestNamedCookie(dedicated); named != "" {
		return named
	}
	if info, err := os.Stat(dedicated); err == nil && info.Mode().IsRegular() {
		return dedicated
	}
	return ""
}

func isAcFunURL(rawURL string) bool {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	host := strings.ToLower(parsed.Hostname())
	return host == "acfun.cn" || strings.HasSuffix(host, ".acfun.cn")
}

func isMissAVURL(rawURL string) bool {
	return site.IsMissAVURL(rawURL)
}

func cookiePathOrFallback(lease cookiepool.Lease, fallback string) string {
	if strings.TrimSpace(lease.Path) != "" {
		return lease.Path
	}
	return fallback
}

func (d *Downloader) reportCookieSuccess(ctx context.Context, lease cookiepool.Lease) {
	if d == nil || d.cookiePool == nil || lease.CookieID == "" {
		return
	}
	reportCtx, cancel := detachedReportContext(ctx)
	defer cancel()
	if err := d.cookiePool.Report(reportCtx, lease, cookiepool.OutcomeSuccess, 0); err != nil {
		log.Printf("cookie success state update failed: %v", err)
	}
}

func (d *Downloader) reportCookieFailure(ctx context.Context, lease cookiepool.Lease, output ExecResult, runErr error) {
	if d == nil || d.cookiePool == nil || lease.CookieID == "" {
		return
	}
	combined := output.Stdout + "\n" + output.Stderr + "\n" + safeErrorText(runErr)
	outcome := cookiepool.ClassifyFailure(combined)
	reportCtx, cancel := detachedReportContext(ctx)
	defer cancel()
	if err := d.cookiePool.Report(reportCtx, lease, outcome, cookiepool.RetryAfterFromText(combined)); err != nil {
		log.Printf("cookie failure state update failed: %v", err)
	}
}

func detachedReportContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		return context.WithTimeout(context.Background(), 10*time.Second)
	}
	return context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
}

func tiktokDownloadError(err error) error {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return errors.New("tiktok timed out")
	case errors.Is(err, context.Canceled):
		return errors.New("tiktok canceled")
	default:
		return err
	}
}

func safeErrorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func taskOutputDir(baseDir, taskID string, itemIndex int) string {
	taskDir := taskDirectoryName(taskID)
	if itemIndex <= 0 {
		return filepath.Join(baseDir, taskDir)
	}
	return filepath.Join(baseDir, taskDir, fmt.Sprintf("item-%03d", itemIndex))
}

func taskDirectoryName(taskID string) string {
	sum := sha256.Sum256([]byte(taskID))
	return "task-" + hex.EncodeToString(sum[:])
}

func TrimOutput(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 1000 {
		return s[len(s)-1000:]
	}
	return s
}

func commandError(tool string, err error, output ExecResult) error {
	// External tools may echo cookie paths, Authorization headers, signed media
	// URLs, and other runtime secrets on stderr/stdout. Keep those bounded tails
	// in-process for private diagnostics only; never place them in returned errors.
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%s timed out", tool)
	}
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("%s canceled", tool)
	}
	if strings.EqualFold(strings.TrimSpace(tool), "yt-dlp") {
		return fmt.Errorf("yt-dlp failed: %s", classifyYTDLPFailure(output.Stderr+"\n"+output.Stdout))
	}
	return fmt.Errorf("%s failed", tool)
}

func classifyYTDLPFailure(output string) string {
	output = strings.ToLower(output)
	switch {
	case strings.Contains(output, "http error 403") || strings.Contains(output, "http 403"):
		return "YouTube HTTP 403 (access policy or PO Token may be required)"
	case strings.Contains(output, "http error 429") || strings.Contains(output, "too many requests"):
		return "YouTube HTTP 429 (request rate limited)"
	case strings.Contains(output, "sign in to confirm") || strings.Contains(output, "login required"):
		return "YouTube requires sign-in or refreshed cookies"
	case strings.Contains(output, "requested format is not available"):
		return "YouTube has no compatible format for this request"
	case strings.Contains(output, "javascript runtime") || strings.Contains(output, "n challenge") || strings.Contains(output, "ejs"):
		return "YouTube JavaScript challenge could not be solved"
	case strings.Contains(output, "video unavailable"):
		return "YouTube video is unavailable or restricted"
	default:
		return "process exited unsuccessfully; private stderr omitted"
	}
}
