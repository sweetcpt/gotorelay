package socialfeed

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"gotobot/internal/security/cookiepool"
	"gotobot/internal/media/processrun"
)

type errorLister struct{ err error }

func (l errorLister) List(context.Context, string, int) ([]Entry, error) { return nil, l.err }

type staticLister struct{ entries []Entry }

func (l staticLister) List(context.Context, string, int) ([]Entry, error) {
	return append([]Entry(nil), l.entries...), nil
}

type countingLister struct {
	entries []Entry
	calls   int
}

func (l *countingLister) List(context.Context, string, int) ([]Entry, error) {
	l.calls++
	return append([]Entry(nil), l.entries...), nil
}

func TestGalleryDLArgsAreControlledAndPostBounded(t *testing.T) {
	cookie := filepath.Join(t.TempDir(), "cookies.txt")
	args, err := BuildGalleryDLArgs("x", "https://x.com/creator", cookie, 7)
	if err != nil {
		t.Fatalf("BuildGalleryDLArgs: %v", err)
	}
	joined := strings.Join(args, "\x00")
	for _, want := range []string{
		"--config-ignore", "--no-input", "--dump-json", "--simulate",
		"--post-range\x001-14", "--cookies\x00" + cookie,
		"extractor.twitter.text-tweets=true", "extractor.twitter.retweets=true",
		"extractor.twitter.quoted=true", "extractor.twitter.videos=true",
		"extractor.twitter.size=orig,4096x4096,large,medium,small",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("gallery-dl args missing %q: %#v", want, args)
		}
	}
	if args[len(args)-1] != "https://x.com/creator" {
		t.Fatalf("target URL is not final argv value: %#v", args)
	}
}

func TestGalleryDLArgsUseInstagramDirectMediaMode(t *testing.T) {
	args, err := BuildGalleryDLArgs("instagram", "https://www.instagram.com/creator/", "", 4)
	if err != nil {
		t.Fatalf("BuildGalleryDLArgs: %v", err)
	}
	joined := strings.Join(args, "\x00")
	if !strings.Contains(joined, "--resolve-json") || strings.Contains(joined, "--dump-json") {
		t.Fatalf("Instagram profile discovery must resolve dispatch extractors: %#v", args)
	}
	for _, want := range []string{
		"extractor.instagram.include=posts,reels",
		"extractor.instagram.max-posts=4",
		"extractor.instagram.user-cache=disk",
		"extractor.instagram.videos=merged",
		"extractor.instagram.static-videos=false",
		"sleep-request=30-60",
		"retries=0",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("Instagram gallery-dl args missing %q: %#v", want, args)
		}
	}
}

func TestInstagramPoolListerExecutesDiscoveryWithinSharedLeaseCommand(t *testing.T) {
	var gotExe string
	var gotArgs []string
	lister := InstagramPoolProcessLister{
		PythonPath: "python3", PoolScript: filepath.Join(t.TempDir(), "instagram_pool.py"),
		Manifest: filepath.Join(t.TempDir(), "pool.json"), SourceAccount: " Creator ",
		Stream: "stories", Operation: "discover:creator:stories", SleepMin: 30 * time.Second, SleepMax: 60 * time.Second,
		DiscoveryInterval: 6 * time.Hour, GalleryDLPath: "gallery-dl", Timeout: 2 * time.Minute,
		Runner: func(_ context.Context, options processrun.Options, exe string, args ...string) (processrun.Result, error) {
			gotExe, gotArgs = exe, append([]string(nil), args...)
			if options.MaxStdoutBytes <= 0 || options.MaxStderrBytes <= 0 {
				t.Fatal("pool child output must be bounded")
			}
			return processrun.Result{Stdout: `[2,{"type":"story","media_id":"story-1","post_url":"https://www.instagram.com/stories/creator/"}]`}, nil
		},
	}
	entries, err := lister.List(context.Background(), "https://www.instagram.com/stories/creator/", 5)
	if err != nil || len(entries) != 1 || entries[0].ID != "story-1" {
		t.Fatalf("pool discovery parse: entries=%#v err=%v", entries, err)
	}
	joined := strings.Join(gotArgs, " ")
	for _, want := range []string{"-I -B", "--discovery-interval 21600", "discover:creator:stories", "gallery-dl", "--simulate", "--resolve-json", "extractor.instagram.include=stories"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("shared pool command missing %q: %q", want, joined)
		}
	}
	if strings.Contains(joined, "--cookies") || gotExe != "python3" {
		t.Fatalf("Go bypassed shared pool Cookie lease: exe=%q args=%q", gotExe, joined)
	}
}

