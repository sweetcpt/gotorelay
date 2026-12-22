package instagram

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const defaultMaxMediaBytes int64 = 256 * 1024 * 1024

// Client is the pure-Go, cookie-free Instagram resolver and downloader shared
// by manual TG Bot downloads and scheduled Instagram polling.
type Client struct {
	downloadItem   func(context.Context, string, string, string) error
	Proxy          string
	MaxMediaBytes  int64
	Balancer       *SourceBalancer
	ResolveSource  func(ctx context.Context, source, targetURL, proxy string) ResolveResult
	EnumeratePosts func(ctx context.Context, username string, limit int) ([]PostSummary, error)
}

func NewClient(proxy string, maxMediaBytes int64) *Client {
	if maxMediaBytes <= 0 {
		maxMediaBytes = defaultMaxMediaBytes
	}
	return &Client{
		Proxy:         strings.TrimSpace(proxy),
		MaxMediaBytes: maxMediaBytes,
		Balancer:      NewSourceBalancer(DefaultSources, 2),
	}
}

func (c *Client) callSource(ctx context.Context, source, targetURL string) ResolveResult {
	if c.ResolveSource != nil {
		return c.ResolveSource(ctx, source, targetURL, c.Proxy)
	}
	switch source {
	case SourceInstavideodl:
		return resolveInstavideodl(ctx, targetURL, c.Proxy)
	case SourceSaveclip:
		return resolveSaveclip(ctx, targetURL, c.Proxy)
	case SourceSnapinsta:
		return resolveSnapinsta(ctx, targetURL, c.Proxy)
	case SourceIndown:
		return resolveIndown(ctx, targetURL, c.Proxy)
	default:
		return ResolveResult{Source: source, Status: "error", Mode: "none", Error: errUnsupportedSource.Error()}
	}
}

func (c *Client) orderedSources(info TargetInfo) []string {
	var base []string
	if c.Balancer != nil {
		base = c.Balancer.NextOrder(true)
	} else {
		base = append([]string(nil), DefaultSources...)
	}
	if info.Kind == KindStoryFull {
		var pri []string
		for _, p := range StoryPrioritySources {
			for _, s := range base {
				if s == p {
					pri = append(pri, p)
					break
				}
			}
		}
		if len(pri) > 0 {
			return pri
		}
	}
	if info.Kind == KindStoryItem || info.Kind == KindHighlight {
		inPri := make(map[string]bool, len(StoryPrioritySources))
		var pri, rest []string
		for _, p := range StoryPrioritySources {
			inPri[p] = true
			for _, s := range base {
				if s == p {
					pri = append(pri, p)
					break
				}
			}
		}
		for _, s := range base {
			if !inPri[s] {
				rest = append(rest, s)
			}
		}
		return append(pri, rest...)
	}
	return base
}

// Resolve resolves any supported public Instagram URL (post, reel, carousel,
// story, highlight, or share link) across the 4 pure-HTTP sources without cookies.
func (c *Client) Resolve(ctx context.Context, rawURL string) (ResolveResult, error) {
	target := strings.TrimSpace(rawURL)
	if target == "" {
		return ResolveResult{}, errors.New("instagram url is empty")
	}
	info := ClassifyTarget(target)
	if info.Kind == KindShare {
		expanded, err := ResolveShareURL(ctx, target, c.Proxy)
		if err == nil && expanded != "" && expanded != target {
			target = expanded
			info = ClassifyTarget(target)
		}
	}
	target = NormalizeURL(target)
	info = ClassifyTarget(target)

	sources := c.orderedSources(info)
	var errs []string
	storyEmptyConfirmed := false

	for _, source := range sources {
		res := c.callSource(ctx, source, target)
		if info.Kind == KindStoryItem && info.StoryID != "" {
			res = FilterStoryResult(res, info.StoryID)
		}
		if res.Status == "ok" && len(res.Items) > 0 {
			if c.Balancer != nil {
				c.Balancer.RecordSuccess(source)
			}
			return res, nil
		}
		if info.Kind == KindStoryFull && res.Status == "empty" {
			if res.VerifiedEmpty {
				storyEmptyConfirmed = true
				continue
			}
		}
		if c.Balancer != nil {
			c.Balancer.RecordFailure(source)
		}
		errs = append(errs, fmt.Sprintf("%s: %s", source, res.Error))
	}

	if info.Kind == KindStoryFull && storyEmptyConfirmed {
		return ResolveResult{Status: "empty", Mode: "direct", VerifiedEmpty: true, Error: "no active public stories"}, nil
	}
	return ResolveResult{}, fmt.Errorf("all instagram sources failed: %s", strings.Join(errs, "; "))
}

