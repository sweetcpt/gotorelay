package socialfeed

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"gotobot/internal/collector"
	"gotobot/internal/security/cookiepool"
	"gotobot/internal/media/processrun"
)

const (
	galleryMessageError     = -1
	galleryMessageDirectory = 2
	galleryMessageURL       = 3
)

// GalleryDLProcessLister uses gallery-dl only as a controlled discovery/parser
// for sites where it has richer media metadata than yt-dlp (notably X and
// Instagram). It never lets gallery-dl write media files; actual downloads are
// still performed by the collector archive layer.
type GalleryDLProcessLister struct {
	Path           string
	CookieFile     string
	Platform       string
	Timeout        time.Duration
	MaxOutputBytes int
	Runner         func(context.Context, processrun.Options, string, ...string) (processrun.Result, error)
}

// InstagramPoolProcessLister runs discovery inside the same Python pool lease
// used by Monitor and Go media downloads. It never receives or copies Cookie
// bytes into the Go process.
type InstagramPoolProcessLister struct {
	PythonPath        string
	PoolScript        string
	Manifest          string
	SourceAccount     string
	Stream            string
	Operation         string
	SleepMin          time.Duration
	SleepMax          time.Duration
	DiscoveryInterval time.Duration
	GalleryDLPath     string
	Timeout           time.Duration
	MaxOutputBytes    int
	Runner            func(context.Context, processrun.Options, string, ...string) (processrun.Result, error)
}

func (l InstagramPoolProcessLister) List(ctx context.Context, targetURL string, limit int) ([]Entry, error) {
	if !filepath.IsAbs(strings.TrimSpace(l.PoolScript)) || !filepath.IsAbs(strings.TrimSpace(l.Manifest)) ||
		strings.TrimSpace(l.PythonPath) == "" || strings.TrimSpace(l.SourceAccount) == "" ||
		strings.TrimSpace(l.GalleryDLPath) == "" || !strings.HasPrefix(l.Operation, "discover:") {
		return nil, errors.New("Instagram shared pool discovery is not configured")
	}
	if l.Stream != "stories" && l.Stream != "feed_reels" {
		return nil, errors.New("Instagram stream is not supported by the shared pool adapter")
	}
	if l.Operation != "discover:"+strings.ToLower(strings.TrimSpace(l.SourceAccount))+":"+l.Stream {
		return nil, errors.New("Instagram shared pool operation does not match its source stream")
	}
	args, err := BuildGalleryDLArgs("instagram", targetURL, "", limit)
	if err != nil {
		return nil, err
	}
	if l.SleepMin < 0 || l.SleepMax < l.SleepMin || l.DiscoveryInterval < 0 {
		return nil, errors.New("Instagram shared pool discovery timing is invalid")
	}
	args = replaceOption(args, "sleep-request=", fmt.Sprintf("sleep-request=%g-%g", l.SleepMin.Seconds(), l.SleepMax.Seconds()))
	include := "posts,reels"
	if l.Stream == "stories" {
		include = "stories"
	}
	args = replaceOption(args, "extractor.instagram.include=", "extractor.instagram.include="+include)
	commandArgs := []string{"-I", "-B", l.PoolScript, "--discovery-interval", strconv.FormatFloat(l.DiscoveryInterval.Seconds(), 'f', -1, 64),
		l.Manifest, strings.ToLower(strings.TrimSpace(l.SourceAccount)), l.Operation,
		strconv.FormatFloat(l.SleepMin.Seconds(), 'f', -1, 64), strconv.FormatFloat(l.SleepMax.Seconds(), 'f', -1, 64),
		strconv.FormatFloat(max(time.Second, l.Timeout).Seconds(), 'f', -1, 64), l.GalleryDLPath}
	commandArgs = append(commandArgs, args...)
	runner := l.Runner
	if runner == nil {
		runner = processrun.RunWithOptions
	}
	maxOutput := l.MaxOutputBytes
	if maxOutput <= 0 {
		maxOutput = 8 * 1024 * 1024
	}
	commandCtx, cancel := context.WithTimeout(ctx, max(time.Second, l.Timeout))
	defer cancel()
	result, runErr := runner(commandCtx, processrun.Options{MaxStdoutBytes: maxOutput, MaxStderrBytes: 32 * 1024}, l.PythonPath, commandArgs...)
	if runErr != nil {
		return nil, classifyInstagramPoolDiscoveryFailure(result.Stderr)
	}
	return parseGalleryDLOutput(result.Stdout, "instagram", limit)
}