func TestInstagramPoolListerRedactsPoolFailure(t *testing.T) {
	lister := InstagramPoolProcessLister{
		PythonPath: "python3", PoolScript: filepath.Join(t.TempDir(), "pool.py"), Manifest: filepath.Join(t.TempDir(), "manifest.json"),
		SourceAccount: "creator", Stream: "stories", Operation: "discover:creator:stories", SleepMin: time.Second, SleepMax: 2 * time.Second,
		DiscoveryInterval: time.Hour, GalleryDLPath: "gallery-dl", Timeout: time.Minute,
		Runner: func(context.Context, processrun.Options, string, ...string) (processrun.Result, error) {
			return processrun.Result{Stderr: "Instagram pool: rate_limited Cookie=SECRET"}, errors.New("child failed")
		},
	}
	_, err := lister.List(context.Background(), "https://www.instagram.com/stories/creator/", 5)
	if err == nil || !strings.Contains(err.Error(), "instagram_story_rate_limited") || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("pool failure was not typed/redacted: %v", err)
	}
}

func TestInstagramPoolListerUsesMonitorFeedReelExtractorInclude(t *testing.T) {
	var gotArgs []string
	lister := InstagramPoolProcessLister{
		PythonPath: "python3", PoolScript: filepath.Join(t.TempDir(), "pool.py"),
		Manifest: filepath.Join(t.TempDir(), "manifest.json"), SourceAccount: "creator",
		Stream: "feed_reels", Operation: "discover:creator:feed_reels",
		SleepMin: 30 * time.Second, SleepMax: 60 * time.Second, DiscoveryInterval: 12 * time.Hour,
		GalleryDLPath: "gallery-dl", Timeout: time.Minute,
		Runner: func(_ context.Context, _ processrun.Options, _ string, args ...string) (processrun.Result, error) {
			gotArgs = append([]string(nil), args...)
			return processrun.Result{}, nil
		},
	}
	if _, err := lister.List(context.Background(), "https://www.instagram.com/creator/", 6); err != nil {
		t.Fatalf("empty Feed/Reels result should parse: %v", err)
	}
	joined := strings.Join(gotArgs, " ")
	if !strings.Contains(joined, "--discovery-interval 43200") || !strings.Contains(joined, "extractor.instagram.include=posts,reels") || strings.Contains(joined, "extractor.instagram.include=stories") {
		t.Fatalf("Feed/Reels request did not preserve its own extractor/cadence: %q", joined)
	}
}

