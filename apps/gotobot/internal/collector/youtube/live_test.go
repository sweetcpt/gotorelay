package youtube

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gotobot/internal/collector"
)

func newLiveTestCollector(t *testing.T, probe LiveProbe, feed *httptest.Server) *Collector {
	t.Helper()
	c, err := NewCollector(Config{
		AccountID: "creator", TargetURL: "https://www.youtube.com/@creator", LiveEnabled: true, LiveProbe: probe,
		RSSURLTemplate: feed.URL + "/feeds?channel_id=%s", HTTPClient: feed.Client(), Resolver: &fakeResolver{channelID: "UC1234567890123456789012"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

type fakeLiveProbe struct {
	current *LiveEntry
	err     error
	calls   int
}

func (p *fakeLiveProbe) CurrentLive(context.Context, string) (*LiveEntry, error) {
	p.calls++
	return p.current, p.err
}

func TestLiveNoticeHasIndependentBaselineAndSurvivesRestart(t *testing.T) {
	feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<feed xmlns="http://www.w3.org/2005/Atom"/>`))
	}))
	defer feed.Close()
	probe := &fakeLiveProbe{current: &LiveEntry{ID: "live-1", URL: "https://youtube.com/watch?v=live-1", Title: "Starting"}}
	c := newLiveTestCollector(t, probe, feed)

	first, err := c.Fetch(context.Background(), collectors.CollectorState{BaselineReady: true, Cursor: `{"channel_id":"UC1234567890123456789012","seen_ids":["rss-1"]}`})
	if err != nil || len(first.Posts) != 0 {
		t.Fatalf("first observed live must be baseline only: posts=%#v err=%v", first.Posts, err)
	}

	probe.current = nil
	second, err := c.Fetch(context.Background(), collectors.CollectorState{BaselineReady: true, Cursor: first.Cursor})
	if err != nil || len(second.Posts) != 0 {
		t.Fatalf("stopped live should not produce notice: posts=%#v err=%v", second.Posts, err)
	}

	probe.current = &LiveEntry{ID: "live-2", URL: "https://youtube.com/watch?v=live-2", Title: "New live"}
	restarted := newLiveTestCollector(t, probe, feed)
	third, err := restarted.Fetch(context.Background(), collectors.CollectorState{BaselineReady: true, Cursor: second.Cursor})
	if err != nil || len(third.Posts) != 1 {
		t.Fatalf("new live after restart should be discovered: posts=%#v err=%v", third.Posts, err)
	}
	post := third.Posts[0]
	if post.Source.ContentID != "live:live-2" || post.Kind != "youtube_live" || post.URL != probe.current.URL || !strings.Contains(post.Text, "New live") || len(post.Media) != 0 {
		t.Fatalf("unexpected URL-only live notice: %#v", post)
	}
}

func TestLiveNoticeKeepsRSSUploadAsSeparateEventForSameVideoID(t *testing.T) {
	feedBody := `<feed xmlns="http://www.w3.org/2005/Atom" xmlns:yt="http://www.youtube.com/xml/schemas/2015"><entry><yt:videoId>live-2</yt:videoId><title>Scheduled stream</title><published>2026-11-25T10:00:00Z</published><link rel="alternate" href="https://youtube.com/watch?v=live-2"/></entry></feed>`
	feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(feedBody)) }))
	defer feed.Close()
	probe := &fakeLiveProbe{current: &LiveEntry{ID: "live-2", URL: "https://youtube.com/watch?v=live-2", Title: "Scheduled stream"}}
	c := newLiveTestCollector(t, probe, feed)
	result, err := c.Fetch(context.Background(), collectors.CollectorState{
		BaselineReady: true,
		Cursor:        `{"channel_id":"UC1234567890123456789012","live_baseline_ready":true}`,
	})
	if err != nil || len(result.Posts) != 2 {
		t.Fatalf("same RSS/live ID should retain both event types: posts=%#v err=%v", result.Posts, err)
	}
	seenKinds := map[string]string{}
	for _, post := range result.Posts {
		seenKinds[post.Kind] = post.Source.ContentID
	}
	if seenKinds["youtube_video"] != "live-2" || seenKinds["youtube_live"] != "live:live-2" {
		t.Fatalf("RSS upload and live notice identities collided or replaced: %#v", seenKinds)
	}

	// Even if the RSS video was discovered earlier, a later live event is an
	// independent notification and must not be hidden by the RSS seen cursor.
	result, err = c.Fetch(context.Background(), collectors.CollectorState{
		BaselineReady: true,
		Cursor:        `{"channel_id":"UC1234567890123456789012","seen_ids":["live-2"],"live_baseline_ready":true}`,
	})
	if err != nil || len(result.Posts) != 1 || result.Posts[0].Kind != "youtube_live" || result.Posts[0].Source.ContentID != "live:live-2" {
		t.Fatalf("prior RSS discovery suppressed independent live event: posts=%#v err=%v", result.Posts, err)
	}
}

func TestLiveProbeErrorDoesNotAdvanceCursor(t *testing.T) {
	feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<feed xmlns="http://www.w3.org/2005/Atom"/>`))
	}))
	defer feed.Close()
	probe := &fakeLiveProbe{err: errors.New("sensitive process detail")}
	c := newLiveTestCollector(t, probe, feed)
	input := collectors.CollectorState{BaselineReady: true, Cursor: `{"channel_id":"UC1234567890123456789012","seen_ids":["rss-1"]}`}
	result, err := c.Fetch(context.Background(), input)
	var saved cursor
	if result.Cursor != "" {
		_ = json.Unmarshal([]byte(result.Cursor), &saved)
	}
	if err != nil || saved.LiveBaselineReady || len(saved.LiveSeenIDs) != 0 {
		t.Fatalf("probe failure must leave RSS usable and live cursor untouched: result=%#v saved=%#v err=%v", result, saved, err)
	}
}

func TestYTDLPLiveProbeRequiresCurrentLiveAndPublicIdentity(t *testing.T) {
	for name, raw := range map[string]string{
		"missing id": `{"webpage_url":"https://youtube.com/watch?v=v1","is_live":true}`,
		"bad URL":    `{"id":"v1","webpage_url":"file:///tmp/private","is_live":true}`,
	} {
		t.Run(name, func(t *testing.T) {
			probe := YTDLPLiveProbe{Path: "yt-dlp", Runner: func(context.Context, string, []string, time.Duration) (string, error) { return raw, nil }}
			live, err := probe.CurrentLive(context.Background(), "https://youtube.com/@creator")
			if err == nil || live != nil {
				t.Fatalf("invalid current-live response accepted: live=%#v err=%v", live, err)
			}
		})
	}
	probe := YTDLPLiveProbe{Path: "yt-dlp", Runner: func(context.Context, string, []string, time.Duration) (string, error) {
		return `{"id":"video-1","webpage_url":"https://youtube.com/watch?v=video-1","live_status":"was_live"}`, nil
	}}
	if live, err := probe.CurrentLive(context.Background(), "https://www.youtube.com/@creator"); err != nil || live != nil {
		t.Fatalf("non-current livestream should not produce a notice: live=%#v err=%v", live, err)
	}
}
