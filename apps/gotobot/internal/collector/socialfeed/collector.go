// Package socialfeed contains the shared, controlled yt-dlp adapter used by
// X, Instagram, and TikTok content collectors. It is a list/discovery layer;
// delivery and task state remain in internal/collector.
package socialfeed

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"gotobot/internal/collector"
	"gotobot/internal/media/processrun"
)

type EntryLister interface {
	List(context.Context, string, int) ([]Entry, error)
}

type Entry struct {
	ID          string
	Kind        string
	WebpageURL  string
	Title       string
	Description string
	Text        string
	Uploader    string
	Channel     string
	PublishedAt time.Time
	Media       []EntryMedia
	Thumbnail   string
	AltText     string
	QuoteURL    string
	RepostOf    string
	LiveStatus  string
}

type EntryMedia struct {
	ID      string
	Type    string
	URL     string
	AltText string
}

type Config struct {
	Platform  string
	AccountID string
	TargetURL string
	Limit     int
	Kind      string
	Lister    EntryLister
	Now       func() time.Time
	// DeliveryNotBefore enables a one-time baseline boundary for an ownership handoff.
	DeliveryNotBefore time.Time
}

type Collector struct {
	platform          string
	accountID         string
	targetURL         string
	limit             int
	kind              string
	lister            EntryLister
	now               func() time.Time
	deliveryNotBefore time.Time
}

