// Package tiktok exposes TikTok post/photo discovery through a dedicated
// flat-playlist yt-dlp adapter preserving per-account start_date, 30-item
// recent scans, >7-day full historical backfill, and rate-limit/cursor safety.
// Media downloading is intentionally separate so the archive path can apply the
// legacy HD-source priority (tikdownloader -> snaptik -> yt-dlp) before upload.
package tiktok

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"gotobot/internal/collector"
	"gotobot/internal/collector/socialfeed"
	"gotobot/internal/security/cookiepool"
	"gotobot/internal/media/processrun"
)

const (
	defaultStartDate          = "19900101"
	defaultRecentPlaylistEnd  = 30
	defaultHistoryScanGapDays = 7
	defaultScanMaxRetries     = 4
	defaultScanRetryBaseDelay = 20 * time.Second
)

var errCookieFileUnavailable = errors.New("TikTok cookie file is unavailable")

type Config struct {
	AccountID   string
	TargetURL   string
	Limit       int
	StartDate   string
	Proxy       string
	CookieFile  string
	YTDLPPath   string
	CookiePool  *cookiepool.Pool
	CookieScope string

	// Optional overrides for testing.
	MaxRetries     int
	RetryBaseDelay time.Duration
	Now            func() time.Time
	Runner         func(context.Context, processrun.Options, string, ...string) (processrun.Result, error)
}

// PlaylistEntry represents a single item returned by yt-dlp flat-playlist.
type PlaylistEntry struct {
	ID          string
	UploadDate  string // YYYYMMDD or "" / "0" when missing
	Title       string
	WebpageURL  string
	Description string
	Kind        string
	Uploader    string
	Channel     string
	Media       []socialfeed.EntryMedia
	Thumbnail   string
}

// PlaylistScanResult is the raw output of a single flat-playlist scan attempt.
type PlaylistScanResult struct {
	Entries    []PlaylistEntry
	Stderr     string
	ReturnCode int
}

// PlaylistScanner lists TikTok account videos with an optional playlist limit
// (0 means unlimited full historical scan).
type PlaylistScanner interface {
	Scan(ctx context.Context, targetURL string, playlistEnd int) (PlaylistScanResult, error)
}

type tikTokCursor struct {
	SeenIDs             []string `json:"seen_ids,omitempty"`
	LegacyLastVideoDate string   `json:"legacy_last_video_date,omitempty"`
	LastCoverageAt      string   `json:"last_coverage_at,omitempty"`
	LastScanAt          string   `json:"last_scan_at,omitempty"`
	LastScanTotal       int      `json:"last_scan_total,omitempty"`
	LastScanLimited     bool     `json:"last_scan_limited,omitempty"`
	LastScanPartial     bool     `json:"last_scan_partial,omitempty"`
}

type collector struct {
	accountID      string
	targetURL      string
	recentLimit    int
	startDate      string
	scanner        PlaylistScanner
	cookiePool     *cookiepool.Pool
	cookieScope    string
	maxRetries     int
	retryBaseDelay time.Duration
	now            func() time.Time
}

func NewCollector(cfg Config) (collectors.Collector, error) {
	if strings.TrimSpace(cfg.YTDLPPath) == "" {
		return nil, errors.New("TikTok yt-dlp path is required")
	}
	scanner := FlatPlaylistScanner{
		YTDLPPath:   strings.TrimSpace(cfg.YTDLPPath),
		CookieFile:  strings.TrimSpace(cfg.CookieFile),
		Proxy:       strings.TrimSpace(cfg.Proxy),
		CookiePool:  cfg.CookiePool,
		CookieScope: strings.TrimSpace(cfg.CookieScope),
		Runner:      cfg.Runner,
	}
	return NewCollectorWithScanner(cfg, scanner)
}

// NewCollectorWithLister adapts a socialfeed.EntryLister for callers/tests
// that provide a socialfeed lister directly.
func NewCollectorWithLister(cfg Config, lister socialfeed.EntryLister) (collectors.Collector, error) {
	if lister == nil {
		return nil, errors.New("TikTok entry lister is required")
	}
	return NewCollectorWithScanner(cfg, entryListerAdapter{lister: lister})
}