func replaceOption(args []string, prefix, value string) []string {
	for index, arg := range args {
		if strings.HasPrefix(arg, prefix) {
			args[index] = value
			return args
		}
	}
	return append(args, "-o", value)
}

func classifyInstagramPoolDiscoveryFailure(stderr string) error {
	if strings.Contains(stderr, "Instagram pool: discovery_already_claimed") {
		return ErrInstagramDiscoveryAlreadyClaimed
	}
	for _, row := range []struct {
		code   string
		status int
	}{
		{"auth_expired", 401}, {"access_denied", 403}, {"rate_limited", 429},
	} {
		if strings.Contains(stderr, "Instagram pool: "+row.code) {
			return &collectors.CollectorError{StatusCode: row.status, Err: errors.New("instagram_story_" + row.code)}
		}
	}
	return errors.New("instagram_story_pool_discovery_failed")
}

var ErrInstagramDiscoveryAlreadyClaimed = errors.New("instagram_discovery_already_claimed")

func (l GalleryDLProcessLister) List(ctx context.Context, targetURL string, limit int) ([]Entry, error) {
	return l.ListWithCookie(ctx, targetURL, limit, l.CookieFile)
}

func (l GalleryDLProcessLister) ListWithCookie(ctx context.Context, targetURL string, limit int, cookieFile string) ([]Entry, error) {
	if strings.TrimSpace(l.Path) == "" {
		return nil, errors.New("gallery-dl path is required")
	}
	args, err := BuildGalleryDLArgs(l.Platform, targetURL, cookieFile, limit)
	if err != nil {
		return nil, err
	}
	runner := l.Runner
	if runner == nil {
		runner = processrun.RunWithOptions
	}
	if l.Timeout <= 0 {
		l.Timeout = 2 * time.Minute
	}
	maxOutput := l.MaxOutputBytes
	if maxOutput <= 0 {
		maxOutput = 8 * 1024 * 1024
	}
	commandCtx, cancel := context.WithTimeout(ctx, l.Timeout)
	defer cancel()
	result, err := runner(commandCtx, processrun.Options{MaxStdoutBytes: maxOutput, MaxStderrBytes: 32 * 1024}, l.Path, args...)
	if err != nil {
		return nil, newCookieFailure(result.Stdout + "\n" + result.Stderr + "\n" + err.Error())
	}
	if terminalCookieFailure(result.Stderr) || galleryDLStderrFailure(result.Stderr) {
		return nil, newCookieFailure(result.Stderr)
	}
	entries, err := parseGalleryDLOutput(result.Stdout, normalize(l.Platform), limit)
	if err != nil {
		return nil, newCookieFailure(result.Stdout + "\n" + result.Stderr)
	}
	return entries, nil
}

// FallbackEntryLister keeps the project's mature gallery-dl path primary for
// X/Instagram while retaining yt-dlp as a bounded compatibility fallback.
// Empty-but-successful primary results are authoritative and do not trigger a
// second scrape.
type FallbackEntryLister struct {
	Primary  EntryLister
	Fallback EntryLister
}

func (l FallbackEntryLister) List(ctx context.Context, targetURL string, limit int) ([]Entry, error) {
	if l.Primary != nil {
		entries, err := l.Primary.List(ctx, targetURL, limit)
		if err == nil {
			return entries, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if terminalDiscoveryFailure(err) {
			return nil, sanitizedDiscoveryFailure(err)
		}
	}
	if l.Fallback == nil {
		return nil, errors.New("source discovery failed")
	}
	entries, err := l.Fallback.List(ctx, targetURL, limit)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if terminalDiscoveryFailure(err) {
			return nil, sanitizedDiscoveryFailure(err)
		}
		return nil, errors.New("source discovery failed")
	}
	return entries, nil
}

