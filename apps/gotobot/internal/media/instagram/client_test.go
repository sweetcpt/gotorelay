package instagram

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestClassifyTargetAndNormalizeURL(t *testing.T) {
	cases := []struct {
		in       string
		kind     TargetKind
		code     string
		storyID  string
		normWant string
	}{
		{"https://www.instagram.com/p/ABC123/", KindPost, "ABC123", "", "https://www.instagram.com/p/ABC123/"},
		{"https://www.instagram.com/reel/XYZ789/", KindPost, "XYZ789", "", "https://www.instagram.com/reel/XYZ789/"},
		{"https://www.instagram.com/creator/p/ABC123/", KindPost, "ABC123", "", "https://www.instagram.com/p/ABC123/"},
		{"https://www.instagram.com/creator/reel/XYZ789/", KindPost, "XYZ789", "", "https://www.instagram.com/reel/XYZ789/"},
		{"https://www.instagram.com/stories/creator/3697407635130898317/", KindStoryItem, "", "3697407635130898317", "https://www.instagram.com/stories/creator/3697407635130898317/"},
		{"https://www.instagram.com/stories/creator/", KindStoryFull, "", "", "https://www.instagram.com/stories/creator/"},
		{"https://www.instagram.com/share/p/short123/", KindShare, "", "", "https://www.instagram.com/share/p/short123/"},
	}
	for _, tc := range cases {
		got := ClassifyTarget(tc.in)
		if got.Kind != tc.kind || got.PostCode != tc.code || got.StoryID != tc.storyID {
			t.Errorf("ClassifyTarget(%q) = %+v, want kind=%s code=%s storyID=%s", tc.in, got, tc.kind, tc.code, tc.storyID)
		}
		if norm := NormalizeURL(tc.in); norm != tc.normWant {
			t.Errorf("NormalizeURL(%q) = %q, want %q", tc.in, norm, tc.normWant)
		}
	}
}

func TestDownloadToDirCarouselCompletenessAcrossSources(t *testing.T) {
	client := NewClient("", 1024*1024)
	client.downloadItem = func(_ context.Context, u, dst, _ string) error {
		if u == "fail" {
			return errors.New("fixture failure")
		}
		return os.WriteFile(dst, []byte(u), 0600)
	}
	client.Balancer = NewSourceBalancer([]string{SourceInstavideodl, SourceSaveclip}, 2)
	client.ResolveSource = func(_ context.Context, source, _ string, _ string) ResolveResult {
		if source == SourceInstavideodl {
			return ResolveResult{
				Source: source,
				Status: "ok",
				Mode:   "direct",
				Items: []MediaItem{
					{Kind: "image", URL: "first"},
					{Kind: "video", URL: "fail"},
				},
			}
		}
		return ResolveResult{
			Source: source,
			Status: "ok",
			Mode:   "direct",
			Items: []MediaItem{
				{Kind: "image", URL: "second"},
				{Kind: "video", URL: "video"},
			},
		}
	}

	outDir := filepath.Join(t.TempDir(), "task-out")
	files, expected, err := client.DownloadToDir(context.Background(), "https://www.instagram.com/p/CAROUSEL1/", outDir)
	if err != nil {
		t.Fatalf("DownloadToDir failed: %v", err)
	}
	if expected != 2 || len(files) != 2 {
		t.Fatalf("expected 2 files, got expected=%d len=%d", expected, len(files))
	}
	data, readErr := os.ReadFile(filepath.Join(outDir, "01.jpg"))
	if readErr != nil || string(data) != "second" {
		t.Fatalf("first provider partial output was reused: %q %v", data, readErr)
	}
	entries, err := os.ReadDir(outDir)
	if err != nil || len(entries) != 2 {
		t.Fatalf("expected 2 flat media files in outputDir, got %d (err=%v)", len(entries), err)
	}
}

func TestIncompleteResolverListDoesNotShipPartialCarousel(t *testing.T) {
	for _, source := range []string{SourceInstavideodl, SourceSnapinsta} {
		result := completeResolverItems(source, "direct", []MediaItem{{Kind: "image", URL: "fixture"}}, 2)
		if result.Status != "error" || len(result.Items) != 0 {
			t.Fatalf("%s accepted a partial list: %+v", source, result)
		}
	}
}