func NewCollectorWithScanner(cfg Config, scanner PlaylistScanner) (collectors.Collector, error) {
	if scanner == nil {
		return nil, errors.New("TikTok playlist scanner is required")
	}
	account := normalizeTikTokAccount(cfg.AccountID)
	if account == "" {
		return nil, errors.New("TikTok account ID is required")
	}
	targetURL := strings.TrimSpace(cfg.TargetURL)
	if !absoluteHTTPURL(targetURL) {
		return nil, errors.New("TikTok target URL must be HTTP(S)")
	}
	recentLimit := cfg.Limit
	if recentLimit <= 0 {
		recentLimit = defaultRecentPlaylistEnd
	}
	startDate := normalizeStartDate(cfg.StartDate)
	if strings.TrimSpace(cfg.StartDate) != "" && parseLegacyDate(strings.TrimSpace(cfg.StartDate)).IsZero() {
		return nil, errors.New("invalid TikTok start_date; expected YYYYMMDD")
	}
	maxRetries := cfg.MaxRetries
	if maxRetries <= 0 {
		maxRetries = defaultScanMaxRetries
	}
	retryBase := cfg.RetryBaseDelay
	if retryBase < 0 {
		retryBase = 0
	} else if retryBase == 0 && cfg.MaxRetries == 0 {
		retryBase = defaultScanRetryBaseDelay
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &collector{
		accountID:      account,
		targetURL:      targetURL,
		recentLimit:    recentLimit,
		startDate:      startDate,
		scanner:        scanner,
		cookiePool:     cfg.CookiePool,
		cookieScope:    strings.TrimSpace(cfg.CookieScope),
		maxRetries:     maxRetries,
		retryBaseDelay: retryBase,
		now:            nowFn,
	}, nil
}

func (c *collector) SourceKey() string {
	if c == nil {
		return ""
	}
	return "tiktok:" + c.accountID
}

func (c *collector) Fetch(ctx context.Context, stored collectors.CollectorState) (collectors.FetchResult, error) {
	if c == nil || c.scanner == nil {
		return collectors.FetchResult{}, errors.New("TikTok collector is not configured")
	}
	if err := ctx.Err(); err != nil {
		return collectors.FetchResult{}, err
	}
	cur, err := decodeTikTokCursor(stored.Cursor)
	if err != nil {
		return collectors.FetchResult{}, err
	}
	now := c.now().UTC()
	playlistEnd := scanPlaylistEnd(cur.LegacyLastVideoDate, now, c.recentLimit)
	// A successfully persisted discovery coverage marker is separate from
	// the historical upload date. Otherwise an old import forces an expensive
	// full scan forever, even after a complete discovery pass.
	if covered, err := time.Parse(time.RFC3339, cur.LastCoverageAt); err == nil && !covered.After(now) {
		playlistEnd = scanPlaylistEnd(covered.UTC().Format("20060102"), now, c.recentLimit)
	}
	if cur.LastScanPartial {
		playlistEnd = 0
	}

	var scanResult PlaylistScanResult
	var scanOK bool
	var scanPartial bool
	var lastErr error
	for attempt := 1; attempt <= c.maxRetries; attempt++ {
		if err := ctx.Err(); err != nil {
			return collectors.FetchResult{}, err
		}
		res, scanErr := c.scanner.Scan(ctx, c.targetURL, playlistEnd)
		if errors.Is(scanErr, errCookieFileUnavailable) {
			return collectors.FetchResult{}, scanErr
		}
		stderr := strings.TrimSpace(res.Stderr)
		rateLimited := isRateLimitText(stderr)
		if scanErr != nil {
			if ctx.Err() != nil {
				return collectors.FetchResult{}, ctx.Err()
			}
			if isRateLimitText(scanErr.Error()) {
				rateLimited = true
			}
			lastErr = scanErr
		}

		// If entries were retrieved despite trailing stderr/rate-limit warnings,
		// treat the scan as usable while recording partial coverage if applicable.
		if len(res.Entries) > 0 {
			scanResult = res
			scanOK = true
			scanPartial = scanErr != nil || res.ReturnCode != 0 || stderr != "" || rateLimited
			if rateLimited {
				log.Printf("[tiktok:%s] list retrieved (%d items); partial coverage due to rate limit", c.accountID, len(res.Entries))
			}
			if playlistEnd > 0 && len(res.Entries) >= playlistEnd {
				log.Printf("[tiktok:%s] scan coverage capped at %d items; historical completeness is not guaranteed", c.accountID, playlistEnd)
			}
			break
		}

		// Genuine empty list: zero exit code, no error, and no stderr.
		if scanErr == nil && res.ReturnCode == 0 && stderr == "" {
			scanResult = res
			scanOK = true
			break
		}

		if rateLimited {
			lastErr = &collectors.CollectorError{
				StatusCode: detectRateLimitStatus(stderr, scanErr),
				RetryAfter: socialfeed.DiscoveryRetryAfter(errors.New(stderr)),
				Err:        errors.New("tiktok_source_rate_limited"),
			}
		} else if lastErr == nil {
			lastErr = errors.New("tiktok source discovery failed")
		}

		if attempt < c.maxRetries && c.retryBaseDelay > 0 {
			wait := c.retryBaseDelay * time.Duration(attempt)
			log.Printf("[tiktok:%s] empty/failed scan (attempt %d/%d), retrying in %s", c.accountID, attempt, c.maxRetries, wait)
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return collectors.FetchResult{}, ctx.Err()
			case <-timer.C:
			}
		}
	}

	if !scanOK {
		if lastErr == nil {
			lastErr = errors.New("tiktok source discovery failed")
		}
		return collectors.FetchResult{}, lastErr
	}

	seen := make(map[string]struct{}, len(cur.SeenIDs))
	for _, id := range cur.SeenIDs {
		seen[id] = struct{}{}
	}

	posts := make([]collectors.CollectedPost, 0, len(scanResult.Entries))
	hasMissingDate := false
	knownTail := false
	// A known item at the oldest end of a limited scan is a conservative
	// overlap marker. A pinned/known item at the beginning is not enough.
	if n := len(scanResult.Entries); n > 0 {
		tail := scanResult.Entries[n-1]
		_, knownTail = seen[strings.TrimSpace(tail.ID)]
		if date := normalizeEntryDate(tail.UploadDate); date != "" && date < c.startDate {
			knownTail = true
		}
	}
	for _, entry := range scanResult.Entries {
		id := strings.TrimSpace(entry.ID)
		if id == "" || strings.EqualFold(id, "NA") {
			scanPartial = true
			continue
		}
		if _, exists := seen[id]; exists {
			continue
		}
		uploadDate := normalizeEntryDate(entry.UploadDate)
		if uploadDate == "" {
			// Do not silently drop items whose upload_date is missing; mark so
			// completion cursors are not prematurely advanced past them.
			hasMissingDate = true
		} else if uploadDate < c.startDate {
			continue
		}
		seen[id] = struct{}{}
		cur.SeenIDs = append(cur.SeenIDs, id)
		posts = append(posts, c.toCollectedPost(entry, id, uploadDate, now))
	}

	// Sort chronologically by (date, id) ascending, matching legacy behavior.
	// Items with missing date ("") sort first or last deterministically; keep
	// missing-date items after dated ones or ordered by ID so dated items
	// progress cleanly.
	sort.SliceStable(posts, func(i, j int) bool {
		di := posts[i].Metadata["tiktok_upload_date"]
		dj := posts[j].Metadata["tiktok_upload_date"]
		if di != dj {
			if di == "" {
				return false
			}
			if dj == "" {
				return true
			}
			return di < dj
		}
		return posts[i].Source.ContentID < posts[j].Source.ContentID
	})

	cur.LastScanAt = now.Format(time.RFC3339)
	cur.LastScanTotal = len(scanResult.Entries)
	cur.LastScanLimited = playlistEnd > 0 && len(scanResult.Entries) >= playlistEnd
	cur.LastScanPartial = hasMissingDate || scanPartial || (cur.LastScanLimited && !knownTail)
	if !cur.LastScanPartial {
		// Runner persists this cursor only after every discovered post has
		// been handled successfully. It is not an upload receipt.
		cur.LastCoverageAt = now.Format(time.RFC3339)
	}

	encoded, err := json.Marshal(cur)
	if err != nil {
		return collectors.FetchResult{}, errors.New("encode TikTok collector cursor")
	}
	return collectors.FetchResult{Cursor: string(encoded), Posts: posts}, nil
}

