// Package instagram exposes Instagram discovery through the common controlled
// media parser. The configured runtime uses StoriesOnly; the combined mode is
// retained for explicit legacy callers. Story failures are never "no update".
package instagram

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"strings"
	"time"

	"gotobot/internal/collector"
	"gotobot/internal/collector/socialfeed"
	instagrammedia "gotobot/internal/media/instagram"
	"gotobot/internal/security/cookiepool"
)

type Config struct {
	AccountID     string
	TargetURL     string
	Limit         int
	CookieFile    string
	GalleryDLPath string
	YTDLPPath     string
	IncludeStory  bool
	// StoriesOnly ignores the legacy Feed/IncludeStory mode and requests only Stories.
	StoriesOnly    bool
	CookiePool     *cookiepool.Pool
	CookieScope    string
	PoolPythonPath string
	PoolScript     string
	PoolManifest   string
	PoolSleepMin   time.Duration
	PoolSleepMax   time.Duration
	Streams        []string
	// PoolRunner is the shared SQLite runtime injected by main via bootstrap.
	PoolRunner InstagramPoolRunner
	// Explicit for verified public profiles only; never enables a Cookie or direct fallback.
	PublicStories *instagrammedia.Client
}

type InstagramPoolRunner interface {
	RunInstagram(context.Context, string, string, time.Duration, string, ...string) (string, error)
	ManifestPath() string
}

func NewCollector(cfg Config) (collectors.Collector, error) {
	streams := cfg.Streams
	if len(streams) == 0 {
		streams = []string{StreamStories}
	}
	created := make(map[string]collectors.Collector, len(streams))
	intervals := make(map[string]time.Duration, len(streams))
	for _, rawStream := range streams {
		stream := strings.ToLower(strings.TrimSpace(rawStream))
		if stream != StreamStories && stream != StreamFeedReels {
			return nil, errors.New("unsupported Instagram stream")
		}
		if _, duplicate := created[stream]; duplicate {
			return nil, errors.New("duplicate Instagram stream")
		}
		var lister socialfeed.EntryLister
		if cfg.PublicStories != nil {
			if stream != StreamStories {
				return nil, errors.New("Instagram third-party discovery currently supports only the Stories stream")
			}
			lister = publicStoryLister{client: cfg.PublicStories}
		} else if strings.TrimSpace(cfg.PoolManifest) != "" {
			if cfg.PoolRunner == nil || cfg.PoolRunner.ManifestPath() != cfg.PoolManifest || strings.TrimSpace(cfg.GalleryDLPath) == "" {
				return nil, errors.New("Instagram SQLite shared pool runner is not configured")
			}
			interval := 6 * time.Hour
			if stream == StreamFeedReels {
				interval = 12 * time.Hour
			}
			lister = sqlitePoolLister{runner: cfg.PoolRunner, source: cfg.AccountID, stream: stream, interval: interval, galleryDL: cfg.GalleryDLPath, low: cfg.PoolSleepMin, high: cfg.PoolSleepMax}
		} else if strings.TrimSpace(cfg.GalleryDLPath) != "" {
			lister = socialfeed.GalleryDLProcessLister{Path: cfg.GalleryDLPath, CookieFile: cfg.CookieFile, Platform: "instagram"}
			if strings.TrimSpace(cfg.YTDLPPath) != "" {
				lister = socialfeed.FallbackEntryLister{Primary: lister, Fallback: socialfeed.ProcessEntryLister{Path: cfg.YTDLPPath, CookieFile: cfg.CookieFile}}
			}
		} else if strings.TrimSpace(cfg.YTDLPPath) != "" {
			lister = socialfeed.ProcessEntryLister{Path: cfg.YTDLPPath, CookieFile: cfg.CookieFile}
		} else {
			return nil, errors.New("Instagram gallery-dl or yt-dlp path is required")
		}
		if cfg.PublicStories == nil {
			lister = wrapCookieScope(cfg, lister)
		}
		if stream == StreamStories {
			storyURL, err := instagramStoryURL(cfg.AccountID, cfg.TargetURL)
			if err != nil {
				return nil, err
			}
			lister = combinedLister{feed: lister, storyURL: storyURL, storiesOnly: true}
		}
		inner, err := socialfeed.NewCollector(socialfeed.Config{Platform: "instagram", AccountID: cfg.AccountID, TargetURL: cfg.TargetURL, Limit: cfg.Limit, Kind: "instagram_post", Lister: lister})
		if err != nil {
			return nil, err
		}
		created[stream] = inner
		intervals[stream] = 6 * time.Hour
		if stream == StreamFeedReels {
			intervals[stream] = 12 * time.Hour
		}
	}
	return NewStreamCollector(cfg.AccountID, created, nil, intervals)
}

func wrapCookieScope(cfg Config, lister socialfeed.EntryLister) socialfeed.EntryLister {
	if strings.TrimSpace(cfg.PoolManifest) != "" {
		return lister
	}
	if cfg.CookiePool == nil || strings.TrimSpace(cfg.CookieScope) == "" || (!cfg.CookiePool.HasAssignments(cfg.CookieScope) && !cfg.CookiePool.HasExplicitScope(cfg.CookieScope)) {
		return lister
	}
	return socialfeed.CookieScopedLister{Pool: cfg.CookiePool, ScopeID: cfg.CookieScope, Lister: lister, FixedSingle: true}
}

