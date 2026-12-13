package socialfeed

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gotobot/internal/collector"
	"gotobot/internal/scheduler/tasks"
)

type noLegacyResendSubmitter struct{ calls int }

func (s *noLegacyResendSubmitter) Submit(_ context.Context, _ collectors.CollectedPost, _ []string) (tasks.Record, bool, error) {
	s.calls++
	return tasks.Record{}, false, nil
}

func TestRealCursorRollStillCannotResendArchivedLegacySeen(t *testing.T) {
	archivePath := filepath.Join(t.TempDir(), "archive.json")
	archive, err := collectors.NewArchiveStore(collectors.ArchiveConfig{Path: archivePath})
	if err != nil {
		t.Fatal(err)
	}
	old := collectors.CollectedPost{Source: collectors.SourceIdentity{Platform: "x", Account: "900000", ContentID: "1"}}
	if count, err := archive.ImportLegacySeeds([]collectors.LegacyArchiveSeed{{Post: old, Status: collectors.ArchiveLegacySeen}}); err != nil || count != 1 {
		t.Fatalf("offline seed: count=%d err=%v", count, err)
	}
	lister := &fakeLister{}
	collector, err := NewCollector(Config{Platform: "x", AccountID: "900000", TargetURL: "https://x.invalid/profile", Lister: lister})
	if err != nil {
		t.Fatal(err)
	}
	// Feed 1001 genuinely newer items through the real cursor implementation.
	for id := 2; id <= 1002; id++ {
		lister.entries = append(lister.entries, Entry{ID: fmt.Sprint(id)})
	}
	rolled, err := collector.Fetch(context.Background(), collectors.CollectorState{Cursor: `{"seen_ids":["1"]}`, BaselineReady: true})
	if err != nil || len(rolled.Posts) != 1001 {
		t.Fatalf("cursor roll fetch: posts=%d err=%v", len(rolled.Posts), err)
	}
	var state struct {
		SeenIDs []string `json:"seen_ids"`
	}
	if err := json.Unmarshal([]byte(rolled.Cursor), &state); err != nil || len(state.SeenIDs) != 1000 {
		t.Fatalf("real cursor was not truncated at 1000: count=%d err=%v", len(state.SeenIDs), err)
	}
	for _, seen := range state.SeenIDs {
		if seen == "1" {
			t.Fatal("old identifier was not evicted; test failed to exercise rollback boundary")
		}
	}
	// Simulate service restart, followed by a repeated old entry after eviction.
	archive, err = collectors.NewArchiveStore(collectors.ArchiveConfig{Path: archivePath})
	if err != nil {
		t.Fatal(err)
	}
	lister.entries = []Entry{{ID: "1"}}
	rescanned, err := collector.Fetch(context.Background(), collectors.CollectorState{Cursor: rolled.Cursor, BaselineReady: true})
	if err != nil || len(rescanned.Posts) != 1 {
		t.Fatalf("evicted old item must reach Archive handler: posts=%d err=%v", len(rescanned.Posts), err)
	}
	sink := &noLegacyResendSubmitter{}
	handler := collectors.NewArchivePostHandler(archive, nil, sink, collectors.ArchiveHandlerConfig{})
	for i := 0; i < 3; i++ {
		if err := handler.Handle(context.Background(), rescanned.Posts[0], false); err != nil {
			t.Fatal(err)
		}
	}
	if sink.calls != 0 {
		t.Fatalf("evicted historical item was redelivered %d times", sink.calls)
	}
	got, found, err := archive.Get(old.ExternalKey())
	if err != nil || !found || got.Status != collectors.ArchiveLegacySeen || got.TaskID != "" {
		t.Fatalf("historical acceptance was lost or forged as delivery: found=%v record=%#v err=%v", found, got, err)
	}
}

type fakeLister struct {
	entries []Entry
	gotURL  string
	gotMax  int
}

type fetchErrorLister struct{ err error }

func (l fetchErrorLister) List(context.Context, string, int) ([]Entry, error) { return nil, l.err }

func (f *fakeLister) List(_ context.Context, targetURL string, limit int) ([]Entry, error) {
	f.gotURL = targetURL
	f.gotMax = limit
	return append([]Entry(nil), f.entries...), nil
}

func TestYTDLPCollectorNormalizesMediaAndDeduplicates(t *testing.T) {
	lister := &fakeLister{entries: []Entry{
		{ID: "2", WebpageURL: "https://x.invalid/2", Title: "two", Description: "desc", Uploader: "creator", PublishedAt: time.Unix(2, 0).UTC(), Media: []EntryMedia{{ID: "m2", Type: "mp4", URL: "https://cdn.invalid/signed", AltText: "video"}}},
		{ID: "1", WebpageURL: "https://x.invalid/1", Title: "one", PublishedAt: time.Unix(1, 0).UTC()},
	}}
	c, err := NewCollector(Config{Platform: "x", AccountID: "Creator", TargetURL: "https://x.invalid/creator", Limit: 5, Lister: lister})
	if err != nil {
		t.Fatalf("NewCollector: %v", err)
	}
	first, err := c.Fetch(context.Background(), collectors.CollectorState{})
	if err != nil || len(first.Posts) != 2 {
		t.Fatalf("first result = %#v, err=%v", first, err)
	}
	if first.Posts[0].ExternalKey() != "x:creator:1" || first.Posts[1].ExternalKey() != "x:creator:2" {
		t.Fatalf("post order/keys = %#v", first.Posts)
	}
	if len(first.Posts[1].Media) != 1 || first.Posts[1].Media[0].URL == "" {
		t.Fatalf("media = %#v", first.Posts[1].Media)
	}
	lister.entries = append(lister.entries, Entry{ID: "3", WebpageURL: "https://x.invalid/3", Title: "three"})
	second, err := c.Fetch(context.Background(), collectors.CollectorState{Cursor: first.Cursor, BaselineReady: true})
	if err != nil || len(second.Posts) != 1 || second.Posts[0].Source.ContentID != "3" {
		t.Fatalf("second result = %#v, err=%v", second, err)
	}
	if lister.gotURL != "https://x.invalid/creator" || lister.gotMax != 5 {
		t.Fatalf("lister args = %q/%d", lister.gotURL, lister.gotMax)
	}
}

