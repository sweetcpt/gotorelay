package instagram

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"gotobot/internal/collector"
	"gotobot/internal/collector/socialfeed"
	"gotobot/internal/media/processrun"
)

type storiesOnlyLister struct {
	urls     []string
	storyErr error
}

func (l *storiesOnlyLister) List(_ context.Context, target string, _ int) ([]socialfeed.Entry, error) {
	l.urls = append(l.urls, target)
	if target != "https://www.instagram.com/stories/Creator/" {
		return nil, errors.New("profile Feed must not be queried in Stories-only mode")
	}
	if l.storyErr != nil {
		return nil, l.storyErr
	}
	return []socialfeed.Entry{{
		ID: "story-1", Kind: "instagram_post",
		WebpageURL: target + "story-1", Text: "Story caption",
		PublishedAt: time.Unix(123, 0).UTC(),
		Media: []socialfeed.EntryMedia{
			{ID: "photo", Type: "photo", URL: "https://cdn.example/photo.jpg"},
			{ID: "video", Type: "video", URL: "https://cdn.example/video.mp4"},
		},
	}}, nil
}

func TestCollectorStoriesOnlyNeverQueriesFeedRegardlessOfLegacyFlag(t *testing.T) {
	for _, legacyIncludeStory := range []bool{false, true} {
		t.Run(map[bool]string{false: "legacy_false", true: "legacy_true"}[legacyIncludeStory], func(t *testing.T) {
			lister := &storiesOnlyLister{}
			collector, err := NewCollectorWithLister(Config{
				AccountID: "Creator", TargetURL: "https://www.instagram.com/Creator/",
				StoriesOnly: true, IncludeStory: legacyIncludeStory,
			}, lister)
			if err != nil {
				t.Fatal(err)
			}
			if collector.SourceKey() != "instagram:creator" {
				t.Fatalf("source identity changed: %q", collector.SourceKey())
			}
			first, err := collector.Fetch(context.Background(), collectors.CollectorState{})
			if err != nil {
				t.Fatalf("Stories were blocked by the unavailable Feed: %v", err)
			}
			if len(lister.urls) != 1 || lister.urls[0] != "https://www.instagram.com/stories/Creator/" {
				t.Fatalf("unexpected discovery requests: %#v", lister.urls)
			}
			if len(first.Posts) != 1 {
				t.Fatalf("got %d posts, want one Story", len(first.Posts))
			}
			post := first.Posts[0]
			if post.Kind != "instagram_story" || post.Text != "Story caption" || !post.PublishedAt.Equal(time.Unix(123, 0)) {
				t.Fatalf("Story identity/text/time changed: %#v", post)
			}
			if len(post.Media) != 2 || post.Media[0].Type != "photo" || post.Media[0].URL != "https://cdn.example/photo.jpg" ||
				post.Media[1].Type != "video" || post.Media[1].URL != "https://cdn.example/video.mp4" {
				t.Fatalf("Story media were lost: %#v", post.Media)
			}
			second, err := collector.Fetch(context.Background(), collectors.CollectorState{Cursor: first.Cursor, BaselineReady: true})
			if err != nil || len(second.Posts) != 0 {
				t.Fatalf("saved Story cursor did not deduplicate: %d posts, err=%v", len(second.Posts), err)
			}
			if len(lister.urls) != 2 || lister.urls[1] != lister.urls[0] {
				t.Fatalf("later poll fell back to Feed: %#v", lister.urls)
			}
		})
	}
}

func TestCollectorStoriesOnlyFailureDoesNotReturnSuccessOrAdvanceCursor(t *testing.T) {
	lister := &storiesOnlyLister{storyErr: errors.New("fixture Story discovery failed")}
	collector, err := NewCollectorWithLister(Config{
		AccountID: "Creator", TargetURL: "https://www.instagram.com/Creator/", StoriesOnly: true,
	}, lister)
	if err != nil {
		t.Fatal(err)
	}
	previous := collectors.CollectorState{
		Cursor: "{\"seen_ids\":[\"previous-story\"]}", BaselineReady: true,
	}
	result, err := collector.Fetch(context.Background(), previous)
	if err == nil || result.Cursor != "" || len(result.Posts) != 0 {
		t.Fatalf("Story failure became success: cursor=%q posts=%d err=%v", result.Cursor, len(result.Posts), err)
	}
	if len(lister.urls) != 1 || lister.urls[0] != "https://www.instagram.com/stories/Creator/" {
		t.Fatalf("Story failure triggered a Feed request: %#v", lister.urls)
	}
}