func (c *collector) toCollectedPost(entry PlaylistEntry, id, uploadDate string, now time.Time) collectors.CollectedPost {
	pageURL := strings.TrimSpace(entry.WebpageURL)
	if pageURL == "" || strings.EqualFold(pageURL, "NA") {
		pageURL = canonicalTikTokVideoURL(c.accountID, id)
	}
	publishedAt := parseLegacyDate(uploadDate)
	title := strings.TrimSpace(entry.Title)
	if strings.EqualFold(title, "NA") {
		title = ""
	}
	text := title
	if desc := strings.TrimSpace(entry.Description); desc != "" && desc != text {
		if text != "" {
			text += "\n\n" + desc
		} else {
			text = desc
		}
	}
	kind := strings.TrimSpace(entry.Kind)
	if kind == "" {
		kind = "tiktok_post"
	}

	media := make([]collectors.MediaCandidate, 0, len(entry.Media)+1)
	if kind != "tiktok_photo_post" {
		// TikTok video artifacts never trust a discovery-time direct media URL.
		// Archive-time download re-resolves via tikdownloader -> snaptik -> yt-dlp.
		media = append(media, collectors.MediaCandidate{ID: id, Type: "mp4", URL: pageURL})
	}
	for _, m := range entry.Media {
		if strings.TrimSpace(m.URL) == "" {
			continue
		}
		cand := collectors.MediaCandidate{ID: m.ID, Type: m.Type, URL: m.URL, AltText: m.AltText}
		if kind == "tiktok_photo_post" || isTikTokImageCandidate(cand) {
			media = append(media, cand)
		}
	}
	if entry.Thumbnail != "" {
		media = append(media, collectors.MediaCandidate{ID: id + "-thumbnail", Type: "jpg", URL: entry.Thumbnail})
	}

	metadata := map[string]string{
		"tiktok_upload_date": uploadDate,
	}
	if uploadDate == "" {
		metadata["tiktok_missing_date"] = "true"
	}

	return collectors.CollectedPost{
		Source:       collectors.SourceIdentity{Platform: "tiktok", Account: c.accountID, ContentID: id},
		Kind:         kind,
		Author:       strings.TrimSpace(entry.Uploader + " " + entry.Channel),
		Text:         text,
		URL:          pageURL,
		PublishedAt:  publishedAt,
		Media:        media,
		Metadata:     metadata,
		DiscoveredAt: now,
	}
}

