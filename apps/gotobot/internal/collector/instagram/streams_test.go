package instagram

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"gotobot/internal/collector"
	"gotobot/internal/collector/socialfeed"
)

type streamFixture struct {
	key   string
	calls int
	err   error
}

func (f *streamFixture) SourceKey() string { return "instagram:creator" }
func (f *streamFixture) Fetch(_ context.Context, state collectors.CollectorState) (collectors.FetchResult, error) {
	f.calls++
	if f.err != nil {
		return collectors.FetchResult{}, f.err
	}
	return collectors.FetchResult{
		Cursor: fmt.Sprintf("%s:%d", f.key, f.calls),
		Posts:  []collectors.CollectedPost{{Source: collectors.SourceIdentity{Platform: "instagram", Account: "creator", ContentID: f.key}}},
	}, nil
}

func TestInstagramPoolDiscoveryClaimSkipDoesNotBecomeFailureOrRetryStorm(t *testing.T) {
	now := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)
	stories := &streamFixture{key: "story", err: socialfeed.ErrInstagramDiscoveryAlreadyClaimed}
	collector, err := NewStreamCollector("creator", map[string]collectors.Collector{StreamStories: stories},
		func() time.Time { return now }, map[string]time.Duration{StreamStories: 6 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	first, err := collector.Fetch(context.Background(), collectors.CollectorState{})
	if err != nil || len(first.Posts) != 0 {
		t.Fatalf("another owner claim must be a successful empty skip: posts=%#v err=%v", first.Posts, err)
	}
	var cursor streamCursor
	if err := json.Unmarshal([]byte(first.Cursor), &cursor); err != nil {
		t.Fatal(err)
	}
	state := cursor.Streams[StreamStories]
	if state.BaselineReady || !state.NextPollAt.After(now) {
		t.Fatalf("claimed skip must defer retry without creating a baseline: %#v", state)
	}
	second, err := collector.Fetch(context.Background(), collectors.CollectorState{Cursor: first.Cursor, BaselineReady: true})
	if err != nil || stories.calls != 1 || second.Cursor == "" {
		t.Fatalf("deferred stream retried during its cadence: calls=%d err=%v", stories.calls, err)
	}
}

func TestInstagramStreamsKeepFirstObservationBaselinesIndependent(t *testing.T) {
	now := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)
	stories := &streamFixture{key: "story"}
	feed := &streamFixture{key: "feed"}
	collector, err := NewStreamCollector("creator", map[string]collectors.Collector{
		StreamStories: stories, StreamFeedReels: feed,
	}, func() time.Time { return now }, map[string]time.Duration{
		StreamStories: 6 * time.Hour, StreamFeedReels: 12 * time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	first, err := collector.Fetch(context.Background(), collectors.CollectorState{})
	if err != nil || len(first.Posts) != 0 {
		t.Fatalf("first observation must baseline both streams: posts=%#v err=%v", first.Posts, err)
	}
	var cursor streamCursor
	if err := json.Unmarshal([]byte(first.Cursor), &cursor); err != nil {
		t.Fatal(err)
	}
	if !cursor.Streams[StreamStories].BaselineReady || !cursor.Streams[StreamFeedReels].BaselineReady {
		t.Fatalf("stream baselines were not persisted independently: %#v", cursor.Streams)
	}
	if stories.calls != 1 || feed.calls != 1 || collector.SourceKey() != "instagram:creator" {
		t.Fatalf("stream fetch identity/calls changed: stories=%d feed=%d source=%s", stories.calls, feed.calls, collector.SourceKey())
	}
}

func TestInstagramStreamsOnlyQueryTheStreamWhoseCycleIsDue(t *testing.T) {
	now := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)
	stories := &streamFixture{key: "story"}
	feed := &streamFixture{key: "feed"}
	collector, err := NewStreamCollector("creator", map[string]collectors.Collector{
		StreamStories: stories, StreamFeedReels: feed,
	}, func() time.Time { return now }, map[string]time.Duration{
		StreamStories: 6 * time.Hour, StreamFeedReels: 12 * time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	prior := streamCursor{Version: 1, Streams: map[string]streamState{
		StreamStories:   {Cursor: "story:old", BaselineReady: true},
		StreamFeedReels: {Cursor: "feed:old", BaselineReady: true, NextPollAt: now.Add(12 * time.Hour)},
	}}
	raw, _ := json.Marshal(prior)
	result, err := collector.Fetch(context.Background(), collectors.CollectorState{Cursor: string(raw), BaselineReady: true})
	if err != nil || len(result.Posts) != 1 || result.Posts[0].Source.ContentID != "story" {
		t.Fatalf("only due Stories should be fetched: posts=%#v err=%v", result.Posts, err)
	}
	if stories.calls != 1 || feed.calls != 0 {
		t.Fatalf("different stream cycle was ignored: stories=%d feed=%d", stories.calls, feed.calls)
	}
	var cursor streamCursor
	if err := json.Unmarshal([]byte(result.Cursor), &cursor); err != nil {
		t.Fatal(err)
	}
	if cursor.Streams[StreamFeedReels].Cursor != "feed:old" || !cursor.Streams[StreamFeedReels].NextPollAt.Equal(now.Add(12*time.Hour)) {
		t.Fatalf("non-due Feed/Reels cursor moved: %#v", cursor.Streams[StreamFeedReels])
	}
}
