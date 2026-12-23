package instagram

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDownloadWithMetadataPostFetchesEmbedCaptionAndTime(t *testing.T) {
	client := NewClient("", 1024*1024)
	client.ResolveSource = func(_ context.Context, source, _ string, _ string) ResolveResult {
		return ResolveResult{Source: source, Status: "ok", Mode: "direct",
			Items: []MediaItem{{Kind: "image", MediaPK: "3388685680091305473", URL: "https://cdn.example/post.jpg"}}}
	}
	client.downloadItem = func(_ context.Context, _ string, dest, _ string) error {
		return os.WriteFile(dest, []byte("jpgdata"), 0o600)
	}
	client.embedHTMLFetcher = func(context.Context, string, string) (string, error) {
		return sampleEmbedHTML, nil
	}
	res, err := client.DownloadWithMetadata(context.Background(), "https://www.instagram.com/p/C8HB6wJS5YB/", filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatalf("DownloadWithMetadata failed: %v", err)
	}
	if res.Expected != 1 || len(res.Files) != 1 || filepath.Base(res.Files[0]) != "01.jpg" {
		t.Fatalf("files = %+v", res)
	}
	if res.IsStory || res.Username != "amano_konoa__" || !strings.Contains(res.Caption, "Hello world") {
		t.Fatalf("metadata = %+v", res)
	}
	if res.TakenAt != 1718182834 || res.TimeSource != "snowflake" {
		t.Fatalf("timestamp = %d %q", res.TakenAt, res.TimeSource)
	}
}

func TestDownloadWithMetadataDegradesWhenEmbedFails(t *testing.T) {
	client := NewClient("", 1024*1024)
	client.ResolveSource = func(_ context.Context, source, _ string, _ string) ResolveResult {
		return ResolveResult{Source: source, Status: "ok", Mode: "direct",
			Items: []MediaItem{{Kind: "image", URL: "https://cdn.example/post.jpg"}}}
	}
	client.downloadItem = func(_ context.Context, _ string, dest, _ string) error {
		return os.WriteFile(dest, []byte("jpgdata"), 0o600)
	}
	client.embedHTMLFetcher = func(context.Context, string, string) (string, error) {
		return "", context.DeadlineExceeded
	}
	res, err := client.DownloadWithMetadata(context.Background(), "https://www.instagram.com/p/C8HB6wJS5YB/", filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatalf("DownloadWithMetadata failed: %v", err)
	}
	if res.Caption != "" || res.Username != "" {
		t.Fatalf("unexpected metadata on degraded path: %+v", res)
	}
	if res.TakenAt != 1718182834 {
		t.Fatalf("snowflake time missing: %+v", res)
	}
}

func TestDownloadWithMetadataVideoStory(t *testing.T) {
	client := NewClient("", 1024*1024)
	client.Balancer = NewSourceBalancer([]string{SourceInstavideodl, SourceSaveclip, SourceSnapinsta, SourceIndown}, 2)
	client.ResolveSource = func(_ context.Context, source, _ string, _ string) ResolveResult {
		switch source {
		case SourceInstavideodl:
			return ResolveResult{Source: source, Status: "ok", Mode: "direct", StoryScope: StoryScopePostOrUnknown,
				Items: []MediaItem{{Kind: "image", MediaPK: "DhLMeJ4Hytf-1", URL: "https://cdn.example/post.jpg"}}}
		case SourceSnapinsta:
			return ResolveResult{Source: source, Status: "ok", Mode: "direct", Username: "429ch_", StoryScope: StoryScopeStory,
				Items: []MediaItem{
					{Kind: "image", MediaPK: "4057695133066684939", URL: "https://cdn.example/story.jpg"},
					{Kind: "video", MediaPK: "4057516360371439684", URL: "https://cdn.example/story-video.mp4"},
				}}
		}
		return ResolveResult{Source: source, Status: "error", Mode: "direct", Error: "nope"}
	}
	var downloaded []string
	client.downloadItem = func(_ context.Context, rawURL, dest, _ string) error {
		downloaded = append(downloaded, rawURL)
		return os.WriteFile(dest, []byte("mp4data"), 0o600)
	}
	res, err := client.DownloadWithMetadata(context.Background(), "https://www.instagram.com/stories/429ch_/4057516360371439684/", filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatalf("DownloadWithMetadata failed: %v", err)
	}
	if res.Expected != 1 || len(res.Files) != 1 || filepath.Base(res.Files[0]) != "01.mp4" {
		t.Fatalf("video story files = %+v", res)
	}
	if !res.IsStory || res.Username != "429ch_" {
		t.Fatalf("video story metadata = %+v", res)
	}
	wantTS, ok := PKToTimestamp("4057516360371439684")
	if !ok || res.TakenAt != wantTS {
		t.Fatalf("video story timestamp = %d, want %d", res.TakenAt, wantTS)
	}
	if len(downloaded) != 1 || downloaded[0] != "https://cdn.example/story-video.mp4" {
		t.Fatalf("downloaded urls = %v", downloaded)
	}
}

func TestDownloadVideoStoryMatchesSnapinstaKindFromFileType(t *testing.T) {
	client := NewClient("", 0)
	calls := 0
	client.downloadItem = func(_ context.Context, rawURL, _, _ string) error {
		calls++
		if rawURL != "https://cdn.example/right.mp4" {
			t.Fatalf("wrong media selected: %q", rawURL)
		}
		return nil
	}
	client.ResolveSource = func(_ context.Context, source, _, _ string) ResolveResult {
		if source == SourceSnapinsta {
			return ResolveResult{Source: source, Status: "ok", Username: "demo", StoryScope: StoryScopeStory,
				Items: []MediaItem{{Kind: "video", MediaPK: "123_9", URL: "https://cdn.example/right.mp4"}}}
		}
		return ResolveResult{Status: "error"}
	}
	if err := client.DownloadPublicStoryTo(context.Background(), "https://www.instagram.com/stories/demo/123/", filepath.Join(t.TempDir(), "story.mp4")); err != nil || calls != 1 {
		t.Fatalf("download video story: %v calls=%d", err, calls)
	}
}