// FlatPlaylistScanner executes yt-dlp --flat-playlist matching the legacy
// TikTok discovery command, without the 100-item cap when playlistEnd == 0.
type FlatPlaylistScanner struct {
	YTDLPPath   string
	CookieFile  string
	Proxy       string
	Timeout     time.Duration
	CookiePool  *cookiepool.Pool
	CookieScope string
	Runner      func(context.Context, processrun.Options, string, ...string) (processrun.Result, error)
}

func (s FlatPlaylistScanner) Scan(ctx context.Context, targetURL string, playlistEnd int) (PlaylistScanResult, error) {
	if !absoluteHTTPURL(targetURL) {
		return PlaylistScanResult{}, errors.New("TikTok target URL must be HTTP(S)")
	}
	if strings.TrimSpace(s.YTDLPPath) == "" {
		return PlaylistScanResult{}, errors.New("yt-dlp path is required")
	}
	cookieFile := strings.TrimSpace(s.CookieFile)
	var lease cookiepool.Lease
	if s.CookiePool != nil && s.CookieScope != "" && (s.CookiePool.HasAssignments(s.CookieScope) || s.CookiePool.HasExplicitScope(s.CookieScope)) {
		acquired, err := s.CookiePool.Acquire(ctx, s.CookieScope)
		if err != nil {
			return PlaylistScanResult{}, err
		}
		lease = acquired
		if lease.Path != "" {
			cookieFile = lease.Path
		}
	}

	if cookieFile != "" {
		info, err := os.Stat(cookieFile)
		if err != nil || !info.Mode().IsRegular() {
			return PlaylistScanResult{}, errCookieFileUnavailable
		}
	}
	args := BuildFlatPlaylistArgs(targetURL, cookieFile, s.Proxy, playlistEnd)
	runner := s.Runner
	if runner == nil {
		runner = processrun.RunWithOptions
	}
	timeout := s.Timeout
	if timeout <= 0 {
		timeout = 3 * time.Minute
	}
	cmdCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	res, err := runner(cmdCtx, processrun.Options{MaxStdoutBytes: 8 * 1024 * 1024, MaxStderrBytes: 64 * 1024}, s.YTDLPPath, args...)
	entries := parseFlatPlaylistOutput(res.Stdout, targetURL)

	if s.CookiePool != nil && lease.CookieID != "" {
		if len(entries) > 0 || (err == nil && strings.TrimSpace(res.Stderr) == "") {
			_ = s.CookiePool.Report(ctx, lease, cookiepool.OutcomeSuccess, 0)
		} else {
			failureText := res.Stderr
			if err != nil {
				failureText += "\n" + err.Error()
			}
			_ = s.CookiePool.Report(ctx, lease, cookiepool.ClassifyFailure(failureText), cookiepool.RetryAfterFromText(failureText))
		}
	}

	// processrun captures bounded tails. A saturated buffer is not proof
	// that the complete list was received.
	if len(res.Stdout) >= 8*1024*1024 {
		err = errors.New("TikTok playlist output reached capture limit")
	}
	return PlaylistScanResult{
		Entries:    entries,
		Stderr:     res.Stderr,
		ReturnCode: res.ExitCode,
	}, err
}

