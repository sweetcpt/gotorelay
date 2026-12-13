package instagram

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"gotobot/internal/collector"
	"gotobot/internal/collector/socialfeed"
)

type recordingLister struct {
	urls         []string
	storyErr     error
	emptyStories bool
}

func (l *recordingLister) List(_ context.Context, target string, _ int) ([]socialfeed.Entry, error) {
	l.urls = append(l.urls, target)
	if strings.Contains(target, "/stories/") {
		if l.storyErr != nil {
			return nil, l.storyErr
		}
		if l.emptyStories {
			return nil, nil
		}
		return []socialfeed.Entry{{ID: "story-1", WebpageURL: target + "story-1"}}, nil
	}
	return []socialfeed.Entry{{ID: "post-1", WebpageURL: target + "p/post-1"}}, nil
}

func TestStoriesOnlyDifferentiatesEmptyAuthRateLimitAndFetchFailure(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		empty  bool
		status int
			retry  time.Duration
		code   string
	}{
			{"no_new_stories", nil, true, 0, 0, ""},
			{"expired_login", errors.New("HTTP 401 token=PRIVATE_SENTINEL"), false, 401, 0, "instagram_story_auth_required"},
			{"forbidden", errors.New("HTTP 403 Forbidden token=PRIVATE_SENTINEL"), false, 403, 0, "instagram_story_auth_required"},
			{"rate_limited", errors.New("429 Too Many Requests retry-after: 37 token=PRIVATE_SENTINEL"), false, 429, 37 * time.Second, "instagram_story_rate_limited"},
			{"network_failed", errors.New("network failure token=PRIVATE_SENTINEL"), false, 0, 0, "instagram_story_fetch_failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lister := &recordingLister{storyErr: tc.err, emptyStories: tc.empty}
			collector, err := NewCollectorWithLister(Config{AccountID: "12345678",
				TargetURL: "https://www.instagram.com/creator/", StoriesOnly: true}, lister)
			if err != nil {
				t.Fatal(err)
			}
			result, fetchErr := collector.Fetch(context.Background(), collectors.CollectorState{BaselineReady: true})
			if len(lister.urls) != 1 || lister.urls[0] != "https://www.instagram.com/stories/creator/" {
				t.Fatalf("Stories-only must never fetch Feed: calls=%v", lister.urls)
			}
			if tc.err == nil {
				if fetchErr != nil || len(result.Posts) != 0 {
					t.Fatalf("empty Stories incorrectly flagged: posts=%d err=%v", len(result.Posts), fetchErr)
				}
				return
			}
			if fetchErr == nil || !strings.Contains(fetchErr.Error(), tc.code) || strings.Contains(fetchErr.Error(), "PRIVATE_SENTINEL") {
				t.Fatalf("discovery failure misclassified or leaked private text: %v", fetchErr)
			}
			var classified *collectors.CollectorError
				if tc.status != 0 {
					if !errors.As(fetchErr, &classified) || classified.StatusCode != tc.status || classified.RetryAfter != tc.retry {
					t.Fatalf("wrong HTTP category for retry controls: %v", fetchErr)
				}
			}
		})
	}
}

func TestCollectorRequestsStoriesSeparatelyWhenEnabled(t *testing.T) {
	lister := &recordingLister{}
	collector, err := NewCollectorWithLister(Config{AccountID: "Creator", TargetURL: "https://www.instagram.com/creator/", IncludeStory: true}, lister)
	if err != nil {
		t.Fatalf("NewCollectorWithLister: %v", err)
	}
	result, err := collector.Fetch(context.Background(), collectors.CollectorState{})
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if len(lister.urls) != 2 || !strings.Contains(lister.urls[1], "/stories/Creator/") {
		t.Fatalf("lister URLs = %#v", lister.urls)
	}
	if len(result.Posts) != 2 || result.Posts[1].Kind != "instagram_story" {
		t.Fatalf("posts = %#v", result.Posts)
	}
}

func TestCollectorDoesNotMasqueradeStoryFailureAsNoUpdate(t *testing.T) {
	lister := &recordingLister{storyErr: errors.New("cookie rejected")}
	collector, err := NewCollectorWithLister(Config{AccountID: "creator", TargetURL: "https://www.instagram.com/creator/", IncludeStory: true}, lister)
	if err != nil {
		t.Fatalf("NewCollectorWithLister: %v", err)
	}
	if _, err := collector.Fetch(context.Background(), collectors.CollectorState{}); err == nil {
		t.Fatal("Story discovery failure was silently treated as empty")
	}
}
