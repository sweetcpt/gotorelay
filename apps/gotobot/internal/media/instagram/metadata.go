package instagram

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/html"
)

const (
	igSnowflakeEpochMS = int64(1314220021721)
	minValidTimestamp  = int64(1262304000)
	maxValidTimestamp  = int64(4102444800)
	shortcodeAlphabet  = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
)

// PostMetadata mirrors ins-downloader 0.7.0's structured post metadata.
type PostMetadata struct {
	Username     string
	Caption      string
	TakenAt      int64
	TimeSource   string
	Fetched      bool
	LikeCount    int
	CommentCount int
	HasLikes     bool
	HasComments  bool
}

var (
	viewAllCommentsRe  = regexp.MustCompile(`(?i)\s*View all [\d,]+ comments?\s*$`)
	viewMoreCommentsRe = regexp.MustCompile(`(?i)\s*View all comments?\s*$`)
	embedLikeCountRe   = regexp.MustCompile(`(?i)([\d,]+(?:\.\d+)?)\s*([KMB]?)\s+likes?\b`)
	embedCommentRe     = regexp.MustCompile(`(?i)View all\s+([\d,]+(?:\.\d+)?)\s*([KMB]?)\s+comments?\b`)
	embedUsernameRe    = regexp.MustCompile(`instagram\.com/([A-Za-z0-9_.]+)/\?utm_source=ig_embed`)
	embedValidCodeRe   = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
)

// ShortcodeToPK decodes an Instagram post/reel shortcode into its numeric media_pk.
func ShortcodeToPK(shortcode string) (int64, bool) {
	code := strings.TrimSpace(shortcode)
	if code == "" {
		return 0, false
	}
	if len(code) > 28 {
		code = code[:len(code)-28]
	}
	var value int64
	for _, ch := range code {
		idx := strings.IndexRune(shortcodeAlphabet, ch)
		if idx < 0 {
			return 0, false
		}
		value = value*64 + int64(idx)
	}
	if value <= 0 {
		return 0, false
	}
	return value, true
}

// PKToTimestamp infers a Unix timestamp (seconds) from an Instagram 64-bit
// Snowflake media_pk, matching ins-downloader's metadata.pk_to_timestamp.
func PKToTimestamp(pk string) (int64, bool) {
	text := strings.TrimSpace(pk)
	if text == "" {
		return 0, false
	}
	if idx := strings.Index(text, "_"); idx >= 0 {
		text = text[:idx]
	}
	if !digitsOnlyRe.MatchString(text) {
		return 0, false
	}
	num, err := strconv.ParseInt(text, 10, 64)
	if err != nil || num < (1<<23) {
		return 0, false
	}
	ts := ((num >> 23) + igSnowflakeEpochMS) / 1000
	if ts < minValidTimestamp || ts > maxValidTimestamp {
		return 0, false
	}
	return ts, true
}

// InferTimestamp returns (unix_timestamp, source) where source is exact,
// snowflake, or fallback.
func InferTimestamp(takenAt int64, mediaPK, shortcode string) (int64, string) {
	if takenAt >= minValidTimestamp && takenAt <= maxValidTimestamp {
		return takenAt, "exact"
	}
	if ts, ok := PKToTimestamp(mediaPK); ok {
		return ts, "snowflake"
	}
	if pk, ok := ShortcodeToPK(shortcode); ok {
		if ts, ok := PKToTimestamp(strconv.FormatInt(pk, 10)); ok {
			return ts, "snowflake"
		}
	}
	return 0, "fallback"
}

