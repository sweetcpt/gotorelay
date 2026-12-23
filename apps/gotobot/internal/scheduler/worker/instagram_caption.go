package worker

import (
	"net/url"
	"strings"
	"time"
	"unicode/utf16"

	"gotobot/internal/media/download"
	"gotobot/internal/scheduler/tasks"
)

const telegramCaptionUTF16Limit = 1024

func isInstagramSite(task tasks.Task) bool {
	site := strings.ToLower(strings.TrimSpace(task.RoutingSource().Site))
	return site == "instagram" || site == "instagram.com" || strings.Contains(site, "instagram")
}

func isInstagramURL(raw string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	host := strings.ToLower(parsed.Hostname())
	return host == "instagram.com" || host == "www.instagram.com" || host == "m.instagram.com"
}

// isManualInstagramCaptureTask identifies /get Instagram tasks handled by the
// native public resolver, which previously delivered captions built from temp
// filenames such as "01".
func isManualInstagramCaptureTask(task tasks.Task) bool {
	if task.Kind != tasks.KindGet {
		return false
	}
	if task.TelegramPublicInstagram {
		return true
	}
	return isInstagramURL(task.URL) && task.ProducerID == "" && !silentSocialTask(task)
}

func instagramAccountFromURL(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	var parts []string
	for _, seg := range strings.Split(parsed.Path, "/") {
		if seg != "" {
			parts = append(parts, seg)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	if strings.EqualFold(parts[0], "stories") && len(parts) >= 2 && !strings.EqualFold(parts[1], "highlights") {
		return parts[1]
	}
	first := parts[0]
	switch strings.ToLower(first) {
	case "p", "reel", "reels", "tv", "share":
		return ""
	}
	info := strings.TrimSpace(first)
	if info != "" && !strings.ContainsAny(info, "?#") {
		return info
	}
	return ""
}

func instagramIsStoryURL(raw string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	var parts []string
	for _, seg := range strings.Split(parsed.Path, "/") {
		if seg != "" {
			parts = append(parts, seg)
		}
	}
	return len(parts) >= 2 && strings.EqualFold(parts[0], "stories")
}

func instagramTagToken(value string) string {
	value = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(value), "@"))
	value = strings.ReplaceAll(value, " ", "")
	value = strings.ReplaceAll(value, "\u3000", "")
	value = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 || r == '#' {
			return -1
		}
		return r
	}, value)
	return strings.TrimSpace(value)
}

func instagramDisplayName(task tasks.Task, meta *download.InstagramMetadata) string {
	for _, d := range task.Deliveries {
		if name := instagramTagToken(d.SourceDisplayName); name != "" && !strings.EqualFold(name, "None") {
			return name
		}
	}
	if meta != nil && strings.TrimSpace(meta.Username) != "" {
		if name := instagramTagToken(meta.Username); name != "" {
			return name
		}
	}
	if name := instagramTagToken(task.Source.Account); name != "" {
		return name
	}
	if meta != nil {
		if name := instagramTagToken(instagramAccountFromURL(meta.URL)); name != "" {
			return name
		}
	}
	return instagramTagToken(instagramAccountFromURL(task.URL))
}

func instagramTimeJST(task tasks.Task, meta *download.InstagramMetadata) time.Time {
	if meta != nil && meta.TakenAt > 0 {
		return time.Unix(meta.TakenAt, 0).UTC()
	}
	if !task.CreatedAt.IsZero() {
		return task.CreatedAt.UTC()
	}
	return time.Now().UTC()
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

func composeInstagramCaption(tagsLine, timeLine, body, link, suffix string) string {
	prefix := tagsLine
	if timeLine != "" {
		if prefix != "" {
			prefix += "\n"
		}
		prefix += timeLine
	}
	tail := ""
	if strings.TrimSpace(suffix) != "" {
		tail += "\n\n" + strings.TrimSpace(suffix)
	}
	if strings.TrimSpace(link) != "" {
		tail += "\n\n" + strings.TrimSpace(link)
	}
	body = strings.TrimSpace(body)
	if body != "" {
		full := prefix + "\n\n" + body + tail
		if utf16Len(full) <= telegramCaptionUTF16Limit {
			return full
		}
		avail := telegramCaptionUTF16Limit - utf16Len(prefix+"\n\n") - utf16Len(tail)
		if avail > 0 {
			if utf16Len(body) > avail {
				body = truncateUTF16(body, avail)
			}
			candidate := prefix + "\n\n" + body + tail
			if utf16Len(candidate) <= telegramCaptionUTF16Limit {
				return candidate
			}
		}
	}
	candidate := prefix + tail
	if utf16Len(candidate) <= telegramCaptionUTF16Limit {
		return candidate
	}
	return truncateUTF16(candidate, telegramCaptionUTF16Limit)
}

// formatInstagramDeliveryText builds the unified manual INS caption:
// name/person tag + #tgbot + #INS/#ins快拍, JST publish time, safe caption body
// (truncated to Telegram's limit) and the original link.
func formatInstagramDeliveryText(task tasks.Task, meta *download.InstagramMetadata) string {
	link := strings.TrimSpace(task.URL)
	if meta != nil && strings.TrimSpace(meta.URL) != "" {
		link = strings.TrimSpace(meta.URL)
	}
	isStory := instagramIsStoryURL(link)
	if meta != nil && meta.IsStory {
		isStory = true
	}
	name := instagramDisplayName(task, meta)
	var tags []string
	if name != "" {
		tags = append(tags, "#"+name)
	}
	if isTelegramBotTask(task) {
		tags = append(tags, "#tgbot")
	}
	if isStory {
		tags = append(tags, "#ins快拍")
	} else {
		tags = append(tags, "#INS")
	}
	jst := time.FixedZone("JST", 9*60*60)
	timeLine := instagramTimeJST(task, meta).In(jst).Format("2006-01-02 15:04:05 JST")
	body := ""
	if meta != nil {
		body = strings.TrimSpace(meta.Caption)
	}
	if body == link {
		body = ""
	}
	return composeInstagramCaption(strings.Join(tags, " "), timeLine, body, link, "")
}

func withInstagramCaptionSuffix(caption, suffix string) string {
	caption = strings.TrimSpace(caption)
	suffix = strings.TrimSpace(suffix)
	if caption == "" || suffix == "" {
		if caption != "" {
			return caption
		}
		return suffix
	}
	full := caption + "\n\n" + suffix
	if utf16Len(full) <= telegramCaptionUTF16Limit {
		return full
	}
	avail := telegramCaptionUTF16Limit - utf16Len(suffix) - 2
	if avail <= 0 {
		return truncateUTF16(suffix, telegramCaptionUTF16Limit)
	}
	lines := strings.Split(caption, "\n")
	// Keep the tag and time header lines, trim the caption body first.
	if len(lines) >= 2 {
		head := lines[0] + "\n" + lines[1]
		rest := strings.Join(lines[2:], "\n")
		restAvail := avail - utf16Len(head) - 2
		if restAvail >= 0 {
			if utf16Len(rest) > restAvail {
				rest = truncateUTF16(strings.TrimSpace(rest), restAvail)
			}
			candidate := head
			if strings.TrimSpace(rest) != "" {
				candidate += "\n\n" + rest
			}
			candidate += "\n\n" + suffix
			if utf16Len(candidate) <= telegramCaptionUTF16Limit {
				return candidate
			}
		}
	}
	return truncateUTF16(caption, avail) + "\n\n" + suffix
}