// BuildFlatPlaylistArgs constructs yt-dlp arguments for TikTok flat-playlist
// scanning. When playlistEnd <= 0, --playlist-end is omitted for full backfill.
func BuildFlatPlaylistArgs(targetURL, cookieFile, proxy string, playlistEnd int) []string {
	args := []string{
		"--flat-playlist",
		"--skip-download",
		"--no-warnings",
		"--print", "%(id)s\t%(upload_date)s\t%(title)s\t%(webpage_url)s",
		"--sleep-requests", "1",
		"--sleep-interval", "1",
		"--max-sleep-interval", "2",
	}
	if playlistEnd > 0 {
		args = append(args, "--playlist-end", strconv.Itoa(playlistEnd))
	}
	if strings.TrimSpace(cookieFile) != "" {
		args = append(args, "--cookies", filepath.Clean(strings.TrimSpace(cookieFile)))
	}
	if strings.TrimSpace(proxy) != "" {
		args = append(args, "--proxy", strings.TrimSpace(proxy))
	}
	return append(args, strings.TrimSpace(targetURL))
}

func parseFlatPlaylistOutput(raw, targetURL string) []PlaylistEntry {
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	entries := make([]PlaylistEntry, 0, len(lines))
	account := normalizeTikTokAccount(targetURL)
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		parts := strings.SplitN(line, "\t", 4)
		if len(parts) < 2 {
			continue
		}
		vid := strings.TrimSpace(parts[0])
		if vid == "" || strings.EqualFold(vid, "NA") {
			continue
		}
		uploadDate := normalizeEntryDate(parts[1])
		title := ""
		if len(parts) > 2 {
			t := strings.TrimSpace(parts[2])
			if !strings.EqualFold(t, "NA") {
				title = t
			}
		}
		pageURL := ""
		if len(parts) > 3 {
			u := strings.TrimSpace(parts[3])
			if u != "" && !strings.EqualFold(u, "NA") {
				pageURL = u
			}
		}
		if pageURL == "" && account != "" {
			pageURL = canonicalTikTokVideoURL(account, vid)
		}
		entries = append(entries, PlaylistEntry{
			ID:         vid,
			UploadDate: uploadDate,
			Title:      title,
			WebpageURL: pageURL,
		})
	}
	return entries
}

