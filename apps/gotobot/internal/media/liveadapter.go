package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"gotobot/internal/media/processrun"
)

const (
	LivePlatformYouTube   = "youtube"
	LivePlatformTikTok    = "tiktok"
	LivePlatformInstagram = "instagram"
)

// LiveStageError reports the exact phase where a live probe or capture failed
// without embedding raw cookies, tokens, or signed media URLs.
type LiveStageError struct {
	Platform string
	Stage    string
	Err      error
}

func (e *LiveStageError) Error() string {
	if e == nil {
		return ""
	}
	if e.Err == nil {
		return fmt.Sprintf("%s live %s failed", e.Platform, e.Stage)
	}
	return fmt.Sprintf("%s live %s failed: %v", e.Platform, e.Stage, e.Err)
}

func (e *LiveStageError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// LiveProbeResult is the shared outcome returned by every lightweight live
// platform adapter (YouTube Live, TikTok Live, Instagram Live).
type LiveProbeResult struct {
	Platform   string
	IsLive     bool
	LiveID     string
	Title      string
	Channel    string
	StreamURL  string
	WebpageURL string
	StartedAt  time.Time
	UsedCookie bool
	Stage      string
}

// LiveAdapter defines the minimal contract shared across live platforms.
type LiveAdapter interface {
	Platform() string
	Probe(ctx context.Context, target string) (LiveProbeResult, error)
}

// LosslessRemuxArgs returns CPU-free lossless MP4 remux arguments.
func LosslessRemuxArgs(inputPath, outputPath string) []string {
	return []string{
		"-nostdin", "-hide_banner", "-loglevel", "error", "-n",
		"-i", inputPath, "-map", "0", "-c", "copy",
		"-fflags", "+genpts", "-avoid_negative_ts", "make_zero",
		"-movflags", "+faststart", outputPath,
	}
}

// LosslessConcatArgs returns CPU-free lossless concat-to-MP4 arguments.
func LosslessConcatArgs(listPath, outputPath string) []string {
	return []string{
		"-hide_banner", "-loglevel", "error", "-nostdin", "-y",
		"-f", "concat", "-safe", "0", "-i", listPath,
		"-c", "copy",
		"-fflags", "+genpts", "-avoid_negative_ts", "make_zero",
		"-movflags", "+faststart", outputPath,
	}
}

// NormalizeLivePlatform canonicalizes user/config platform names.
func NormalizeLivePlatform(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "youtube", "yt", "youtubelive", "youtube_live", "youtube-live":
		return LivePlatformYouTube, nil
	case "tiktok", "tiktoklive", "tiktok_live", "tiktok-live":
		return LivePlatformTikTok, nil
	case "instagram", "ins", "ig", "instagramlive", "instagram_live", "instagram-live", "inslive", "ins_live":
		return LivePlatformInstagram, nil
	default:
		return "", fmt.Errorf("unsupported live platform %q", raw)
	}
}

// YTDLPLiveAdapter implements LiveAdapter on top of the existing yt-dlp binary
// with zero extra containers. Cookie fallback is strictly OFF by default.
type YTDLPLiveAdapter struct {
	TargetPlatform string
	YTDLPPath      string
	Proxy          string
	CookieFile     string
	CookieFallback bool
	Timeout        time.Duration
	Runner         CommandRunner
}

func (a YTDLPLiveAdapter) Platform() string {
	p, err := NormalizeLivePlatform(a.TargetPlatform)
	if err != nil {
		return strings.ToLower(strings.TrimSpace(a.TargetPlatform))
	}
	return p
}

// NormalizeLiveTarget converts a handle or URL into the platform's live URL.
func NormalizeLiveTarget(platform, target string) (string, error) {
	p, err := NormalizeLivePlatform(platform)
	if err != nil {
		return "", err
	}
	raw := strings.TrimSpace(target)
	if raw == "" {
		return "", &LiveStageError{Platform: p, Stage: "validate_target", Err: errors.New("target is required")}
	}
	if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
		u, parseErr := url.Parse(raw)
		if parseErr != nil || u.Hostname() == "" || u.User != nil {
			return "", &LiveStageError{Platform: p, Stage: "validate_target", Err: errors.New("invalid target URL")}
		}
		return strings.TrimRight(raw, "/"), nil
	}
	handle := strings.Trim(strings.TrimPrefix(raw, "@"), "/")
	if handle == "" || strings.ContainsAny(handle, " \t\r\n?#") {
		return "", &LiveStageError{Platform: p, Stage: "validate_target", Err: errors.New("invalid account handle")}
	}
	switch p {
	case LivePlatformYouTube:
		return "https://www.youtube.com/@" + handle + "/live", nil
	case LivePlatformTikTok:
		return "https://www.tiktok.com/@" + handle + "/live", nil
	case LivePlatformInstagram:
		return "https://www.instagram.com/" + handle + "/live/", nil
	default:
		return "", &LiveStageError{Platform: p, Stage: "validate_target", Err: errors.New("unsupported platform")}
	}
}