func (l FallbackEntryLister) ListWithCookie(ctx context.Context, targetURL string, limit int, cookieFile string) ([]Entry, error) {
	if l.Primary != nil {
		if primary, ok := l.Primary.(CookiePathLister); ok {
			entries, err := primary.ListWithCookie(ctx, targetURL, limit, cookieFile)
			if err == nil {
				return entries, nil
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if terminalDiscoveryFailure(err) {
				return nil, sanitizedDiscoveryFailure(err)
			}
		} else {
			entries, err := l.Primary.List(ctx, targetURL, limit)
			if err == nil {
				return entries, nil
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if terminalDiscoveryFailure(err) {
				return nil, sanitizedDiscoveryFailure(err)
			}
		}
	}
	if l.Fallback == nil {
		return nil, errors.New("source discovery failed")
	}
	if fallback, ok := l.Fallback.(CookiePathLister); ok {
		entries, err := fallback.ListWithCookie(ctx, targetURL, limit, cookieFile)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if terminalDiscoveryFailure(err) {
				return nil, sanitizedDiscoveryFailure(err)
			}
			return nil, errors.New("source discovery failed")
		}
		return entries, nil
	}
	entries, err := l.Fallback.List(ctx, targetURL, limit)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if terminalDiscoveryFailure(err) {
			return nil, sanitizedDiscoveryFailure(err)
		}
		return nil, errors.New("source discovery failed")
	}
	return entries, nil
}

func terminalDiscoveryFailure(err error) bool {
	switch DiscoveryFailureKind(err) {
	case cookiepool.OutcomeAuthRequired, cookiepool.OutcomeRateLimited, cookiepool.OutcomeRiskStop, cookiepool.OutcomeSourceChanged:
		return true
	default:
		return false
	}
}

func terminalCookieFailure(raw string) bool {
	switch cookiepool.ClassifyFailure(raw) {
	case cookiepool.OutcomeAuthRequired, cookiepool.OutcomeRateLimited, cookiepool.OutcomeRiskStop, cookiepool.OutcomeSourceChanged:
		return true
	default:
		return false
	}
}

func galleryDLStderrFailure(raw string) bool {
	for _, line := range strings.Split(raw, "\n") {
		line = strings.ToLower(strings.TrimSpace(line))
		if strings.Contains(line, "[error]") || strings.HasPrefix(line, "error:") || strings.HasPrefix(line, "fatal:") {
			return true
		}
	}
	return false
}

