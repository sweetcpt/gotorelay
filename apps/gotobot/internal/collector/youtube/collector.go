// Package youtube monitors channels through the public Atom/RSS feed. Channel
// handle resolution is cached in the collector cursor and never requires an
// API key.
package youtube

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"gotobot/internal/collector"
)

const defaultRSSURLTemplate = "https://www.youtube.com/feeds/videos.xml?channel_id=%s"

type ChannelResolver interface {
	Resolve(context.Context, string) (string, error)
}

type Config struct {
	AccountID        string
	TargetURL        string
	RSSURLTemplate   string
	HTTPClient       *http.Client
	Resolver         ChannelResolver
	LiveEnabled      bool
	LiveProbe        LiveProbe
	MinInterval      time.Duration
	MaxResponseBytes int64
}

type Collector struct {
	accountID        string
	channelID        string
	rssURLTemplate   string
	httpClient       *http.Client
	resolver         ChannelResolver
	targetURL        string
	liveEnabled      bool
	liveProbe        LiveProbe
	maxResponseBytes int64
	minInterval      time.Duration
	mu               sync.Mutex
	lastRequest      time.Time
}

func NewCollector(cfg Config) (*Collector, error) {
	rawAccount := strings.TrimSpace(strings.TrimPrefix(cfg.AccountID, "@"))
	account := strings.ToLower(rawAccount)
	if account == "" {
		return nil, errors.New("YouTube account or handle is required")
	}
	channelID := ""
	if isChannelID(rawAccount) {
		channelID = rawAccount
	}
	if cfg.RSSURLTemplate == "" {
		cfg.RSSURLTemplate = defaultRSSURLTemplate
	}
	if !strings.Contains(cfg.RSSURLTemplate, "%s") {
		return nil, errors.New("YouTube RSS URL template must contain %s")
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 30 * time.Second}
	}
	if cfg.MaxResponseBytes <= 0 {
		cfg.MaxResponseBytes = 2 * 1024 * 1024
	}
	if cfg.LiveEnabled {
		if cfg.LiveProbe == nil {
			return nil, errors.New("YouTube live probe is required when live monitoring is enabled")
		}
		cfg.TargetURL = strings.TrimSpace(cfg.TargetURL)
		if !isPublicYouTubeChannelURL(cfg.TargetURL) {
			return nil, errors.New("YouTube live monitoring requires a public channel URL")
		}
	}
	return &Collector{accountID: account, channelID: channelID, targetURL: cfg.TargetURL, rssURLTemplate: cfg.RSSURLTemplate, httpClient: cfg.HTTPClient, resolver: cfg.Resolver, liveEnabled: cfg.LiveEnabled, liveProbe: cfg.LiveProbe, maxResponseBytes: cfg.MaxResponseBytes, minInterval: cfg.MinInterval}, nil
}

func (c *Collector) SourceKey() string {
	if c == nil {
		return ""
	}
	return "youtube:" + c.accountID
}

