package youtube

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gotobot/internal/collector"
)

func TestCollectorParsesRSSAndResolvesHandleOnce(t *testing.T) {
	var feedCalls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		feedCalls++
		_, _ = w.Write([]byte(`<?xml version="1.0"?><feed xmlns="http://www.w3.org/2005/Atom" xmlns:yt="http://www.youtube.com/xml/schemas/2015"><entry><id>yt:video:1</id><yt:videoId>1</yt:videoId><title>One</title><published>2026-08-08T10:00:00Z</published><author><name>Creator</name></author><link rel="alternate" href="https://youtube.invalid/watch?v=1"/></entry></feed>`))
	}))
	defer server.Close()
	resolver := fakeResolver{channelID: "UC1234567890"}
	c, err := NewCollector(Config{AccountID: "@creator", RSSURLTemplate: server.URL + "/feeds?channel_id=%s", HTTPClient: server.Client(), Resolver: &resolver})
	if err != nil {
		t.Fatalf("NewCollector: %v", err)
	}
	first, err := c.Fetch(context.Background(), collectors.CollectorState{})
	if err != nil || len(first.Posts) != 1 {
		t.Fatalf("first result = %#v, err=%v", first, err)
	}
	if first.Posts[0].ExternalKey() != "youtube:creator:1" || first.Posts[0].Text != "One" {
		t.Fatalf("post = %#v", first.Posts[0])
	}
	second, err := c.Fetch(context.Background(), collectors.CollectorState{Cursor: first.Cursor, BaselineReady: true})
	if err != nil || len(second.Posts) != 0 {
		t.Fatalf("second result = %#v, err=%v", second, err)
	}
	if feedCalls != 2 || resolver.calls != 1 {
		t.Fatalf("feed calls=%d resolver calls=%d", feedCalls, resolver.calls)
	}
}

func TestCollectorPreservesCaseOfStableChannelIDForRSSRequest(t *testing.T) {
	var requestedID string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestedID = r.URL.Query().Get("channel_id")
		_, _ = w.Write([]byte(`<feed xmlns="http://www.w3.org/2005/Atom"/>`))
	}))
	defer server.Close()
	const channelID = "UCAbCdEfGhIjKlMnOpQrStUv"
	c, err := NewCollector(Config{AccountID: channelID, RSSURLTemplate: server.URL + "/feeds?channel_id=%s", HTTPClient: server.Client()})
	if err != nil {
		t.Fatalf("NewCollector: %v", err)
	}
	if _, err := c.Fetch(context.Background(), collectors.CollectorState{}); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if requestedID != channelID {
		t.Fatalf("RSS channel_id = %q, want case-preserved %q", requestedID, channelID)
	}
	if c.SourceKey() != "youtube:"+strings.ToLower(channelID) {
		t.Fatalf("source key must retain normalized stable identity: %q", c.SourceKey())
	}
}

type fakeResolver struct {
	channelID string
	calls     int
}

func (r *fakeResolver) Resolve(_ context.Context, _ string) (string, error) {
	r.calls++
	return r.channelID, nil
}
