package site

import (
	"fmt"
	"net/url"
	"strings"
)

type Tool string

const (
	ToolGalleryDL Tool = "gallery-dl"
	ToolYTDLP     Tool = "yt-dlp"
	ToolMissAV    Tool = "missav-helper"
	ToolTikTok    Tool = "tiktok-custom"
)

type Strategy struct {
	Tool    Tool
	URL     string
	Args    []string
	Headers map[string]string
}

var tagBuilders = map[string]func(tag string) string{
	"db":       func(tag string) string { return "https://danbooru.donmai.us/posts?tags=" + url.QueryEscape(tag) },
	"danbooru": func(tag string) string { return "https://danbooru.donmai.us/posts?tags=" + url.QueryEscape(tag) },
	"gb": func(tag string) string {
		return "https://gelbooru.com/index.php?page=post&s=list&tags=" + url.QueryEscape(tag)
	},
	"gelbooru": func(tag string) string {
		return "https://gelbooru.com/index.php?page=post&s=list&tags=" + url.QueryEscape(tag)
	},
	"e621":   func(tag string) string { return "https://e621.net/posts?tags=" + url.QueryEscape(tag) },
	"pixiv":  func(tag string) string { return "https://www.pixiv.net/en/tags/" + url.PathEscape(tag) + "/artworks" },
	"tumblr": func(tag string) string { return "https://www.tumblr.com/tagged/" + url.PathEscape(tag) },
	"tw": func(tag string) string {
		return "https://x.com/search?q=" + url.QueryEscape(prefixHash(tag)) + "&f=live"
	},
	"twitter": func(tag string) string {
		return "https://x.com/search?q=" + url.QueryEscape(prefixHash(tag)) + "&f=live"
	},
	"x": func(tag string) string {
		return "https://x.com/search?q=" + url.QueryEscape(prefixHash(tag)) + "&f=live"
	},
}

var missAVDomains = []string{"missav.ws", "missav.ai", "missav.com", "missav.live"}

// NormalizeMediaURL validates user-supplied download input before it reaches
// gallery-dl/yt-dlp argv. Anything starting with "-" would be parsed as a CLI
// flag by those tools (yt-dlp --exec can run arbitrary commands), so only
// http/https URLs are accepted; bare "host/path" input gets an https prefix.
func NormalizeMediaURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("empty url")
	}
	if strings.HasPrefix(raw, "-") {
		return "", fmt.Errorf("url must not start with '-'")
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("invalid url: %w", err)
	}
	switch parsed.Scheme {
	case "http", "https":
		if parsed.Host == "" {
			return "", fmt.Errorf("url has no host")
		}
		return raw, nil
	case "":
		withScheme := "https://" + raw
		reparsed, err := url.Parse(withScheme)
		if err != nil || reparsed.Host == "" || !strings.Contains(reparsed.Host, ".") {
			return "", fmt.Errorf("unsupported url: %s", raw)
		}
		return withScheme, nil
	default:
		return "", fmt.Errorf("unsupported url scheme: %s", parsed.Scheme)
	}
}

func ResolveGet(rawURL string) Strategy {
	if isTikTokURL(rawURL) {
		return Strategy{Tool: ToolTikTok, URL: rawURL}
	}
	if shouldPreferMissAV(rawURL) {
		return Strategy{Tool: ToolMissAV, URL: rawURL}
	}
	if shouldPreferGalleryDL(rawURL) {
		return Strategy{Tool: ToolGalleryDL, URL: rawURL}
	}
	return Strategy{Tool: ToolYTDLP, URL: rawURL}
}

func isTikTokURL(rawURL string) bool {
	lowered := strings.ToLower(rawURL)
	return strings.Contains(lowered, "tiktok.com")
}

func ResolveTag(siteAlias, tag string) (Strategy, error) {
	builder, ok := tagBuilders[strings.ToLower(siteAlias)]
	if !ok {
		return Strategy{}, fmt.Errorf("unsupported site alias: %s", siteAlias)
	}
	url := builder(strings.TrimSpace(tag))
	return Strategy{Tool: ToolGalleryDL, URL: url}, nil
}

func shouldPreferGalleryDL(rawURL string) bool {
	for _, host := range []string{
		"danbooru.donmai.us",
		"gelbooru.com",
		"e621.net",
		"pixiv.net",
		"tumblr.com",
		"x.com",
		"twitter.com",
		"instagram.com",
	} {
		if strings.Contains(rawURL, host) {
			return true
		}
	}
	return false
}

func shouldPreferMissAV(rawURL string) bool {
	return IsMissAVURL(rawURL)
}

// IsMissAVURL recognizes the supported MissAV domains and their subdomains,
// while rejecting lookalike hosts such as notmissav.com.
func IsMissAVURL(rawURL string) bool {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || parsed.Hostname() == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return false
	}
	host := strings.ToLower(strings.TrimSuffix(parsed.Hostname(), "."))
	for _, domain := range missAVDomains {
		if host == domain || strings.HasSuffix(host, "."+domain) {
			return true
		}
	}
	return false
}

func prefixHash(tag string) string {
	tag = strings.TrimSpace(tag)
	if strings.HasPrefix(tag, "#") {
		return tag
	}
	return "#" + tag
}