func (c *Collector) Fetch(ctx context.Context, stored collectors.CollectorState) (collectors.FetchResult, error) {
	if c == nil || c.httpClient == nil {
		return collectors.FetchResult{}, errors.New("YouTube collector is not configured")
	}
	state, err := decodeCursor(stored.Cursor)
	if err != nil {
		return collectors.FetchResult{}, err
	}
	if state.ChannelID == "" {
		if c.channelID != "" {
			state.ChannelID = c.channelID
		} else if c.resolver != nil {
			if err := c.wait(ctx); err != nil {
				return collectors.FetchResult{}, err
			}
			state.ChannelID, err = c.resolver.Resolve(ctx, c.accountID)
			if err != nil || !isChannelID(state.ChannelID) {
				return collectors.FetchResult{}, errors.New("YouTube handle could not be resolved to a channel ID")
			}
		} else {
			return collectors.FetchResult{}, errors.New("YouTube handle resolver is not configured")
		}
	}
	if err := c.wait(ctx); err != nil {
		return collectors.FetchResult{}, err
	}
	feedURL := fmt.Sprintf(c.rssURLTemplate, url.QueryEscape(state.ChannelID))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, feedURL, nil)
	if err != nil {
		return collectors.FetchResult{}, errors.New("build YouTube RSS request")
	}
	req.Header.Set("Accept", "application/atom+xml,application/xml;q=0.9")
	req.Header.Set("User-Agent", "GotoBot-Collector/1.0")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return collectors.FetchResult{}, &collectors.CollectorError{StatusCode: 0, Err: errors.New("YouTube RSS request failed")}
	}
	data, readErr := io.ReadAll(io.LimitReader(resp.Body, c.maxResponseBytes+1))
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return collectors.FetchResult{}, &collectors.CollectorError{StatusCode: resp.StatusCode, Err: fmt.Errorf("YouTube RSS returned HTTP %d", resp.StatusCode)}
	}
	if readErr != nil || int64(len(data)) > c.maxResponseBytes {
		return collectors.FetchResult{}, errors.New("read YouTube RSS response")
	}
	var feed atomFeed
	if err := xml.Unmarshal(data, &feed); err != nil {
		return collectors.FetchResult{}, errors.New("decode YouTube RSS response")
	}
	seen := map[string]struct{}{}
	for _, id := range state.SeenIDs {
		seen[id] = struct{}{}
	}
	posts := make([]collectors.CollectedPost, 0, len(feed.Entries))
	for _, entry := range feed.Entries {
		videoID := strings.TrimSpace(entry.VideoID)
		if videoID == "" {
			videoID = strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(entry.ID), "yt:video:"), "video:")
		}
		if videoID == "" {
			continue
		}
		if _, exists := seen[videoID]; exists {
			continue
		}
		seen[videoID] = struct{}{}
		state.SeenIDs = append(state.SeenIDs, videoID)
		if len(state.SeenIDs) > 500 {
			state.SeenIDs = append([]string(nil), state.SeenIDs[len(state.SeenIDs)-500:]...)
		}
		videoURL := firstLink(entry.Links)
		if videoURL == "" {
			videoURL = "https://www.youtube.com/watch?v=" + url.QueryEscape(videoID)
		}
		media := []collectors.MediaCandidate{}
		if entry.Media.Thumbnail.URL != "" {
			media = append(media, collectors.MediaCandidate{ID: videoID + "-thumbnail", Type: "jpg", URL: entry.Media.Thumbnail.URL})
		}
		posts = append(posts, collectors.CollectedPost{Source: collectors.SourceIdentity{Platform: "youtube", Account: c.accountID, ContentID: videoID}, Kind: "youtube_video", Author: strings.TrimSpace(entry.Author.Name), Text: strings.TrimSpace(entry.Title), URL: videoURL, PublishedAt: parseTime(entry.Published), Media: media, Metadata: map[string]string{"channel_id": state.ChannelID}, DiscoveredAt: time.Now().UTC()})
	}
	if c.liveEnabled {
		if err := c.wait(ctx); err != nil {
			return collectors.FetchResult{}, err
		}
		live, probeErr := c.liveProbe.CurrentLive(ctx, c.targetURL)
		if probeErr != nil {
			if ctx.Err() != nil {
				return collectors.FetchResult{}, ctx.Err()
			}
			// A temporary live-status failure must not stop the independent RSS
			// source or advance the live-specific cursor/baseline.
			log.Printf("YouTube live status probe failed; keeping prior live cursor")
		} else if !state.LiveBaselineReady {
			state.LiveBaselineReady = true
			if live != nil {
				state.LiveSeenIDs = appendLiveSeen(state.LiveSeenIDs, live.ID)
			}
		} else if live != nil && !containsLiveID(state.LiveSeenIDs, live.ID) {
			state.LiveSeenIDs = appendLiveSeen(state.LiveSeenIDs, live.ID)
			title := strings.TrimSpace(live.Title)
			text := "[YouTube] " + c.accountID
			if title != "" {
				text += "\n" + title
			}
			text += "\n" + time.Now().UTC().Format("2006-01-02")
			posts = append(posts, collectors.CollectedPost{
				// A live notice is a separate durable event from its RSS upload,
				// such as a premiere or scheduled stream.
				Source: collectors.SourceIdentity{Platform: "youtube", Account: c.accountID, ContentID: "live:" + live.ID},
				Kind:   "youtube_live", Author: live.Channel, Text: text, URL: live.URL,
				PublishedAt: live.StartedAt, Metadata: map[string]string{"live_status": "is_live", "video_id": live.ID}, DiscoveredAt: time.Now().UTC(),
			})
		}
	}
	cursor, err := jsonMarshal(state)
	if err != nil {
		return collectors.FetchResult{}, err
	}
	return collectors.FetchResult{Cursor: cursor, Posts: posts}, nil
}

