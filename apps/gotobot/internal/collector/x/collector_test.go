package x

import (
	"context"
	"testing"

	"gotobot/internal/collector"
	"gotobot/internal/collector/socialfeed"
)

type fakeLister struct{ entries []socialfeed.Entry }

func (l fakeLister) List(context.Context, string, int) ([]socialfeed.Entry, error) {
	return append([]socialfeed.Entry(nil), l.entries...), nil
}

func TestXCollectorPreservesQuoteRepostAndMultipleMedia(t *testing.T) {
	collector, err := NewCollectorWithLister(Config{AccountID: "creator", TargetURL: "https://x.com/creator", Limit: 5}, fakeLister{entries: []socialfeed.Entry{{
		ID:         "10",
		WebpageURL: "https://x.com/creator/status/10",
		Text:       "post",
		QuoteURL:   "https://x.com/i/web/status/8",
		RepostOf:   "9",
		Media: []socialfeed.EntryMedia{
			{ID: "a", Type: "jpg", URL: "https://pbs.twimg.com/a.jpg", AltText: "a"},
			{ID: "b", Type: "mp4", URL: "https://video.twimg.com/b.mp4", AltText: "b"},
		},
		}, {
			ID: "11", WebpageURL: "https://x.com/creator/status/11", Text: "text only",
		}}})
	if err != nil {
		t.Fatalf("NewCollectorWithLister: %v", err)
	}
	result, err := collector.Fetch(context.Background(), collectors.CollectorState{})
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if len(result.Posts) != 2 || len(result.Posts[0].Media) != 2 {
		t.Fatalf("posts = %#v", result.Posts)
	}
	if result.Posts[0].Metadata["quote_url"] == "" || result.Posts[0].Metadata["repost_of"] != "9" {
		t.Fatalf("metadata = %#v", result.Posts[0].Metadata)
	}
	if result.Posts[1].Text != "text only" || len(result.Posts[1].Media) != 0 {
		t.Fatalf("text-only post changed: %#v", result.Posts[1])
	}
}

func TestXCollectorValidatesProfileAndPreservesInternalRoutingKey(t *testing.T) {
	legacy, err := NewCollectorWithLister(Config{AccountID: "internal-alias", TargetURL: "https://x.com/bob"}, fakeLister{})
	if err != nil || legacy.SourceKey() != "x:internal-alias" {
		t.Fatalf("existing People routing alias rejected: source=%v err=%v", legacy, err)
	}
	if _, err := NewCollectorWithLister(Config{AccountID: "alice", TargetURL: "https://www.instagram.com/alice/"}, fakeLister{}); err == nil {
		t.Fatal("non-X profile route was accepted")
	}
	collector, err := NewCollectorWithLister(Config{AccountID: "1234567890123456789", TargetURL: "https://twitter.com/alice"}, fakeLister{})
	if err != nil || collector.SourceKey() != "x:1234567890123456789" {
		t.Fatalf("stable X identity/profile locator rejected or rewritten: source=%v err=%v", collector, err)
	}
}
