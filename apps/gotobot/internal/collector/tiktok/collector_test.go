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
	"gotobot/internal/security/cookiepool"
	"gotobot/internal/media/processrun"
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

func TestCollectorBackfillOver7DaysUnlimited(t *testing.T) {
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

	// 10 days gap -> playlistEnd must be 0 (unlimited, >100 items allowed).
	curJSON, _ := json.Marshal(tikTokCursor{LegacyLastVideoDate: "20260110"})
	res, err := c.Fetch(context.Background(), collectors.CollectorState{Cursor: string(curJSON)})
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if len(scanner.calls) != 1 || scanner.calls[0] != 0 {
		t.Fatalf("expected unlimited scan (0), got %v", scanner.calls)
	}
	if len(res.Posts) != 125 {
		t.Fatalf("expected all 125 posts without 100-item cap, got %d", len(res.Posts))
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

func TestCollectorCoverageMarkerStopsRepeatedFullBackfill(t *testing.T) {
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
	if fmt.Sprint(scanner.calls) != "[0 30 0]" {
		t.Fatalf("expected full, recent, full after partial scan; got %v", scanner.calls)
	}
}

func TestCollectorCappedScanWithoutKnownTailRequiresBackfill(t *testing.T) {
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
	if fmt.Sprint(scanner.calls) != "[2 0]" {
		t.Fatalf("known pinned post must not hide a coverage gap, calls=%v", scanner.calls)
	}
}