func BuildGalleryDLArgs(platform, targetURL, cookieFile string, limit int) ([]string, error) {
	if err := validateTargetURL(targetURL); err != nil {
		return nil, err
	}
	platform = normalize(platform)
	if platform != "x" && platform != "instagram" {
		return nil, errors.New("gallery-dl social platform is unsupported")
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	outputMode := "--dump-json"
	postLimit := limit
	if platform == "instagram" {
		// Instagram profile URLs are dispatch extractors. Resolve their child
		// post/reel extractors so the output contains actual media messages.
		outputMode = "--resolve-json"
	}
	if platform == "x" && postLimit <= 100 {
		// gallery-dl may expand a quoted target as an intermediary tweet. Give
		// those children room without reducing the caller-visible post limit.
		postLimit *= 2
		if postLimit > 200 {
			postLimit = 200
		}
	}
	args := []string{
		"--config-ignore",
		"--no-input",
		outputMode,
		"--simulate",
		"--post-range", "1-" + strconv.Itoa(postLimit),
	}
	if strings.TrimSpace(cookieFile) != "" {
		if !filepath.IsAbs(cookieFile) {
			return nil, errors.New("gallery-dl cookie path must be absolute")
		}
		args = append(args, "--cookies", filepath.Clean(cookieFile))
	}
	switch platform {
	case "x":
		// Preserve text-only posts as archive records, include repost/quote
		// material, use original-size images with explicit fallbacks, and let
		// gallery-dl select the highest-bitrate direct video variant.
		args = append(args,
			"-o", "extractor.twitter.text-tweets=true",
			"-o", "extractor.twitter.retweets=true",
			"-o", "extractor.twitter.quoted=true",
			"-o", "extractor.twitter.videos=true",
			"-o", "extractor.twitter.size=orig,4096x4096,large,medium,small",
		)
	case "instagram":
		// Profile URLs should cover regular posts and Reels. "merged" avoids
		// ytdl: pseudo URLs so the archive keeps ownership of the actual HTTP
		// download. Static Stories remain their original photo form.
		args = append(args,
			"-o", "extractor.instagram.include=posts,reels",
			"-o", "extractor.instagram.max-posts="+strconv.Itoa(limit),
			"-o", "extractor.instagram.user-cache=disk",
			"-o", "extractor.instagram.videos=merged",
			"-o", "extractor.instagram.static-videos=false",
			"-o", "sleep-request=30-60",
			"-o", "retries=0",
		)
	}
	return append(args, strings.TrimSpace(targetURL)), nil
}

type galleryMessage struct {
	Code int
	URL  string
	Meta map[string]any
}

func parseGalleryDLOutput(raw, platform string, limit int) ([]Entry, error) {
	messages, err := decodeGalleryMessages(raw)
	if err != nil {
		return nil, err
	}
	entries := make(map[string]*Entry)
	order := make([]string, 0)
	current := map[string]any(nil)
	// For X, gallery-dl marks an expanded quoted target with quote_id equal
	// to the parent tweet that quoted it. Keep that relationship separate so
	// the quoted target does not become a false independent monitored post.
	xQuoteParents := make(map[string]string)
	xTopLevel := make(map[string]bool)
	for _, msg := range messages {
		if msg.Code == galleryMessageError {
			return nil, errors.New("gallery-dl source discovery returned an extractor error")
		}
		if msg.Code != galleryMessageDirectory && msg.Code != galleryMessageURL {
			continue
		}
		meta := msg.Meta
		if msg.Code == galleryMessageDirectory {
			current = cloneMetadata(meta)
		} else if len(current) > 0 {
			meta = mergeMetadata(current, meta)
		}
		// Instagram Story directory messages describe the enclosing reel, not
		// an individual story item. Do not emit a phantom post for that reel;
		// subsequent URL messages carry per-item media_id values.
		if platform == "instagram" && msg.Code == galleryMessageDirectory && strings.EqualFold(firstMetadataString(meta, "type"), "story") && firstMetadataString(meta, "media_id") == "" {
			continue
		}
		key := galleryPostKey(platform, meta)
		if platform == "x" && key != "" && msg.Code == galleryMessageDirectory {
			if parentID := firstMetadataString(meta, "quote_id"); parentID != "" && parentID != "0" {
				xQuoteParents[key] = parentID
			} else {
				xTopLevel[key] = true
			}
		}
		if key == "" {
			continue
		}
		entry := entries[key]
		if entry == nil {
			value := galleryEntry(platform, meta, key)
			entry = &value
			entries[key] = entry
			order = append(order, key)
		} else {
			mergeGalleryEntry(entry, galleryEntry(platform, meta, key))
		}
		if msg.Code == galleryMessageURL && isHTTPURL(msg.URL) {
			media := galleryMedia(meta, msg.URL, len(entry.Media)+1)
			if media.URL != "" && !entryContainsMedia(*entry, media.URL) {
				entry.Media = append(entry.Media, media)
			}
		}
	}
	if platform == "x" {
		for childID, parentID := range xQuoteParents {
			child := entries[childID]
			parent := entries[parentID]
			if child != nil && parent != nil && parent.QuoteURL == "" {
				quoteURL := child.WebpageURL
				if quoteURL == "" {
					quoteURL = "https://x.com/i/web/status/" + url.PathEscape(childID)
				}
				parent.QuoteURL = quoteURL
			}
		}
	}
	result := make([]Entry, 0, len(order))
	for _, key := range order {
		if platform == "x" {
			if _, quotedChild := xQuoteParents[key]; quotedChild && !xTopLevel[key] {
				continue
			}
		}
		if entry := entries[key]; entry != nil {
			result = append(result, *entry)
		}
	}
	// gallery-dl's --post-range is applied by the extractor. A user profile can
	// dispatch more than one child extractor (e.g. Instagram posts + reels), so
	// enforce the caller's global upper bound as well.
	if limit > 0 && len(result) > limit {
		sort.SliceStable(result, func(i, j int) bool {
			if result[i].PublishedAt.Equal(result[j].PublishedAt) {
				return result[i].ID > result[j].ID
			}
			return result[i].PublishedAt.After(result[j].PublishedAt)
		})
		result = result[:limit]
	}
	return result, nil
}

// ParseInstagramGalleryOutput reuses the existing bounded gallery-dl parser
// for the native SQLite pool runner.
func ParseInstagramGalleryOutput(raw string, limit int) ([]Entry, error) {
	return parseGalleryDLOutput(raw, "instagram", limit)
}

func decodeGalleryMessages(raw string) ([]galleryMessage, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	// gallery-dl historically emits one JSON array for -j. Newer releases can
	// also emit JSONL. Accept both so collector correctness does not depend on a
	// recently introduced output.jsonl option.
	if decoded, err := decodeGalleryJSONValue([]byte(raw)); err == nil {
		return galleryMessagesFromDecoded(decoded)
	}
	messages := make([]galleryMessage, 0)
	scanner := bufio.NewScanner(strings.NewReader(raw))
	buffer := make([]byte, 64*1024)
	scanner.Buffer(buffer, 16*1024*1024)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		decoded, err := decodeGalleryJSONValue(line)
		if err != nil {
			return nil, errors.New("decode gallery-dl source output")
		}
		chunk, err := galleryMessagesFromDecoded(decoded)
		if err != nil {
			return nil, err
		}
		messages = append(messages, chunk...)
	}
	if err := scanner.Err(); err != nil {
		return nil, errors.New("read gallery-dl source output")
	}
	return messages, nil
}