// DownloadToDir resolves and downloads all media items directly into outputDir
// as flat, sequentially numbered files (01.jpg, 02.mp4, ...) with no .txt/.json
// or nested directories. It enforces carousel completeness: every resolved item
// must be downloaded and non-empty, switching to the next source if a source
// fails mid-carousel.
func (c *Client) DownloadToDir(ctx context.Context, rawURL, outputDir string) ([]string, int, error) {
	target := strings.TrimSpace(rawURL)
	if target == "" {
		return nil, 0, errors.New("instagram url is empty")
	}
	if err := os.MkdirAll(outputDir, 0o755); err != nil {
		return nil, 0, fmt.Errorf("create instagram output dir: %w", err)
	}

	info := ClassifyTarget(target)
	if info.Kind == KindShare {
		expanded, err := ResolveShareURL(ctx, target, c.Proxy)
		if err == nil && expanded != "" && expanded != target {
			target = expanded
		}
	}
	target = NormalizeURL(target)
	info = ClassifyTarget(target)

	sources := c.orderedSources(info)
	var errs []string

	fetch := c.downloadFile
	if c.downloadItem != nil {
		fetch = c.downloadItem
	}
	for _, source := range sources {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		res := c.callSource(ctx, source, target)
		if info.Kind == KindStoryItem && info.StoryID != "" {
			res = FilterStoryResult(res, info.StoryID)
		}
		if res.Status != "ok" || len(res.Items) == 0 {
			if c.Balancer != nil && !(info.Kind == KindStoryFull && res.Status == "empty") {
				c.Balancer.RecordFailure(source)
			}
			errs = append(errs, fmt.Sprintf("%s: %s", source, res.Error))
			continue
		}

		expected := len(res.Items)
		if expected > 20 {
			continue
		}
		downloaded := make([]string, 0, expected)
		sourceFailed := false
		referer := SourceReferers[source]

		for idx, item := range res.Items {
			ext := ".jpg"
			if item.Kind == "video" {
				ext = ".mp4"
			}
			dest := filepath.Join(outputDir, fmt.Sprintf("%02d%s", idx+1, ext))
			if st, err := os.Stat(dest); err == nil && st.Mode().IsRegular() && st.Size() > 0 {
				downloaded = append(downloaded, dest)
				continue
			}
			if err := fetch(ctx, item.URL, dest, referer); err != nil {
				sourceFailed = true
				errs = append(errs, fmt.Sprintf("%s item %d/%d: %v", source, idx+1, expected, err))
				continue
			}
			downloaded = append(downloaded, dest)
		}

		if !sourceFailed && len(downloaded) == expected {
			if c.Balancer != nil {
				c.Balancer.RecordSuccess(source)
			}
			return downloaded, expected, nil
		}
		for _, dst := range downloaded {
			if err := os.Remove(dst); err != nil {
				return nil, 0, errors.New("cannot clear incomplete Instagram media")
			}
		}
		if c.Balancer != nil {
			c.Balancer.RecordFailure(source)
		}
	}

	return nil, 0, fmt.Errorf("instagram native download incomplete or failed: %s", strings.Join(errs, "; "))
}

func (c *Client) downloadFile(ctx context.Context, mediaURL, dest, referer string) error {
	var lastErr error
	for _, att := range proxyAttempts(c.Proxy) {
		client, err := newHTTPClient(att.proxy, 90*time.Second, false)
		if err != nil {
			lastErr = err
			continue
		}
		u, err := url.Parse(mediaURL)
		if err != nil || !approvedPublicURL(u) {
			return errors.New("Instagram media destination is not approved")
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, mediaURL, nil)
		if err != nil {
			lastErr = err
			continue
		}
		applyDefaultHeaders(req)
		if referer != "" {
			req.Header.Set("Referer", referer)
		}
		resp, err := client.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			lastErr = errors.New("Instagram media request failed")
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			_ = resp.Body.Close()
			lastErr = fmt.Errorf("HTTP %d", resp.StatusCode)
			continue
		}
		tmp := dest + ".part"
		f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
		if err != nil {
			_ = resp.Body.Close()
			return err
		}
		limit := c.MaxMediaBytes
		if limit <= 0 {
			limit = defaultMaxMediaBytes
		}
		buf := bufio.NewReader(resp.Body)
		head, _ := buf.Peek(512)
		mime := http.DetectContentType(head)
		var n int64
		var copyErr error
		if (strings.HasSuffix(dest, ".jpg") && !strings.HasPrefix(mime, "image/")) || (strings.HasSuffix(dest, ".mp4") && mime != "video/mp4") {
			copyErr = errors.New("Instagram response did not contain the expected media type")
		} else {
			n, copyErr = io.Copy(f, io.LimitReader(buf, limit+1))
		}
		closeErr := f.Close()
		_ = resp.Body.Close()
		if copyErr != nil || closeErr != nil || n <= 0 || n > limit {
			_ = os.Remove(tmp)
			if copyErr != nil {
				lastErr = copyErr
			} else if closeErr != nil {
				lastErr = closeErr
			} else if n > limit {
				lastErr = fmt.Errorf("media exceeds max size %d bytes", limit)
			} else {
				lastErr = errors.New("empty media response")
			}
			continue
		}
		if err := os.Rename(tmp, dest); err != nil {
			_ = os.Remove(tmp)
			return err
		}
		return nil
	}
	return lastErr
}

// EnumerateProfilePosts delegates to the logged-out GraphQL enumerator.
func (c *Client) EnumerateProfilePosts(ctx context.Context, username string, limit int) ([]PostSummary, error) {
	if c.EnumeratePosts != nil {
		return c.EnumeratePosts(ctx, username, limit)
	}
	return EnumerateProfilePosts(ctx, username, limit, c.Proxy)
}