func TestGalleryDLParsesTwitterMultiMediaQuoteRepostAndTextOnly(t *testing.T) {
	const parentID = "1891234567890123456"
	const quotedID = "1870000000000000000"
	raw := strings.Join([]string{
		`[2,{"tweet_id":1891234567890123456,"content":"hello","author":{"name":"creator","nick":"Creator"},"date":"2026-08-08T10:00:00+00:00","retweet_id":1880000000000000000}]`,
		`[3,"https://pbs.twimg.com/media/a.jpg?format=jpg&name=orig",{"tweet_id":1891234567890123456,"media_id":"m1","extension":"jpg","description":"first image"}]`,
		`[3,"https://pbs.twimg.com/media/b.jpg?format=jpg&name=orig",{"tweet_id":1891234567890123456,"media_id":"m2","extension":"jpg","description":"second image"}]`,
		// gallery-dl puts quote_id on the expanded quoted target and the value
		// points back to the parent tweet that quoted it.
		`[2,{"tweet_id":1870000000000000000,"quote_id":1891234567890123456,"content":"quoted child","author":{"name":"other"}}]`,
		`[3,"https://pbs.twimg.com/media/quoted.jpg?format=jpg&name=orig",{"tweet_id":1870000000000000000,"quote_id":1891234567890123456,"media_id":"qm1","extension":"jpg"}]`,
		`[2,{"tweet_id":1891234567890123457,"content":"text only","author":{"name":"creator"},"date":"2026-08-08T10:01:00+00:00"}]`,
	}, "\n")
	entries, err := parseGalleryDLOutput(raw, "x", 10)
	if err != nil {
		t.Fatalf("parseGalleryDLOutput: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("expanded quoted target must not become an independent monitored post: %#v", entries)
	}
	first := entries[0]
	if first.ID != parentID || first.Text != "hello" || first.Uploader != "creator" || first.Channel != "Creator" {
		t.Fatalf("twitter metadata = %#v", first)
	}
	if len(first.Media) != 2 || first.Media[0].AltText != "first image" || first.Media[1].AltText != "second image" {
		t.Fatalf("twitter media = %#v", first.Media)
	}
	if first.RepostOf != "1880000000000000000" || first.QuoteURL != "https://x.com/i/web/status/"+quotedID {
		t.Fatalf("twitter quote/repost = %#v", first)
	}
	if entries[1].ID != "1891234567890123457" || entries[1].Text != "text only" || len(entries[1].Media) != 0 {
		t.Fatalf("text-only entry = %#v", entries[1])
	}
}

func TestGalleryDLParsesInstagramCarouselAndSeparatesStories(t *testing.T) {
	carousel := strings.Join([]string{
		`[2,{"post_id":"100","post_shortcode":"ABC","post_url":"https://www.instagram.com/p/ABC/","description":"carousel","username":"creator","fullname":"Creator","date":"2026-08-08T10:00:00+00:00","type":"post"}]`,
		`[3,"https://cdn.instagram.test/1.jpg",{"post_id":"100","media_id":"101","extension":"jpg"}]`,
		`[3,"https://cdn.instagram.test/2.mp4",{"post_id":"100","media_id":"102","extension":"mp4"}]`,
	}, "\n")
	entries, err := parseGalleryDLOutput(carousel, "instagram", 10)
	if err != nil {
		t.Fatalf("parse carousel: %v", err)
	}
	if len(entries) != 1 || entries[0].ID != "100" || len(entries[0].Media) != 2 || entries[0].Kind != "instagram_post" {
		t.Fatalf("carousel = %#v", entries)
	}

	stories := strings.Join([]string{
		`[2,{"post_id":"reel","post_url":"https://www.instagram.com/stories/creator/","username":"creator","type":"story"}]`,
		`[3,"https://cdn.instagram.test/story-1.jpg",{"post_id":"reel","media_id":"201","extension":"jpg","type":"story"}]`,
		`[3,"https://cdn.instagram.test/story-2.mp4",{"post_id":"reel","media_id":"202","extension":"mp4","type":"story"}]`,
	}, "\n")
	entries, err = parseGalleryDLOutput(stories, "instagram", 10)
	if err != nil {
		t.Fatalf("parse stories: %v", err)
	}
	if len(entries) != 2 || entries[0].ID != "201" || entries[1].ID != "202" {
		t.Fatalf("stories must have per-item IDs: %#v", entries)
	}
	for _, entry := range entries {
		if entry.Kind != "instagram_story" || len(entry.Media) != 1 {
			t.Fatalf("story = %#v", entry)
		}
	}
}

func TestGalleryDLParserAcceptsHistoricalArrayOutput(t *testing.T) {
	raw := `[
		[2,{"tweet_id":42,"content":"array mode"}],
		[3,"https://pbs.twimg.com/media/a.jpg",{"tweet_id":42,"media_id":"m1","extension":"jpg"}]
	]`
	entries, err := parseGalleryDLOutput(raw, "x", 5)
	if err != nil || len(entries) != 1 || entries[0].ID != "42" || len(entries[0].Media) != 1 {
		t.Fatalf("historical array output = %#v, err=%v", entries, err)
	}
}

func TestGalleryDLParserRejectsExtractorErrorMessage(t *testing.T) {
	if _, err := parseGalleryDLOutput(`[-1,{"error":"AuthenticationError","message":"sensitive provider text"}]`, "x", 5); err == nil || strings.Contains(err.Error(), "sensitive") {
		t.Fatalf("expected generic extractor error, got %v", err)
	}
}

func TestFallbackEntryListerUsesYTDLPOnlyAfterPrimaryFailure(t *testing.T) {
	want := []Entry{{ID: "fallback"}}
	lister := FallbackEntryLister{Primary: errorLister{err: errors.New("primary failed")}, Fallback: staticLister{entries: want}}
	got, err := lister.List(context.Background(), "https://x.com/creator", 3)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("fallback result = %#v, err=%v", got, err)
	}
}

