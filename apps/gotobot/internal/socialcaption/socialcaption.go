// Package socialcaption renders the single, shared social-delivery caption
// used by both the manual Telegram bot (apps/gotobot worker) and the automatic
// polling monitor. It produces one HTML four-section layout so the two ends can
// never drift into incompatible formats:
//
//	#<person> #<platform> · <a href="url">原链接</a>
//	<YYYY-MM-DD HH:MM:SS JST>
//
//	<blockquote expandable>body</blockquote>
//
//	#tgbot #<subtype>
//
// Empty fields are omitted; the final plain text is kept within Telegram's
// 1024 UTF-16 caption limit by trimming the body first.
package socialcaption

import (
	"html"
	"strings"
	"time"
	"unicode/utf16"
)

// TelegramCaptionUTF16Limit is Telegram's hard caption limit (UTF-16 units).
const TelegramCaptionUTF16Limit = 1024

var jst = time.FixedZone("JST", 9*60*60)

// Input carries the platform-neutral fields of one social delivery caption.
type Input struct {
	Person       string    // person or account display name
	Platform     string    // platform tag without '#', e.g. INS, X, TikTok
	Subtype      string    // subtype tag without '#', e.g. ins快拍, ins帖子, x动态
	URL          string    // original media URL
	Body         string    // post body text (already translated if applicable)
	PublishedAt  time.Time // publish time; zero means omit the time line
	IncludeTgbot bool      // include #tgbot in the bottom tag line
}

// PlatformTag maps a routing source site to the unified platform hashtag body.
func PlatformTag(site string) string {
	key := strings.ToLower(strings.TrimSpace(site))
	key = strings.TrimPrefix(key, "www.")
	key = strings.TrimSuffix(key, ".com")
	switch key {
	case "instagram", "ig", "ins", "l.instagram", "instagramlive", "inslive":
		return "INS"
	case "twitter", "x", "mobile.twitter":
		return "X"
	case "tiktok", "vt.tiktok", "vm.tiktok", "m.tiktok", "tiktoklive":
		return "TikTok"
	case "youtube", "yt", "youtu.be", "m.youtube", "music.youtube", "youtubelive":
		return "YouTube"
	case "xiaohongshu", "xhs", "redbook":
		return "小红书"
	case "bilibili", "bili":
		return "B站"
	case "showroom":
		return "Showroom"
	case "weibo":
		return "微博"
	default:
		return cleanTag(key)
	}
}

// SubtypeTag maps a platform and kind to the unified subtype hashtag body.
func SubtypeTag(platform, kind string, isStory bool) string {
	k := strings.ToLower(strings.TrimSpace(kind))
	isLive := strings.Contains(k, "live")
	switch strings.ToUpper(strings.TrimSpace(platform)) {
	case "INS":
		if isLive {
			return "ins直播"
		}
		if isStory || strings.Contains(k, "story") {
			return "ins快拍"
		}
		return "ins帖子"
	case "X":
		return "x动态"
	case "TIKTOK":
		if isLive {
			return "tiktok直播"
		}
		return "tiktok视频"
	case "YOUTUBE":
		if isLive {
			return "youtube直播"
		}
		return "youtube视频"
	default:
		return ""
	}
}

func cleanTag(s string) string {
	s = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(s), "#"))
	s = strings.ReplaceAll(s, " ", "")
	s = strings.ReplaceAll(s, "\u3000", "")
	s = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 || r == '#' {
			return -1
		}
		return r
	}, s)
	return strings.TrimSpace(s)
}

func utf16Len(s string) int {
	return len(utf16.Encode([]rune(s)))
}

func truncateUTF16(s string, limit int) string {
	if limit <= 0 || s == "" {
		return ""
	}
	if utf16Len(s) <= limit {
		return s
	}
	if limit == 1 {
		return "…"
	}
	runes := []rune(s)
	used := 0
	out := make([]rune, 0, len(runes))
	for _, r := range runes {
		n := utf16.RuneLen(r)
		if n < 0 {
			n = 1
		}
		if used+n > limit-1 {
			break
		}
		out = append(out, r)
		used += n
	}
	return strings.TrimRight(string(out), " \n") + "…"
}