func (a YTDLPLiveAdapter) Probe(ctx context.Context, target string) (LiveProbeResult, error) {
	platform, err := NormalizeLivePlatform(a.TargetPlatform)
	if err != nil {
		return LiveProbeResult{}, err
	}
	if ctx == nil || strings.TrimSpace(a.YTDLPPath) == "" {
		return LiveProbeResult{}, &LiveStageError{Platform: platform, Stage: "probe", Err: errors.New("context and yt-dlp path are required")}
	}
	liveURL, err := NormalizeLiveTarget(platform, target)
	if err != nil {
		return LiveProbeResult{}, err
	}
	res, err := a.probeOnce(ctx, platform, liveURL, "")
	if err == nil || ctx.Err() != nil {
		return res, err
	}
	cookieFile := strings.TrimSpace(a.CookieFile)
	if !a.CookieFallback || cookieFile == "" || isRiskControlError(err) {
		return LiveProbeResult{}, err
	}
	if info, statErr := os.Lstat(cookieFile); statErr != nil || !info.Mode().IsRegular() {
		return LiveProbeResult{}, &LiveStageError{Platform: platform, Stage: "cookie_fallback", Err: errors.New("fallback cookie file unavailable")}
	}
	fallbackRes, fallbackErr := a.probeOnce(ctx, platform, liveURL, cookieFile)
	if fallbackErr != nil {
		return LiveProbeResult{}, &LiveStageError{Platform: platform, Stage: "cookie_fallback", Err: fallbackErr}
	}
	fallbackRes.UsedCookie = true
	return fallbackRes, nil
}

const defaultLiveUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

func platformReferer(platform string) string {
	switch platform {
	case LivePlatformYouTube:
		return "https://www.youtube.com/"
	case LivePlatformTikTok:
		return "https://www.tiktok.com/"
	case LivePlatformInstagram:
		return "https://www.instagram.com/"
	default:
		return ""
	}
}

type liveFormat struct {
	URL         string  `json:"url"`
	ManifestURL string  `json:"manifest_url"`
	Ext         string  `json:"ext"`
	Protocol    string  `json:"protocol"`
	VCodec      string  `json:"vcodec"`
	Height      int     `json:"height"`
	TBR         float64 `json:"tbr"`
}

func selectBestLiveStreamURL(topManifest, topURL string, formats []liveFormat) string {
	if s := strings.TrimSpace(topManifest); isSafeHTTPURL(s) {
		return s
	}
	if s := strings.TrimSpace(topURL); isSafeHTTPURL(s) {
		return s
	}
	bestURL := ""
	bestScore := -1.0
	for _, f := range formats {
		cand := strings.TrimSpace(f.ManifestURL)
		if cand == "" {
			cand = strings.TrimSpace(f.URL)
		}
		if !isSafeHTTPURL(cand) {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(f.VCodec), "none") {
			continue
		}
		score := float64(f.Height)*1000 + f.TBR
		proto := strings.ToLower(f.Protocol)
		if strings.Contains(proto, "m3u8") || strings.Contains(strings.ToLower(cand), ".m3u8") {
			score += 100
		} else if strings.EqualFold(f.Ext, "flv") || strings.Contains(strings.ToLower(cand), ".flv") {
			score += 50
		}
		if score > bestScore {
			bestScore = score
			bestURL = cand
		}
	}
	return bestURL
}

func isOfflineStderr(stderr string) bool {
	s := strings.ToLower(stderr)
	for _, marker := range []string{"is offline", "not live", "not currently live", "stream offline", "live has ended", "live event will begin", "premieres in"} {
		if strings.Contains(s, marker) {
			return true
		}
	}
	return false
}

func isRiskControlStderr(stderr string) bool {
	s := strings.ToLower(stderr)
	for _, marker := range []string{"http error 429", "too many requests", "please wait a few minutes", "challenge_required", "checkpoint_required"} {
		if strings.Contains(s, marker) {
			return true
		}
	}
	return false
}

func isRiskControlError(err error) bool {
	var se *LiveStageError
	if errors.As(err, &se) && se.Stage == "rate_limited" {
		return true
	}
	return false
}

