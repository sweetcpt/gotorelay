package missav

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"gotobot/internal/media/processrun"
)

type Options struct {
	URL               string
	BrowserScriptPath string
	BrowserRunner     string
	CookiesPath       string
	Timeout           time.Duration
}

type CaptureResult struct {
	URL       string            `json:"url,omitempty"`
	PageURL   string            `json:"page_url,omitempty"`
	M3U8URL   string            `json:"m3u8_url,omitempty"`
	Title     string            `json:"title,omitempty"`
	Referer   string            `json:"referer,omitempty"`
	UserAgent string            `json:"user_agent,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
}

func Resolve(ctx context.Context, opts Options) (CaptureResult, error) {
	if strings.TrimSpace(opts.URL) == "" {
		return CaptureResult{}, errors.New("url is required")
	}
	if opts.Timeout <= 0 {
		opts.Timeout = 30 * time.Minute
	}
	if strings.TrimSpace(opts.BrowserRunner) == "" {
		opts.BrowserRunner = "node"
	}

	ctx, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()

	if strings.TrimSpace(opts.BrowserScriptPath) != "" {
		args := []string{opts.BrowserScriptPath, "--url", opts.URL}
		if strings.TrimSpace(opts.CookiesPath) != "" {
			args = append(args, "--cookies", opts.CookiesPath)
		}
		stdout, stderr, err := runCommand(ctx, opts.BrowserRunner, args...)
		if err != nil {
			return CaptureResult{}, wrapCaptureError("missav browser capture failed", stdout, stderr, err)
		}
		result, err := parseCaptureResult(stdout)
		if err != nil {
			return CaptureResult{}, fmt.Errorf("missav browser capture returned invalid json: %w", err)
		}
		if strings.TrimSpace(result.M3U8URL) == "" {
			return CaptureResult{}, errors.New("missav browser capture did not return m3u8_url")
		}
		if strings.TrimSpace(result.URL) == "" {
			result.URL = opts.URL
		}
		if strings.TrimSpace(result.PageURL) == "" {
			result.PageURL = opts.URL
		}
		if result.Headers == nil {
			result.Headers = make(map[string]string)
		}
		if strings.TrimSpace(result.Referer) == "" {
			result.Referer = result.PageURL
		}
		return result, nil
	}

	if direct := strings.TrimSpace(os.Getenv("MISSAV_M3U8_URL")); direct != "" {
		result := CaptureResult{
			URL:       opts.URL,
			PageURL:   opts.URL,
			M3U8URL:   direct,
			Title:     os.Getenv("MISSAV_TITLE"),
			Referer:   os.Getenv("MISSAV_REFERER"),
			UserAgent: os.Getenv("MISSAV_USER_AGENT"),
		}
		if result.Referer == "" {
			result.Referer = opts.URL
		}
		if result.UserAgent != "" {
			result.Headers = map[string]string{"User-Agent": result.UserAgent}
		}
		return result, nil
	}

	if strings.HasSuffix(strings.ToLower(opts.URL), ".m3u8") {
		return CaptureResult{
			URL:     opts.URL,
			PageURL: opts.URL,
			M3U8URL: opts.URL,
			Referer: opts.URL,
		}, nil
	}

	return CaptureResult{}, errors.New("missav browser script is not configured and no fallback m3u8 was provided")
}

func parseCaptureResult(raw string) (CaptureResult, error) {
	var result CaptureResult
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &result); err != nil {
		return CaptureResult{}, err
	}
	return result, nil
}

func wrapCaptureError(prefix, _, _ string, err error) error {
	// Browser helpers may print signed m3u8 URLs, cookie paths, request headers,
	// and an absolute executable path. Keep all of that out of returned errors.
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%s: timed out", prefix)
	}
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("%s: canceled", prefix)
	}
	return errors.New(prefix)
}

func runCommand(ctx context.Context, name string, args ...string) (stdout string, stderr string, err error) {
	result, err := processrun.RunWithOptions(ctx, processrun.Options{
		MaxStdoutBytes: processrun.DefaultMaxOutputBytes,
		MaxStderrBytes: processrun.DefaultMaxOutputBytes,
	}, name, args...)
	return result.Stdout, result.Stderr, err
}
