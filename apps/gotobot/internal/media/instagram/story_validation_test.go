package instagram

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fixedStoryNow(t *testing.T) {
	t.Helper()
	old := nowFunc
	nowFunc = func() time.Time { return time.Date(2026, 12, 23, 0, 6, 4, 0, time.UTC) }
	t.Cleanup(func() { nowFunc = old })
}

func storyFullResolveFixtures() func(ctx context.Context, source, targetURL, proxy string) ResolveResult {
	return func(_ context.Context, source, _ string, _ string) ResolveResult {
		switch source {
		case SourceInstavideodl:
			return ResolveResult{Source: source, Status: "ok", Mode: "direct", Username: "rui_tachihara",
				StoryScope: StoryScopePostOrUnknown, Items: []MediaItem{
					{Kind: "image", MediaPK: "DhQB4fJGHw9-1", Width: 3072, Height: 4096, URL: "https://cdn.example/post1.jpg"},
					{Kind: "image", MediaPK: "DhNfAK1GFQ2-1", Width: 3072, Height: 4096, URL: "https://cdn.example/post2.jpg"},
					{Kind: "image", MediaPK: "DhLMRg9GFgQ-1", Width: 3072, Height: 4096, URL: "https://cdn.example/post3.jpg"},
					{Kind: "image", MediaPK: "DhIah-OE87s-1", Width: 3072, Height: 4095, URL: "https://cdn.example/post4.jpg"},
					{Kind: "image", MediaPK: "DhFuD22k0-a-1", Width: 2940, Height: 3920, URL: "https://cdn.example/post5.jpg"},
					{Kind: "image", MediaPK: "DhDL3RrE93e-1", Width: 3072, Height: 4095, URL: "https://cdn.example/post6.jpg"},
				}}
		case SourceSaveclip:
			return ResolveResult{Source: source, Status: "error", Mode: "direct", Error: "Video is private"}
		case SourceSnapinsta:
			return ResolveResult{Source: source, Status: "ok", Mode: "direct", Username: "rui_tachihara",
				StoryScope: StoryScopeStory, Items: []MediaItem{
					{Kind: "image", MediaPK: "4057599932246310201", URL: "https://cdn.example/story1.jpg"},
					{Kind: "image", MediaPK: "4057608022530228046", URL: "https://cdn.example/story2.jpg"},
					{Kind: "image", MediaPK: "4057612992352698497", URL: "https://cdn.example/story3.jpg"},
					{Kind: "image", MediaPK: "4057621621302706190", URL: "https://cdn.example/story4.jpg"},
					{Kind: "image", MediaPK: "4057637800654367417", URL: "https://cdn.example/story5.jpg"},
					{Kind: "video", MediaPK: "4057751697969371542", URL: "https://cdn.example/story6.mp4"},
				}}
		}
		return ResolveResult{Source: source, Status: "error", Mode: "direct", Error: "not configured"}
	}
}

func TestKindStoryFullRejectsPostGridAndSwitchesSource(t *testing.T) {
	fixedStoryNow(t)
	client := NewClient("", 1024*1024)
	client.ResolveSource = storyFullResolveFixtures()
	client.Balancer = NewSourceBalancer([]string{SourceInstavideodl, SourceSaveclip, SourceSnapinsta, SourceIndown}, 2)

	res, err := client.Resolve(context.Background(), "https://www.instagram.com/stories/rui_tachihara/")
	if err != nil {
		t.Fatalf("Resolve failed: %v", err)
	}
	if res.Source != SourceSnapinsta || len(res.Items) != 6 {
		t.Fatalf("source/items = %q/%d: %+v", res.Source, len(res.Items), res.Items)
	}
	for _, item := range res.Items {
		if strings.Contains(item.URL, "/post") {
			t.Fatalf("post media leaked into story result: %+v", item)
		}
		if item.TakenAt <= 0 {
			t.Fatalf("story item missing inferred timestamp: %+v", item)
		}
	}
	if res.Items[5].Kind != "video" {
		t.Fatalf("video story kind lost: %+v", res.Items[5])
	}
}

func TestKindStoryFullDownloadUsesValidatedStorySourceOnly(t *testing.T) {
	fixedStoryNow(t)
	client := NewClient("", 1024*1024)
	client.ResolveSource = storyFullResolveFixtures()
	client.Balancer = NewSourceBalancer([]string{SourceInstavideodl, SourceSaveclip, SourceSnapinsta, SourceIndown}, 2)
	var downloaded []string
	client.downloadItem = func(_ context.Context, rawURL, dest, _ string) error {
		downloaded = append(downloaded, rawURL)
		return os.WriteFile(dest, []byte(rawURL), 0o600)
	}
	outDir := filepath.Join(t.TempDir(), "out")
	files, expected, err := client.DownloadToDir(context.Background(), "https://www.instagram.com/stories/rui_tachihara/", outDir)
	if err != nil {
		t.Fatalf("DownloadToDir failed: %v", err)
	}
	if expected != 6 || len(files) != 6 {
		t.Fatalf("expected 6 files, got expected=%d files=%d", expected, len(files))
	}
	extCount := map[string]int{}
	for _, f := range files {
		extCount[filepath.Ext(f)]++
	}
	if extCount[".jpg"] != 5 || extCount[".mp4"] != 1 {
		t.Fatalf("extensions = %v", extCount)
	}
	for _, u := range downloaded {
		if strings.Contains(u, "/post") {
			t.Fatalf("downloaded post media for story: %q", u)
		}
	}
}

