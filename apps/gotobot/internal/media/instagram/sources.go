package instagram

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/html"
)

const (
	SourceInstavideodl = "instavideodl"
	SourceSaveclip     = "saveclip"
	SourceSnapinsta    = "snapinsta"
	SourceIndown       = "indown"
)

var (
	DefaultSources = []string{SourceInstavideodl, SourceSaveclip, SourceSnapinsta, SourceIndown}
	// StoryPrioritySources lists the sources that can prove a real active Story:
	// they resolve an actual /stories/ URL and tag StoryScopeStory. Full-page
	// Story targets try these first and then fall back to the generic resolvers,
	// instead of being locked to instavideodl/saveclip which only ever return
	// post_or_unknown feed media for a Story URL (rejected by story validation).
	StoryPrioritySources = []string{SourceSnapinsta, SourceIndown}
	SourceReferers       = map[string]string{
		SourceInstavideodl: "https://instavideodl.com/",
		SourceSaveclip:     "https://saveclip.app/",
		SourceSnapinsta:    "https://snapinsta.com.br/",
		SourceIndown:       "https://indown.io/",
	}
)

const (
	defaultUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	maxBodyBytes     = 8 * 1024 * 1024
)

// SourceBalancer provides thread-safe round-robin dispatch across the 4 pure-HTTP
// sources with automatic failure deprioritization.
type SourceBalancer struct {
	mu            sync.Mutex
	sources       []string
	failures      map[string]int
	failThreshold int
	cursor        int
}

func NewSourceBalancer(sources []string, failThreshold int) *SourceBalancer {
	if len(sources) == 0 {
		sources = DefaultSources
	}
	if failThreshold <= 0 {
		failThreshold = 2
	}
	sCopy := append([]string(nil), sources...)
	fails := make(map[string]int, len(sCopy))
	for _, s := range sCopy {
		fails[s] = 0
	}
	return &SourceBalancer{
		sources:       sCopy,
		failures:      fails,
		failThreshold: failThreshold,
	}
}

func (b *SourceBalancer) NextOrder(rotate bool) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var healthy, degraded []string
	for _, s := range b.sources {
		if b.failures[s] < b.failThreshold {
			healthy = append(healthy, s)
		} else {
			degraded = append(degraded, s)
		}
	}
	if len(healthy) > 0 {
		if rotate && len(healthy) > 1 {
			off := b.cursor % len(healthy)
			b.cursor++
			out := make([]string, 0, len(b.sources))
			out = append(out, healthy[off:]...)
			out = append(out, healthy[:off]...)
			out = append(out, degraded...)
			return out
		}
		return append(healthy, degraded...)
	}
	if rotate && len(degraded) > 1 {
		off := b.cursor % len(degraded)
		b.cursor++
		out := make([]string, 0, len(degraded))
		out = append(out, degraded[off:]...)
		out = append(out, degraded[:off]...)
		return out
	}
	return degraded
}

func (b *SourceBalancer) RecordSuccess(source string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.failures[source]; ok {
		b.failures[source] = 0
	}
}

func (b *SourceBalancer) RecordFailure(source string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.failures[source]; ok {
		b.failures[source]++
	}
}

// newHTTPClient builds a direct-first HTTP client that never inherits OS/env proxies
// when proxyURL is empty (matching ins-downloader 0.6.3-direct.1).
func newHTTPClient(proxyURL string, timeout time.Duration, withJar bool) (*http.Client, error) {
	if strings.TrimSpace(proxyURL) != "" {
		return nil, errors.New("Instagram public downloads require direct connections")
	}
	tr := publicTransport()
	var jar http.CookieJar
	if withJar {
		jar, _ = cookiejar.New(nil)
	}
	if timeout <= 0 {
		timeout = 45 * time.Second
	}
	return &http.Client{
		Transport:     tr,
		Timeout:       timeout,
		Jar:           jar,
		CheckRedirect: validatePublicRedirect,
	}, nil
}

