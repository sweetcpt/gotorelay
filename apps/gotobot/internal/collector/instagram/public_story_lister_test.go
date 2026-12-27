package instagram

import (
	"context"
	"errors"
	"gotobot/internal/collector"
	"strings"
	"testing"

	instagrammedia "gotobot/internal/media/instagram"
)

func TestThirdPartyStoriesUsesOnlyCanonicalMediaReferences(t *testing.T) {
	c := instagrammedia.NewClient("", 0)
	c.ResolveSource = func(_ context.Context, provider, u, proxy string) instagrammedia.ResolveResult {
		if provider != instagrammedia.SourceSnapinsta || u != "https://www.instagram.com/stories/demo/" || proxy != "" {
			t.Fatalf("unexpected resolver route: %q %q %q", provider, u, proxy)
		}
		return instagrammedia.ResolveResult{Status: "ok", Items: []instagrammedia.MediaItem{{MediaPK: "123", TakenAt: 1700000000, Kind: "video", URL: "https://example.test/signed"}}}
	}
	l := publicStoryLister{client: c}
	items, err := l.List(t.Context(), "https://www.instagram.com/stories/demo/", 5)
	if err != nil || len(items) != 1 || items[0].Kind != "instagram_story" || items[0].Media[0].URL != "https://www.instagram.com/stories/demo/123/" || items[0].Media[0].Type != "mp4" {
		t.Fatalf("unexpected Stories result: %+v %v", items, err)
	}
}

func TestThirdPartyStoriesLeavesZeroPublishedAtWhenTimestampMissing(t *testing.T) {
	c := instagrammedia.NewClient("", 0)
	c.ResolveSource = func(_ context.Context, _, _, _ string) instagrammedia.ResolveResult {
		return instagrammedia.ResolveResult{Status: "ok", Items: []instagrammedia.MediaItem{{MediaPK: "DhN-daVB9AG-1", TakenAt: 0, Kind: "video"}}}
	}
	l := publicStoryLister{client: c}
	items, err := l.List(t.Context(), "https://www.instagram.com/stories/demo/", 5)
	if err != nil || len(items) != 1 || !items[0].PublishedAt.IsZero() {
		t.Fatalf("expected zero PublishedAt when taken_at missing, got: %+v %v", items, err)
	}
}

func TestThirdPartyStoryModeDoesNotFallBackToGalleryDL(t *testing.T) {
	cfg := Config{AccountID: "demo", TargetURL: "https://www.instagram.com/demo/", PublicStories: instagrammedia.NewClient("", 0), PoolManifest: "must-not-be-read"}
	if _, err := NewCollector(cfg); err != nil {
		t.Fatalf("public Stories mode unexpectedly requires authenticated discovery: %v", err)
	}
	cfg.Streams = []string{StreamStories, StreamFeedReels}
	if _, err := NewCollector(cfg); err == nil || !strings.Contains(err.Error(), "only the Stories stream") {
		t.Fatalf("unsupported feed can silently fall back: %v", err)
	}
}

func TestPublicStoryProviderLimitReachesCollector(t *testing.T) {
	c := instagrammedia.NewClient("", 0)
	c.ResolveSource = func(_ context.Context, source, _, _ string) instagrammedia.ResolveResult {
		if source == instagrammedia.SourceSnapinsta {
			return instagrammedia.ResolveResult{Status: "rate_limited"}
		}
		return instagrammedia.ResolveResult{Status: "error", Error: "private fixture"}
	}
	stream, err := NewCollector(Config{AccountID: "demo", TargetURL: "https://www.instagram.com/demo/", PublicStories: c, Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	_, err = stream.Fetch(t.Context(), collectors.CollectorState{})
	var ce *collectors.CollectorError
	if !errors.As(err, &ce) || ce.StatusCode != 429 || strings.Contains(err.Error(), "private fixture") {
		t.Fatalf("missing safe 429: %v", err)
	}
	c.ResolveSource = func(_ context.Context, source, _, _ string) instagrammedia.ResolveResult {
		if source == instagrammedia.SourceSnapinsta {
			return instagrammedia.ResolveResult{Status: "rate_limited"}
		}
		return instagrammedia.ResolveResult{Status: "empty", VerifiedEmpty: true}
	}
	if _, err = stream.Fetch(t.Context(), collectors.CollectorState{}); err != nil {
		t.Fatalf("verified alternative rejected: %v", err)
	}
}

func TestPublicStoryUnconfirmedIsNotEmpty(t *testing.T) {
	c := instagrammedia.NewClient("", 0)
	c.ResolveSource = func(_ context.Context, source, _, _ string) instagrammedia.ResolveResult {
		if source == instagrammedia.SourceSnapinsta {
			return instagrammedia.ResolveResult{Status: "empty"}
		}
		return instagrammedia.ResolveResult{Status: "error", Error: "private fixture: timeout"}
	}
	stream, err := NewCollector(Config{AccountID: "demo", TargetURL: "https://www.instagram.com/demo/", PublicStories: c, Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	_, err = stream.Fetch(t.Context(), collectors.CollectorState{})
	var ce *collectors.CollectorError
	if !errors.As(err, &ce) || !strings.Contains(ce.Detail, "snapinsta=unconfirmed") || !strings.Contains(ce.Detail, "timeout") || strings.Contains(ce.Detail+err.Error(), "private fixture") || !strings.Contains(err.Error(), "未确认") {
		t.Fatalf("missing safe reasons: %v", err)
	}
}
