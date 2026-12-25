package socialcaption

import (
	"regexp"
	"strings"
	"testing"
	"time"
)

var captionTagRe = regexp.MustCompile(`<[^>]+>`)

func plainLen(s string) int {
	return utf16Len(captionTagRe.ReplaceAllString(s, ""))
}

func TestRenderInstagramStoryHTML(t *testing.T) {
	got := Render(Input{
		Person:       "館原るい",
		Platform:     "INS",
		Subtype:      "ins快拍",
		URL:          "https://www.instagram.com/stories/rui_tachihara/123/",
		PublishedAt:  time.Date(2026, 12, 22, 10, 22, 55, 0, time.UTC),
		IncludeTgbot: true,
	})
	want := "#館原るい #INS · <a href=\"https://www.instagram.com/stories/rui_tachihara/123/\">原链接</a>\n" +
		"2026-12-22 19:22:55 JST\n\n" +
		"#tgbot #ins快拍"
	if got != want {
		t.Fatalf("story caption = %q, want %q", got, want)
	}
}

func TestRenderInstagramPostWithBodyAndEscaping(t *testing.T) {
	got := Render(Input{
		Person:       "bob",
		Platform:     "INS",
		Subtype:      "ins帖子",
		URL:          "https://www.instagram.com/p/C8HB6wJS5YB/",
		Body:         "第一行 <tag> & 第二行",
		PublishedAt:  time.Date(2024, 6, 12, 9, 0, 34, 0, time.UTC),
		IncludeTgbot: true,
	})
	want := "#bob #INS · <a href=\"https://www.instagram.com/p/C8HB6wJS5YB/\">原链接</a>\n" +
		"2024-06-12 18:00:34 JST\n\n" +
		"<blockquote expandable>第一行 &lt;tag&gt; &amp; 第二行</blockquote>\n\n" +
		"#tgbot #ins帖子"
	if got != want {
		t.Fatalf("post caption = %q, want %q", got, want)
	}
}

func TestRenderOmitsEmptyFieldsAndDedupesTags(t *testing.T) {
	got := Render(Input{
		Person:       "demo",
		Platform:     "X",
		Subtype:      "x动态",
		IncludeTgbot: true,
	})
	// No URL, no time, no body -> header + bottom only; tags deduped.
	want := "#demo #X\n\n#tgbot #x动态"
	if got != want {
		t.Fatalf("caption = %q, want %q", got, want)
	}
}

func TestRenderTruncatesLongBodyWithinLimit(t *testing.T) {
	got := Render(Input{
		Person:       "person",
		Platform:     "INS",
		Subtype:      "ins帖子",
		URL:          "https://www.instagram.com/p/C8HB6wJS5YB/",
		Body:         strings.Repeat("长配文", 500),
		PublishedAt:  time.Date(2024, 6, 12, 9, 0, 34, 0, time.UTC),
		IncludeTgbot: true,
	})
	if plainLen(got) > TelegramCaptionUTF16Limit {
		t.Fatalf("caption exceeds limit: %d", plainLen(got))
	}
	for _, want := range []string{"#person #INS", "<blockquote expandable>", "</blockquote>", "#tgbot #ins帖子"} {
		if !strings.Contains(got, want) {
			t.Fatalf("caption missing %q: %q", want, got)
		}
	}
}

func TestRenderDropsNumericPlaceholderBody(t *testing.T) {
	got := Render(Input{Person: "x", Platform: "INS", Subtype: "ins快拍", Body: "01", IncludeTgbot: true})
	if strings.Contains(got, "blockquote") || strings.Contains(got, "01") {
		t.Fatalf("numeric placeholder leaked: %q", got)
	}
}

func TestPlatformAndSubtypeTags(t *testing.T) {
	cases := []struct {
		site, platform, kind  string
		story                 bool
		wantPlatform, wantSub string
	}{
		{"instagram", "INS", "instagram_story", true, "INS", "ins快拍"},
		{"instagram", "INS", "post", false, "INS", "ins帖子"},
		{"x", "X", "", false, "X", "x动态"},
		{"tiktok", "TikTok", "", false, "TikTok", "tiktok视频"},
		{"vt.tiktok.com", "TikTok", "tiktok_live_recording", false, "TikTok", "tiktok直播"},
		{"youtu.be", "YouTube", "youtube_live", false, "YouTube", "youtube直播"},
		{"instagramlive", "INS", "instagram_live", false, "INS", "ins直播"},
	}
	for _, c := range cases {
		if p := PlatformTag(c.site); p != c.wantPlatform {
			t.Fatalf("PlatformTag(%q) = %q, want %q", c.site, p, c.wantPlatform)
		}
		if s := SubtypeTag(c.platform, c.kind, c.story); s != c.wantSub {
			t.Fatalf("SubtypeTag(%q,%q,%v) = %q, want %q", c.platform, c.kind, c.story, s, c.wantSub)
		}
	}
}
