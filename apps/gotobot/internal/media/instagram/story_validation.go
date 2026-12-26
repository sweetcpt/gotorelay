package instagram

import (
	"fmt"
	"net/url"
	"strings"
	"time"
)

const (
	// Instagram Stories expire after 24h; allow clock/timezone skew and the
	// source's cached story window while still rejecting old profile posts.
	storyMaxAge     = 48 * time.Hour
	storyFutureSkew = 2 * time.Hour
)

// nowFunc is overridable in tests to keep story-window validation deterministic.
var nowFunc = time.Now

func inferMediaKind(item *MediaItem) {
	if item == nil {
		return
	}
	ext := ""
	if parsed, err := url.Parse(strings.TrimSpace(item.URL)); err == nil {
		lowPath := strings.ToLower(parsed.Path)
		if strings.HasSuffix(lowPath, ".mp4") || strings.HasSuffix(lowPath, ".mov") || strings.HasSuffix(lowPath, ".webm") {
			ext = "video"
		}
	}
	if ext == "" {
		lowName := strings.ToLower(item.Filename)
		if strings.HasSuffix(lowName, ".mp4") || strings.HasSuffix(lowName, ".mov") || strings.HasSuffix(lowName, ".webm") {
			ext = "video"
		}
	}
	if item.Kind == "video" || (item.Kind == "" && ext == "video") {
		item.Kind = "video"
		return
	}
	if item.Kind == "" || item.Kind == "image" {
		item.Kind = "image"
	}
}

// enrichResolvedItems normalises media kinds/timestamps using metadata the
// sources return implicitly (CDN extension, numeric media_pk Snowflake time).
func enrichResolvedItems(res *ResolveResult) {
	if res == nil || res.Status != "ok" {
		return
	}
	for i := range res.Items {
		inferMediaKind(&res.Items[i])
		if res.Items[i].TakenAt <= 0 {
			if ts, ok := PKToTimestamp(normalizeStoryID(res.Items[i].MediaPK)); ok {
				res.Items[i].TakenAt = ts
			}
		}
	}
}

// prepareResolvedResult applies story-ownership and strict StoryID checks so
// post/profile media can never be delivered for a Story target.
func prepareResolvedResult(info TargetInfo, res ResolveResult) ResolveResult {
	enrichResolvedItems(&res)
	if (res.Status == "ok" || (res.Status == "empty" && res.VerifiedEmpty)) && (info.Kind == KindStoryFull || info.Kind == KindStoryItem) {
		if target := strings.TrimPrefix(strings.TrimSpace(info.Username), "@"); target != "" {
			if owner := strings.TrimPrefix(strings.TrimSpace(res.Username), "@"); owner != "" && !strings.EqualFold(owner, target) {
				return ResolveResult{
					Source: res.Source, Status: "error", Mode: res.Mode,
					Error: fmt.Sprintf("source returned media for a different instagram user than %s", target),
				}
			}
		}
	}
	switch info.Kind {
	case KindStoryItem:
		if info.StoryID != "" {
			res = FilterStoryResult(res, info.StoryID)
		}
	case KindStoryFull:
		res = validateStoryFullResult(res)
	}
	return res
}

// validateStoryFullResult rejects responses that cannot prove their items are
// active Story media (for example instavideodl /api/stories returning recent
// profile feed posts as "stories").
func validateStoryFullResult(res ResolveResult) ResolveResult {
	if res.Status != "ok" {
		return res
	}
	if res.StoryScope == StoryScopePostOrUnknown {
		return ResolveResult{
			Source: res.Source, Status: "error", Mode: res.Mode,
			Error: "source returned post or unverifiable media for story target",
		}
	}
	if len(res.Items) == 0 {
		return ResolveResult{Source: res.Source, Status: "empty", Mode: res.Mode, Error: "story source returned no media"}
	}
	seen := make(map[string]bool, len(res.Items))
	now := nowFunc()
	for _, item := range res.Items {
		id := normalizeStoryID(item.MediaPK)
		if id == "" || !storyItemIDRe.MatchString(id) {
			return ResolveResult{
				Source: res.Source, Status: "error", Mode: res.Mode,
				Error: "story source returned media without a stable story identity",
			}
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		if res.StoryScope != StoryScopeStory {
			continue
		}
		// A story-scoped resolver must return numeric Story media IDs inside
		// Instagram's active Story window; profile posts are days/weeks old.
		if !digitsOnlyRe.MatchString(id) {
			return ResolveResult{
				Source: res.Source, Status: "error", Mode: res.Mode,
				Error: "story-scoped source returned non-numeric media identity",
			}
		}
		ts := item.TakenAt
		if ts <= 0 {
			var ok bool
			if ts, ok = PKToTimestamp(id); !ok {
				return ResolveResult{
					Source: res.Source, Status: "error", Mode: res.Mode,
					Error: "story-scoped source returned media without a verifiable publish time",
				}
			}
		}
		t := time.Unix(ts, 0).UTC()
		if t.Before(now.Add(-storyMaxAge)) || t.After(now.Add(storyFutureSkew)) {
			return ResolveResult{
				Source: res.Source, Status: "error", Mode: res.Mode,
				Error: "story-scoped source returned media outside the active story window",
			}
		}
	}
	return res
}