func TestKindStoryItemRejectsPostMediaAndMatchesStoryID(t *testing.T) {
	client := NewClient("", 1024*1024)
	client.Balancer = NewSourceBalancer([]string{SourceInstavideodl, SourceSaveclip, SourceSnapinsta, SourceIndown}, 2)
	client.ResolveSource = func(_ context.Context, source, _ string, _ string) ResolveResult {
		switch source {
		case SourceInstavideodl:
			return ResolveResult{Source: source, Status: "ok", Mode: "direct", Username: "429ch_",
				StoryScope: StoryScopePostOrUnknown, Items: []MediaItem{
					{Kind: "image", MediaPK: "DhLMeJ4Hytf-1", URL: "https://cdn.example/post1.jpg"},
					{Kind: "image", MediaPK: "DhCt9WFhVMk-1", URL: "https://cdn.example/post2.jpg"},
				}}
		case SourceSaveclip:
			return ResolveResult{Source: source, Status: "ok", Mode: "direct", StoryScope: StoryScopePostOrUnknown,
				Items: []MediaItem{{Kind: "image", MediaPK: "4057599932246310201", URL: "https://cdn.example/other-post.jpg"}}}
		case SourceSnapinsta:
			return ResolveResult{Source: source, Status: "ok", Mode: "direct", Username: "429ch_",
				StoryScope: StoryScopeStory, Items: []MediaItem{
					{Kind: "video", MediaPK: "4057516360371439684", URL: "https://cdn.example/story-video.mp4"},
					{Kind: "image", MediaPK: "4057695133066684939", URL: "https://cdn.example/story-image.jpg"},
				}}
		}
		return ResolveResult{Source: source, Status: "error", Mode: "direct", Error: "not configured"}
	}
	res, err := client.Resolve(context.Background(), "https://www.instagram.com/stories/429ch_/4057695133066684939/")
	if err != nil {
		t.Fatalf("Resolve failed: %v", err)
	}
	if res.Source != SourceSnapinsta || len(res.Items) != 1 || res.Items[0].MediaPK != "4057695133066684939" ||
		strings.Contains(res.Items[0].URL, "post") {
		t.Fatalf("unexpected filtered story result: %+v", res)
	}
}

func TestFilterStoryResultRequiresExactStoryIDAndHandlesCompositePK(t *testing.T) {
	res := FilterStoryResult(ResolveResult{Status: "ok", Items: []MediaItem{{Kind: "image", URL: "x"}}}, "123")
	if res.Status == "ok" {
		t.Fatal("story result without MediaPK was accepted")
	}
	res = FilterStoryResult(ResolveResult{Status: "ok", Items: []MediaItem{{Kind: "video", MediaPK: "123_456", URL: "x"}}}, "123")
	if res.Status != "ok" || len(res.Items) != 1 {
		t.Fatalf("composite numeric story ID rejected: %+v", res)
	}
}

func TestStoryScopeRejectsStaleOrNonNumericPostMedia(t *testing.T) {
	fixedStoryNow(t)
	stale := validateStoryFullResult(ResolveResult{
		Source: SourceSnapinsta, Status: "ok", StoryScope: StoryScopeStory,
		Items: []MediaItem{{Kind: "image", MediaPK: "4054004742282892068"}}, // 2026-12-17
	})
	if stale.Status == "ok" {
		t.Fatalf("stale post media accepted as story: %+v", stale)
	}
	nonNumeric := validateStoryFullResult(ResolveResult{
		Source: SourceSnapinsta, Status: "ok", StoryScope: StoryScopeStory,
		Items: []MediaItem{{Kind: "image", MediaPK: "DhLMeJ4Hytf-1"}},
	})
	if nonNumeric.Status == "ok" {
		t.Fatalf("opaque post id accepted from story-scoped source: %+v", nonNumeric)
	}
}

func TestKindStoryFullFallsBackToIndownWithPosterPK(t *testing.T) {
	fixedStoryNow(t)
	client := NewClient("", 1024*1024)
	client.ResolveSource = func(_ context.Context, source, _ string, _ string) ResolveResult {
		switch source {
		case SourceInstavideodl, SourceSaveclip:
			return ResolveResult{Source: source, Status: "ok", StoryScope: StoryScopePostOrUnknown, Username: "rui_tachihara",
				Items: []MediaItem{{Kind: "image", MediaPK: "DhQB4fJGHw9-1", Width: 3072, Height: 4096, URL: "https://cdn.example/post1.jpg"}}}
		case SourceSnapinsta:
			return ResolveResult{Source: source, Status: "error", Error: "snapinsta unavailable"}
		case SourceIndown:
			return ResolveResult{Source: source, Status: "ok", StoryScope: StoryScopeStory, Username: "rui_tachihara",
				Items: []MediaItem{{Kind: "video", MediaPK: "4057751697969371542", TakenAt: 1797934975, URL: "https://cdn.example/story-video.mp4"}}}
		}
		return ResolveResult{Source: source, Status: "error"}
	}
	client.Balancer = NewSourceBalancer([]string{SourceInstavideodl, SourceSaveclip, SourceSnapinsta, SourceIndown}, 2)
	res, err := client.Resolve(context.Background(), "https://www.instagram.com/stories/rui_tachihara/")
	if err != nil {
		t.Fatalf("Resolve failed: %v", err)
	}
	if res.Source != SourceIndown || len(res.Items) != 1 || res.Items[0].Kind != "video" {
		t.Fatalf("indown story fallback failed: %+v", res)
	}
}
