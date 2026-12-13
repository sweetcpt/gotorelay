// Package x exposes the X/Twitter source adapter. gallery-dl is preferred for
// discovery because it preserves original-size images, multi-media posts,
// repost/quote metadata, and direct highest-bitrate video URLs. yt-dlp remains
// a bounded fallback when gallery-dl cannot resolve a source.
package x

import (
	"errors"
	"net/url"
	"regexp"
	"strings"
	"time"

	"gotobot/internal/collector"
	"gotobot/internal/collector/socialfeed"
	"gotobot/internal/security/cookiepool"
)

type Config struct {
	AccountID     string
	TargetURL     string
	StartDate     string
	Limit         int
	CookieFile    string
	GalleryDLPath string
	YTDLPPath     string
	CookiePool    *cookiepool.Pool
	CookieScope   string
}

func NewCollector(cfg Config) (collectors.Collector, error) {
	lister, err := defaultLister(cfg)
	if err != nil {
		return nil, err
	}
	return NewCollectorWithLister(cfg, lister)
}

func defaultLister(cfg Config) (socialfeed.EntryLister, error) {
	var primary socialfeed.EntryLister
	var fallback socialfeed.EntryLister
	if strings.TrimSpace(cfg.GalleryDLPath) != "" {
		primary = socialfeed.GalleryDLProcessLister{Path: cfg.GalleryDLPath, CookieFile: cfg.CookieFile, Platform: "x"}
	}
	if strings.TrimSpace(cfg.YTDLPPath) != "" {
		fallback = socialfeed.ProcessEntryLister{Path: cfg.YTDLPPath, CookieFile: cfg.CookieFile}
	}
	if primary == nil && fallback == nil {
		return nil, errors.New("X gallery-dl or yt-dlp path is required")
	}
	if primary == nil {
		return wrapCookieScope(cfg, fallback), nil
	}
	if fallback == nil {
		return wrapCookieScope(cfg, primary), nil
	}
	return wrapCookieScope(cfg, socialfeed.FallbackEntryLister{Primary: primary, Fallback: fallback}), nil
}

func wrapCookieScope(cfg Config, lister socialfeed.EntryLister) socialfeed.EntryLister {
	if cfg.CookiePool == nil || strings.TrimSpace(cfg.CookieScope) == "" || (!cfg.CookiePool.HasAssignments(cfg.CookieScope) && !cfg.CookiePool.HasExplicitScope(cfg.CookieScope)) {
		return lister
	}
	return socialfeed.CookieScopedLister{Pool: cfg.CookiePool, ScopeID: cfg.CookieScope, Lister: lister}
}

func NewCollectorWithLister(cfg Config, lister socialfeed.EntryLister) (collectors.Collector, error) {
	if lister == nil {
		return nil, errors.New("X entry lister is required")
	}
	if err := validateProfileRoute(cfg.AccountID, cfg.TargetURL); err != nil {
		return nil, err
	}
	var cutoff time.Time
	if raw := strings.TrimSpace(cfg.StartDate); raw != "" {
		var err error
		cutoff, err = time.Parse(time.RFC3339, raw)
		if err != nil || cutoff.IsZero() {
			return nil, errors.New("X start_date must be a nonzero RFC3339 timestamp")
		}
	}
	return socialfeed.NewCollector(socialfeed.Config{Platform: "x", AccountID: cfg.AccountID, TargetURL: cfg.TargetURL, Limit: cfg.Limit, Kind: "x_post", Lister: lister, DeliveryNotBefore: cutoff})
}

var xProfileHandlePattern = regexp.MustCompile(`^[A-Za-z0-9_]{1,15}$`)

func validateProfileRoute(accountID, targetURL string) error {
	parsed, err := url.Parse(strings.TrimSpace(targetURL))
	if err != nil || parsed.User != nil || parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" ||
		(parsed.Scheme != "https" && parsed.Scheme != "http") {
		return errors.New("X discovery requires a public profile URL")
	}
	host := strings.ToLower(parsed.Hostname())
	switch host {
	case "x.com", "www.x.com", "twitter.com", "www.twitter.com", "mobile.twitter.com":
	default:
		return errors.New("X discovery requires a public profile URL")
	}
	handle := strings.Trim(parsed.Path, "/")
	if !xProfileHandlePattern.MatchString(handle) {
		return errors.New("X discovery requires a public profile URL")
	}
	account := strings.TrimPrefix(strings.TrimSpace(accountID), "@")
	if account == "" {
		return errors.New("X account ID is required")
	}
	// AccountID may be a durable internal routing key inherited from People,
	// not the X profile handle. Do not conflate them or invent a mapping.
	return nil
}