func NewCollectorWithLister(cfg Config, lister socialfeed.EntryLister) (collectors.Collector, error) {
	if lister == nil {
		return nil, errors.New("Instagram entry lister is required")
	}
	if cfg.StoriesOnly || cfg.IncludeStory {
		storyURL, err := instagramStoryURL(cfg.AccountID, cfg.TargetURL)
		if err != nil {
			return nil, err
		}
		lister = combinedLister{feed: lister, storyURL: storyURL, storiesOnly: cfg.StoriesOnly}
	}
	return socialfeed.NewCollector(socialfeed.Config{Platform: "instagram", AccountID: cfg.AccountID, TargetURL: cfg.TargetURL, Limit: cfg.Limit, Kind: "instagram_post", Lister: lister})
}

type combinedLister struct {
	feed        socialfeed.EntryLister
	storyURL    string
	storiesOnly bool
}

func (l combinedLister) List(ctx context.Context, targetURL string, limit int) ([]socialfeed.Entry, error) {
	var feed []socialfeed.Entry
	if !l.storiesOnly {
		var err error
		feed, err = l.feed.List(ctx, targetURL, limit)
		if err != nil {
			return nil, err
		}
	}
	stories, err := l.feed.List(ctx, l.storyURL, limit)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, socialfeed.ErrInstagramDiscoveryAlreadyClaimed) {
			return nil, socialfeed.ErrInstagramDiscoveryAlreadyClaimed
		}
		var lookup *instagrammedia.StoryLookupError
		if errors.As(err, &lookup) {
			return nil, &collectors.CollectorError{Code: collectors.ErrCodeStoryUnconfirmed, Detail: lookup.Error(), Err: lookup}
		}
		var classified *collectors.CollectorError
		if errors.As(err, &classified) {
			switch classified.StatusCode {
			case 401, 403, 429:
				return nil, &collectors.CollectorError{
					StatusCode: classified.StatusCode, RetryAfter: classified.RetryAfter,
					Err: errors.New("instagram_story_discovery_blocked"),
				}
			}
		}
		// Source fetch errors must never be rendered as "no new Stories".
		// Distinguish only recognized safe failure classes; do not echo the
		// underlying stderr, URL, cookie path or account information.
		switch socialfeed.DiscoveryFailureKind(err) {
		case cookiepool.OutcomeAuthRequired:
			status := socialfeed.DiscoveryFailureStatus(err)
			if status != 403 {
				status = 401
			}
			return nil, &collectors.CollectorError{StatusCode: status, Err: errors.New("instagram_story_auth_required")}
		case cookiepool.OutcomeRateLimited:
			return nil, &collectors.CollectorError{StatusCode: 429, RetryAfter: socialfeed.DiscoveryRetryAfter(err), Err: errors.New("instagram_story_rate_limited")}
		default:
			return nil, errors.New("instagram_story_fetch_failed")
		}
	}
	result := make([]socialfeed.Entry, 0, len(feed)+len(stories))
	for _, entry := range feed {
		result = append(result, entry)
	}
	for _, entry := range stories {
		entry.Kind = "instagram_story"
		result = append(result, entry)
	}
	return result, nil
}

var instagramProfileHandlePattern = regexp.MustCompile(`^[A-Za-z0-9._]{1,30}$`)

func instagramStoryURL(accountID, targetURL string) (string, error) {
	account := strings.TrimPrefix(strings.TrimSpace(accountID), "@")
	if account == "" {
		return "", errors.New("Instagram account ID is required for Story discovery")
	}
	parsed, err := url.Parse(strings.TrimSpace(targetURL))
	if err != nil || parsed.Host == "" || (parsed.Scheme != "https" && parsed.Scheme != "http") {
		return "", errors.New("Instagram target URL must be HTTP(S)")
	}
	host := strings.ToLower(parsed.Hostname())
	handle := strings.Trim(parsed.Path, "/")
	if (host != "instagram.com" && host != "www.instagram.com") || parsed.User != nil ||
		parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" ||
		!instagramProfileHandlePattern.MatchString(handle) {
		return "", errors.New("Instagram Story discovery requires a public profile URL")
	}
	switch strings.ToLower(handle) {
	case ".", "..", "p", "reel", "reels", "stories", "explore", "accounts", "direct":
		return "", errors.New("Instagram Story discovery requires a public profile URL")
	}
	if strings.Trim(account, "0123456789") == "" {
		// Preserve the numeric account in SourceKey/Source.Account. Only the
		// request locator comes from the explicitly configured profile handle.
		account = handle
	} else if !strings.EqualFold(account, handle) {
		return "", errors.New("Instagram account handle does not match profile URL")
	}
	return parsed.Scheme + "://" + parsed.Host + "/stories/" + url.PathEscape(account) + "/", nil
}
