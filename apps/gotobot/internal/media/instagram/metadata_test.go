package instagram

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/url"
	"strings"
	"testing"
)

var sampleEmbedHTML = buildSampleEmbedHTML()

func buildSampleEmbedHTML() string {
	cacheKey := url.QueryEscape(base64.StdEncoding.EncodeToString([]byte("3388685680091305473")))
	return fmt.Sprintf("<div class=\"Embed\">"+
		"<img class=\"EmbeddedMediaImage\" src=\"https://scontent-nrt6-1.cdninstagram.com/v/t51/pic.jpg?ig_cache_key=%s.3-ccb7-5\" />"+
		"<div class=\"SocialProof\">6,738 likes</div>"+
		"<div class=\"Caption\">"+
		"<a class=\"CaptionUsername\" href=\"https://www.instagram.com/amano_konoa__/?utm_source=ig_embed\">amano_konoa__</a>"+
		"Hello world<br />Second line"+
		"</div>"+
		"<div class=\"CaptionComments\">View all 184 comments</div>"+
		"</div>", cacheKey)
}

func TestShortcodeToPKAndPKToTimestamp(t *testing.T) {
	pk, ok := ShortcodeToPK("C8HB6wJS5YB")
	if !ok || pk != 3388685680091305473 {
		t.Fatalf("ShortcodeToPK = %d, %v", pk, ok)
	}
	ts, ok := PKToTimestamp("3388685680091305473")
	if !ok || ts != 1718182834 {
		t.Fatalf("PKToTimestamp = %d, %v", ts, ok)
	}
	if got, src := InferTimestamp(0, "", "C8HB6wJS5YB"); got != 1718182834 || src != "snowflake" {
		t.Fatalf("InferTimestamp = %d, %q", got, src)
	}
	if _, ok := PKToTimestamp("not-a-pk"); ok {
		t.Fatal("non-numeric pk accepted")
	}
}

func TestParseEmbedMetadataAndStats(t *testing.T) {
	username, caption := ParseEmbedHTML(sampleEmbedHTML)
	if username != "amano_konoa__" {
		t.Fatalf("username = %q", username)
	}
	if !strings.Contains(caption, "Hello world\nSecond line") {
		t.Fatalf("caption = %q", caption)
	}
	if strings.Contains(caption, "amano_konoa__") || strings.Contains(caption, "View all") {
		t.Fatalf("caption leaked username/UI noise: %q", caption)
	}
	likes, hasLikes, comments, hasComments := ParseEmbedStats(sampleEmbedHTML)
	if !hasLikes || likes != 6738 || !hasComments || comments != 184 {
		t.Fatalf("stats = %d/%v %d/%v", likes, hasLikes, comments, hasComments)
	}
	items := ParseEmbedMedia(sampleEmbedHTML)
	if len(items) != 1 || items[0].Kind != "image" || items[0].MediaPK != "3388685680091305473" ||
		!strings.Contains(items[0].URL, "scontent-nrt6-1.cdninstagram.com") {
		t.Fatalf("media = %+v", items)
	}
}

func TestCleanCaptionStripsEmbedNoise(t *testing.T) {
	if got := CleanCaption("正文\r\nView all 1,234 comments"); got != "正文" {
		t.Fatalf("CleanCaption = %q", got)
	}
	if got := CleanCaption("第一行\n\n\n\n第二行\nView all comments"); got != "第一行\n\n第二行" {
		t.Fatalf("CleanCaption = %q", got)
	}
}

func TestFetchPostMetadataEmbedAndDegradedFallback(t *testing.T) {
	c := NewClient("", 0)
	c.embedHTMLFetcher = func(_ context.Context, code, route string) (string, error) {
		if code != "C8HB6wJS5YB" || route != "p" {
			t.Fatalf("unexpected embed request %q %q", code, route)
		}
		return sampleEmbedHTML, nil
	}
	meta := c.FetchPostMetadata(context.Background(), "https://www.instagram.com/p/C8HB6wJS5YB/")
	if !meta.Fetched || meta.Username != "amano_konoa__" || !strings.Contains(meta.Caption, "Hello world") {
		t.Fatalf("meta = %+v", meta)
	}
	if meta.TakenAt != 1718182834 || meta.TimeSource != "snowflake" {
		t.Fatalf("timestamp = %d %q", meta.TakenAt, meta.TimeSource)
	}

	c.embedHTMLFetcher = func(context.Context, string, string) (string, error) {
		return "", context.DeadlineExceeded
	}
	degraded := c.FetchPostMetadata(context.Background(), "https://www.instagram.com/reel/C8HB6wJS5YB/")
	if degraded.Fetched || degraded.Caption != "" || degraded.Username != "" {
		t.Fatalf("degraded meta = %+v", degraded)
	}
	if degraded.TakenAt != 1718182834 || degraded.TimeSource != "snowflake" {
		t.Fatalf("degraded timestamp lost: %+v", degraded)
	}

	empty := c.FetchPostMetadata(context.Background(), "https://www.instagram.com/")
	if empty.Fetched || empty.TakenAt != 0 || empty.TimeSource != "fallback" {
		t.Fatalf("empty target meta = %+v", empty)
	}
}