func (a YTDLPLiveAdapter) probeOnce(ctx context.Context, platform, liveURL, cookieFile string) (LiveProbeResult, error) {
	timeout := a.Timeout
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	args := []string{
		"--ignore-config", "--dump-single-json", "--skip-download",
		"--no-playlist", "--no-warnings", "--socket-timeout", "20",
		"--user-agent", defaultLiveUserAgent,
	}
	if ref := platformReferer(platform); ref != "" {
		args = append(args, "--referer", ref)
	}
	if proxy := strings.TrimSpace(a.Proxy); proxy != "" {
		args = append(args, "--proxy", proxy)
	}
	if cookieFile != "" {
		args = append(args, "--cookies", cookieFile)
	}
	args = append(args, "--", liveURL)

	runner := a.Runner
	if runner == nil {
		runner = processrun.RunWithOptions
	}
	stage := "probe_no_cookie"
	if cookieFile != "" {
		stage = "probe_cookie"
	}
	out, err := runner(probeCtx, processrun.Options{MaxStdoutBytes: 2 * 1024 * 1024, MaxStderrBytes: 16 * 1024}, a.YTDLPPath, args...)
	if err != nil || out.ExitCode != 0 {
		if isOfflineStderr(out.Stderr) {
			return LiveProbeResult{Platform: platform, IsLive: false, WebpageURL: liveURL, Stage: "offline"}, nil
		}
		if isRiskControlStderr(out.Stderr) {
			return LiveProbeResult{}, &LiveStageError{Platform: platform, Stage: "rate_limited", Err: errors.New("upstream rate limit or challenge detected; cookie fallback skipped")}
		}
		return LiveProbeResult{}, &LiveStageError{Platform: platform, Stage: stage, Err: errors.New("yt-dlp probe returned non-zero exit")}
	}
	var raw struct {
		ID               string       `json:"id"`
		WebpageURL       string       `json:"webpage_url"`
		URL              string       `json:"url"`
		ManifestURL      string       `json:"manifest_url"`
		Formats          []liveFormat `json:"formats"`
		Title            string       `json:"title"`
		Channel          string       `json:"channel"`
		Uploader         string       `json:"uploader"`
		IsLive           bool         `json:"is_live"`
		LiveStatus       string       `json:"live_status"`
		ReleaseTimestamp float64      `json:"release_timestamp"`
		Timestamp        float64      `json:"timestamp"`
	}
	if decErr := json.Unmarshal([]byte(out.Stdout), &raw); decErr != nil {
		return LiveProbeResult{}, &LiveStageError{Platform: platform, Stage: "decode", Err: errors.New("invalid JSON metadata from yt-dlp")}
	}
	status := strings.ToLower(strings.TrimSpace(raw.LiveStatus))
	switch status {
	case "is_upcoming", "was_live", "post_live", "not_live":
		return LiveProbeResult{Platform: platform, IsLive: false, WebpageURL: liveURL, Stage: "skip_" + status}, nil
	}
	isLive := raw.IsLive || status == "is_live"
	if !isLive {
		return LiveProbeResult{Platform: platform, IsLive: false, WebpageURL: liveURL, Stage: stage}, nil
	}
	streamURL := selectBestLiveStreamURL(raw.ManifestURL, raw.URL, raw.Formats)
	if !isSafeHTTPURL(streamURL) {
		return LiveProbeResult{}, &LiveStageError{Platform: platform, Stage: "resolve_stream_url", Err: errors.New("live entry contains no valid HTTP(S) stream URL")}
	}
	var startedAt time.Time
	for _, ts := range []float64{raw.ReleaseTimestamp, raw.Timestamp} {
		if ts > 0 {
			startedAt = time.Unix(int64(ts), 0).UTC()
			break
		}
	}
	pageURL := strings.TrimSpace(raw.WebpageURL)
	if pageURL == "" {
		pageURL = liveURL
	}
	channel := strings.TrimSpace(raw.Channel)
	if channel == "" {
		channel = strings.TrimSpace(raw.Uploader)
	}
	return LiveProbeResult{
		Platform: platform, IsLive: true, LiveID: strings.TrimSpace(raw.ID),
		Title: strings.TrimSpace(raw.Title), Channel: channel,
		StreamURL: streamURL, WebpageURL: pageURL, StartedAt: startedAt, Stage: stage,
	}, nil
}

func isSafeHTTPURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && u.Hostname() != "" && u.User == nil && (u.Scheme == "http" || u.Scheme == "https")
}