func applyDefaultHeaders(req *http.Request) {
	req.Header.Set("User-Agent", defaultUserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,application/json,*/*;q=0.8")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
}

type attemptMode struct {
	mode  string
	proxy string
}

func proxyAttempts(proxy string) []attemptMode {
	attempts := []attemptMode{{mode: "direct", proxy: ""}}
	if strings.TrimSpace(proxy) != "" {
		attempts = append(attempts, attemptMode{mode: "proxy", proxy: strings.TrimSpace(proxy)})
	}
	return attempts
}

func readBounded(r io.Reader) ([]byte, error) {
	return io.ReadAll(io.LimitReader(r, maxBodyBytes))
}

// --- Source 1: instavideodl ---

var storyUserRe = regexp.MustCompile(`(?i)instagram\.com/stories/([^/?#]+)`)

func extractStoryUsername(rawURL string) string {
	m := storyUserRe.FindStringSubmatch(rawURL)
	if len(m) < 2 || strings.EqualFold(m[1], "highlights") {
		return ""
	}
	return m[1]
}

func resolveInstavideodl(ctx context.Context, targetURL, proxy string) ResolveResult {
	const base = "https://instavideodl.com"
	username := extractStoryUsername(targetURL)
	var apiURL string
	if username != "" {
		apiURL = base + "/api/stories?username=" + url.QueryEscape(username)
	} else {
		apiURL = base + "/api/resolve?url=" + url.QueryEscape(targetURL)
	}

	var errs []string
	for _, att := range proxyAttempts(proxy) {
		client, err := newHTTPClient(att.proxy, 45*time.Second, false)
		if err != nil {
			errs = append(errs, err.Error())
			continue
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
		if err != nil {
			errs = append(errs, err.Error())
			continue
		}
		applyDefaultHeaders(req)
		req.Header.Set("Referer", base+"/")
		req.Header.Set("Origin", base)

		resp, err := client.Do(req)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", att.mode, err))
			continue
		}
		body, readErr := readBounded(resp.Body)
		_ = resp.Body.Close()
		if readErr != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", att.mode, readErr))
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			errs = append(errs, fmt.Sprintf("%s: HTTP %d", att.mode, resp.StatusCode))
			continue
		}

		var payload struct {
			Error    string            `json:"error"`
			Message  string            `json:"message"`
			Fallback map[string]string `json:"fallback"`
			Author   struct {
				Username string `json:"username"`
			} `json:"author"`
			Stories []struct {
				DownloadURL string  `json:"downloadUrl"`
				URL         string  `json:"url"`
				Kind        string  `json:"kind"`
				Filename    string  `json:"filename"`
				Width       int     `json:"width"`
				Height      int     `json:"height"`
				Duration    float64 `json:"duration"`
				ID          string  `json:"id"`
				TakenAt     int64   `json:"taken_at"`
			} `json:"stories"`
			Items []struct {
				DownloadURL string  `json:"downloadUrl"`
				URL         string  `json:"url"`
				Kind        string  `json:"kind"`
				Filename    string  `json:"filename"`
				Width       int     `json:"width"`
				Height      int     `json:"height"`
				Duration    float64 `json:"duration"`
				ID          string  `json:"id"`
				TakenAt     int64   `json:"taken_at"`
			} `json:"items"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			errs = append(errs, fmt.Sprintf("%s: invalid json: %v", att.mode, err))
			continue
		}
		if payload.Error != "" {
			errs = append(errs, fmt.Sprintf("%s: %s: %s", att.mode, payload.Error, payload.Message))
			continue
		}

		var items []MediaItem
		want := len(payload.Items)
		if username != "" {
			want = len(payload.Stories)
		}
		addRaw := func(idx int, dlURL, rawURL, kind, filename, id string, w, h int, dur float64, taken int64) {
			chosen := strings.TrimSpace(dlURL)
			if chosen == "" {
				chosen = strings.TrimSpace(rawURL)
			}
			if chosen == "" {
				return
			}
			note := ""
			if mapped := payload.Fallback[chosen]; mapped != "" {
				if strings.HasPrefix(mapped, "/") {
					chosen = base + mapped
				} else {
					chosen = mapped
				}
				note = "via instavideodl /api/proxy fallback"
			}
			if kind == "" {
				if dur > 0 {
					kind = "video"
				} else {
					kind = "image"
				}
			}
			if kind != "video" {
				kind = "image"
			}
			if filename == "" {
				ext := "jpg"
				if kind == "video" {
					ext = "mp4"
				}
				filename = fmt.Sprintf("instavideodl_%d.%s", idx, ext)
			}
			pk := id
			if pk == "" {
				pk = pkFromURL(chosen)
			}
			items = append(items, MediaItem{
				Kind:     kind,
				URL:      chosen,
				Filename: filename,
				MediaPK:  pk,
				TakenAt:  taken,
				Width:    w,
				Height:   h,
				Duration: dur,
				Note:     note,
			})
		}

		if username != "" {
			if payload.Stories == nil {
				return ResolveResult{Source: SourceInstavideodl, Status: "empty", Mode: att.mode, Error: "stories API returned missing stories field"}
			}
			if len(payload.Stories) == 0 {
				return ResolveResult{Source: SourceInstavideodl, Status: "empty", Mode: att.mode, VerifiedEmpty: true, Username: payload.Author.Username, Error: "stories API returned 0 items"}
			}
			for i, r := range payload.Stories {
				addRaw(i+1, r.DownloadURL, r.URL, r.Kind, r.Filename, r.ID, r.Width, r.Height, r.Duration, r.TakenAt)
			}
			out := completeResolverItems(SourceInstavideodl, att.mode, items, want)
			out.Username = strings.TrimPrefix(strings.TrimSpace(payload.Author.Username), "@")
			// Probed instavideodl /api/stories returns recent profile feed posts
			// (shortcode IDs, 3:4 dimensions, days old) as "stories". Never let
			// this response satisfy a Story target without independent proof.
			out.StoryScope = StoryScopePostOrUnknown
			return out
		}
		if len(payload.Items) == 0 {
			return ResolveResult{Source: SourceInstavideodl, Status: "empty", Mode: att.mode, Error: "resolve API returned 0 items"}
		}
		for i, r := range payload.Items {
			addRaw(i+1, r.DownloadURL, r.URL, r.Kind, r.Filename, r.ID, r.Width, r.Height, r.Duration, r.TakenAt)
		}
		out := completeResolverItems(SourceInstavideodl, att.mode, items, want)
		out.StoryScope = StoryScopePostOrUnknown
		return out
	}
	return ResolveResult{Source: SourceInstavideodl, Status: "error", Mode: "none", Error: strings.Join(errs, "; ")}
}

// --- Source 2: snapinsta ---

func resolveSnapinsta(ctx context.Context, targetURL, proxy string) ResolveResult {
	return publicStoryLimits.resolve(ctx, targetURL, proxy, (*http.Client).Do)
}

// Public Story clients share provider quotas across monitored accounts.
var publicStoryLimits storyCooldowns

type storyCooldowns struct {
	mu    sync.Mutex
	until map[string]time.Time
}

func (c *storyCooldowns) blocked(endpoint string, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return now.Before(c.until[endpoint])
}

func (c *storyCooldowns) pause(endpoint, header string, body []byte, now time.Time) {
	until := now.Add(15 * time.Minute)
	if seconds, err := strconv.ParseUint(strings.TrimSpace(header), 10, 32); err == nil && seconds > 0 {
		until = now.Add(time.Duration(seconds) * time.Second)
	} else if date, err := http.ParseTime(header); err == nil && date.After(now) {
		until = date
	} else if isDailyQuotaBody(body) {
		until = now.Add(6 * time.Hour)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.until == nil {
		c.until = make(map[string]time.Time)
	}
	if until.After(c.until[endpoint]) {
		c.until[endpoint] = until
	}
}

func isDailyQuotaBody(body []byte) bool {
	if len(body) == 0 {
		return false
	}
	text := strings.ToLower(string(body))
	for _, needle := range []string{"por hoje", "volte amanh", "daily limit", "per day"} {
		if strings.Contains(text, needle) {
			return true
		}
	}
	return false
}

func (c *storyCooldowns) resolve(ctx context.Context, targetURL, proxy string, do func(*http.Client, *http.Request) (*http.Response, error)) ResolveResult {
	info := ClassifyTarget(targetURL)
	endpoints := []string{
		"https://snapinsta.com.br/api/download.php",
		"https://base44.app/api/apps/6a5d6264bd9a67071621e0cb/functions/visolixDownload",
	}
	reqBody, _ := json.Marshal(map[string]string{"url": targetURL})

	var errs []string
	limited := false
	for _, endpoint := range endpoints {
		if info.Kind == KindStoryFull && c.blocked(endpoint, time.Now()) {
			limited = true
			continue
		}
		for _, att := range proxyAttempts(proxy) {
			client, err := newHTTPClient(att.proxy, 45*time.Second, false)
			if err != nil {
				errs = append(errs, err.Error())
				continue
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(reqBody))
			if err != nil {
				errs = append(errs, err.Error())
				continue
			}
			applyDefaultHeaders(req)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", "https://snapinsta.com.br")
			req.Header.Set("Referer", "https://snapinsta.com.br/")

			resp, err := do(client, req)
			if err != nil {
				errs = append(errs, fmt.Sprintf("%s (%s): %v", endpoint, att.mode, err))
				continue
			}
			if info.Kind == KindStoryFull && resp.StatusCode == http.StatusTooManyRequests {
				limitBody, _ := readBounded(resp.Body)
				_ = resp.Body.Close()
				c.pause(endpoint, resp.Header.Get("Retry-After"), limitBody, time.Now())
				limited = true
				break
			}
			body, readErr := readBounded(resp.Body)
			ct := resp.Header.Get("Content-Type")
			_ = resp.Body.Close()
			if readErr != nil || resp.StatusCode < 200 || resp.StatusCode >= 300 || !strings.Contains(ct, "application/json") {
				errs = append(errs, fmt.Sprintf("%s (%s): HTTP %d ct=%s", endpoint, att.mode, resp.StatusCode, ct))
				continue
			}

			var payload struct {
				Status  bool   `json:"status"`
				Message string `json:"message"`
				Error   string `json:"error"`
				Media   []struct {
					URL       string `json:"url"`
					FileType  string `json:"fileType"`
					Quality   string `json:"quality"`
					Thumbnail string `json:"thumbnail"`
				} `json:"media"`
			}
			if err := json.Unmarshal(body, &payload); err != nil {
				errs = append(errs, fmt.Sprintf("%s (%s): invalid json", endpoint, att.mode))
				continue
			}
			if !payload.Status {
				msg := payload.Message
				if msg == "" {
					msg = payload.Error
				}
				if msg == "" {
					msg = "status=false"
				}
				errs = append(errs, fmt.Sprintf("%s: %s", endpoint, msg))
				continue
			}
			if len(payload.Media) == 0 {
				if info.Kind == KindStoryFull {
					errs = append(errs, "snapinsta returned unverified empty story list")
					continue
				}
				return ResolveResult{Source: SourceSnapinsta, Status: "empty", Mode: att.mode, Error: "snapinsta returned 0 media items"}
			}
			var items []MediaItem
			for i, raw := range payload.Media {
				if strings.TrimSpace(raw.URL) == "" {
					continue
				}
				kind := "image"
				if strings.HasPrefix(strings.ToLower(raw.FileType), "video") {
					kind = "video"
				}
				name := filenameFromURL(raw.URL, fmt.Sprintf("snapinsta_%d", i+1), kind)
				pk := pkFromURL(raw.Thumbnail)
				if pk == "" {
					pk = pkFromURL(raw.URL)
				}
				items = append(items, MediaItem{
					Kind:     kind,
					URL:      raw.URL,
					Filename: name,
					MediaPK:  pk,
					Note:     "fileType=" + raw.FileType,
				})
			}
			out := completeResolverItems(SourceSnapinsta, att.mode, items, len(payload.Media))
			if info.Kind == KindStoryFull || info.Kind == KindStoryItem {
				out.StoryScope = StoryScopeStory
				out.Username = info.Username
			}
			// An HTTP success may still be unusable for discovery. Try the
			// other endpoint before giving up on this provider.
			if info.Kind == KindStoryFull {
				checked := prepareResolvedResult(info, out)
				if checked.Status != "ok" {
					errs = append(errs, checked.Error)
					continue
				}
			}
			return out
		}
	}
	if limited {
		return ResolveResult{Source: SourceSnapinsta, Status: "rate_limited"}
	}
	return ResolveResult{Source: SourceSnapinsta, Status: "error", Mode: "none", Error: strings.Join(errs, "; ")}
}

// --- Source 3: saveclip ---

var (
	saveclipPackerRe  = regexp.MustCompile(`(?s)\}\("([^"]+)",(\d+),"([^"]+)",(\d+),(\d+),(\d+)\)\)`)
	saveclipKExpRe    = regexp.MustCompile(`k_exp="([^"]+)"`)
	saveclipKTokenRe  = regexp.MustCompile(`k_token="([^"]+)"`)
	saveclipKLangRe   = regexp.MustCompile(`k_lang="([^"]*)"`)
	saveclipTokenRe   = regexp.MustCompile(`token=([A-Za-z0-9_.-]+)`)
	saveclipPhotoIDRe = regexp.MustCompile(`(?:photo|video)_dl_(\d+)_`)
)

// UnpackSaveclip decodes the P.A.C.K.E.R-like payload returned by saveclip's ajaxSearch.
func UnpackSaveclip(data string) string {
	idx := strings.Index(data, "eval(function")
	if idx < 0 {
		return data
	}
	m := saveclipPackerRe.FindStringSubmatch(data[idx:])
	if len(m) < 7 {
		return data
	}
	h, n := m[1], m[3]
	tVal, err1 := strconv.Atoi(m[4])
	eVal, err2 := strconv.Atoi(m[5])
	if err1 != nil || err2 != nil || eVal < 0 || eVal >= len(n) {
		return data
	}
	delim := string(n[eVal])
	var out strings.Builder
	for _, chunk := range strings.Split(h, delim) {
		if chunk == "" {
			continue
		}
		s := chunk
		for j := 0; j < len(n); j++ {
			s = strings.ReplaceAll(s, string(n[j]), strconv.Itoa(j))
		}
		val, err := strconv.ParseInt(s, 2, 64)
		if err != nil {
			continue
		}
		out.WriteRune(rune(val - int64(tVal)))
	}
	decoded, err := url.QueryUnescape(out.String())
	if err != nil {
		return out.String()
	}
	return decoded
}

func decodeJWTPayload(token string) map[string]any {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil
	}
	return m
}

func pkFromIGCacheKey(val string) string {
	if val == "" {
		return ""
	}
	tok := strings.SplitN(val, ".", 2)[0]
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(tok, "="))
	if err != nil {
		return ""
	}
	s := string(raw)
	if digitsOnlyRe.MatchString(s) {
		return s
	}
	return ""
}

func pkFromURL(rawURL string) string {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return ""
	}
	return pkFromIGCacheKey(parsed.Query().Get("ig_cache_key"))
}

func pkFromSaveclipHref(href string) string {
	m := saveclipTokenRe.FindStringSubmatch(href)
	if len(m) < 2 {
		return ""
	}
	payload := decodeJWTPayload(m[1])
	if payload == nil {
		return ""
	}
	orig, _ := payload["url"].(string)
	return pkFromURL(orig)
}

func ParseSaveclipHTML(rawHTML string) []MediaItem {
	cleaned := strings.ReplaceAll(strings.ReplaceAll(rawHTML, `\"`, `"`), `\/`, `/`)
	doc, err := html.Parse(strings.NewReader(cleaned))
	if err != nil {
		return nil
	}
	var items []MediaItem
	addAnchor := func(n *html.Node, thumbHref string) {
		href := attrVal(n, "href")
		if !strings.Contains(href, "snapcdn.app") {
			return
		}
		text := nodeText(n)
		title := attrVal(n, "title")
		if strings.Contains(text, "Thumbnail") || strings.Contains(text, "Avatar") || strings.Contains(title, "Avatar") {
			return
		}
		var payload map[string]any
		if m := saveclipTokenRe.FindStringSubmatch(href); len(m) >= 2 {
			payload = decodeJWTPayload(m[1])
		}
		filename, _ := payload["filename"].(string)
		isVideo := strings.Contains(text, "Video") || strings.HasSuffix(strings.ToLower(filename), ".mp4") || strings.Contains(strings.ToLower(href), ".mp4")
		kind := "image"
		if isVideo {
			kind = "video"
		}
		if filename == "" {
			ext := "jpg"
			if isVideo {
				ext = "mp4"
			}
			filename = fmt.Sprintf("saveclip_%d.%s", len(items)+1, ext)
		}
		pk := ""
		if idm := saveclipPhotoIDRe.FindStringSubmatch(attrVal(n, "id")); len(idm) >= 2 {
			pk = idm[1]
		}
		if pk == "" {
			pk = pkFromSaveclipHref(href)
		}
		if pk == "" && thumbHref != "" {
			pk = pkFromSaveclipHref(thumbHref)
		}
		items = append(items, MediaItem{
			Kind:     kind,
			URL:      href,
			Filename: filename,
			MediaPK:  pk,
		})
	}

	var containers []*html.Node
	walkNodes(doc, func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "div" && hasClass(n, "download-items") {
			containers = append(containers, n)
		}
	})
	if len(containers) > 0 {
		for _, c := range containers {
			thumbHref := ""
			var anchors []*html.Node
			walkNodes(c, func(n *html.Node) {
				if n.Type == html.ElementNode && n.Data == "a" && attrVal(n, "href") != "" {
					anchors = append(anchors, n)
					if thumbHref == "" && (strings.Contains(nodeText(n), "Thumbnail") || strings.Contains(attrVal(n, "title"), "Thumbnail")) {
						thumbHref = attrVal(n, "href")
					}
				}
			})
			for _, a := range anchors {
				addAnchor(a, thumbHref)
			}
		}
		return items
	}
	walkNodes(doc, func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "a" && attrVal(n, "href") != "" {
			addAnchor(n, "")
		}
	})
	return items
}

func resolveSaveclip(ctx context.Context, targetURL, proxy string) ResolveResult {
	const (
		pageURL   = "https://saveclip.app/en8"
		verifyURL = "https://saveclip.app/api/userverify"
		searchURL = "https://v3.saveclip.app/api/ajaxSearch"
	)
	var errs []string
	for _, att := range proxyAttempts(proxy) {
		client, err := newHTTPClient(att.proxy, 40*time.Second, true)
		if err != nil {
			errs = append(errs, err.Error())
			continue
		}
		pageReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s?cb=%d", pageURL, time.Now().Unix()), nil)
		applyDefaultHeaders(pageReq)
		pageResp, err := client.Do(pageReq)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: page fetch: %v", att.mode, err))
			continue
		}
		pageBody, _ := readBounded(pageResp.Body)
		_ = pageResp.Body.Close()
		if pageResp.StatusCode < 200 || pageResp.StatusCode >= 300 {
			errs = append(errs, fmt.Sprintf("%s: page HTTP %d", att.mode, pageResp.StatusCode))
			continue
		}
		htmlStr := string(pageBody)
		ke := saveclipKExpRe.FindStringSubmatch(htmlStr)
		kt := saveclipKTokenRe.FindStringSubmatch(htmlStr)
		kl := saveclipKLangRe.FindStringSubmatch(htmlStr)
		if len(ke) < 2 || len(kt) < 2 {
			errs = append(errs, fmt.Sprintf("%s: saveclip page token missing", att.mode))
			continue
		}
		lang := "en"
		if len(kl) >= 2 && kl[1] != "" {
			lang = kl[1]
		}

		// Step 2: userverify
		vForm := url.Values{"url": {targetURL}}
		vReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, verifyURL, strings.NewReader(vForm.Encode()))
		applyDefaultHeaders(vReq)
		vReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		vReq.Header.Set("Referer", pageURL)
		vReq.Header.Set("Origin", "https://saveclip.app")
		vReq.Header.Set("X-Requested-With", "XMLHttpRequest")
		vResp, err := client.Do(vReq)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: userverify: %v", att.mode, err))
			continue
		}
		vBody, _ := readBounded(vResp.Body)
		_ = vResp.Body.Close()
		var vPayload struct {
			Token string `json:"token"`
		}
		if err := json.Unmarshal(vBody, &vPayload); err != nil || vPayload.Token == "" {
			errs = append(errs, fmt.Sprintf("%s: userverify returned no token", att.mode))
			continue
		}

		// Step 3: ajaxSearch
		sForm := url.Values{
			"q":       {targetURL},
			"t":       {"media"},
			"lang":    {lang},
			"v":       {"v2"},
			"html":    {""},
			"k_exp":   {ke[1]},
			"k_token": {kt[1]},
			"cftoken": {vPayload.Token},
		}
		sReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, searchURL, strings.NewReader(sForm.Encode()))
		applyDefaultHeaders(sReq)
		sReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		sReq.Header.Set("Referer", pageURL)
		sReq.Header.Set("Origin", "https://saveclip.app")
		sReq.Header.Set("X-Requested-With", "XMLHttpRequest")
		sResp, err := client.Do(sReq)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: ajaxSearch: %v", att.mode, err))
			continue
		}
		sBody, _ := readBounded(sResp.Body)
		_ = sResp.Body.Close()
		var sPayload struct {
			Status string `json:"status"`
			Mess   string `json:"mess"`
			Data   string `json:"data"`
		}
		if err := json.Unmarshal(sBody, &sPayload); err != nil {
			errs = append(errs, fmt.Sprintf("%s: ajaxSearch non-JSON HTTP %d", att.mode, sResp.StatusCode))
			continue
		}
		if sPayload.Status != "ok" || sPayload.Mess != "" {
			msg := sPayload.Mess
			if msg == "" {
				msg = sPayload.Status
			}
			errs = append(errs, fmt.Sprintf("%s: %s", att.mode, msg))
			continue
		}
		decoded := UnpackSaveclip(sPayload.Data)
		items := ParseSaveclipHTML(decoded)
		if len(items) == 0 {
			return ResolveResult{Source: SourceSaveclip, Status: "empty", Mode: att.mode, Error: "saveclip returned no media links"}
		}
		return ResolveResult{Source: SourceSaveclip, Status: "ok", Mode: att.mode, Items: items, StoryScope: StoryScopePostOrUnknown}
	}
	return ResolveResult{Source: SourceSaveclip, Status: "error", Mode: "none", Error: strings.Join(errs, "; ")}
}

// --- Source 4: indown ---

var indownSkipTokens = []string{"thumbnail", "thumb", "avatar", "profile", "cover", "poster"}

func ParseIndownFormFields(rawHTML, pageURL string) url.Values {
	fields := url.Values{}
	fields.Set("referer", pageURL)
	fields.Set("locale", "en")
	doc, err := html.Parse(strings.NewReader(rawHTML))
	if err != nil {
		return fields
	}
	var form *html.Node
	walkNodes(doc, func(n *html.Node) {
		if form != nil || n.Type != html.ElementNode || n.Data != "form" {
			return
		}
		if attrVal(n, "id") == "downloadForm" || strings.Contains(attrVal(n, "action"), "/download") {
			form = n
		}
	})
	if form == nil {
		return fields
	}
	walkNodes(form, func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "input" {
			name := strings.TrimSpace(attrVal(n, "name"))
			if name == "" || name == "link" {
				return
			}
			fields.Set(name, attrVal(n, "value"))
		}
	})
	return fields
}

func canonicalIndownMediaURL(href string) string {
	parsed, err := url.Parse(strings.TrimSpace(href))
	if err == nil && strings.Contains(strings.ToLower(parsed.Hostname()), "indown.io") && strings.HasPrefix(parsed.Path, "/fetch") {
		if inner := parsed.Query().Get("url"); strings.HasPrefix(inner, "http") {
			if idx := strings.Index(inner, "?"); idx >= 0 {
				inner = inner[:idx]
			}
			return inner
		}
	}
	if idx := strings.Index(href, "?"); idx >= 0 {
		return href[:idx]
	}
	return href
}

// indownPosterPKPattern recovers a numeric Instagram media PK embedded in a
// <video poster=...> thumbnail URL. The video src on the CDN usually carries no
// media identity, so without the poster a video Story is misread as
// post_or_unknown and dropped; the poster path embeds the numeric Story PK.
var indownPosterPKPattern = regexp.MustCompile(`(\d{6,}(?:_\d{6,})?)`)

func mediaPKFromPoster(poster string) string {
	if pk := pkFromURL(poster); pk != "" {
		return pk
	}
	if m := indownPosterPKPattern.FindStringSubmatch(poster); len(m) >= 2 {
		return m[1]
	}
	return ""
}

func ParseIndownHTML(rawHTML string) []MediaItem {
	doc, err := html.Parse(strings.NewReader(rawHTML))
	if err != nil {
		return nil
	}
	var items []MediaItem
	seen := make(map[string]bool)

	add := func(href, text, kindHint, poster string) bool {
		href = strings.TrimSpace(href)
		if !strings.HasPrefix(href, "http") {
			return false
		}
		canon := canonicalIndownMediaURL(href)
		if seen[canon] {
			return true
		}
		low := strings.ToLower(href)
		tlow := strings.ToLower(text)
		for _, tok := range indownSkipTokens {
			if strings.Contains(tlow, tok) {
				return false
			}
		}
		if !strings.Contains(low, "cdninstagram") && !strings.Contains(low, "fbcdn") &&
			!strings.Contains(low, "indown.io/fetch") && !strings.Contains(low, "dl=1") {
			return false
		}
		seen[canon] = true
		kind := "image"
		if kindHint == "video" || strings.Contains(tlow, "video") || strings.Contains(tlow, "mp4") || strings.Contains(low, ".mp4") {
			kind = "video"
		}
		pk := pkFromURL(href)
		if pk == "" && strings.TrimSpace(poster) != "" {
			pk = mediaPKFromPoster(poster)
		}
		items = append(items, MediaItem{
			Kind:     kind,
			URL:      href,
			Filename: filenameFromURL(href, fmt.Sprintf("indown_%d", len(items)+1), kind),
			MediaPK:  pk,
			Note:     "via indown HTTP POST",
		})
		return true
	}

	// Extract anchors and video elements in the same DOM order. Choose a
	// single source within a video element, not one entry per rendition.
	collect := func(resultOnly bool) {
		var visit func(*html.Node, bool)
		visit = func(n *html.Node, inResult bool) {
			if n.Type == html.ElementNode {
				inResult = inResult || attrVal(n, "id") == "result" || hasClass(n, "result")
				if !resultOnly || inResult {
					switch n.Data {
					case "a":
						add(attrVal(n, "href"), nodeText(n), "", "")
					case "video":
						poster := attrVal(n, "poster")
						if add(attrVal(n, "src"), "", "video", poster) {
							return
						}
						for child := n.FirstChild; child != nil; child = child.NextSibling {
							if child.Type == html.ElementNode && child.Data == "source" &&
								add(attrVal(child, "src"), "", "video", poster) {
								return
							}
						}
					}
				}
			}
			for child := n.FirstChild; child != nil; child = child.NextSibling {
				visit(child, inResult)
			}
		}
		visit(doc, false)
	}
	collect(true)
	if len(items) == 0 {
		collect(false)
	}
	return items
}

func resolveIndown(ctx context.Context, targetURL, proxy string) ResolveResult {
	const (
		pageURL     = "https://indown.io/en6"
		downloadURL = "https://indown.io/download"
	)
	var errs []string
	for _, att := range proxyAttempts(proxy) {
		client, err := newHTTPClient(att.proxy, 35*time.Second, true)
		if err != nil {
			errs = append(errs, err.Error())
			continue
		}
		r0Req, _ := http.NewRequestWithContext(ctx, http.MethodGet, pageURL, nil)
		applyDefaultHeaders(r0Req)
		r0, err := client.Do(r0Req)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: page fetch: %v", att.mode, err))
			continue
		}
		r0Body, _ := readBounded(r0.Body)
		finalURL := pageURL
		if r0.Request != nil && r0.Request.URL != nil {
			finalURL = r0.Request.URL.String()
		}
		_ = r0.Body.Close()
		if r0.StatusCode < 200 || r0.StatusCode >= 300 {
			errs = append(errs, fmt.Sprintf("%s: page HTTP %d", att.mode, r0.StatusCode))
			continue
		}
		fields := ParseIndownFormFields(string(r0Body), pageURL)
		if fields.Get("_token") == "" {
			errs = append(errs, fmt.Sprintf("%s: indown _token missing", att.mode))
			continue
		}
		fields.Set("link", targetURL)

		r1Req, _ := http.NewRequestWithContext(ctx, http.MethodPost, downloadURL, strings.NewReader(fields.Encode()))
		applyDefaultHeaders(r1Req)
		r1Req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r1Req.Header.Set("Referer", finalURL)
		r1Req.Header.Set("Origin", "https://indown.io")
		r1, err := client.Do(r1Req)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: post: %v", att.mode, err))
			continue
		}
		r1Body, _ := readBounded(r1.Body)
		_ = r1.Body.Close()
		if r1.StatusCode < 200 || r1.StatusCode >= 300 {
			errs = append(errs, fmt.Sprintf("%s: post HTTP %d", att.mode, r1.StatusCode))
			continue
		}
		items := ParseIndownHTML(string(r1Body))
		if len(items) == 0 {
			return ResolveResult{Source: SourceIndown, Status: "empty", Mode: att.mode, Error: "indown returned no media links"}
		}
		out := ResolveResult{Source: SourceIndown, Status: "ok", Mode: att.mode, Items: items}
		if info := ClassifyTarget(targetURL); info.Kind == KindStoryFull || info.Kind == KindStoryItem {
			out.Username = info.Username
			out.StoryScope = StoryScopePostOrUnknown
			allNumeric := true
			for _, item := range items {
				if id := normalizeStoryID(item.MediaPK); id == "" || !digitsOnlyRe.MatchString(id) {
					allNumeric = false
					break
				}
			}
			if allNumeric {
				out.StoryScope = StoryScopeStory
			}
		}
		return out
	}
	return ResolveResult{Source: SourceIndown, Status: "error", Mode: "none", Error: strings.Join(errs, "; ")}
}

// --- HTML & filename helpers ---

func walkNodes(n *html.Node, fn func(*html.Node)) {
	fn(n)
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		walkNodes(c, fn)
	}
}

func attrVal(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			return a.Val
		}
	}
	return ""
}

func hasClass(n *html.Node, target string) bool {
	for _, cls := range strings.Fields(attrVal(n, "class")) {
		if cls == target {
			return true
		}
	}
	return false
}

func nodeText(n *html.Node) string {
	var b strings.Builder
	walkNodes(n, func(c *html.Node) {
		if c.Type == html.TextNode {
			b.WriteString(c.Data)
			b.WriteByte(' ')
		}
	})
	return strings.TrimSpace(strings.Join(strings.Fields(b.String()), " "))
}

func filenameFromURL(rawURL, fallbackStem, kind string) string {
	parsed, err := url.Parse(rawURL)
	if err == nil {
		base := path.Base(parsed.Path)
		if decoded, err := url.PathUnescape(base); err == nil {
			base = decoded
		}
		if base != "" && base != "." && base != "/" && strings.Contains(base, ".") {
			return base
		}
	}
	ext := "jpg"
	if kind == "video" {
		ext = "mp4"
	}
	return fallbackStem + "." + ext
}

var errUnsupportedSource = errors.New("unsupported instagram source")

// Count the original list, not the subset with nonempty URLs. A partial
// response cannot be delivered as a complete carousel.
func completeResolverItems(source, mode string, items []MediaItem, want int) ResolveResult {
	if want < 1 || len(items) != want {
		return ResolveResult{Source: source, Mode: mode, Status: "error", Error: "resolver media list is incomplete"}
	}
	return ResolveResult{Source: source, Mode: mode, Status: "ok", Items: items}
}