func galleryMessagesFromDecoded(decoded any) ([]galleryMessage, error) {
	values, ok := decoded.([]any)
	if !ok || len(values) == 0 {
		return nil, errors.New("decode gallery-dl source output")
	}
	if _, nested := values[0].([]any); !nested {
		msg, err := galleryMessageFromValue(values)
		if err != nil {
			return nil, err
		}
		return []galleryMessage{msg}, nil
	}
	messages := make([]galleryMessage, 0, len(values))
	for _, value := range values {
		msg, err := galleryMessageFromValue(value)
		if err != nil {
			return nil, err
		}
		messages = append(messages, msg)
	}
	return messages, nil
}

func decodeGalleryJSONValue(raw []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return nil, errors.New("multiple JSON values")
		}
		return nil, err
	}
	return value, nil
}

func galleryMessageFromValue(value any) (galleryMessage, error) {
	parts, ok := value.([]any)
	if !ok || len(parts) < 2 {
		return galleryMessage{}, errors.New("decode gallery-dl source message")
	}
	code64, err := strconv.ParseInt(stringify(parts[0]), 10, 32)
	if err != nil {
		return galleryMessage{}, errors.New("decode gallery-dl source message code")
	}
	msg := galleryMessage{Code: int(code64)}
	switch msg.Code {
	case galleryMessageDirectory, galleryMessageError:
		msg.Meta, _ = parts[1].(map[string]any)
	case galleryMessageURL:
		if len(parts) < 3 {
			return galleryMessage{}, errors.New("decode gallery-dl URL message")
		}
		msg.URL = stringify(parts[1])
		msg.Meta, _ = parts[2].(map[string]any)
	default:
		if len(parts) >= 3 {
			msg.URL = stringify(parts[1])
			msg.Meta, _ = parts[2].(map[string]any)
		}
	}
	if msg.Meta == nil {
		msg.Meta = map[string]any{}
	}
	return msg, nil
}

func galleryPostKey(platform string, meta map[string]any) string {
	switch platform {
	case "x":
		return firstMetadataString(meta, "tweet_id", "id")
	case "instagram":
		kind := strings.ToLower(firstMetadataString(meta, "type"))
		if kind == "story" {
			if id := firstMetadataString(meta, "media_id"); id != "" {
				return id
			}
		}
		return firstMetadataString(meta, "post_id", "post_shortcode", "media_id", "shortcode", "id")
	default:
		return firstMetadataString(meta, "id")
	}
}

func galleryEntry(platform string, meta map[string]any, id string) Entry {
	entry := Entry{ID: id, PublishedAt: galleryTime(firstMetadata(meta, "date", "post_date"))}
	switch platform {
	case "x":
		entry.Text = firstMetadataString(meta, "content", "description")
		entry.Uploader = nestedMetadataString(meta, "author", "name")
		entry.Channel = nestedMetadataString(meta, "author", "nick")
		entry.WebpageURL = firstMetadataString(meta, "tweet_url", "post_url")
		if entry.WebpageURL == "" {
			entry.WebpageURL = "https://x.com/i/web/status/" + url.PathEscape(id)
		}
		if repost := firstMetadataString(meta, "retweet_id"); repost != "" && repost != "0" {
			entry.RepostOf = repost
		}
		entry.Kind = "x_post"
	case "instagram":
		entry.Description = firstMetadataString(meta, "description", "content")
		entry.Uploader = firstMetadataString(meta, "username")
		entry.Channel = firstMetadataString(meta, "fullname")
		entry.WebpageURL = firstMetadataString(meta, "post_url")
		kind := strings.ToLower(firstMetadataString(meta, "type"))
		switch kind {
		case "story":
			entry.Kind = "instagram_story"
		case "reel":
			entry.Kind = "instagram_reel"
		default:
			entry.Kind = "instagram_post"
		}
	}
	return entry
}

