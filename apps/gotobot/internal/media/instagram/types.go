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

const (
	// StoryScopeUnspecified is used by injected/legacy resolvers; callers keep
	// legacy compatibility for those results.
	StoryScopeUnspecified = ""
	// StoryScopeStory marks a resolver response obtained from a story-scoped
	// path (snapinsta/indown resolving an actual /stories/ URL).
	StoryScopeStory = "story"
	// StoryScopePostOrUnknown marks generic resolvers and sources that can
	// return post/profile media for a story URL (e.g. instavideodl /api/stories
	// returning recent feed posts).
	StoryScopePostOrUnknown = "post_or_unknown"
)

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
	StoryScope    string
}

// DownloadResult is the structured result returned by DownloadWithMetadata.
type DownloadResult struct {
	Files      []string
	Expected   int
	Source     string
	Info       TargetInfo
	Username   string
	Caption    string
	TakenAt    int64
	TimeSource string
	IsStory    bool
	Items      []MediaItem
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

// FilterStoryResult keeps only the media item strictly matching an individual
// story URL's StoryID/MediaPK. A source returning unidentifiable items is
// rejected so a post/profile image can never pass as the requested story.
func FilterStoryResult(res ResolveResult, storyID string) ResolveResult {
	if res.Status != "ok" || storyID == "" {
		return res
	}
	if len(res.Items) == 0 {
		return ResolveResult{
			Source: res.Source, Status: "empty", Mode: res.Mode,
			Error: fmt.Sprintf("story id %s returned no media items", storyID),
		}
	}
	want := normalizeStoryID(storyID)
	var matched []MediaItem
	for _, it := range res.Items {
		id := normalizeStoryID(it.MediaPK)
		if id != "" && id == want {
			matched = append(matched, it)
		}
	}
	if len(matched) == 0 {
		return ResolveResult{
			Source: res.Source,
			Status: "empty",
			Mode:   res.Mode,
			Error:  fmt.Sprintf("story id %s not found in %d returned items", storyID, len(res.Items)),
		}
	}
	out := res
	out.Items = matched
	return out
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

var instagramUsernameRe = regexp.MustCompile(`^[A-Za-z0-9._]{1,30}$`)

// ThirdPartyDownloadURL canonicalizes any Instagram media URL supported by the
// pure-Go third-party resolvers (post, reel, reels, tv, username-prefixed
// post/reel, story, highlight, or share link) and strips tracking query params.
func ThirdPartyDownloadURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" {
		return ""
	}
	switch strings.ToLower(u.Host) {
	case "instagram.com", "www.instagram.com", "m.instagram.com":
	default:
		return ""
	}
	var parts []string
	for _, seg := range strings.Split(u.EscapedPath(), "/") {
		if seg != "" {
			parts = append(parts, seg)
		}
	}
	if len(parts) < 2 {
		return ""
	}
	firstLower := strings.ToLower(parts[0])
	switch firstLower {
	case "p", "reel", "reels", "tv":
		if len(parts) != 2 || !storyItemIDRe.MatchString(parts[1]) {
			return ""
		}
		kindPath := "p"
		if firstLower != "p" {
			kindPath = "reel"
		}
		return "https://www.instagram.com/" + kindPath + "/" + parts[1] + "/"
	case "stories":
		if strings.EqualFold(parts[1], "highlights") {
			if len(parts) != 3 || !storyItemIDRe.MatchString(parts[2]) {
				return ""
			}
			return "https://www.instagram.com/stories/highlights/" + parts[2] + "/"
		}
		user := parts[1]
		if !isValidInstagramUsername(user) {
			return ""
		}
		if len(parts) == 2 {
			return "https://www.instagram.com/stories/" + user + "/"
		}
		if len(parts) == 3 && storyItemIDRe.MatchString(parts[2]) {
			return "https://www.instagram.com/stories/" + user + "/" + parts[2] + "/"
		}
		return ""
	case "share":
		if len(parts) > 3 {
			return ""
		}
		for _, seg := range parts[1:] {
			if !storyItemIDRe.MatchString(seg) {
				return ""
			}
		}
		return "https://www.instagram.com/share/" + strings.Join(parts[1:], "/") + "/"
	}
	if len(parts) == 3 && !reservedProfilePaths[firstLower] && isValidInstagramUsername(parts[0]) {
		secondLower := strings.ToLower(parts[1])
		if (secondLower == "p" || secondLower == "reel" || secondLower == "reels" || secondLower == "tv") && storyItemIDRe.MatchString(parts[2]) {
			kindPath := "p"
			if secondLower != "p" {
				kindPath = "reel"
			}
			return "https://www.instagram.com/" + kindPath + "/" + parts[2] + "/"
		}
	}
	return ""
}

func isValidInstagramUsername(user string) bool {
	return user != "." && user != ".." && instagramUsernameRe.MatchString(user)
}