func TestFallbackEntryListerDoesNotFallbackOnSuccessfulEmptyResult(t *testing.T) {
	lister := FallbackEntryLister{Primary: staticLister{}, Fallback: staticLister{entries: []Entry{{ID: "unexpected"}}}}
	got, err := lister.List(context.Background(), "https://x.com/creator", 3)
	if err != nil || len(got) != 0 {
		t.Fatalf("empty primary result = %#v, err=%v", got, err)
	}
}

func TestFallbackEntryListerDoesNotMaskPrimaryAuthOrRateLimit(t *testing.T) {
	for _, tc := range []struct {
		name       string
		raw        string
		want       string
		wantStatus int
	}{
		{name: "unauthorized", raw: "HTTP 401 login required PRIVATE_SENTINEL", want: cookiepool.OutcomeAuthRequired, wantStatus: 401},
		{name: "forbidden", raw: "HTTP 403 Forbidden PRIVATE_SENTINEL", want: cookiepool.OutcomeAuthRequired, wantStatus: 403},
		{name: "rate_limit", raw: "HTTP 429 Too Many Requests retry-after: 30 PRIVATE_SENTINEL", want: cookiepool.OutcomeRateLimited, wantStatus: 429},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fallback := &countingLister{}
			lister := FallbackEntryLister{Primary: errorLister{err: newCookieFailure(tc.raw)}, Fallback: fallback}
			entries, err := lister.List(context.Background(), "https://www.instagram.com/stories/creator/", 3)
			if err == nil || len(entries) != 0 {
				t.Fatalf("terminal primary failure became success: entries=%#v err=%v", entries, err)
			}
			if fallback.calls != 0 {
				t.Fatalf("terminal primary failure invoked fallback %d time(s)", fallback.calls)
			}
			if got := DiscoveryFailureKind(err); got != tc.want {
				t.Fatalf("failure kind=%q want=%q", got, tc.want)
			}
			if got := DiscoveryFailureStatus(err); got != tc.wantStatus {
				t.Fatalf("failure status=%d want=%d", got, tc.wantStatus)
			}
			if strings.Contains(err.Error(), "PRIVATE_SENTINEL") {
				t.Fatalf("terminal failure exposed provider diagnostics: %v", err)
			}
		})
	}
}

func TestFallbackEntryListerPreservesTerminalFallbackFailureWithoutCookieScope(t *testing.T) {
	for _, tc := range []struct {
		name       string
		raw        string
		wantStatus int
	}{
		{name: "forbidden", raw: "HTTP 403 Forbidden PRIVATE_SENTINEL", wantStatus: 403},
		{name: "rate_limit", raw: "HTTP 429 Too Many Requests retry-after: 42 PRIVATE_SENTINEL", wantStatus: 429},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lister := FallbackEntryLister{
				Primary:  errorLister{err: errors.New("primary extractor failed")},
				Fallback: errorLister{err: errors.New(tc.raw)},
			}
			entries, err := lister.List(context.Background(), "https://x.com/creator", 3)
			if err == nil || len(entries) != 0 {
				t.Fatalf("terminal fallback failure became success: entries=%#v err=%v", entries, err)
			}
			if got := DiscoveryFailureStatus(err); got != tc.wantStatus {
				t.Fatalf("fallback status=%d want=%d", got, tc.wantStatus)
			}
			if tc.wantStatus == 429 && DiscoveryRetryAfter(err) != 42*time.Second {
				t.Fatalf("retry-after=%v want=42s", DiscoveryRetryAfter(err))
			}
			if strings.Contains(err.Error(), "PRIVATE_SENTINEL") {
				t.Fatalf("terminal fallback leaked diagnostics: %v", err)
			}
		})
	}
}