type cursor struct {
	ChannelID         string   `json:"channel_id"`
	SeenIDs           []string `json:"seen_ids,omitempty"`
	LiveBaselineReady bool     `json:"live_baseline_ready,omitempty"`
	LiveSeenIDs       []string `json:"live_seen_ids,omitempty"`
}

func containsLiveID(ids []string, id string) bool {
	for _, existing := range ids {
		if existing == id {
			return true
		}
	}
	return false
}

func appendLiveSeen(ids []string, id string) []string {
	if id == "" || containsLiveID(ids, id) {
		return ids
	}
	ids = append(ids, id)
	if len(ids) > 500 {
		ids = append([]string(nil), ids[len(ids)-500:]...)
	}
	return ids
}

func decodeCursor(raw string) (cursor, error) {
	if strings.TrimSpace(raw) == "" {
		return cursor{}, nil
	}
	var value cursor
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		return cursor{}, errors.New("YouTube collector cursor is corrupt")
	}
	return value, nil
}

func jsonMarshal(value cursor) (string, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return "", errors.New("encode YouTube collector cursor")
	}
	return string(data), nil
}

type atomFeed struct {
	Entries []atomEntry `xml:"entry"`
}

type atomEntry struct {
	ID        string     `xml:"id"`
	VideoID   string     `xml:"videoId"`
	Title     string     `xml:"title"`
	Published string     `xml:"published"`
	Author    atomAuthor `xml:"author"`
	Links     []atomLink `xml:"link"`
	Media     atomMedia  `xml:"group"`
}

type atomAuthor struct {
	Name string `xml:"name"`
}

type atomLink struct {
	Rel  string `xml:"rel,attr"`
	Href string `xml:"href,attr"`
}

type atomMedia struct {
	Thumbnail atomThumbnail `xml:"thumbnail"`
}

type atomThumbnail struct {
	URL string `xml:"url,attr"`
}

func firstLink(links []atomLink) string {
	for _, link := range links {
		if link.Rel == "alternate" && link.Href != "" {
			return link.Href
		}
	}
	if len(links) > 0 {
		return links[0].Href
	}
	return ""
}

func parseTime(raw string) time.Time {
	value, err := time.Parse(time.RFC3339, strings.TrimSpace(raw))
	if err != nil {
		return time.Time{}
	}
	return value.UTC()
}

func isChannelID(value string) bool {
	return strings.HasPrefix(strings.TrimSpace(value), "UC") && len(strings.TrimSpace(value)) >= 10
}

func (c *Collector) wait(ctx context.Context) error {
	c.mu.Lock()
	now := time.Now()
	delay := time.Duration(0)
	if !c.lastRequest.IsZero() && c.minInterval > 0 {
		delay = c.lastRequest.Add(c.minInterval).Sub(now)
		if delay < 0 {
			delay = 0
		}
	}
	c.lastRequest = now.Add(delay)
	c.mu.Unlock()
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

var channelIDPattern = regexp.MustCompile(`(?i)channelId["']?\s*[:=]\s*["'](UC[\w-]+)`)

type HTTPChannelResolver struct {
	HTTPClient       *http.Client
	MaxResponseBytes int64
}

func (r HTTPChannelResolver) Resolve(ctx context.Context, handle string) (string, error) {
	if r.HTTPClient == nil {
		r.HTTPClient = &http.Client{Timeout: 30 * time.Second}
	}
	if r.MaxResponseBytes <= 0 {
		r.MaxResponseBytes = 2 * 1024 * 1024
	}
	requestURL := "https://www.youtube.com/@" + strings.TrimPrefix(strings.TrimSpace(handle), "@")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL, nil)
	if err != nil {
		return "", errors.New("build YouTube handle request")
	}
	req.Header.Set("User-Agent", "GotoBot-Collector/1.0")
	resp, err := r.HTTPClient.Do(req)
	if err != nil {
		return "", errors.New("YouTube handle request failed")
	}
	data, readErr := io.ReadAll(io.LimitReader(resp.Body, r.MaxResponseBytes+1))
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || readErr != nil || int64(len(data)) > r.MaxResponseBytes {
		return "", errors.New("YouTube handle response is unavailable")
	}
	match := channelIDPattern.FindSubmatch(data)
	if len(match) != 2 || !isChannelID(string(match[1])) {
		return "", errors.New("YouTube channel ID was not found")
	}
	return string(match[1]), nil
}