func NewCollector(cfg Config) (*Collector, error) {
	platform := normalize(cfg.Platform)
	account := normalize(strings.TrimPrefix(cfg.AccountID, "@"))
	if platform == "" || account == "" {
		return nil, errors.New("social collector platform and account are required")
	}
	if !isHTTPURL(cfg.TargetURL) {
		return nil, errors.New("social collector target URL must be HTTP(S)")
	}
	if cfg.Lister == nil {
		return nil, errors.New("social collector entry lister is required")
	}
	if cfg.Limit <= 0 {
		cfg.Limit = 20
	}
	if cfg.Limit > 100 {
		cfg.Limit = 100
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	kind := strings.TrimSpace(cfg.Kind)
	if kind == "" {
		kind = "post"
	}
	return &Collector{platform: platform, accountID: account, targetURL: strings.TrimSpace(cfg.TargetURL), limit: cfg.Limit, kind: kind, lister: cfg.Lister, now: cfg.Now, deliveryNotBefore: cfg.DeliveryNotBefore}, nil
}

func (c *Collector) SourceKey() string {
	if c == nil {
		return ""
	}
	return c.platform + ":" + c.accountID
}

func (c *Collector) Fetch(ctx context.Context, stored collectors.CollectorState) (collectors.FetchResult, error) {
	if c == nil || c.lister == nil {
		return collectors.FetchResult{}, errors.New("social collector is not configured")
	}
	if err := ctx.Err(); err != nil {
		return collectors.FetchResult{}, err
	}
	state, err := decodeCursor(stored.Cursor)
	if err != nil {
		return collectors.FetchResult{}, err
	}
	entries, err := c.lister.List(ctx, c.targetURL, c.limit)
	if err != nil {
		if ctx.Err() != nil {
			return collectors.FetchResult{}, ctx.Err()
		}
		if errors.Is(err, ErrInstagramDiscoveryAlreadyClaimed) {
			return collectors.FetchResult{}, ErrInstagramDiscoveryAlreadyClaimed
		}
		// Preserve only typed, bounded status codes from the source adapter.
		// Forwarding its original error text could expose cookies, tokens,
		// signed download links or other stderr from external processes.
		var sourceErr *collectors.CollectorError
		if errors.As(err, &sourceErr) {
			code := "source_discovery_http_failure"
			if c.platform == "instagram" {
				switch sourceErr.StatusCode {
				case 401, 403:
					code = "instagram_story_auth_required"
				case 429:
					code = "instagram_story_rate_limited"
				}
			} else if c.platform == "x" {
				switch sourceErr.StatusCode {
				case 401, 403:
					code = "x_source_auth_required"
				case 429:
					code = "x_source_rate_limited"
				}
			}
			return collectors.FetchResult{}, &collectors.CollectorError{
				Code: sourceErr.Code, StatusCode: sourceErr.StatusCode, RetryAfter: sourceErr.RetryAfter, Detail: sourceErr.Detail, Err: errors.New(code)}
		}
		if status := DiscoveryFailureStatus(err); status != 0 {
			code := "source_discovery_http_failure"
			switch c.platform {
			case "instagram":
				if status == 429 {
					code = "instagram_story_rate_limited"
				} else {
					code = "instagram_story_auth_required"
				}
			case "x":
				if status == 429 {
					code = "x_source_rate_limited"
				} else {
					code = "x_source_auth_required"
				}
			}
			return collectors.FetchResult{}, &collectors.CollectorError{
				StatusCode: status, RetryAfter: DiscoveryRetryAfter(err), Detail: DiscoveryFailureDetail(err), Err: errors.New(code)}
		}
		if c.platform == "instagram" && err.Error() == "instagram_story_fetch_failed" {
			return collectors.FetchResult{}, errors.New("instagram_story_fetch_failed")
		}
		return collectors.FetchResult{}, fmt.Errorf("%s source discovery failed", c.platform)
	}
	var cutoff time.Time
	if !c.deliveryNotBefore.IsZero() {
		if state.HandoffBaselineAt.IsZero() {
			// Write the boundary only when the runner durably commits this fetch.
			state.HandoffBaselineAt = c.now().UTC()
		}
		cutoff = c.deliveryNotBefore
		if state.HandoffBaselineAt.After(cutoff) {
			cutoff = state.HandoffBaselineAt
		}
	}
	seen := make(map[string]struct{}, len(state.SeenIDs))
	for _, id := range state.SeenIDs {
		seen[id] = struct{}{}
	}
	posts := make([]collectors.CollectedPost, 0, len(entries))
	for _, entry := range entries {
		id := stableEntryID(entry)
		if id == "" {
			continue
		}
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		state.SeenIDs = append(state.SeenIDs, id)
		if len(state.SeenIDs) > 1000 {
			state.SeenIDs = append([]string(nil), state.SeenIDs[len(state.SeenIDs)-1000:]...)
		}
		if !cutoff.IsZero() && stored.BaselineReady && !entry.PublishedAt.After(cutoff) {
			continue
		}
		posts = append(posts, normalizeEntry(c.platform, c.accountID, c.kind, entry, id, c.now().UTC()))
	}
	sort.SliceStable(posts, func(i, j int) bool {
		if posts[i].PublishedAt.Equal(posts[j].PublishedAt) {
			return posts[i].ExternalKey() < posts[j].ExternalKey()
		}
		if posts[i].PublishedAt.IsZero() {
			return false
		}
		if posts[j].PublishedAt.IsZero() {
			return true
		}
		return posts[i].PublishedAt.Before(posts[j].PublishedAt)
	})
	cursor, err := json.Marshal(state)
	if err != nil {
		return collectors.FetchResult{}, errors.New("encode social collector cursor")
	}
	return collectors.FetchResult{Cursor: string(cursor), Posts: posts}, nil
}

type cursor struct {
	SeenIDs             []string  `json:"seen_ids,omitempty"`
	LegacyLastVideoDate string    `json:"legacy_last_video_date,omitempty"`
	HandoffBaselineAt   time.Time `json:"handoff_baseline_at,omitzero"`
}

// MergeLegacyCursor preserves historical TikTok processed IDs and the legacy
// account progress marker inside the existing social-feed cursor. It is
// idempotent and does not discard newer IDs already owned by the Go runtime.
func MergeLegacyCursor(raw string, seenIDs []string, lastVideoDate string) (string, error) {
	state, err := decodeCursor(raw)
	if err != nil {
		return "", err
	}
	seen := make(map[string]struct{}, len(state.SeenIDs)+len(seenIDs))
	merged := make([]string, 0, len(state.SeenIDs)+len(seenIDs))
	for _, id := range append(append([]string(nil), state.SeenIDs...), seenIDs...) {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		merged = append(merged, id)
	}
	state.SeenIDs = merged
	lastVideoDate = strings.TrimSpace(lastVideoDate)
	if lastVideoDate != "" && lastVideoDate > state.LegacyLastVideoDate {
		state.LegacyLastVideoDate = lastVideoDate
	}
	encoded, err := json.Marshal(state)
	if err != nil {
		return "", errors.New("encode social collector cursor")
	}
	return string(encoded), nil
}

func decodeCursor(raw string) (cursor, error) {
	if strings.TrimSpace(raw) == "" {
		return cursor{}, nil
	}
	var value cursor
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		return cursor{}, errors.New("social collector cursor is corrupt")
	}
	return value, nil
}