func TestSocialCollectorReportsXAuthAndRateLimitAsTypedHTTP(t *testing.T) {
	for _, tc := range []struct {
		name       string
		raw        string
		wantStatus int
		wantRetry  time.Duration
		wantCode   string
	}{
		{name: "unauthorized", raw: "HTTP 401 login required PRIVATE_SENTINEL", wantStatus: 401, wantCode: "x_source_auth_required"},
		{name: "forbidden", raw: "HTTP 403 Forbidden PRIVATE_SENTINEL", wantStatus: 403, wantCode: "x_source_auth_required"},
		{name: "rate_limit", raw: "HTTP 429 Too Many Requests retry-after: 17 PRIVATE_SENTINEL", wantStatus: 429, wantRetry: 17 * time.Second, wantCode: "x_source_rate_limited"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			collector, err := NewCollector(Config{Platform: "x", AccountID: "creator", TargetURL: "https://x.com/creator", Lister: fetchErrorLister{err: newCookieFailure(tc.raw)}})
			if err != nil {
				t.Fatal(err)
			}
			_, fetchErr := collector.Fetch(context.Background(), collectors.CollectorState{BaselineReady: true})
			var classified *collectors.CollectorError
			if !errors.As(fetchErr, &classified) || classified.StatusCode != tc.wantStatus || classified.RetryAfter != tc.wantRetry {
				t.Fatalf("typed failure=%#v err=%v", classified, fetchErr)
			}
			if !strings.Contains(fetchErr.Error(), tc.wantCode) || strings.Contains(fetchErr.Error(), "PRIVATE_SENTINEL") {
				t.Fatalf("unsafe or wrong X failure: %v", fetchErr)
			}
		})
	}
}

func TestNormalizeEntryKeepsMixedMediaWithoutSyntheticThumbnail(t *testing.T) {
	post := normalizeEntry("x", "creator", "x_post", Entry{
		ID: "mixed", Text: "caption", Thumbnail: "https://cdn.invalid/preview.jpg",
		Media: []EntryMedia{
			{ID: "image", Type: "jpg", URL: "https://cdn.invalid/original.jpg"},
			{ID: "video", Type: "mp4", URL: "https://cdn.invalid/original.mp4"},
		},
	}, "mixed", time.Unix(1, 0).UTC())
	if post.Text != "caption" || len(post.Media) != 2 || post.Media[0].ID != "image" || post.Media[1].ID != "video" {
		t.Fatalf("mixed media gained or lost content: %#v", post)
	}
}

func TestYTDLPArgsUseAnArgumentArrayAndBoundCookies(t *testing.T) {
	cookiePath := filepath.Join(t.TempDir(), "cookie.txt")
	args, err := BuildYTDLPArgs("https://x.invalid/creator", cookiePath, 8)
	if err != nil {
		t.Fatalf("BuildYTDLPArgs: %v", err)
	}
	if len(args) == 0 || args[len(args)-1] != "https://x.invalid/creator" {
		t.Fatalf("args = %#v", args)
	}
	foundCookie := false
	for index, arg := range args {
		if arg == "--cookies" && index+1 < len(args) && args[index+1] == cookiePath {
			foundCookie = true
		}
	}
	if !foundCookie {
		t.Fatalf("cookie flag/value not present as separate arguments: %#v", args)
	}
}

func TestSafePublicURLRemovesUserinfoAndSignedQuery(t *testing.T) {
	got := safePublicURL("https://user:password@example.com/post/1?sig=secret&id=1#fragment")
	if got != "https://example.com/post/1?id=1" {
		t.Fatalf("safe public URL = %q", got)
	}
}

func TestDecodeEntriesPreservesRequestedDownloadsCarouselAndSocialMetadata(t *testing.T) {
	raw := []json.RawMessage{json.RawMessage(`{
		"id":"post-1","webpage_url":"https://social.invalid/post-1","quote_url":"https://x.invalid/quoted","repost_of":"original-1",
		"requested_downloads":[{"format_id":"best","url":"https://cdn.invalid/video.mp4","ext":"mp4"}],
		"entries":[{"id":"slide-1","url":"https://cdn.invalid/image.jpg","ext":"jpg"}]
	}`)}
	entries, err := decodeEntries(raw)
	if err != nil {
		t.Fatalf("decodeEntries: %v", err)
	}
	if len(entries) != 1 || len(entries[0].Media) != 2 || entries[0].QuoteURL == "" || entries[0].RepostOf != "original-1" {
		t.Fatalf("decoded entry = %#v", entries)
	}
}

func TestYTDLPArgsRequestFullMetadataNotFlatPlaylist(t *testing.T) {
	args, err := BuildYTDLPArgs("https://x.invalid/creator", "", 4)
	if err != nil {
		t.Fatalf("BuildYTDLPArgs: %v", err)
	}
	for _, arg := range args {
		if arg == "--flat-playlist" {
			t.Fatalf("full metadata discovery unexpectedly uses --flat-playlist: %#v", args)
		}
	}
}