func TestPublicOptInStripsTrackingAndRejectsUnsupportedPaths(t *testing.T) {
	if got := PublicOptInURL("https://instagram.com/reel/AB-c/?igsh=tracking#frag"); got != "https://www.instagram.com/reel/AB-c/" {
		t.Fatal(got)
	}
	for _, raw := range []string{"https://instagram.com/p/", "https://instagram.com/p/code/embed/", "https://instagram.com/stories/user/12/", "http://instagram.com/p/code/", "https://instagram.com:443/p/code/"} {
		if PublicOptInURL(raw) != "" {
			t.Fatalf("accepted %s", raw)
		}
	}
}

func TestThirdPartyDownloadURLCanonicalizesSupportedInstagramMedia(t *testing.T) {
	for _, tc := range []struct {
		raw, want string
	}{
		{"https://instagram.com/p/DhNih5Ekb3a/?utm_source=ig_web_copy_link&fqnt=abc", "https://www.instagram.com/p/DhNih5Ekb3a/"},
		{"https://www.instagram.com/reel/AB-c/?igsh=tracking#frag", "https://www.instagram.com/reel/AB-c/"},
		{"https://m.instagram.com/reels/AB-c/", "https://www.instagram.com/reel/AB-c/"},
		{"https://www.instagram.com/someone/p/XYZ123/?igsh=1", "https://www.instagram.com/p/XYZ123/"},
		{"https://www.instagram.com/stories/nagata__shiori/123456/?igsh=1", "https://www.instagram.com/stories/nagata__shiori/123456/"},
		{"https://www.instagram.com/stories/nagata__shiori/", "https://www.instagram.com/stories/nagata__shiori/"},
		{"https://www.instagram.com/stories/highlights/18012345678/?hl=ja", "https://www.instagram.com/stories/highlights/18012345678/"},
		{"https://www.instagram.com/share/reel/BA12345/?igsh=1", "https://www.instagram.com/share/reel/BA12345/"},
	} {
		if got := ThirdPartyDownloadURL(tc.raw); got != tc.want {
			t.Fatalf("ThirdPartyDownloadURL(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
	for _, raw := range []string{
		"https://instagram.com/p/",
		"https://instagram.com/p/code/embed/",
		"https://www.instagram.com/nagata__shiori/",
		"http://instagram.com/p/code/",
		"https://instagram.com:443/p/code/",
		"https://www.instagram.com/stories/../123/",
	} {
		if got := ThirdPartyDownloadURL(raw); got != "" {
			t.Fatalf("ThirdPartyDownloadURL(%q) = %q, want empty", raw, got)
		}
	}
}

func TestIndownMixedCarouselKeepsDocumentOrder(t *testing.T) {
	const imgA = "https://scontent.cdninstagram.com/first.jpg"
	const imgB = "https://scontent.cdninstagram.com/last.jpg"
	const vid = "https://scontent.cdninstagram.com/middle.mp4"
	const alt = "https://scontent.cdninstagram.com/middle-alt.mp4"
	const cover = "https://scontent.cdninstagram.com/cover.jpg"
	const mixed = `<div><a href="` + imgA + `">Download photo</a></div>
 <div><video poster="` + cover + `"><source src="` + vid + `"><source src="` + alt + `"></video>
 <a href="` + cover + `">Download thumbnail</a><a href="` + vid + `">Download video</a></div>
 <div><a href="` + imgB + `">Download image</a></div>`

	for _, tc := range []struct{ name, markup string }{
		{"result", `<a href="https://scontent.cdninstagram.com/unrelated.jpg">Other</a><div id="result">` + mixed + `</div>`},
		{"no wrapper", mixed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := ParseIndownHTML(tc.markup)
			want := []string{imgA, vid, imgB}
			if len(items) != len(want) {
				t.Fatalf("got %d items, want %d: %+v", len(items), len(want), items)
			}
			for i, u := range want {
				if items[i].URL != u {
					t.Fatalf("item %d = %s, want %s", i, items[i].URL, u)
				}
			}
			if items[0].Kind != "image" || items[1].Kind != "video" || items[2].Kind != "image" {
				t.Fatalf("wrong kind: %+v", items)
			}
		})
	}
}
