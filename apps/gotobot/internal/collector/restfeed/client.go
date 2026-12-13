// Package restfeed provides the bounded JSON HTTP transport shared by APIs
// that return source records directly. It never exposes request credentials in
// errors and has no global client or limiter.
package restfeed

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"gotobot/internal/collector"
)

type Config struct {
	BaseURL     string
	HTTPClient  *http.Client
	Headers     map[string]string
	BearerToken string
	MinInterval time.Duration
	MaxResponse int64
	MaxRequests int
	Now         func() time.Time
}

type Client struct {
	baseURL     string
	httpClient  *http.Client
	headers     map[string]string
	bearerToken string
	maxResponse int64
	limiter     limiter
}

func NewClient(cfg Config) (*Client, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	parsed, err := url.Parse(base)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return nil, errors.New("REST source base URL must be absolute HTTP(S)")
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 30 * time.Second}
	}
	if cfg.MaxResponse <= 0 {
		cfg.MaxResponse = 4 * 1024 * 1024
	}
	if cfg.MaxRequests <= 0 {
		cfg.MaxRequests = 60
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	headers := map[string]string{}
	for key, value := range cfg.Headers {
		headers[key] = value
	}
	return &Client{baseURL: base, httpClient: cfg.HTTPClient, headers: headers, bearerToken: strings.TrimSpace(cfg.BearerToken), maxResponse: cfg.MaxResponse, limiter: limiter{minInterval: cfg.MinInterval, maxRequests: cfg.MaxRequests, now: cfg.Now}}, nil
}

func (c *Client) BeginRun() {
	if c != nil {
		c.limiter.reset()
	}
}

func (c *Client) GetJSON(ctx context.Context, path string, query url.Values, destination any) error {
	if c == nil {
		return errors.New("REST source client is not configured")
	}
	if !strings.HasPrefix(path, "/") {
		return errors.New("REST source path must start with '/'")
	}
	if err := c.limiter.wait(ctx); err != nil {
		return &collectors.CollectorError{StatusCode: 0, Err: err}
	}
	requestURL := c.baseURL + path
	if len(query) > 0 {
		requestURL += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL, nil)
	if err != nil {
		return errors.New("build REST source request")
	}
	for key, value := range c.headers {
		req.Header.Set(key, value)
	}
	if c.bearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+c.bearerToken)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return &collectors.CollectorError{StatusCode: 0, Err: errors.New("REST source request failed")}
	}
	data, readErr := io.ReadAll(io.LimitReader(resp.Body, c.maxResponse+1))
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &collectors.CollectorError{StatusCode: resp.StatusCode, RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After"), c.limiter.now()), Err: fmt.Errorf("REST source returned HTTP %d", resp.StatusCode)}
	}
	if readErr != nil || int64(len(data)) > c.maxResponse {
		return errors.New("read REST source response")
	}
	if destination == nil || len(strings.TrimSpace(string(data))) == 0 {
		return nil
	}
	if err := json.Unmarshal(data, destination); err != nil {
		return errors.New("decode REST source response")
	}
	return nil
}

type limiter struct {
	mu          sync.Mutex
	minInterval time.Duration
	maxRequests int
	now         func() time.Time
	last        time.Time
	used        int
}

func (l *limiter) reset() {
	l.mu.Lock()
	l.used = 0
	l.mu.Unlock()
}

func (l *limiter) wait(ctx context.Context) error {
	l.mu.Lock()
	if l.maxRequests > 0 && l.used >= l.maxRequests {
		l.mu.Unlock()
		return errors.New("REST source request limit reached")
	}
	now := l.now()
	delay := time.Duration(0)
	if !l.last.IsZero() && l.minInterval > 0 {
		delay = l.last.Add(l.minInterval).Sub(now)
		if delay < 0 {
			delay = 0
		}
	}
	l.used++
	l.last = now.Add(delay)
	l.mu.Unlock()
	if delay <= 0 {
		return nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func parseRetryAfter(raw string, now time.Time) time.Duration {
	raw = strings.TrimSpace(raw)
	if seconds, err := strconv.Atoi(raw); err == nil && seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	if when, err := http.ParseTime(raw); err == nil && when.After(now) {
		return when.Sub(now)
	}
	return 0
}
