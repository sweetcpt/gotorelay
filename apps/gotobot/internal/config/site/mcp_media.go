package site

import (
	"errors"
	"net/url"
	"regexp"
	"strings"
)

const MCPMediaProducer = "mcp-guarded-media-v1"

type MCPMedia struct {
	URL, Platform, Account, ContentID, Kind string
}

var (
	mcpTikTokPath = regexp.MustCompile("^/@([A-Za-z0-9_.]{1,24})/video/([0-9]{1,24})$")
	mcpXPath      = regexp.MustCompile("^/([A-Za-z0-9_]{1,15})/status/([0-9]{1,24})/?$")
	mcpIGPost     = regexp.MustCompile("^/(p|reel)/([A-Za-z0-9_-]{1,32})/?$")
	mcpIGStory    = regexp.MustCompile("^/stories/([A-Za-z0-9_.]{1,30})/([0-9]{1,32})/?$")
	mcpYTID       = regexp.MustCompile("^[A-Za-z0-9_-]{11}$")
	mcpBiliPath   = regexp.MustCompile("^/video/(BV[A-Za-z0-9]{10}|av[0-9]{1,18})/?$")
)

func validMCPHandle(v string) bool {
	return !strings.Contains(v, "..") && !strings.HasPrefix(v, ".") && !strings.HasSuffix(v, ".")
}
func ParseMCPMedia(raw string) (MCPMedia, error) {
	bad := errors.New("unsupported media URL")
	u, e := url.Parse(raw)
	if e != nil || len(raw) > 512 || u.Scheme != "https" || u.User != nil || u.Opaque != "" || u.Port() != "" || u.RawPath != "" || u.ForceQuery || u.Fragment != "" || strings.ContainsAny(raw, "\\\r\n\t") {
		return MCPMedia{}, bad
	}
	switch u.Host {
	case "www.tiktok.com", "tiktok.com":
		m := mcpTikTokPath.FindStringSubmatch(u.Path)
		if len(m) == 3 && validMCPHandle(m[1]) && u.RawQuery == "" {
			return MCPMedia{"https://www.tiktok.com" + u.Path, "tiktok", strings.ToLower(m[1]), m[2], "video"}, nil
		}
	case "x.com", "www.x.com", "twitter.com", "www.twitter.com", "mobile.twitter.com":
		m := mcpXPath.FindStringSubmatch(u.Path)
		if len(m) == 3 && u.RawQuery == "" {
			return MCPMedia{"https://x.com/" + m[1] + "/status/" + m[2], "x", strings.ToLower(m[1]), m[2], "post"}, nil
		}
	case "instagram.com", "www.instagram.com":
		if u.RawQuery != "" {
			break
		}
		if m := mcpIGPost.FindStringSubmatch(u.Path); len(m) == 3 {
			// Post/reel shortcode alone cannot prove its account. Never guess an
			// account-specific route or pool assignment from an unrelated user field.
			return MCPMedia{"https://www.instagram.com/" + m[1] + "/" + m[2] + "/", "instagram", "", m[2], m[1]}, nil
		}
		if m := mcpIGStory.FindStringSubmatch(u.Path); len(m) == 3 && validMCPHandle(m[1]) {
			return MCPMedia{"https://www.instagram.com/stories/" + m[1] + "/" + m[2] + "/", "instagram", strings.ToLower(m[1]), m[2], "story"}, nil
		}
	case "youtube.com", "www.youtube.com", "m.youtube.com":
		// Exact, single video query: no playlist, tracking or arbitrary query values.
		if u.Path == "/watch" && strings.HasPrefix(u.RawQuery, "v=") && mcpYTID.MatchString(strings.TrimPrefix(u.RawQuery, "v=")) {
			id := strings.TrimPrefix(u.RawQuery, "v=")
			return MCPMedia{"https://www.youtube.com/watch?v=" + id, "youtube", "", id, "video"}, nil
		}
	case "youtu.be":
		id := strings.TrimPrefix(u.Path, "/")
		if u.RawQuery == "" && mcpYTID.MatchString(id) {
			return MCPMedia{"https://www.youtube.com/watch?v=" + id, "youtube", "", id, "video"}, nil
		}
	case "www.bilibili.com", "bilibili.com":
		if m := mcpBiliPath.FindStringSubmatch(u.Path); len(m) == 2 && u.RawQuery == "" {
			return MCPMedia{"https://www.bilibili.com/video/" + m[1], "bilibili", "", m[1], "video"}, nil
		}
	}
	return MCPMedia{}, bad
}

// Compatibility helper for the original TikTok-only callers.
func MCPMediaURL(raw string) (canonical, account, content string, err error) {
	m, e := ParseMCPMedia(raw)
	if e != nil {
		return "", "", "", e
	}
	return m.URL, m.Account, m.ContentID, nil
}
