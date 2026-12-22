package instagram

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

type TargetKind string

const (
	KindPost      TargetKind = "post"
	KindStoryItem TargetKind = "story_item"
	KindStoryFull TargetKind = "story_full"
	KindHighlight TargetKind = "highlight"
	KindShare     TargetKind = "share"
	KindProfile   TargetKind = "profile"
	KindOther     TargetKind = "other"
)

type TargetInfo struct {
	Kind        TargetKind
	Username    string
	StoryID     string
	HighlightID string
	PostCode    string
	Section     string
}

type MediaItem struct {
	Kind     string // "image" or "video"
	URL      string
	Filename string
	MediaPK  string
	TakenAt  int64
	Width    int
	Height   int
	Duration float64
	Note     string
}

type ResolveResult struct {
	Source        string
	Status        string // "ok", "empty", "error"
	Mode          string // "direct", "proxy", "none"
	Items         []MediaItem
	Error         string
	Username      string
	TakenAt       int64
	Caption       string
	VerifiedEmpty bool
}

type PostSummary struct {
	Code    string
	URL     string
	TakenAt int64
	Caption string
	IsVideo bool
}

var reservedProfilePaths = map[string]bool{
	"about": true, "accounts": true, "ads": true, "api": true, "audio": true,
	"business": true, "challenge": true, "creators": true, "developer": true,
	"direct": true, "download": true, "emails": true, "embed": true, "explore": true,
	"graphql": true, "legal": true, "lite": true, "nametag": true, "oauth": true,
	"p": true, "privacy": true, "reel": true, "reels": true, "reposts": true,
	"session": true, "share": true, "stories": true, "terms": true, "tv": true,
	"web": true, "your_activity": true,
}

var (
	digitsOnlyRe  = regexp.MustCompile(`^[0-9]+$`)
	storyItemIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
)

// ClassifyTarget mirrors ins-downloader's URL classification and additionally
// recognizes username-prefixed post/reel URLs such as /<user>/p/<code>/.
func ClassifyTarget(rawURL string) TargetInfo {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return TargetInfo{Kind: KindOther}
	}
	host := strings.ToLower(parsed.Hostname())
	if host != "instagram.com" && host != "www.instagram.com" && host != "m.instagram.com" {
		return TargetInfo{Kind: KindOther}
	}
	var parts []string
	for _, p := range strings.Split(parsed.Path, "/") {
		if p != "" {
			parts = append(parts, p)
		}
	}
	if len(parts) == 0 {
		return TargetInfo{Kind: KindOther}
	}
	first := parts[0]
	firstLower := strings.ToLower(first)

	switch firstLower {
	case "share":
		return TargetInfo{Kind: KindShare}
	case "stories":
		if len(parts) >= 2 && strings.EqualFold(parts[1], "highlights") {
			hid := ""
			if len(parts) >= 3 {
				hid = parts[2]
			}
			return TargetInfo{Kind: KindHighlight, HighlightID: hid, Section: "highlights"}
		}
		if len(parts) < 2 {
			return TargetInfo{Kind: KindOther}
		}
		user := parts[1]
		if len(parts) >= 3 && storyItemIDRe.MatchString(parts[2]) {
			return TargetInfo{Kind: KindStoryItem, Username: user, StoryID: parts[2], Section: "stories"}
		}
		return TargetInfo{Kind: KindStoryFull, Username: user, Section: "stories"}
	case "p", "reel", "reels", "tv":
		code := ""
		if len(parts) >= 2 {
			code = parts[1]
		}
		sec := "posts"
		if firstLower != "p" {
			sec = "reels"
		}
		return TargetInfo{Kind: KindPost, PostCode: code, Section: sec}
	}

	if reservedProfilePaths[firstLower] {
		return TargetInfo{Kind: KindOther}
	}
	// Handle /<username>/p/<code>/ and /<username>/reel/<code>/
	if len(parts) >= 3 {
		secondLower := strings.ToLower(parts[1])
		if secondLower == "p" || secondLower == "reel" || secondLower == "reels" || secondLower == "tv" {
			sec := "posts"
			if secondLower != "p" {
				sec = "reels"
			}
			return TargetInfo{Kind: KindPost, Username: first, PostCode: parts[2], Section: sec}
		}
	}
	if len(parts) == 1 {
		return TargetInfo{Kind: KindProfile, Username: first}
	}
	if len(parts) == 2 {
		switch strings.ToLower(parts[1]) {
		case "reels", "reposts", "tagged", "highlights":
			return TargetInfo{Kind: KindProfile, Username: first, Section: strings.ToLower(parts[1])}
		}
	}
	return TargetInfo{Kind: KindOther}
}

// NormalizeURL strips username prefixes on public post/reel URLs so all
// third-party resolvers receive canonical /p/<code>/ or /reel/<code>/ paths.
func NormalizeURL(rawURL string) string {
	raw := strings.TrimSpace(rawURL)
	info := ClassifyTarget(raw)
	if info.Kind == KindPost && info.PostCode != "" && info.Username != "" {
		kindPath := "p"
		if info.Section == "reels" {
			kindPath = "reel"
		}
		return fmt.Sprintf("https://www.instagram.com/%s/%s/", kindPath, info.PostCode)
	}
	return raw
}

// FilterStoryResult keeps only the media item matching an individual story URL's story_id.
func FilterStoryResult(res ResolveResult, storyID string) ResolveResult {
	if res.Status != "ok" || len(res.Items) == 0 || storyID == "" {
		return res
	}
	var withPK []MediaItem
	for _, it := range res.Items {
		if it.MediaPK != "" {
			withPK = append(withPK, it)
		}
	}
	if len(withPK) > 0 {
		var matched []MediaItem
		for _, it := range res.Items {
			if it.MediaPK == storyID {
				matched = append(matched, it)
			}
		}
		if len(matched) > 0 {
			out := res
			out.Items = matched
			return out
		}
		return ResolveResult{
			Source: res.Source,
			Status: "empty",
			Mode:   res.Mode,
			Error:  fmt.Sprintf("story id %s not found in %d returned items", storyID, len(res.Items)),
		}
	}
	if len(res.Items) == 1 {
		return res
	}
	return ResolveResult{
		Source: res.Source,
		Status: "error",
		Mode:   res.Mode,
		Error:  fmt.Sprintf("cannot filter individual story: source returned %d items without media ids", len(res.Items)),
	}
}

// PublicOptInURL canonicalizes an explicitly opted-in post/reel before any
// external resolver sees it. Its shape alone does not establish visibility.
func PublicOptInURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" {
		return ""
	}
	switch strings.ToLower(u.Host) {
	case "instagram.com", "www.instagram.com", "m.instagram.com":
	default:
		return ""
	}
	m := publicPostPath.FindStringSubmatch(u.EscapedPath())
	if m == nil {
		return ""
	}
	return "https://www.instagram.com/" + m[1] + "/" + m[2] + "/"
}

var publicPostPath = regexp.MustCompile(`^/(p|reel)/([A-Za-z0-9_-]{1,64})/?$`)