func TestCollectorStoriesOnlyUsesProfileLocatorForStableNumericID(t *testing.T) {
	const stableID = "1234567890123456789"
	lister := &storiesOnlyLister{}
	collector, err := NewCollectorWithLister(Config{
		AccountID: stableID, TargetURL: "https://www.instagram.com/Creator/", StoriesOnly: true,
	}, lister)
	if err != nil {
		t.Fatal(err)
	}
	result, err := collector.Fetch(context.Background(), collectors.CollectorState{})
	if err != nil || len(result.Posts) != 1 || collector.SourceKey() != "instagram:"+stableID ||
		result.Posts[0].Source.Account != stableID || len(lister.urls) != 1 ||
		lister.urls[0] != "https://www.instagram.com/stories/Creator/" {
		t.Fatalf("stable source identity or profile locator changed: source=%q posts=%#v URLs=%#v err=%v",
			collector.SourceKey(), result.Posts, lister.urls, err)
	}
}

func TestInstagramStoryLocatorRejectsUnverifiedIdentityMapping(t *testing.T) {
	for _, tc := range []struct{ account, profile string }{
		{"1234567890123456789", ""},
		{"1234567890123456789", "https://example.invalid/creator/"},
		{"1234567890123456789", "https://www.instagram.com/p/post/"},
		{"1234567890123456789", "https://www.instagram.com/creator/?marker=TEST"},
		{"1234567890123456789", "https://test-user:test-value@www.instagram.com/creator/"},
		{"alice", "https://www.instagram.com/bob/"},
	} {
		if _, err := instagramStoryURL(tc.account, tc.profile); err == nil {
			t.Fatal("invalid or ambiguous Instagram profile mapping was accepted")
		}
	}
}

func TestStoriesOnlyGalleryDiscoveryPreservesOriginalMediaAndArchiveIdentity(t *testing.T) {
	const stableID = "1234567890123456789"
	lister := socialfeed.GalleryDLProcessLister{
		Path: "gallery-dl", Platform: "instagram",
		Runner: func(_ context.Context, _ processrun.Options, _ string, _ ...string) (processrun.Result, error) {
			return processrun.Result{Stdout: "" +
				`[2,{"post_id":"reel-42","post_url":"https://www.instagram.com/stories/Creator/","username":"Creator","fullname":"Creator Name","date":"2026-11-03T10:00:00+00:00","type":"story"}]` + "\n" +
				`[3,"https://cdn.instagram.test/original-photo.jpg?sig=PRIVATE_ONE",{"post_id":"reel-42","media_id":"201","extension":"jpg","type":"story","date":"2026-11-03T10:00:01+00:00"}]` + "\n" +
				`[3,"https://cdn.instagram.test/original-video.mp4?sig=PRIVATE_TWO",{"post_id":"reel-42","media_id":"202","extension":"mp4","type":"story","date":"2026-11-03T10:00:02+00:00"}]`}, nil
		},
	}
	collector, err := NewCollectorWithLister(Config{
		AccountID: stableID, TargetURL: "https://www.instagram.com/Creator/", StoriesOnly: true,
	}, lister)
	if err != nil {
		t.Fatal(err)
	}

	result, err := collector.Fetch(context.Background(), collectors.CollectorState{})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Posts) != 2 {
		t.Fatalf("Story discovery returned %d posts, want 2: %#v", len(result.Posts), result.Posts)
	}
	wantKeys := []string{"instagram:" + stableID + ":201", "instagram:" + stableID + ":202"}
	wantMedia := []string{
		"https://cdn.instagram.test/original-photo.jpg?sig=PRIVATE_ONE",
		"https://cdn.instagram.test/original-video.mp4?sig=PRIVATE_TWO",
	}
	for index, post := range result.Posts {
		if post.ExternalKey() != wantKeys[index] || post.Kind != "instagram_story" || len(post.Media) != 1 || post.Media[0].URL != wantMedia[index] {
			t.Fatalf("Story %d lost stable identity/original media: %#v", index, post)
		}
	}

	store, err := collectors.NewArchiveStore(collectors.ArchiveConfig{Path: filepath.Join(t.TempDir(), "archive.json")})
	if err != nil {
		t.Fatal(err)
	}
	for _, post := range result.Posts {
		if _, err := store.SaveDiscovered(post, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := store.SaveDiscovered(post, nil); err != nil {
			t.Fatal(err)
		}
	}
	public, err := store.ListPublic()
	if err != nil {
		t.Fatal(err)
	}
	if len(public) != 2 {
		t.Fatalf("archive dedupe collapsed or duplicated distinct Stories: %#v", public)
	}
	for index, key := range wantKeys {
		record, found, err := store.Get(key)
		if err != nil || !found || len(record.Media) != 1 || record.Media[0].ID != result.Posts[index].Media[0].ID {
			t.Fatalf("archive record %q = %#v found=%v err=%v", key, record, found, err)
		}
	}
}