func TestGalleryDLStderrErrorFallsBackInsteadOfLookingLikeNoUpdate(t *testing.T) {
	primary := GalleryDLProcessLister{Path: "gallery-dl", Platform: "x", Runner: func(context.Context, processrun.Options, string, ...string) (processrun.Result, error) {
		return processrun.Result{Stderr: "[twitter][error] extractor failed PRIVATE_SENTINEL"}, nil
	}}
	want := []Entry{{ID: "fallback"}}
	lister := FallbackEntryLister{Primary: primary, Fallback: staticLister{entries: want}}
	got, err := lister.List(context.Background(), "https://x.com/creator", 3)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("gallery stderr error did not route to fallback: got=%#v err=%v", got, err)
	}
}

func TestProcessListersFailClosedOnSuccessfulAuthOrRateLimitDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		name string
		list EntryLister
		want string
	}{
		{
			name: "gallery_auth",
			list: GalleryDLProcessLister{Path: "gallery-dl", Platform: "instagram", Runner: func(context.Context, processrun.Options, string, ...string) (processrun.Result, error) {
				return processrun.Result{Stderr: "HTTP 401 login required PRIVATE_SENTINEL"}, nil
			}},
			want: cookiepool.OutcomeAuthRequired,
		},
		{
			name: "ytdlp_rate_limit",
			list: ProcessEntryLister{Path: "yt-dlp", Runner: func(context.Context, processrun.Options, string, ...string) (processrun.Result, error) {
				return processrun.Result{Stderr: "HTTP 429 Too Many Requests retry-after: 45 PRIVATE_SENTINEL"}, nil
			}},
			want: cookiepool.OutcomeRateLimited,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entries, err := tc.list.List(context.Background(), "https://www.instagram.com/stories/creator/", 3)
			if err == nil || len(entries) != 0 {
				t.Fatalf("diagnostic failure became success: entries=%#v err=%v", entries, err)
			}
			if got := DiscoveryFailureKind(err); got != tc.want {
				t.Fatalf("failure kind=%q want=%q", got, tc.want)
			}
			if strings.Contains(err.Error(), "PRIVATE_SENTINEL") {
				t.Fatalf("process diagnostics leaked: %v", err)
			}
		})
	}
}

func TestYTDLPIgnoreErrorsCannotTurnExtractorFailureIntoEmptySuccess(t *testing.T) {
	lister := ProcessEntryLister{Path: "yt-dlp", Runner: func(context.Context, processrun.Options, string, ...string) (processrun.Result, error) {
		return processrun.Result{Stderr: "ERROR: unsupported Story response PRIVATE_SENTINEL"}, nil
	}}
	entries, err := lister.List(context.Background(), "https://www.instagram.com/stories/creator/", 3)
	if err == nil || len(entries) != 0 {
		t.Fatalf("ignored extractor error became empty success: entries=%#v err=%v", entries, err)
	}
	if got := DiscoveryFailureKind(err); got != cookiepool.OutcomeFailed {
		t.Fatalf("failure kind=%q want=%q", got, cookiepool.OutcomeFailed)
	}
	if strings.Contains(err.Error(), "PRIVATE_SENTINEL") {
		t.Fatalf("extractor diagnostics leaked: %v", err)
	}
}