func normalizeEntry(platform, account, kind string, entry Entry, id string, now time.Time) collectors.CollectedPost {
	kind = inferEntryKind(platform, kind, entry)
	text := strings.TrimSpace(entry.Text)
	if text == "" {
		text = strings.TrimSpace(entry.Title)
	}
	if description := strings.TrimSpace(entry.Description); description != "" && description != text {
		if text != "" {
			text += "\n\n" + description
		} else {
			text = description
		}
	}
	media := make([]collectors.MediaCandidate, 0, len(entry.Media)+1)
	for _, item := range entry.Media {
		if strings.TrimSpace(item.URL) == "" {
			continue
		}
		media = append(media, collectors.MediaCandidate{ID: item.ID, Type: item.Type, URL: item.URL, AltText: item.AltText})
	}
	if len(media) == 0 && entry.Thumbnail != "" {
		media = append(media, collectors.MediaCandidate{ID: id + "-thumbnail", Type: "jpg", URL: entry.Thumbnail, AltText: entry.AltText})
	}
	metadata := map[string]string{}
	if entry.QuoteURL != "" {
		metadata["quote_url"] = safePublicURL(entry.QuoteURL)
	}
	if entry.RepostOf != "" {
		metadata["repost_of"] = strings.TrimSpace(entry.RepostOf)
	}
	if entry.LiveStatus != "" {
		metadata["live_status"] = strings.TrimSpace(entry.LiveStatus)
	}
	return collectors.CollectedPost{
		Source:       collectors.SourceIdentity{Platform: platform, Account: account, ContentID: id},
		Kind:         kind,
		Author:       strings.TrimSpace(entry.Uploader + " " + entry.Channel),
		Text:         text,
		URL:          safePublicURL(entry.WebpageURL),
		PublishedAt:  entry.PublishedAt.UTC(),
		Media:        media,
		Metadata:     metadata,
		DiscoveredAt: now,
	}
}

func inferEntryKind(platform, fallback string, entry Entry) string {
	if strings.TrimSpace(entry.Kind) != "" {
		return strings.TrimSpace(entry.Kind)
	}
	page := strings.ToLower(entry.WebpageURL)
	switch normalize(platform) {
	case "instagram":
		if strings.Contains(page, "/stories/") {
			return "instagram_story"
		}
		if strings.Contains(page, "/reel/") || strings.Contains(page, "/reels/") {
			return "instagram_reel"
		}
		if len(entry.Media) > 1 {
			return "instagram_carousel"
		}
	case "tiktok":
		if len(entry.Media) > 0 && !entryHasVideo(entry) {
			return "tiktok_photo_post"
		}
	}
	return strings.TrimSpace(fallback)
}

func entryHasVideo(entry Entry) bool {
	for _, item := range entry.Media {
		typeName := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(item.Type), "."))
		switch typeName {
		case "mp4", "webm", "mov", "mkv", "m4v", "video":
			return true
		}
	}
	return false
}

