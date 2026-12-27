package instagram

import (
	"context"
	"errors"
	"net/url"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var (
	ErrPublicStoryRateLimited = errors.New("public Instagram Story provider rate limited")
	publicStoryHandle         = regexp.MustCompile(`^[a-zA-Z0-9_.]{1,30}$`)
	numericCompositeStoryIDRe = regexp.MustCompile(`^[0-9]+_[0-9]+$`)
)

// normalizeStoryID strips the trailing owner suffix only for pure numeric
// composite Instagram media PKs (e.g. "1234567890_987654321"), preserving
// opaque third-party IDs that legitimately contain underscores.
func normalizeStoryID(raw string) string {
	raw = strings.TrimSpace(raw)
	if numericCompositeStoryIDRe.MatchString(raw) {
		id, _, _ := strings.Cut(raw, "_")
		return id
	}
	return raw
}

// ListPublicStories asks the existing public Story resolvers only. It returns
// canonical item links, not temporary download URLs or guessed identities.
func (c *Client) ListPublicStories(ctx context.Context, username string, limit int) ([]PostSummary, error) {
	username = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(username), "@"))
	if !publicStoryHandle.MatchString(username) || username == "." || username == ".." {
		return nil, errors.New("invalid public Instagram username")
	}
	if limit < 1 || limit > 100 {
		return nil, errors.New("invalid public Instagram discovery limit")
	}
	target := "https://www.instagram.com/stories/" + url.PathEscape(username) + "/"
	result, err := c.Resolve(ctx, target)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, ErrPublicStoryRateLimited) {
			return nil, ErrPublicStoryRateLimited
		}
		var lookup *StoryLookupError
		if errors.As(err, &lookup) {
			return nil, lookup
		}
		return nil, errors.New("third-party public Instagram Story lookup failed")
	}
	if result.Status == "empty" && result.VerifiedEmpty {
		return nil, nil
	}
	if result.Status != "ok" || len(result.Items) == 0 {
		return nil, errors.New("third-party public Instagram Story lookup returned empty")
	}
	if result.Username != "" && !strings.EqualFold(strings.TrimPrefix(strings.TrimSpace(result.Username), "@"), username) {
		return nil, errors.New("third-party Instagram Story owner mismatch")
	}
	seen := make(map[string]bool, len(result.Items))
	items := make([]PostSummary, 0, len(result.Items))
	for _, item := range result.Items {
		id := normalizeStoryID(item.MediaPK)
		if !storyItemIDRe.MatchString(id) || item.TakenAt < 0 {
			return nil, errors.New("third-party Instagram Story lacks a stable identity")
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		items = append(items, PostSummary{Code: id, URL: target + id + "/", TakenAt: item.TakenAt, IsVideo: item.Kind == "video"})
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].TakenAt == items[j].TakenAt {
			return items[i].Code < items[j].Code
		}
		return items[i].TakenAt > items[j].TakenAt
	})
	if len(items) > limit {
		items = items[:limit]
	}
	return items, nil
}

// DownloadPublicStoryTo refuses providers that cannot prove the item ID. A
// profile's sole active Story is not necessarily the specific requested Story.
func (c *Client) DownloadPublicStoryTo(ctx context.Context, rawURL, destination string) error {
	info := ClassifyTarget(rawURL)
	if info.Kind != KindStoryItem || !publicStoryHandle.MatchString(info.Username) ||
		!storyItemIDRe.MatchString(info.StoryID) ||
		rawURL != "https://www.instagram.com/stories/"+info.Username+"/"+info.StoryID+"/" {
		return errors.New("invalid public Instagram Story reference")
	}
	fetch := c.downloadFile
	if c.downloadItem != nil {
		fetch = c.downloadItem
	}
	for _, source := range c.orderedSources(info) {
		if err := ctx.Err(); err != nil {
			return err
		}
		result := c.callSource(ctx, source, rawURL)
		if result.Source == "" {
			result.Source = source
		}
		result = prepareResolvedResult(info, result)
		if result.Status != "ok" || (result.Username != "" && !strings.EqualFold(strings.TrimPrefix(result.Username, "@"), info.Username)) {
			continue
		}
		for _, item := range result.Items {
			id := normalizeStoryID(item.MediaPK)
			ext := ".jpg"
			if item.Kind == "video" {
				ext = ".mp4"
			}
			if id != normalizeStoryID(info.StoryID) || !strings.EqualFold(filepath.Ext(destination), ext) {
				continue
			}
			if err := fetch(ctx, item.URL, destination, SourceReferers[source]); err == nil {
				return nil
			}
		}
	}
	return errors.New("public Instagram Story media unavailable with matching ID")
}
