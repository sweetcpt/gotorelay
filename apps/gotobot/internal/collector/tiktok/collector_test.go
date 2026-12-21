package tiktok

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gotobot/internal/collector"
	"gotobot/internal/media/processrun"
	"gotobot/internal/security/cookiepool"
)

func TestFlatPlaylistScannerUsesStaticAndScopedCookies(t *testing.T) {
	dir := t.TempDir()
	staticPath := filepath.Join(dir, "static.txt")
	leasedPath := filepath.Join(dir, "leased.txt")
	for _, path := range []string{staticPath, leasedPath} {
		if err := os.WriteFile(path, []byte("# Netscape HTTP Cookie File\n.tiktok.com\tTRUE\t/\tTRUE\t4102444800\tfixture\tsynthetic\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	scope := cookiepool.CollectorScopeID("tiktok", "creator")
	pool, err := cookiepool.New(filepath.Join(dir, "pool.json"), []cookiepool.Scope{
		{ID: scope, Domains: []string{"tiktok.com"}},
	}, func() ([]cookiepool.File, error) {
		return []cookiepool.File{{ID: "tiktok:fixture", Path: leasedPath, Present: true}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.SetScopes("tiktok:fixture", []string{scope}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		pool *cookiepool.Pool
		want string
	}{
		{name: "static", want: staticPath},
		{name: "scoped", pool: pool, want: leasedPath},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scanner := FlatPlaylistScanner{
				YTDLPPath: "fixture-yt-dlp", CookieFile: staticPath, CookiePool: tc.pool, CookieScope: scope,
				Runner: func(_ context.Context, _ processrun.Options, _ string, args ...string) (processrun.Result, error) {
					i := slices.Index(args, "--cookies")
					if i < 0 || i+1 == len(args) || args[i+1] != tc.want {
						t.Fatal("yt-dlp did not receive the expected cookie path")
					}
					return processrun.Result{}, nil
				},
			}
			if _, err := scanner.Scan(context.Background(), "https://www.tiktok.com/@creator", 30); err != nil {
				t.Fatal(err)
			}
		})
	}
}

type scriptedScanner struct {
	results []PlaylistScanResult
	errs    []error
	calls   []int
}

func (s *scriptedScanner) Scan(_ context.Context, _ string, playlistEnd int) (PlaylistScanResult, error) {
	idx := len(s.calls)
	s.calls = append(s.calls, playlistEnd)
	var res PlaylistScanResult
	var err error
	if idx < len(s.results) {
		res = s.results[idx]
	}
	if idx < len(s.errs) {
		err = s.errs[idx]
	}
	return res, err
}

func TestCollectorStartDatePinnedDuplicateAndSort(t *testing.T) {
	scanner := &scriptedScanner{
		results: []PlaylistScanResult{{
			Entries: []PlaylistEntry{
				{ID: "300", UploadDate: "20260110", Title: "Pinned newest"},
				{ID: "100", UploadDate: "20260107", Title: "Before start date"},
				{ID: "200", UploadDate: "20260108", Title: "Exact start date"},
				{ID: "200", UploadDate: "20260108", Title: "Duplicate ID"},
				{ID: "250", UploadDate: "0", Title: "Missing date"},
			},
		}},
	}
	now := time.Date(2026, 1, 11, 12, 0, 0, 0, time.UTC)
	c, err := NewCollectorWithScanner(Config{
		AccountID:      "demo_creator_1",
		TargetURL:      "https://www.tiktok.com/@demo_creator_1",
		StartDate:      "20260108",
		MaxRetries:     2,
		RetryBaseDelay: 0,
		Now:            func() time.Time { return now },
	}, scanner)
	if err != nil {
		t.Fatalf("NewCollectorWithScanner: %v", err)
	}

	curJSON, _ := json.Marshal(tikTokCursor{LegacyLastVideoDate: "20260109", SeenIDs: []string{"existing-1"}})
	res, err := c.Fetch(context.Background(), collectors.CollectorState{Cursor: string(curJSON)})
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if len(scanner.calls) != 1 || scanner.calls[0] != 30 {
		t.Fatalf("expected recent 30-item scan, got calls=%v", scanner.calls)
	}
	if len(res.Posts) != 3 {
		t.Fatalf("got %d posts, want 3 (200, 300, 250): %#v", len(res.Posts), res.Posts)
	}
	if res.Posts[0].Source.ContentID != "200" || res.Posts[1].Source.ContentID != "300" || res.Posts[2].Source.ContentID != "250" {
		t.Fatalf("unexpected post order: %s, %s, %s", res.Posts[0].Source.ContentID, res.Posts[1].Source.ContentID, res.Posts[2].Source.ContentID)
	}
	if res.Posts[2].Metadata["tiktok_missing_date"] != "true" {
		t.Fatalf("expected tiktok_missing_date=true on post 250")
	}
	var nextCur tikTokCursor
	if err := json.Unmarshal([]byte(res.Cursor), &nextCur); err != nil {
		t.Fatalf("decode cursor: %v", err)
	}
	if !nextCur.LastScanPartial {
		t.Fatalf("expected LastScanPartial=true when missing date encountered")
	}
}

func TestCollectorOldCursorRetainsUncoveredHistoryWithinDefaultLimit(t *testing.T) {
	entries := make([]PlaylistEntry, 0, 125)
	for i := 1; i <= 125; i++ {
		entries = append(entries, PlaylistEntry{
			ID:         fmt.Sprintf("%03d", i),
			UploadDate: "20250101",
			Title:      "Backfill",
		})
	}
	scanner := &scriptedScanner{results: []PlaylistScanResult{{Entries: entries}}}
	now := time.Date(2026, 1, 20, 0, 0, 0, 0, time.UTC)
	c, err := NewCollectorWithScanner(Config{
		AccountID:      "demo_creator_3",
		TargetURL:      "https://www.tiktok.com/@demo_creator_3",
		StartDate:      "19900101",
		MaxRetries:     1,
		RetryBaseDelay: 0,
		Now:            func() time.Time { return now },
	}, scanner)
	if err != nil {
		t.Fatalf("NewCollectorWithScanner: %v", err)
	}

	// 10 days gap -> playlistEnd must stay bounded by fetch_limit (default 30), never 0.
	curJSON, _ := json.Marshal(tikTokCursor{LegacyLastVideoDate: "20260110"})
	res, err := c.Fetch(context.Background(), collectors.CollectorState{Cursor: string(curJSON)})
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if len(scanner.calls) != 1 || scanner.calls[0] != defaultRecentPlaylistEnd {
		t.Fatalf("expected bounded scan (%d), got %v", defaultRecentPlaylistEnd, scanner.calls)
	}
	if len(res.Posts) != defaultRecentPlaylistEnd {
		t.Fatalf("expected only %d of the 125 returned posts, got %d", defaultRecentPlaylistEnd, len(res.Posts))
	}
	var nextCur tikTokCursor
	if err := json.Unmarshal([]byte(res.Cursor), &nextCur); err != nil {
		t.Fatalf("decode cursor: %v", err)
	}
	if !nextCur.LastScanPartial || nextCur.LastCoverageAt != "" {
		t.Fatalf("expected uncovered history to remain partial without advancing LastCoverageAt: %+v", nextCur)
	}

	args := BuildFlatPlaylistArgs("https://www.tiktok.com/@demo_creator_3", "", "http://127.0.0.1:10808", 0)
	joined := strings.Join(args, " ")
	if strings.Contains(joined, "--playlist-end") {
		t.Fatalf("unlimited backfill must not pass --playlist-end: %s", joined)
	}
	if !strings.Contains(joined, "--flat-playlist") || !strings.Contains(joined, "--proxy http://127.0.0.1:10808") {
		t.Fatalf("missing flat-playlist or proxy in args: %s", joined)
	}
}

func TestCollectorRateLimitRetryAndPartialScan(t *testing.T) {
	scanner := &scriptedScanner{
		results: []PlaylistScanResult{
			{Stderr: "ERROR: HTTP Error 429: Too Many Requests", ReturnCode: 1},
			{Entries: []PlaylistEntry{{ID: "901", UploadDate: "20260110", Title: "Recovered"}}, Stderr: "WARNING: 403 Forbidden"},
		},
		errs: []error{errors.New("exit 1"), nil},
	}
	c, err := NewCollectorWithScanner(Config{
		AccountID:      "creator",
		TargetURL:      "https://www.tiktok.com/@creator",
		MaxRetries:     2,
		RetryBaseDelay: time.Millisecond,
	}, scanner)
	if err != nil {
		t.Fatalf("NewCollectorWithScanner: %v", err)
	}
	res, err := c.Fetch(context.Background(), collectors.CollectorState{})
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if len(scanner.calls) != 2 || len(res.Posts) != 1 || res.Posts[0].Source.ContentID != "901" {
		t.Fatalf("unexpected recovery result: calls=%v posts=%d", scanner.calls, len(res.Posts))
	}

	// All retries fail with 403 -> must return CollectorError and not produce a cursor.
	failScanner := &scriptedScanner{
		results: []PlaylistScanResult{
			{Stderr: "HTTP Error 403: Forbidden", ReturnCode: 1},
			{Stderr: "HTTP Error 403: Forbidden", ReturnCode: 1},
		},
		errs: []error{errors.New("exit 1"), errors.New("exit 1")},
	}
	failCol, _ := NewCollectorWithScanner(Config{
		AccountID:      "creator",
		TargetURL:      "https://www.tiktok.com/@creator",
		MaxRetries:     2,
		RetryBaseDelay: time.Millisecond,
	}, failScanner)
	failRes, err := failCol.Fetch(context.Background(), collectors.CollectorState{})
	if err == nil {
		t.Fatal("expected error when all scan attempts fail")
	}
	if failRes.Cursor != "" {
		t.Fatalf("cursor must not advance on failure, got %q", failRes.Cursor)
	}
	var ce *collectors.CollectorError
	if !errors.As(err, &ce) || ce.StatusCode != 403 {
		t.Fatalf("expected CollectorError 403, got %v", err)
	}
}

func TestCollectorKeepsLimitAcrossCoverageMarkerAndPartialScan(t *testing.T) {
	entry := PlaylistEntry{ID: "1", UploadDate: "20260110"}
	scanner := &scriptedScanner{results: []PlaylistScanResult{
		{Entries: []PlaylistEntry{entry}},
		{Entries: []PlaylistEntry{entry}, ReturnCode: 1},
		{Entries: []PlaylistEntry{entry}},
	}}
	now := time.Date(2026, 1, 20, 0, 0, 0, 0, time.UTC)
	c, err := NewCollectorWithScanner(Config{
		AccountID: "creator", TargetURL: "https://www.tiktok.com/@creator", MaxRetries: 1,
		Now: func() time.Time { return now },
	}, scanner)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(tikTokCursor{LegacyLastVideoDate: "20260110"})
	state := collectors.CollectorState{Cursor: string(raw)}
	for i := 0; i < 3; i++ {
		result, err := c.Fetch(context.Background(), state)
		if err != nil {
			t.Fatal(err)
		}
		state.Cursor = result.Cursor
		cur, err := decodeTikTokCursor(state.Cursor)
		if err != nil || cur.LegacyLastVideoDate != "20260110" {
			t.Fatal("legacy upload cursor must be retained independently")
		}
		if i == 1 && !cur.LastScanPartial {
			t.Fatal("nonzero exit with entries must mark partial coverage")
		}
	}
	if fmt.Sprint(scanner.calls) != "[30 30 30]" {
		t.Fatalf("expected all scans bounded by fetch_limit=30 even after partial scan; got %v", scanner.calls)
	}
}

func TestCollectorCappedScanWithoutKnownTailStaysPartial(t *testing.T) {
	entries := []PlaylistEntry{
		{ID: "pinned", UploadDate: "20260110"},
		{ID: "new", UploadDate: "20260111"},
	}
	scanner := &scriptedScanner{results: []PlaylistScanResult{{Entries: entries}, {Entries: entries}}}
	c, err := NewCollectorWithScanner(Config{
		AccountID: "creator", TargetURL: "https://www.tiktok.com/@creator", Limit: 2,
		MaxRetries: 1, Now: func() time.Time { return time.Date(2026, 1, 12, 0, 0, 0, 0, time.UTC) },
	}, scanner)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(tikTokCursor{LegacyLastVideoDate: "20260110", SeenIDs: []string{"pinned"}})
	first, err := c.Fetch(context.Background(), collectors.CollectorState{Cursor: string(raw)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Fetch(context.Background(), collectors.CollectorState{Cursor: first.Cursor}); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(scanner.calls) != "[2 2]" {
		t.Fatalf("capped scan must stay bounded at fetch_limit=2 without escalating to 0, calls=%v", scanner.calls)
	}
	var nextCur tikTokCursor
	if err := json.Unmarshal([]byte(first.Cursor), &nextCur); err != nil {
		t.Fatal(err)
	}
	if !nextCur.LastScanPartial || nextCur.LastCoverageAt != "" {
		t.Fatalf("known pinned post must leave coverage gap marked partial, got %+v", nextCur)
	}
}

type windowingScanner struct {
	all   []PlaylistEntry
	calls []int
	errs  []error
}

func (s *windowingScanner) Scan(_ context.Context, _ string, playlistEnd int) (PlaylistScanResult, error) {
	idx := len(s.calls)
	s.calls = append(s.calls, playlistEnd)
	if idx < len(s.errs) && s.errs[idx] != nil {
		return PlaylistScanResult{Stderr: s.errs[idx].Error(), ReturnCode: 1}, s.errs[idx]
	}
	limit := len(s.all)
	if playlistEnd > 0 && playlistEnd < limit {
		limit = playlistEnd
	}
	out := make([]PlaylistEntry, limit)
	copy(out, s.all[:limit])
	return PlaylistScanResult{Entries: out}, nil
}

func TestCollectorRestartPartialAndOldCursorStayWithinFetchLimit10Of63(t *testing.T) {
	all := make([]PlaylistEntry, 0, 63)
	for i := 63; i >= 1; i-- {
		all = append(all, PlaylistEntry{
			ID:         fmt.Sprintf("76000000000000000%02d", i),
			UploadDate: "20261220",
			Title:      fmt.Sprintf("Video %02d", i),
		})
	}
	scanner := &windowingScanner{
		all:  all,
		errs: []error{errors.New("temporary 429 Too Many Requests"), nil, nil},
	}
	now := time.Date(2026, 12, 22, 4, 0, 0, 0, time.UTC)
	newCol := func() collectors.Collector {
		c, err := NewCollectorWithScanner(Config{
			AccountID:      "demo_creator",
			TargetURL:      "https://www.tiktok.com/@demo_creator",
			Limit:          10,
			StartDate:      "20260101",
			MaxRetries:     2,
			RetryBaseDelay: time.Millisecond,
			Now:            func() time.Time { return now },
		}, scanner)
		if err != nil {
			t.Fatalf("NewCollectorWithScanner: %v", err)
		}
		return c
	}

	// Simulate restart recovery with an old cursor (>7 days) and LastScanPartial=true.
	initialCur, _ := json.Marshal(tikTokCursor{
		LegacyLastVideoDate: "20261101",
		LastScanPartial:     true,
		SeenIDs:             []string{all[0].ID}, // pinned/already-seen newest item
	})
	firstRes, err := newCol().Fetch(context.Background(), collectors.CollectorState{Cursor: string(initialCur)})
	if err != nil {
		t.Fatalf("first Fetch: %v", err)
	}
	// Retry + success must BOTH pass playlistEnd=10 (never 0 / 63).
	if fmt.Sprint(scanner.calls) != "[10 10]" {
		t.Fatalf("expected retry and recovery scans capped at 10, got %v", scanner.calls)
	}
	if len(firstRes.Posts) != 9 {
		t.Fatalf("expected 9 new posts (10 scanned minus 1 seen), got %d", len(firstRes.Posts))
	}
	var afterFirst tikTokCursor
	if err := json.Unmarshal([]byte(firstRes.Cursor), &afterFirst); err != nil {
		t.Fatal(err)
	}
	if !afterFirst.LastScanPartial || !afterFirst.LastScanLimited {
		t.Fatalf("expected partial+limited when 53 older items remain uncovered: %+v", afterFirst)
	}
	if afterFirst.LastCoverageAt != "" {
		t.Fatalf("LastCoverageAt must not advance over uncovered history, got %q", afterFirst.LastCoverageAt)
	}
	if afterFirst.LegacyLastVideoDate != "20261101" {
		t.Fatalf("LegacyLastVideoDate must not advance, got %q", afterFirst.LegacyLastVideoDate)
	}

	// Second restart with persisted cursor: still capped at 10, no duplicate enqueue.
	secondRes, err := newCol().Fetch(context.Background(), collectors.CollectorState{Cursor: firstRes.Cursor})
	if err != nil {
		t.Fatalf("second Fetch: %v", err)
	}
	if fmt.Sprint(scanner.calls) != "[10 10 10]" {
		t.Fatalf("expected restart scan capped at 10, got %v", scanner.calls)
	}
	if len(secondRes.Posts) != 0 {
		t.Fatalf("expected 0 duplicate posts on restart, got %d", len(secondRes.Posts))
	}
	var afterSecond tikTokCursor
	if err := json.Unmarshal([]byte(secondRes.Cursor), &afterSecond); err != nil {
		t.Fatal(err)
	}
	if !afterSecond.LastScanPartial || afterSecond.LastCoverageAt != "" {
		t.Fatalf("uncovered history must remain partial after restart: %+v", afterSecond)
	}
}

func TestCollectorScannerOverrunDoesNotEnqueueBeyondLimitOrAdvanceCoverage(t *testing.T) {
	entries := []PlaylistEntry{
		{ID: "3", UploadDate: "20261220"},
		{ID: "2", UploadDate: "20261219"},
		{ID: "1", UploadDate: "20261218"},
	}
	scanner := &scriptedScanner{results: []PlaylistScanResult{{Entries: entries}}}
	c, err := NewCollectorWithScanner(Config{
		AccountID: "creator", TargetURL: "https://www.tiktok.com/@creator", Limit: 2, MaxRetries: 1,
	}, scanner)
	if err != nil {
		t.Fatal(err)
	}
	res, err := c.Fetch(context.Background(), collectors.CollectorState{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Posts) != 2 || res.Posts[0].Source.ContentID != "2" || res.Posts[1].Source.ContentID != "3" {
		t.Fatalf("expected only the first two playlist entries, got %+v", res.Posts)
	}
	cur, err := decodeTikTokCursor(res.Cursor)
	if err != nil {
		t.Fatal(err)
	}
	if cur.LastScanTotal != 2 || !cur.LastScanLimited || !cur.LastScanPartial || cur.LastCoverageAt != "" {
		t.Fatalf("over-limit response must remain partial: %+v", cur)
	}
}