// ExtractShortcode pulls the shortcode out of an Instagram post/reel/tv URL.
func ExtractShortcode(rawURL string) string {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return ""
	}
	var parts []string
	for _, seg := range strings.Split(parsed.Path, "/") {
		if seg != "" {
			parts = append(parts, seg)
		}
	}
	for i, seg := range parts {
		switch strings.ToLower(seg) {
		case "p", "reel", "reels", "tv":
			if i+1 < len(parts) {
				return parts[i+1]
			}
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return parts[len(parts)-1]
}

func embedRouteForURL(rawURL string) string {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err == nil {
		for _, seg := range strings.Split(parsed.Path, "/") {
			if seg == "" {
				continue
			}
			switch strings.ToLower(seg) {
			case "reel", "reels", "tv":
				return "reel"
			case "p":
				return "p"
			}
			break
		}
	}
	return "p"
}

func htmlHasClass(n *html.Node, target string) bool {
	return n != nil && n.Type == html.ElementNode && hasClass(n, target)
}

func renderEmbedCaption(n *html.Node, skip *html.Node) string {
	if n == nil || n == skip {
		return ""
	}
	if n.Type == html.TextNode {
		return n.Data
	}
	if n.Type == html.ElementNode && n.Data == "br" {
		return "\n"
	}
	var b strings.Builder
	for child := n.FirstChild; child != nil; child = child.NextSibling {
		b.WriteString(renderEmbedCaption(child, skip))
	}
	return b.String()
}

// ParseEmbedHTML returns (username, caption) parsed from an Instagram
// /embed/captioned/ page.
func ParseEmbedHTML(rawHTML string) (string, string) {
	doc, err := html.Parse(strings.NewReader(rawHTML))
	if err != nil {
		return "", ""
	}
	username := ""
	caption := ""
	var captionNode *html.Node
	var usernameNode *html.Node
	walkNodes(doc, func(n *html.Node) {
		if captionNode != nil {
			return
		}
		if n.Type != html.ElementNode || n.Data != "div" || !hasClass(n, "Caption") {
			return
		}
		captionNode = n
		walkNodes(n, func(child *html.Node) {
			if usernameNode != nil {
				return
			}
			if child.Type == html.ElementNode && child.Data == "a" && hasClass(child, "CaptionUsername") {
				usernameNode = child
				username = strings.TrimSpace(nodeText(child))
			}
		})
	})
	if captionNode != nil {
		caption = CleanCaption(renderEmbedCaption(captionNode, usernameNode))
	}
	if username == "" {
		if m := embedUsernameRe.FindStringSubmatch(rawHTML); len(m) >= 2 {
			username = m[1]
		}
	}
	return username, caption
}

// CleanCaption normalises caption text and strips embed UI noise.
func CleanCaption(text string) string {
	if text == "" {
		return ""
	}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	text = viewAllCommentsRe.ReplaceAllString(text, "")
	text = viewMoreCommentsRe.ReplaceAllString(text, "")
	lines := strings.Split(text, "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " \t")
	}
	text = strings.Join(lines, "\n")
	for strings.Contains(text, "\n\n\n") {
		text = strings.ReplaceAll(text, "\n\n\n", "\n\n")
	}
	return strings.TrimSpace(text)
}

func parseHumanCount(raw string) (int, bool) {
	m := regexp.MustCompile(`([\d,]+(?:\.\d+)?)\s*([KMB]?)`).FindStringSubmatch(raw)
	if len(m) < 3 {
		return 0, false
	}
	val, err := strconv.ParseFloat(strings.ReplaceAll(m[1], ",", ""), 64)
	if err != nil {
		return 0, false
	}
	mult := 1.0
	switch strings.ToUpper(m[2]) {
	case "K":
		mult = 1000
	case "M":
		mult = 1000000
	case "B":
		mult = 1000000000
	}
	return int(val*mult + 0.5), true
}

// ParseEmbedStats extracts like/comment counts from an embed/captioned page.
func ParseEmbedStats(rawHTML string) (likes int, hasLikes bool, comments int, hasComments bool) {
	if m := embedLikeCountRe.FindStringSubmatch(rawHTML); len(m) >= 3 {
		if n, ok := parseHumanCount(m[1] + m[2]); ok {
			likes, hasLikes = n, true
		}
	}
	if m := embedCommentRe.FindStringSubmatch(rawHTML); len(m) >= 3 {
		if n, ok := parseHumanCount(m[1] + m[2]); ok {
			comments, hasComments = n, true
		}
	}
	return likes, hasLikes, comments, hasComments
}

// ParseEmbedMedia extracts direct CDN media items from an embed/captioned page.
func ParseEmbedMedia(rawHTML string) []MediaItem {
	doc, err := html.Parse(strings.NewReader(rawHTML))
	if err != nil {
		return nil
	}
	var items []MediaItem
	seen := map[string]bool{}
	walkNodes(doc, func(n *html.Node) {
		if n.Type != html.ElementNode || n.Data != "img" || !hasClass(n, "EmbeddedMediaImage") {
			return
		}
		src := strings.TrimSpace(attrVal(n, "src"))
		if !strings.HasPrefix(src, "http") || seen[src] {
			return
		}
		seen[src] = true
		items = append(items, MediaItem{
			Kind:     "image",
			URL:      src,
			Filename: fmt.Sprintf("igembed_%d.jpg", len(items)+1),
			MediaPK:  pkFromURL(src),
			Note:     "via instagram embed",
		})
	})
	return items
}

func (c *Client) fetchEmbedHTML(ctx context.Context, code, route string) (string, error) {
	if c != nil && c.embedHTMLFetcher != nil {
		return c.embedHTMLFetcher(ctx, code, route)
	}
	if !embedValidCodeRe.MatchString(code) {
		return "", errors.New("invalid instagram shortcode")
	}
	client, err := newHTTPClient("", 20*time.Second, false)
	if err != nil {
		return "", err
	}
	embedURL := fmt.Sprintf("https://www.instagram.com/%s/%s/embed/captioned/", route, url.PathEscape(code))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, embedURL, nil)
	if err != nil {
		return "", err
	}
	applyDefaultHeaders(req)
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	body, readErr := readBounded(resp.Body)
	_ = resp.Body.Close()
	if readErr != nil {
		return "", readErr
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("embed HTTP %d", resp.StatusCode)
	}
	if resp.Request != nil && resp.Request.URL != nil && strings.Contains(resp.Request.URL.Path, "/accounts/login") {
		return "", errors.New("embed redirected to login")
	}
	return string(body), nil
}

// FetchPostMetadata fetches caption + publish time for a single post/reel URL
// from Instagram's login-free embed page. It never fails hard: snowflake time
// decoded from the shortcode remains available even when the embed fetch fails.
func (c *Client) FetchPostMetadata(ctx context.Context, postURL string) PostMetadata {
	code := ExtractShortcode(postURL)
	meta := PostMetadata{TimeSource: "fallback"}
	if pk, ok := ShortcodeToPK(code); ok {
		if ts, ok := PKToTimestamp(strconv.FormatInt(pk, 10)); ok {
			meta.TakenAt, meta.TimeSource = ts, "snowflake"
		}
	}
	if code == "" {
		return meta
	}
	htmlText, err := c.fetchEmbedHTML(ctx, code, embedRouteForURL(postURL))
	if err != nil || htmlText == "" {
		return meta
	}
	username, caption := ParseEmbedHTML(htmlText)
	likes, hasLikes, comments, hasComments := ParseEmbedStats(htmlText)
	meta.Username = username
	meta.Caption = caption
	meta.LikeCount, meta.HasLikes = likes, hasLikes
	meta.CommentCount, meta.HasComments = comments, hasComments
	meta.Fetched = true
	return meta
}