func stableEntryID(entry Entry) string {
	if id := strings.TrimSpace(entry.ID); id != "" {
		return id
	}
	hash := sha256.Sum256([]byte(strings.TrimSpace(entry.WebpageURL) + "\x00" + entry.PublishedAt.UTC().Format(time.RFC3339Nano) + "\x00" + entry.Title + "\x00" + entry.Description))
	return "fallback-" + hex.EncodeToString(hash[:12])
}

type ProcessEntryLister struct {
	Path           string
	CookieFile     string
	Timeout        time.Duration
	MaxOutputBytes int
	Runner         func(context.Context, processrun.Options, string, ...string) (processrun.Result, error)
}

func (l ProcessEntryLister) List(ctx context.Context, targetURL string, limit int) ([]Entry, error) {
	return l.ListWithCookie(ctx, targetURL, limit, l.CookieFile)
}

func (l ProcessEntryLister) ListWithCookie(ctx context.Context, targetURL string, limit int, cookieFile string) ([]Entry, error) {
	if err := validateTargetURL(targetURL); err != nil {
		return nil, err
	}
	args, err := BuildYTDLPArgs(targetURL, cookieFile, limit)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(l.Path) == "" {
		return nil, errors.New("yt-dlp path is required")
	}
	runner := l.Runner
	if runner == nil {
		runner = processrun.RunWithOptions
	}
	if l.Timeout <= 0 {
		l.Timeout = 2 * time.Minute
	}
	commandCtx, cancel := context.WithTimeout(ctx, l.Timeout)
	defer cancel()
	result, err := runner(commandCtx, processrun.Options{MaxStdoutBytes: l.MaxOutputBytes, MaxStderrBytes: 32 * 1024}, l.Path, args...)
	if err != nil {
		return nil, newCookieFailure(result.Stdout + "\n" + result.Stderr + "\n" + err.Error())
	}
	// --ignore-errors can make yt-dlp exit zero after extractor failures. With
	// --no-warnings enabled, stderr is failure evidence rather than a harmless
	// warning channel; fail closed instead of turning it into an empty feed.
	if strings.TrimSpace(result.Stderr) != "" {
		return nil, newCookieFailure(result.Stderr)
	}
	entries, err := parseYTDLPOutput(result.Stdout)
	if err != nil {
		return nil, newCookieFailure(result.Stdout + "\n" + result.Stderr)
	}
	return entries, nil
}

func BuildYTDLPArgs(targetURL, cookieFile string, limit int) ([]string, error) {
	if err := validateTargetURL(targetURL); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	args := []string{"--dump-single-json", "--skip-download", "--no-warnings", "--ignore-errors", "--playlist-end", strconv.Itoa(limit)}
	if strings.TrimSpace(cookieFile) != "" {
		if !filepath.IsAbs(cookieFile) {
			return nil, errors.New("yt-dlp cookie path must be absolute")
		}
		args = append(args, "--cookies", filepath.Clean(cookieFile))
	}
	return append(args, strings.TrimSpace(targetURL)), nil
}

func parseYTDLPOutput(raw string) ([]Entry, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	var document struct {
		Entries []json.RawMessage `json:"entries"`
	}
	if strings.HasPrefix(raw, "{") {
		if err := json.Unmarshal([]byte(raw), &document); err == nil && len(document.Entries) > 0 {
			return decodeEntries(document.Entries)
		}
	}
	lines := strings.Split(raw, "\n")
	values := make([]json.RawMessage, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line != "" {
			values = append(values, json.RawMessage(line))
		}
	}
	return decodeEntries(values)
}