func galleryMedia(meta map[string]any, rawURL string, index int) EntryMedia {
	mediaID := firstMetadataString(meta, "media_id", "source_id", "id")
	if mediaID == "" {
		mediaID = fmt.Sprintf("media-%d", index)
	}
	ext := strings.TrimPrefix(strings.ToLower(firstMetadataString(meta, "extension", "ext")), ".")
	if ext == "" {
		if parsed, err := url.Parse(rawURL); err == nil {
			ext = strings.TrimPrefix(strings.ToLower(filepath.Ext(parsed.Path)), ".")
		}
	}
	return EntryMedia{ID: mediaID, Type: ext, URL: strings.TrimSpace(rawURL), AltText: firstMetadataString(meta, "description", "alt_text", "alt")}
}

func mergeGalleryEntry(dst *Entry, src Entry) {
	if dst.WebpageURL == "" {
		dst.WebpageURL = src.WebpageURL
	}
	if dst.Title == "" {
		dst.Title = src.Title
	}
	if dst.Description == "" {
		dst.Description = src.Description
	}
	if dst.Text == "" {
		dst.Text = src.Text
	}
	if dst.Uploader == "" {
		dst.Uploader = src.Uploader
	}
	if dst.Channel == "" {
		dst.Channel = src.Channel
	}
	if dst.PublishedAt.IsZero() {
		dst.PublishedAt = src.PublishedAt
	}
	if dst.QuoteURL == "" {
		dst.QuoteURL = src.QuoteURL
	}
	if dst.RepostOf == "" {
		dst.RepostOf = src.RepostOf
	}
	if dst.Kind == "" {
		dst.Kind = src.Kind
	}
}

func entryContainsMedia(entry Entry, rawURL string) bool {
	for _, media := range entry.Media {
		if media.URL == rawURL {
			return true
		}
	}
	return false
}

func cloneMetadata(src map[string]any) map[string]any {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[string]any, len(src))
	for key, value := range src {
		dst[key] = value
	}
	return dst
}

func mergeMetadata(base, override map[string]any) map[string]any {
	result := cloneMetadata(base)
	if result == nil {
		result = map[string]any{}
	}
	for key, value := range override {
		result[key] = value
	}
	return result
}

func firstMetadata(meta map[string]any, keys ...string) any {
	for _, key := range keys {
		if value, ok := meta[key]; ok && value != nil {
			return value
		}
	}
	return nil
}

func firstMetadataString(meta map[string]any, keys ...string) string {
	return stringify(firstMetadata(meta, keys...))
}

func nestedMetadataString(meta map[string]any, parent, key string) string {
	value, _ := meta[parent].(map[string]any)
	if value == nil {
		return ""
	}
	return stringify(value[key])
}

func stringify(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(typed)
	case json.Number:
		return typed.String()
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(typed), 'f', -1, 32)
	case int:
		return strconv.Itoa(typed)
	case int64:
		return strconv.FormatInt(typed, 10)
	case int32:
		return strconv.FormatInt(int64(typed), 10)
	case uint64:
		return strconv.FormatUint(typed, 10)
	case uint:
		return strconv.FormatUint(uint64(typed), 10)
	default:
		return strings.TrimSpace(fmt.Sprint(value))
	}
}

func galleryTime(value any) time.Time {
	raw := stringify(value)
	if raw == "" || raw == "0" {
		return time.Time{}
	}
	if seconds, err := strconv.ParseInt(raw, 10, 64); err == nil && seconds > 0 {
		return time.Unix(seconds, 0).UTC()
	}
	for _, layout := range []string{
		time.RFC3339Nano,
		"2006-01-02 15:04:05-07:00",
		"2006-01-02 15:04:05",
	} {
		if parsed, err := time.Parse(layout, raw); err == nil {
			return parsed.UTC()
		}
	}
	return time.Time{}
}