// scanPlaylistEnd returns 0 (unlimited backfill) when lastVideoDate is missing,
// invalid, or more than 7 days older than today; otherwise returns recentLimit.
func scanPlaylistEnd(lastVideoDate string, now time.Time, recentLimit int) int {
	if recentLimit <= 0 {
		recentLimit = defaultRecentPlaylistEnd
	}
	lastDate := parseLegacyDate(lastVideoDate)
	if lastDate.IsZero() {
		return 0
	}
	today := time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day(), 0, 0, 0, 0, time.UTC)
	gap := today.Sub(lastDate)
	if gap > time.Duration(defaultHistoryScanGapDays)*24*time.Hour {
		return 0
	}
	return recentLimit
}

func decodeTikTokCursor(raw string) (tikTokCursor, error) {
	if strings.TrimSpace(raw) == "" {
		return tikTokCursor{}, nil
	}
	var cur tikTokCursor
	if err := json.Unmarshal([]byte(raw), &cur); err != nil {
		return tikTokCursor{}, errors.New("TikTok collector cursor is corrupt")
	}
	return cur, nil
}

func normalizeStartDate(raw string) string {
	raw = strings.TrimSpace(raw)
	if len(raw) == 8 && !parseLegacyDate(raw).IsZero() {
		return raw
	}
	return defaultStartDate
}

func normalizeEntryDate(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "0" || strings.EqualFold(raw, "NA") {
		return ""
	}
	if len(raw) == 8 && !parseLegacyDate(raw).IsZero() {
		return raw
	}
	return ""
}

func isRateLimitText(text string) bool {
	lower := strings.ToLower(text)
	return strings.Contains(lower, "403") ||
		strings.Contains(lower, "429") ||
		strings.Contains(lower, "forbidden") ||
		strings.Contains(lower, "too many")
}

func detectRateLimitStatus(stderr string, err error) int {
	combined := stderr
	if err != nil {
		combined += " " + err.Error()
	}
	if strings.Contains(combined, "429") || strings.Contains(strings.ToLower(combined), "too many") {
		return 429
	}
	return 403
}

type entryListerAdapter struct {
	lister socialfeed.EntryLister
}

func (a entryListerAdapter) Scan(ctx context.Context, targetURL string, playlistEnd int) (PlaylistScanResult, error) {
	entries, err := a.lister.List(ctx, targetURL, playlistEnd)
	if err != nil {
		return PlaylistScanResult{}, err
	}
	out := make([]PlaylistEntry, 0, len(entries))
	for _, e := range entries {
		dateStr := ""
		if !e.PublishedAt.IsZero() {
			dateStr = e.PublishedAt.UTC().Format("20060102")
		}
		out = append(out, PlaylistEntry{
			ID:          e.ID,
			UploadDate:  dateStr,
			Title:       e.Title,
			WebpageURL:  e.WebpageURL,
			Description: e.Description,
			Kind:        e.Kind,
			Uploader:    e.Uploader,
			Channel:     e.Channel,
			Media:       e.Media,
			Thumbnail:   e.Thumbnail,
		})
	}
	return PlaylistScanResult{Entries: out}, nil
}

func isTikTokImageCandidate(media collectors.MediaCandidate) bool {
	typeName := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(media.Type), "."))
	switch typeName {
	case "jpg", "jpeg", "png", "webp", "gif", "avif", "thumbnail":
		return true
	default:
		return false
	}
}