func decodeEntries(values []json.RawMessage) ([]Entry, error) {
	entries := make([]Entry, 0, len(values))
	for _, raw := range values {
		entry, err := decodeEntry(raw)
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

func decodeEntry(raw json.RawMessage) (Entry, error) {
	var wire struct {
		ID                 string          `json:"id"`
		WebpageURL         string          `json:"webpage_url"`
		OriginalURL        string          `json:"original_url"`
		Title              string          `json:"title"`
		Description        string          `json:"description"`
		Uploader           string          `json:"uploader"`
		Channel            string          `json:"channel"`
		Timestamp          json.RawMessage `json:"timestamp"`
		UploadDate         string          `json:"upload_date"`
		URL                string          `json:"url"`
		Thumbnail          string          `json:"thumbnail"`
		Ext                string          `json:"ext"`
		AltText            string          `json:"alt_title"`
		LiveStatus         string          `json:"live_status"`
		QuoteURL           string          `json:"quote_url"`
		RepostOf           string          `json:"repost_of"`
		RequestedDownloads []struct {
			ID       string `json:"id"`
			FormatID string `json:"format_id"`
			URL      string `json:"url"`
			Ext      string `json:"ext"`
			AltText  string `json:"alt_title"`
		} `json:"requested_downloads"`
		Entries []json.RawMessage `json:"entries"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return Entry{}, errors.New("decode yt-dlp source entry")
	}
	pageURL := strings.TrimSpace(wire.WebpageURL)
	if pageURL == "" {
		pageURL = strings.TrimSpace(wire.OriginalURL)
	}
	entry := Entry{ID: wire.ID, WebpageURL: pageURL, Title: wire.Title, Description: wire.Description, Uploader: wire.Uploader, Channel: wire.Channel, PublishedAt: parseEntryTime(wire.Timestamp, wire.UploadDate), Thumbnail: wire.Thumbnail, AltText: wire.AltText, LiveStatus: wire.LiveStatus, QuoteURL: wire.QuoteURL, RepostOf: wire.RepostOf}
	for _, item := range wire.RequestedDownloads {
		if strings.TrimSpace(item.URL) == "" {
			continue
		}
		id := strings.TrimSpace(item.ID)
		if id == "" {
			id = strings.TrimSpace(item.FormatID)
		}
		entry.Media = append(entry.Media, EntryMedia{ID: id, Type: item.Ext, URL: item.URL, AltText: item.AltText})
	}
	if len(entry.Media) == 0 && strings.TrimSpace(wire.URL) != "" {
		entry.Media = append(entry.Media, EntryMedia{ID: wire.ID, Type: wire.Ext, URL: wire.URL, AltText: wire.AltText})
	}
	// Instagram carousels and some social extractors expose child entries. Keep
	// them under the parent post so one source item remains one Task while all
	// resolved media artifacts are preserved.
	for _, childRaw := range wire.Entries {
		child, err := decodeEntry(childRaw)
		if err != nil {
			return Entry{}, err
		}
		for _, media := range child.Media {
			entry.Media = append(entry.Media, media)
		}
		if child.Thumbnail != "" && len(child.Media) == 0 {
			entry.Media = append(entry.Media, EntryMedia{ID: child.ID + "-image", Type: "jpg", URL: child.Thumbnail, AltText: child.AltText})
		}
	}
	return entry, nil
}

func parseEntryTime(raw json.RawMessage, uploadDate string) time.Time {
	if value, err := strconv.ParseInt(strings.Trim(string(raw), `"`), 10, 64); err == nil && value > 0 {
		return time.Unix(value, 0).UTC()
	}
	if len(uploadDate) == 8 {
		if value, err := time.Parse("20060102", uploadDate); err == nil {
			return value.UTC()
		}
	}
	return time.Time{}
}

func validateTargetURL(targetURL string) error {
	if !isHTTPURL(targetURL) {
		return errors.New("source target URL must be HTTP(S)")
	}
	return nil
}

func isHTTPURL(raw string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && parsed.Host != "" && (parsed.Scheme == "http" || parsed.Scheme == "https")
}

func safePublicURL(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return ""
	}
	query := parsed.Query()
	allowed := url.Values{}
	for _, key := range []string{"v", "id", "video_id", "post", "story"} {
		for _, value := range query[key] {
			if len(value) <= 200 {
				allowed.Add(key, value)
			}
		}
	}
	parsed.User = nil
	parsed.RawQuery = allowed.Encode()
	parsed.Fragment = ""
	return parsed.String()
}

func normalize(value string) string {
	return strings.ToLower(strings.TrimSpace(value))
}
