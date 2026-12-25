package youtube

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strings"
	"time"

	"gotobot/internal/media/processrun"
)

const maxLiveProbeOutput = 2 * 1024 * 1024

var youtubeVideoIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{6,32}$`)

type LiveEntry struct {
	ID        string
	URL       string
	Title     string
	Channel   string
	StartedAt time.Time
}

type LiveProbe interface {
	CurrentLive(context.Context, string) (*LiveEntry, error)
}

type LiveCommandRunner func(context.Context, string, []string, time.Duration) (string, error)

type YTDLPLiveProbe struct {
	Path           string
	CookieFile     string
	CookieFallback bool
	Timeout        time.Duration
	Runner         LiveCommandRunner
}

func (p YTDLPLiveProbe) CurrentLive(ctx context.Context, targetURL string) (*LiveEntry, error) {
	targetURL = strings.TrimSpace(targetURL)
	if ctx == nil || !isPublicYouTubeChannelURL(targetURL) {
		return nil, errors.New("invalid YouTube live probe target")
	}
	path := strings.TrimSpace(p.Path)
	if path == "" {
		return nil, errors.New("yt-dlp path is required")
	}
	timeout := p.Timeout
	if timeout <= 0 {
		timeout = 90 * time.Second
	}
	baseArgs := []string{"--ignore-config", "--dump-single-json", "--skip-download", "--no-playlist", "--socket-timeout", "20", "--no-warnings"}
	target := youtubeLiveURL(targetURL)
	runner := p.Runner
	if runner == nil {
		runner = runLiveCommand
	}
	output, err := runner(ctx, path, append(append([]string{}, baseArgs...), "--", target), timeout)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		cookieFile := strings.TrimSpace(p.CookieFile)
		if !p.CookieFallback || cookieFile == "" {
			return nil, errors.New("yt-dlp live probe failed (stage=probe_no_cookie)")
		}
		withCookie := append(append([]string{}, baseArgs...), "--cookies", cookieFile, "--", target)
		output, err = runner(ctx, path, withCookie, timeout)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, errors.New("yt-dlp live probe failed (stage=probe_cookie_fallback)")
		}
	}
	var raw struct {
		ID          string  `json:"id"`
		WebpageURL  string  `json:"webpage_url"`
		OriginalURL string  `json:"original_url"`
		Title       string  `json:"title"`
		Channel     string  `json:"channel"`
		Uploader    string  `json:"uploader"`
		IsLive      bool    `json:"is_live"`
		LiveStatus  string  `json:"live_status"`
		ReleaseTime float64 `json:"release_timestamp"`
		Timestamp   float64 `json:"timestamp"`
		ReleaseDate string  `json:"release_date"`
		UploadDate  string  `json:"upload_date"`
	}
	if err := json.Unmarshal([]byte(output), &raw); err != nil {
		return nil, errors.New("decode yt-dlp live response")
	}
	if !raw.IsLive && raw.LiveStatus != "is_live" {
		return nil, nil
	}
	id := strings.TrimSpace(raw.ID)
	if !youtubeVideoIDPattern.MatchString(id) {
		return nil, errors.New("yt-dlp live response has no valid video ID")
	}
	pageURL := strings.TrimSpace(raw.WebpageURL)
	if pageURL == "" {
		pageURL = strings.TrimSpace(raw.OriginalURL)
	}
	if !isPublicYouTubeVideoURL(pageURL) {
		return nil, errors.New("yt-dlp live response has no public video URL")
	}
	startedAt := time.Time{}
	for _, stamp := range []float64{raw.ReleaseTime, raw.Timestamp} {
		if stamp > 0 {
			startedAt = time.Unix(int64(stamp), 0).UTC()
			break
		}
	}
	if startedAt.IsZero() {
		date := raw.ReleaseDate
		if date == "" {
			date = raw.UploadDate
		}
		if parsed, parseErr := time.Parse("20060102", date); parseErr == nil {
			startedAt = parsed.UTC()
		}
	}
	return &LiveEntry{ID: id, URL: pageURL, Title: strings.TrimSpace(raw.Title), Channel: firstNonEmpty(raw.Channel, raw.Uploader), StartedAt: startedAt}, nil
}

func runLiveCommand(ctx context.Context, path string, args []string, timeout time.Duration) (string, error) {
	commandCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	result, err := processrun.RunWithOptions(commandCtx, processrun.Options{MaxStdoutBytes: maxLiveProbeOutput, MaxStderrBytes: 16 * 1024}, path, args...)
	if err != nil || result.ExitCode != 0 || len(result.Stdout) >= maxLiveProbeOutput {
		return "", errors.New("yt-dlp live probe failed")
	}
	return result.Stdout, nil
}

func youtubeLiveURL(channelURL string) string {
	return strings.TrimRight(channelURL, "/") + "/live"
}

func isPublicYouTubeChannelURL(raw string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed == nil || parsed.Scheme != "https" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return false
	}
	switch strings.ToLower(parsed.Hostname()) {
	case "youtube.com", "www.youtube.com", "m.youtube.com":
	default:
		return false
	}
	path := strings.Trim(strings.TrimSpace(parsed.Path), "/")
	if path == "" || strings.Contains(path, "//") {
		return false
	}
	parts := strings.Split(path, "/")
	switch {
	case len(parts) == 1 && strings.HasPrefix(parts[0], "@") && len(parts[0]) > 1:
		return true
	case len(parts) == 2 && (parts[0] == "channel" || parts[0] == "c" || parts[0] == "user") && parts[1] != "":
		return true
	default:
		return false
	}
}

func isPublicYouTubeVideoURL(raw string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed == nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.User != nil {
		return false
	}
	switch strings.ToLower(parsed.Hostname()) {
	case "youtube.com", "www.youtube.com", "m.youtube.com", "youtu.be":
		return true
	default:
		return false
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}
