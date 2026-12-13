package download

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"gotobot/internal/security/cookiepool"
	"gotobot/internal/media/processrun"
	"gotobot/internal/config/site"
	"gotobot/internal/scheduler/tasks"
)

const scopedMaxBytes int64 = 64 << 20
const scopedMaxFiles = 32

// InitializeMCPScopedMedia proves the actual kernel/launcher and pinned SDK
// dependencies before exposing new platform capabilities. No network is used.
func (d *Downloader) InitializeMCPScopedMedia(ctx context.Context) error {
	if !d.cfg.MCPScopedMediaEnabled {
		return nil
	}
	if runtime.GOOS != "linux" {
		return errors.New("scoped media kernel isolation requires Linux")
	}
	for _, p := range []string{d.cfg.MCPScopedMediaPython, d.cfg.MCPScopedMediaLauncher, d.cfg.MCPScopedMediaBwrap} {
		if !filepath.IsAbs(p) {
			return errors.New("scoped media runtime requires absolute trusted paths")
		}
		i, e := os.Stat(p)
		if e != nil || !i.Mode().IsRegular() {
			return errors.New("scoped media runtime unavailable")
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	_, e := processrun.RunWithOptions(ctx, processrun.Options{Env: scopedHostEnv(), MaxStdoutBytes: 4096, MaxStderrBytes: 4096}, d.cfg.MCPScopedMediaPython, "-I", "-B", d.cfg.MCPScopedMediaLauncher, "probe", "--bwrap", d.cfg.MCPScopedMediaBwrap)
	if e != nil {
		return errors.New("scoped media isolation or pinned SDK probe failed")
	}
	d.scopedReady = true
	return nil
}
func scopedHostEnv() []string {
	// Do not inherit proxy/credential/PYTHONPATH/LD_PRELOAD/etc from the server.
	// Runtime dependencies are explicitly configured by the owner.
	return []string{"PATH=/usr/bin:/bin", "LANG=C.UTF-8"}
}
func (d *Downloader) MCPMediaPlatforms() []string {
	if d.scopedReady {
		return []string{"tiktok", "x", "instagram", "youtube", "bilibili"}
	}
	return []string{"tiktok"}
}
func (d *Downloader) scopedLimit() int64 {
	limit := scopedMaxBytes
	if n := d.cfg.CollectorMaxMediaBytes; n > 0 && n < limit {
		limit = n
	}
	if n := d.cfg.MaxUploadSizeMB; n > 0 && n < 64 {
		limit = min(limit, n<<20)
	}
	return limit
}
func scopedFailure(code int) (error, string) {
	switch code {
	case 20:
		return errors.New("scoped_media_auth_required"), cookiepool.OutcomeAuthRequired
	case 21:
		return errors.New("scoped_media_rate_limited"), cookiepool.OutcomeRateLimited
	case 22:
		return errors.New("scoped_media_risk_stop"), cookiepool.OutcomeRiskStop
	case 23:
		return errors.New("scoped_media_source_changed"), cookiepool.OutcomeSourceChanged
	case 24:
		return errors.New("scoped_media_no_supported_media"), cookiepool.OutcomeFailed
	case 25:
		return errors.New("scoped_media_size_limit"), cookiepool.OutcomeFailed
	case 28:
		return errors.New("scoped_media_timeout"), cookiepool.OutcomeFailed
	case 29:
		return errors.New("scoped_media_session_blocked"), cookiepool.OutcomeRiskStop
	case 30:
		return errors.New("scoped_media_access_denied"), cookiepool.OutcomeRiskStop
	case 26:
		return errors.New("scoped_media_extraction_failed"), cookiepool.OutcomeFailed
	default:
		return errors.New("scoped_media_isolation_unavailable"), cookiepool.OutcomeFailed
	}
}
func (d *Downloader) downloadScoped(ctx context.Context, task tasks.Task, media site.MCPMedia) (Result, error) {
	if !d.scopedReady || runtime.GOOS != "linux" {
		return Result{}, errors.New("scoped_media_isolation_unavailable")
	}
	// Do not route an untrusted caller-provided source/account to a different
	// cookie owner. Only the parsed identity, or stable manual assignment, is used.
	source := media.Account
	if source == "" {
		source = "manual-download"
	}
	limit := d.scopedLimit()
	if limit < 1024 {
		return Result{}, errors.New("scoped_media_size_limit")
	}
	timeout := 5 * time.Minute
	if n := d.cfg.CommandTimeout; n > 0 && n < timeout {
		timeout = n
	}
	if timeout < 2*time.Second {
		return Result{}, errors.New("scoped_media_timeout")
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	strategy := site.Strategy{URL: media.URL}
	lease, e := d.acquireCookieLease(ctx, strategy)
	if e != nil {
		return Result{}, errors.New("scoped_media_cookie_unavailable")
	}
	isIG := media.Platform == "instagram"
	usePool := isIG && d.cfg.InstagramPoolManifest != ""
	if usePool {
		// The Python scoped launcher acquires the legacy pool lock internally.
		// It must not bypass the new SQLite execution gate.
		return Result{}, errors.New("scoped_media_instagram_shared_pool_requires_native_adapter")
	}
	if isIG && !usePool {
		if d.instagramGate == nil || lease.Path == "" {
			return Result{}, errors.New("scoped_media_session_unavailable")
		}
		if e = d.instagramGate.acquire(ctx); e != nil {
			return Result{}, errors.New("scoped_media_session_blocked")
		}
		defer func() { _ = d.instagramGate.complete(); d.instagramGate.release() }()
	}
	report := func(outcome string) {
		if lease.CookieID != "" && d.cookiePool != nil {
			_ = d.cookiePool.Report(context.Background(), lease, outcome, 0)
		}
		if isIG && !usePool && outcome != cookiepool.OutcomeSuccess {
			_ = d.instagramGate.pause(outcome)
		}
	}
	// Scoped extraction does not inherit unbound legacy general cookies.
	proxy, e := newScopedProxy(ctx, media.Platform, limit+(16<<20))
	if e != nil {
		return Result{}, errors.New("scoped_media_proxy_unavailable")
	}
	defer proxy.close()
	dir := d.TaskTempDir(task.ID)
	if e = os.MkdirAll(dir, 0700); e != nil {
		return Result{}, errors.New("scoped_media_storage_unavailable")
	}
	stage, e := os.MkdirTemp(dir, "scoped-")
	if e != nil {
		return Result{}, errors.New("scoped_media_storage_unavailable")
	}
	complete := false
	defer func() {
		if !complete {
			os.RemoveAll(stage)
		}
	}()
	output := filepath.Join(stage, "output")
	low, high := d.cfg.InstagramRequestSleepMin, d.cfg.InstagramRequestSleepMax
	if isIG && !usePool {
		low, high = d.instagramGate.requestSleepMin, d.instagramGate.requestSleepMax
	}
	if low <= 0 {
		low = 30 * time.Second
	}
	if high < low {
		high = max(low, 60*time.Second)
	}
	args := []string{"-I", "-B", d.cfg.MCPScopedMediaLauncher, media.Platform,
		"--bwrap", d.cfg.MCPScopedMediaBwrap, "--proxy-socket", proxy.path(), "--url", media.URL,
		"--output", output, "--limit", strconv.FormatInt(limit, 10), "--timeout", strconv.Itoa(int(timeout/time.Second) - 1),
		"--sleep-min", strconv.FormatFloat(low.Seconds(), 'f', -1, 64), "--sleep-max", strconv.FormatFloat(high.Seconds(), 'f', -1, 64)}
	if usePool {
		args = append(args, "--pool", d.cfg.InstagramPoolManifest, "--source", source, "--operation", "download:"+task.ID)
	}
	if lease.Path != "" {
		args = append(args, "--cookie", lease.Path)
	}
	result, e := processrun.RunWithOptions(ctx, processrun.Options{Env: scopedHostEnv(), Dir: stage, MaxStdoutBytes: 4096, MaxStderrBytes: 4096, ResourceWeight: 20}, d.cfg.MCPScopedMediaPython, args...)
	if e != nil {
		failure, outcome := scopedFailure(result.ExitCode)
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			failure = errors.New("scoped_media_timeout")
		}
		report(outcome)
		return Result{}, failure
	}
	files, e := d.validateScopedOutput(ctx, output, limit)
	if e != nil {
		report(cookiepool.OutcomeFailed)
		return Result{}, e
	}
	report(cookiepool.OutcomeSuccess)
	complete = true
	return Result{Files: files}, nil
}
func (d *Downloader) validateScopedOutput(ctx context.Context, dir string, limit int64) ([]FileResult, error) {
	entries, e := os.ReadDir(dir)
	if e != nil || len(entries) == 0 || len(entries) > scopedMaxFiles {
		return nil, errors.New("scoped_media_no_supported_media")
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	total := int64(0)
	files := []FileResult{}
	for i, v := range entries {
		path := filepath.Join(dir, v.Name())
		info, e := os.Lstat(path)
		ext := strings.ToLower(filepath.Ext(path))
		if e != nil || !info.Mode().IsRegular() || info.Size() <= 0 || v.Name() != fmt.Sprintf("media-%03d%s", i+1, ext) {
			return nil, errors.New("scoped_media_invalid_output")
		}
		total += info.Size()
		if total > limit {
			return nil, errors.New("scoped_media_size_limit")
		}
		switch ext {
		case ".mp4":
			if e = d.validateMCPMP4(ctx, path); e != nil {
				return nil, errors.New("scoped_media_invalid_video")
			}
		case ".jpg", ".jpeg", ".png":
			if e = d.validateScopedImage(ctx, path, ext); e != nil {
				return nil, errors.New("scoped_media_invalid_image")
			}
		default:
			return nil, errors.New("scoped_media_unsupported_format")
		}
		files = append(files, FileResult{Path: path, Size: info.Size()})
	}
	return files, nil
}