// isPlaceholderBody reports whether a body is a bare media index / temp name
// that must never be shown as real caption text.
func isPlaceholderBody(body string) bool {
	if body == "" {
		return false
	}
	lower := strings.ToLower(strings.TrimSpace(body))
	if lower == "none" || lower == "null" || lower == "instagram" {
		return true
	}
	if strings.HasPrefix(lower, "none_") || strings.HasPrefix(lower, "source_") ||
		strings.HasPrefix(lower, "tmp_") || strings.HasPrefix(lower, "temp_") {
		return true
	}
	allDigits := true
	for _, r := range body {
		if r < '0' || r > '9' {
			allDigits = false
			break
		}
	}
	return allDigits
}

// Render builds the unified HTML caption for one social delivery.
func Render(in Input) string {
	person := cleanTag(in.Person)
	platform := cleanTag(in.Platform)
	var headTags []string
	if person != "" {
		headTags = append(headTags, "#"+person)
	}
	if platform != "" {
		headTags = append(headTags, "#"+platform)
	}
	header := strings.Join(headTags, " ")

	url := strings.TrimSpace(in.URL)
	headerPlain := header
	headerHTML := header
	if url != "" {
		if headerPlain != "" {
			headerPlain += " · "
		}
		headerPlain += "原链接"
		if headerHTML != "" {
			headerHTML += " · "
		}
		headerHTML += `<a href="` + html.EscapeString(url) + `">原链接</a>`
	}

	timeLine := ""
	if !in.PublishedAt.IsZero() {
		timeLine = in.PublishedAt.In(jst).Format("2006-01-02 15:04:05 JST")
	}

	seen := map[string]bool{}
	for _, t := range headTags {
		seen[strings.ToLower(t)] = true
	}
	var bottomTags []string
	if in.IncludeTgbot && !seen["#tgbot"] {
		bottomTags = append(bottomTags, "#tgbot")
		seen["#tgbot"] = true
	}
	if sub := cleanTag(in.Subtype); sub != "" && !seen[strings.ToLower("#"+sub)] {
		bottomTags = append(bottomTags, "#"+sub)
	}
	bottom := strings.Join(bottomTags, " ")

	body := strings.TrimSpace(in.Body)
	if body == url || isPlaceholderBody(body) {
		body = ""
	}

	plainOf := func(bodyRaw string) int {
		h := headerPlain
		if timeLine != "" {
			if h != "" {
				h += "\n"
			}
			h += timeLine
		}
		s := h
		if strings.TrimSpace(bodyRaw) != "" {
			s += "\n\n" + bodyRaw
		}
		if bottom != "" {
			s += "\n\n" + bottom
		}
		return utf16Len(s)
	}
	assemble := func(bodyRaw string) string {
		var secs []string
		h := headerHTML
		if timeLine != "" {
			if h != "" {
				h += "\n"
			}
			h += timeLine
		}
		if h != "" {
			secs = append(secs, h)
		}
		if strings.TrimSpace(bodyRaw) != "" {
			secs = append(secs, "<blockquote expandable>"+html.EscapeString(bodyRaw)+"</blockquote>")
		}
		if bottom != "" {
			secs = append(secs, bottom)
		}
		return strings.Join(secs, "\n\n")
	}

	if body != "" {
		// Reserve the "\n\n" separator that precedes the body block.
		avail := TelegramCaptionUTF16Limit - plainOf("") - 2
		if avail > 0 && utf16Len(body) > avail {
			body = truncateUTF16(body, avail)
		}
	}
	if plainOf(body) > TelegramCaptionUTF16Limit {
		// The fixed sections alone overflow the limit: drop the body entirely.
		body = ""
	}
	return assemble(body)
}
