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
	downloadItem     func(context.Context, string, string, string) error
	embedHTMLFetcher func(ctx context.Context, code, route string) (string, error)
	Proxy            string
	MaxMediaBytes    int64
	Balancer         *SourceBalancer
	ResolveSource    func(ctx context.Context, source, targetURL, proxy string) ResolveResult
	EnumeratePosts   func(ctx context.Context, username string, limit int) ([]PostSummary, error)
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
		res := c.ResolveSource(ctx, source, targetURL, c.Proxy)
		if res.Source == "" {
			res.Source = source
		}
		return res
	}
	var res ResolveResult
	switch source {
	case SourceInstavideodl:
		return resolveInstavideodl(ctx, targetURL, c.Proxy)
	case SourceSaveclip:
		res = resolveSaveclip(ctx, targetURL, c.Proxy)
	case SourceSnapinsta:
		res = resolveSnapinsta(ctx, targetURL, c.Proxy)
	case SourceIndown:
		res = resolveIndown(ctx, targetURL, c.Proxy)
	default:
		return ResolveResult{Source: source, Status: "error", Mode: "none", Error: errUnsupportedSource.Error()}
	}
	if res.Source == "" {
		res.Source = source
	}
	return res
}

func (c *Client) orderedSources(info TargetInfo) []string {
	var base []string
	if c.Balancer != nil {
		base = c.Balancer.NextOrder(true)
	} else {
		base = append([]string(nil), DefaultSources...)
	}
	if info.Kind == KindStoryFull || info.Kind == KindStoryItem || info.Kind == KindHighlight {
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

// StoryLookupError contains only fixed provider names and outcome codes.
type StoryLookupError struct{ detail string }

func (e *StoryLookupError) Error() string { return "Instagram Story status unconfirmed: " + e.detail }

func storyOutcome(source string, res ResolveResult) string {
	switch source {
	case SourceSnapinsta, SourceIndown, SourceSaveclip, SourceInstavideodl:
	default:
		source = "other"
	}
	s := strings.ToLower(res.Error)
	reason := "unavailable"
	switch {
	case res.Status == "empty":
		reason = "unconfirmed"
	case strings.Contains(s, "timeout"), strings.Contains(s, "timed out"), strings.Contains(s, "deadline exceeded"):
		reason = "timeout"
	case strings.Contains(s, "different instagram user"):
		reason = "owner_mismatch"
	case strings.Contains(s, "post or unverifiable"):
		reason = "not_story"
	case strings.Contains(s, "http 403"):
		reason = "denied"
	}
	return source + "=" + reason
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
	storyLimited := false

	for _, source := range sources {
		res := c.callSource(ctx, source, target)
		if res.Source == "" {
			res.Source = source
		}
		res = prepareResolvedResult(info, res)
		if res.Status == "ok" && len(res.Items) > 0 {
			if c.Balancer != nil {
				c.Balancer.RecordSuccess(source)
			}
			return res, nil
		}
		if info.Kind == KindStoryFull && res.Status == "rate_limited" {
			storyLimited = true
			continue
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
		if info.Kind == KindStoryFull {
			if len(errs) < 4 {
				errs = append(errs, storyOutcome(source, res))
			}
			continue
		}
		errs = append(errs, fmt.Sprintf("%s: %s", source, res.Error))
	}

	if info.Kind == KindStoryFull && storyEmptyConfirmed {
		return ResolveResult{Status: "empty", Mode: "direct", VerifiedEmpty: true, Error: "no active public stories"}, nil
	}
	if storyLimited {
		return ResolveResult{}, ErrPublicStoryRateLimited
	}
	if info.Kind == KindStoryFull {
		return ResolveResult{}, &StoryLookupError{detail: strings.Join(errs, ",")}
	}
	return ResolveResult{}, fmt.Errorf("all instagram sources failed: %s", strings.Join(errs, "; "))
}

// DownloadToDir resolves and downloads all media items directly into outputDir
// as flat, sequentially numbered files (01.jpg, 02.mp4, ...) with no .txt/.json
// or nested directories. It keeps the original signature for callers that only
// need files; new callers should use DownloadWithMetadata for structured data.
func (c *Client) DownloadToDir(ctx context.Context, rawURL, outputDir string) ([]string, int, error) {
	res, err := c.download(ctx, rawURL, outputDir, false)
	if err != nil {
		return nil, 0, err
	}
	return res.Files, res.Expected, nil
}

// DownloadWithMetadata resolves and downloads media into outputDir and returns
// structured metadata (owner, caption/title, publish time) with the files.
func (c *Client) DownloadWithMetadata(ctx context.Context, rawURL, outputDir string) (DownloadResult, error) {
	return c.download(ctx, rawURL, outputDir, true)
}

func (c *Client) download(ctx context.Context, rawURL, outputDir string, withMetadata bool) (DownloadResult, error) {
	target := strings.TrimSpace(rawURL)
	if target == "" {
		return DownloadResult{}, errors.New("instagram url is empty")
	}
	if err := os.MkdirAll(outputDir, 0o755); err != nil {
		return DownloadResult{}, fmt.Errorf("create instagram output dir: %w", err)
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
			return DownloadResult{}, err
		}
		res := c.callSource(ctx, source, target)
		if res.Source == "" {
			res.Source = source
		}
		res = prepareResolvedResult(info, res)
		if res.Status != "ok" || len(res.Items) == 0 {
			if c.Balancer != nil && !(info.Kind == KindStoryFull && res.Status == "empty") {
				c.Balancer.RecordFailure(source)
			}
			if info.Kind == KindStoryFull {
				if len(errs) < 4 {
					errs = append(errs, storyOutcome(source, res))
				}
				continue
			}
			errs = append(errs, fmt.Sprintf("%s: %s", source, res.Error))
			continue
		}

		expected := len(res.Items)
		if expected > 20 {
			errs = append(errs, fmt.Sprintf("%s: resolver returned too many items", source))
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
			out := DownloadResult{
				Files: downloaded, Expected: expected, Source: res.Source,
				Info: info, Items: res.Items,
			}
			if withMetadata {
				c.populateDownloadMetadata(ctx, &out, target, res)
			}
			return out, nil
		}
		for _, dst := range downloaded {
			if err := os.Remove(dst); err != nil {
				return DownloadResult{}, errors.New("cannot clear incomplete Instagram media")
			}
		}
		if c.Balancer != nil {
			c.Balancer.RecordFailure(source)
		}
	}

	return DownloadResult{}, fmt.Errorf("instagram native download incomplete or failed: %s", strings.Join(errs, "; "))
}

func (c *Client) populateDownloadMetadata(ctx context.Context, out *DownloadResult, target string, res ResolveResult) {
	if out == nil {
		return
	}
	out.IsStory = out.Info.Kind == KindStoryFull || out.Info.Kind == KindStoryItem
	username := strings.TrimPrefix(strings.TrimSpace(res.Username), "@")
	if username == "" {
		username = strings.TrimPrefix(strings.TrimSpace(out.Info.Username), "@")
	}
	caption := strings.TrimSpace(res.Caption)
	ts := res.TakenAt
	timeSource := ""
	if !out.IsStory && out.Info.Kind == KindPost {
		meta := c.FetchPostMetadata(ctx, target)
		if meta.Username != "" {
			username = strings.TrimPrefix(strings.TrimSpace(meta.Username), "@")
		}
		if meta.Caption != "" {
			caption = meta.Caption
		}
		if meta.TakenAt > 0 {
			ts = meta.TakenAt
		}
		timeSource = meta.TimeSource
	}
	mediaPK := ""
	if len(res.Items) > 0 {
		mediaPK = res.Items[0].MediaPK
		if ts <= 0 {
			ts = res.Items[0].TakenAt
		}
	}
	if out.Info.StoryID != "" {
		mediaPK = out.Info.StoryID
	}
	if ts <= 0 || timeSource == "" || timeSource == "fallback" {
		if inferred, src := InferTimestamp(ts, mediaPK, out.Info.PostCode); inferred > 0 {
			ts, timeSource = inferred, src
		}
	}
	if ts > 0 && timeSource == "" {
		timeSource = "exact"
	}
	if timeSource == "" {
		timeSource = "fallback"
	}
	out.Username = username
	out.Caption = CleanCaption(caption)
	out.TakenAt = ts
	out.TimeSource = timeSource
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
