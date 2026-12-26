package instagram

import (
	"context"
	"path/filepath"
	"testing"
)

func TestDownloadPublicStoryRejectsMissingID(t *testing.T) {
	c := NewClient("", 0)
	calls := 0
	c.ResolveSource = func(_ context.Context, source, _, _ string) ResolveResult {
		if source == SourceInstavideodl {
			return ResolveResult{Status: "ok", Items: []MediaItem{{Kind: "video", URL: "https://example.test/other"}}}
		}
		if source == SourceSaveclip {
			return ResolveResult{Status: "ok", Items: []MediaItem{{MediaPK: "123_9", Kind: "video", URL: "https://example.test/right"}}}
		}
		return ResolveResult{Status: "error"}
	}
	c.downloadItem = func(_ context.Context, raw, _, _ string) error {
		calls++
		if raw != "https://example.test/right" {
			t.Fatalf("wrong Story selected: %q", raw)
		}
		return nil
	}
	if err := c.DownloadPublicStoryTo(t.Context(), "https://www.instagram.com/stories/demo/123/", filepath.Join(t.TempDir(), "story.mp4")); err != nil || calls != 1 {
		t.Fatalf("download: %v, calls=%d", err, calls)
	}
}

func TestListPublicStoriesUsesExistingResolverAndCanonicalIDs(t *testing.T) {
	c := NewClient("", 0)
	calls := 0
	c.ResolveSource = func(_ context.Context, source, target, proxy string) ResolveResult {
		calls++
		if source != SourceSnapinsta || target != "https://www.instagram.com/stories/demo/" || proxy != "" {
			t.Fatalf("unexpected Story resolver request: %q %q %q", source, target, proxy)
		}
		return ResolveResult{Status: "ok", Username: "demo", Items: []MediaItem{
			{MediaPK: "234_1", TakenAt: 100, URL: "https://media.example/old?private=marker"},
			{MediaPK: "345", TakenAt: 200, Kind: "video"},
			{MediaPK: "345", TakenAt: 200, Kind: "video"},
		}}
	}
	items, err := c.ListPublicStories(t.Context(), "@demo", 1)
	if err != nil || calls != 1 || len(items) != 1 || items[0].Code != "345" || items[0].URL != "https://www.instagram.com/stories/demo/345/" || !items[0].IsVideo {
		t.Fatalf("unexpected result: %+v %v", items, err)
	}
}

func TestListPublicStoriesAcceptsInstavideodlOpaqueIDsWithoutTimestamp(t *testing.T) {
	c := NewClient("", 0)
	c.ResolveSource = func(_ context.Context, _, _, _ string) ResolveResult {
		return ResolveResult{Status: "ok", Username: "instagram", Items: []MediaItem{
			{MediaPK: "DhN-daVB9AG-1", Kind: "video", TakenAt: 0},
			{MediaPK: "DhGk5h5NZun-1", Kind: "video", TakenAt: 0},
			{MediaPK: "DhN-daVB9AG-1", Kind: "video", TakenAt: 0},
		}}
	}
	items, err := c.ListPublicStories(t.Context(), "instagram", 10)
	if err != nil || len(items) != 2 || items[0].Code != "DhGk5h5NZun-1" || items[1].Code != "DhN-daVB9AG-1" {
		t.Fatalf("unexpected result: %+v %v", items, err)
	}
	if info := ClassifyTarget(items[1].URL); info.Kind != KindStoryItem || info.StoryID != "DhN-daVB9AG-1" {
		t.Fatalf("canonical URL did not classify as KindStoryItem: %+v", info)
	}
}

func TestListPublicStoriesRejectsEmptyResponses(t *testing.T) {
	for _, res := range []ResolveResult{
		{Status: "empty"},
		{Status: "ok", Items: nil},
	} {
		c := NewClient("", 0)
		c.ResolveSource = func(_ context.Context, _, _, _ string) ResolveResult {
			return res
		}
		if _, err := c.ListPublicStories(t.Context(), "demo", 4); err == nil {
			t.Fatalf("empty provider response accepted: %+v", res)
		}
	}
}

func TestListPublicStoriesReturnsNilOnVerifiedEmpty(t *testing.T) {
	c := NewClient("", 0)
	c.ResolveSource = func(_ context.Context, _, _, _ string) ResolveResult {
		return ResolveResult{Status: "empty", VerifiedEmpty: true}
	}
	items, err := c.ListPublicStories(t.Context(), "demo", 4)
	if err != nil || items != nil {
		t.Fatalf("verified empty response rejected: items=%+v err=%v", items, err)
	}
}

func TestListPublicStoriesPreservesOpaqueUnderscoreIDs(t *testing.T) {
	c := NewClient("", 0)
	c.ResolveSource = func(_ context.Context, _, _, _ string) ResolveResult {
		return ResolveResult{Status: "ok", Username: "demo", Items: []MediaItem{
			{MediaPK: "DhN_daVB9AG-1", Kind: "video", TakenAt: 0},
			{MediaPK: "DhN_other-2", Kind: "image", TakenAt: 0},
			{MediaPK: "_abc123", Kind: "image", TakenAt: 0},
		}}
	}
	items, err := c.ListPublicStories(t.Context(), "demo", 10)
	if err != nil || len(items) != 3 {
		t.Fatalf("unexpected result: items=%+v err=%v", items, err)
	}
	if items[0].Code != "DhN_daVB9AG-1" || items[1].Code != "DhN_other-2" || items[2].Code != "_abc123" {
		t.Fatalf("opaque underscore IDs were truncated: %+v", items)
	}
}

func TestDownloadPublicStoryMatchesOpaqueUnderscoreID(t *testing.T) {
	c := NewClient("", 0)
	c.ResolveSource = func(_ context.Context, source, _, _ string) ResolveResult {
		if source == SourceInstavideodl {
			return ResolveResult{Status: "ok", Username: "demo", Items: []MediaItem{
				{MediaPK: "DhN_other-2", Kind: "video", URL: "https://example.test/wrong"},
				{MediaPK: "DhN_daVB9AG-1", Kind: "video", URL: "https://example.test/right"},
			}}
		}
		return ResolveResult{Status: "error"}
	}
	calls := 0
	c.downloadItem = func(_ context.Context, raw, _, _ string) error {
		calls++
		if raw != "https://example.test/right" {
			t.Fatalf("wrong Story selected: %q", raw)
		}
		return nil
	}
	if err := c.DownloadPublicStoryTo(t.Context(), "https://www.instagram.com/stories/demo/DhN_daVB9AG-1/", filepath.Join(t.TempDir(), "story.mp4")); err != nil || calls != 1 {
		t.Fatalf("download: %v, calls=%d", err, calls)
	}
}

func TestListPublicStoriesDoesNotAdvanceOnInvalidResults(t *testing.T) {
	c := NewClient("", 0)
	c.ResolveSource = func(_ context.Context, _, _, _ string) ResolveResult {
		return ResolveResult{Status: "ok", Items: []MediaItem{{MediaPK: "", TakenAt: 0}}}
	}
	if _, err := c.ListPublicStories(t.Context(), "demo", 4); err == nil {
		t.Fatal("incomplete provider response accepted")
	}
}

func TestListPublicStoriesRejectsWrongOwnerEmpty(t *testing.T) {
	c := NewClient("", 0)
	c.ResolveSource = func(_ context.Context, _, _, _ string) ResolveResult {
		return ResolveResult{Status: "empty", VerifiedEmpty: true, Username: "@other"}
	}
	if _, err := c.ListPublicStories(t.Context(), "demo", 4); err == nil {
		t.Fatal("accepted another account's empty Story list")
	}
}