func TestCookieScopedListerKeepsOneCookieAcrossFallback(t *testing.T) {
	root := t.TempDir()
	cookiePath := filepath.Join(root, "x.cookies")
	if err := os.WriteFile(cookiePath, []byte("# Netscape HTTP Cookie File\n.x.com\tTRUE\t/\tTRUE\t0\ta\tb\n"), 0o600); err != nil {
		t.Fatalf("write cookie: %v", err)
	}
	pool, err := cookiepool.New(filepath.Join(root, "cookie-usage.json"), []cookiepool.Scope{{ID: "collector:x:creator", Domains: []string{"x.com"}}}, func() ([]cookiepool.File, error) {
		return []cookiepool.File{{ID: "x", Path: cookiePath, Present: true}}, nil
	})
	if err != nil {
		t.Fatalf("new cookie pool: %v", err)
	}
	if err := pool.SetScopes("x", []string{"collector:x:creator"}); err != nil {
		t.Fatalf("set cookie usage: %v", err)
	}
	var primaryCookie, fallbackCookie string
	primary := GalleryDLProcessLister{Path: "gallery-dl", Platform: "x"}
	primary.Runner = func(_ context.Context, _ processrun.Options, _ string, args ...string) (processrun.Result, error) {
		for index := range args[:len(args)-1] {
			if args[index] == "--cookies" {
				primaryCookie = args[index+1]
				break
			}
		}
		return processrun.Result{Stderr: "temporary discovery failure"}, errors.New("primary failed")
	}
	fallback := ProcessEntryLister{Path: "yt-dlp", Runner: func(_ context.Context, _ processrun.Options, _ string, args ...string) (processrun.Result, error) {
		for index := range args[:len(args)-1] {
			if args[index] == "--cookies" {
				fallbackCookie = args[index+1]
				break
			}
		}
		return processrun.Result{Stdout: `{"entries":[{"id":"1","webpage_url":"https://x.com/creator/status/1","title":"one"}]}`}, nil
	}}
	lister := CookieScopedLister{Pool: pool, ScopeID: "collector:x:creator", Lister: FallbackEntryLister{Primary: primary, Fallback: fallback}}
	entries, err := lister.List(context.Background(), "https://x.com/creator", 3)
	if err != nil || len(entries) != 1 || entries[0].ID != "1" {
		t.Fatalf("scoped fallback result = %#v, err=%v", entries, err)
	}
	if primaryCookie == "" || primaryCookie != fallbackCookie || primaryCookie != cookiePath {
		t.Fatalf("fallback changed cookie: primary=%q fallback=%q want=%q", primaryCookie, fallbackCookie, cookiePath)
	}
}

func TestCookieScopedFallbackKeepsPrimaryRateLimitAndPoolState(t *testing.T) {
	root := t.TempDir()
	cookiePath := filepath.Join(root, "instagram.cookies")
	if err := os.WriteFile(cookiePath, []byte("# Netscape HTTP Cookie File\n.instagram.com\tTRUE\t/\tTRUE\t0\tsessionid\tfixture\n"), 0o600); err != nil {
		t.Fatalf("write cookie: %v", err)
	}
	const scope = "collector:instagram:creator"
	pool, err := cookiepool.New(filepath.Join(root, "cookie-usage.json"), []cookiepool.Scope{{ID: scope, Domains: []string{"instagram.com"}}}, func() ([]cookiepool.File, error) {
		return []cookiepool.File{{ID: "instagram", Path: cookiePath, Present: true}}, nil
	})
	if err != nil {
		t.Fatalf("new cookie pool: %v", err)
	}
	if err := pool.SetScopes("instagram", []string{scope}); err != nil {
		t.Fatalf("set cookie usage: %v", err)
	}

	primary := GalleryDLProcessLister{Path: "gallery-dl", Platform: "instagram", Runner: func(context.Context, processrun.Options, string, ...string) (processrun.Result, error) {
		return processrun.Result{Stderr: "HTTP 429 Too Many Requests retry-after: 30 PRIVATE_SENTINEL"}, nil
	}}
	fallbackCalls := 0
	fallback := ProcessEntryLister{Path: "yt-dlp", Runner: func(context.Context, processrun.Options, string, ...string) (processrun.Result, error) {
		fallbackCalls++
		return processrun.Result{}, nil
	}}
	lister := CookieScopedLister{Pool: pool, ScopeID: scope, Lister: FallbackEntryLister{Primary: primary, Fallback: fallback}, FixedSingle: true}
	entries, err := lister.List(context.Background(), "https://www.instagram.com/stories/creator/", 3)
	if err == nil || len(entries) != 0 || DiscoveryFailureKind(err) != cookiepool.OutcomeRateLimited {
		t.Fatalf("rate limit was not preserved: entries=%#v err=%v kind=%q", entries, err, DiscoveryFailureKind(err))
	}
	if fallbackCalls != 0 {
		t.Fatalf("rate-limited primary invoked fallback %d time(s)", fallbackCalls)
	}
	state, ok := pool.Metadata("instagram").ScopeStates[scope]
	if !ok || state.Status != cookiepool.StatusDisabled || state.LastError != cookiepool.OutcomeRateLimited {
		t.Fatalf("cookie pool state=%#v ok=%v", state, ok)
	}
}
