package media

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gotobot/internal/media/processrun"
)

func TestLosslessRemuxAndConcatArgs(t *testing.T) {
	remux := LosslessRemuxArgs("in.ts", "out.mp4")
	for _, want := range []string{"-c", "copy", "-fflags", "+genpts", "-avoid_negative_ts", "make_zero", "-movflags", "+faststart", "out.mp4"} {
		if !slices.Contains(remux, want) {
			t.Fatalf("remux args missing %q: %v", want, remux)
		}
	}
	concat := LosslessConcatArgs("segments.txt", "final.mp4")
	for _, want := range []string{"-f", "concat", "-c", "copy", "-fflags", "+genpts", "-avoid_negative_ts", "make_zero", "-movflags", "+faststart", "final.mp4"} {
		if !slices.Contains(concat, want) {
			t.Fatalf("concat args missing %q: %v", want, concat)
		}
	}
}

func TestNormalizeLiveTargetHandlesAllThreePlatforms(t *testing.T) {
	cases := []struct {
		platform, input, want string
	}{
		{"youtube", "@demo_ch", "https://www.youtube.com/@demo_ch/live"},
		{"tiktok", "@demo_tt", "https://www.tiktok.com/@demo_tt/live"},
		{"ins", "demo_ig", "https://www.instagram.com/demo_ig/live/"},
	}
	for _, c := range cases {
		got, err := NormalizeLiveTarget(c.platform, c.input)
		if err != nil || got != c.want {
			t.Fatalf("NormalizeLiveTarget(%q, %q) = (%q, %v), want %q", c.platform, c.input, got, err, c.want)
		}
	}
}

func TestYTDLPLiveAdapterCookieDefaultOffAndOptionalFallback(t *testing.T) {
	cookiePath := filepath.Join(t.TempDir(), "cookie.txt")
	if err := os.WriteFile(cookiePath, []byte("# netscape\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	noFallback := YTDLPLiveAdapter{
		TargetPlatform: "tiktok",
		YTDLPPath:      "yt-dlp",
		CookieFile:     cookiePath,
		CookieFallback: false,
		Runner: func(_ context.Context, _ processrun.Options, _ string, args ...string) (processrun.Result, error) {
			calls++
			if slices.Contains(args, "--cookies") {
				t.Fatal("cookie must not be used when CookieFallback is false")
			}
			return processrun.Result{ExitCode: 1}, errors.New("not live")
		},
	}
	if _, err := noFallback.Probe(context.Background(), "@demo"); err == nil || !strings.Contains(err.Error(), "probe_no_cookie") {
		t.Fatalf("expected structured no-cookie stage error, got %v", err)
	}
	if calls != 1 {
		t.Fatalf("expected 1 call without fallback, got %d", calls)
	}
	calls = 0
	withFallback := YTDLPLiveAdapter{
		TargetPlatform: "instagram",
		YTDLPPath:      "yt-dlp",
		CookieFile:     cookiePath,
		CookieFallback: true,
		Runner: func(_ context.Context, _ processrun.Options, _ string, args ...string) (processrun.Result, error) {
			calls++
			if calls == 1 {
				if slices.Contains(args, "--cookies") {
					t.Fatal("first attempt must be cookie-free")
				}
				return processrun.Result{ExitCode: 1}, errors.New("login required")
			}
			if !slices.Contains(args, "--cookies") {
				t.Fatal("second attempt must pass fallback cookie")
			}
			return processrun.Result{
				ExitCode: 0,
				Stdout:   `{"id":"ig_live_1","is_live":true,"live_status":"is_live","manifest_url":"https://stream.example.invalid/live.m3u8","title":"Live Test"}`,
			}, nil
		},
	}
	res, err := withFallback.Probe(context.Background(), "demo_ig")
	if err != nil {
		t.Fatalf("expected fallback success, got %v", err)
	}
	if !res.IsLive || !res.UsedCookie || res.LiveID != "ig_live_1" || res.StreamURL != "https://stream.example.invalid/live.m3u8" {
		t.Fatalf("unexpected probe result: %+v", res)
	}
}

func TestYTDLPLiveAdapterSkipsUpcomingPicksFormatAndGuardsRiskControl(t *testing.T) {
	// YouTube upcoming placeholder must NOT be treated as live even if is_live is true.
	upcoming := YTDLPLiveAdapter{
		TargetPlatform: "youtube",
		YTDLPPath:      "yt-dlp",
		Runner: func(_ context.Context, _ processrun.Options, _ string, _ ...string) (processrun.Result, error) {
			return processrun.Result{ExitCode: 0, Stdout: `{"id":"yt_up","is_live":true,"live_status":"is_upcoming"}`}, nil
		},
	}
	res, err := upcoming.Probe(context.Background(), "@demo_ch")
	if err != nil || res.IsLive || res.Stage != "skip_is_upcoming" {
		t.Fatalf("expected upcoming skipped, got res=%+v err=%v", res, err)
	}

	// TikTok formats fallback picks highest video HLS stream when top-level url is empty.
	tt := YTDLPLiveAdapter{
		TargetPlatform: "tiktok",
		YTDLPPath:      "yt-dlp",
		Runner: func(_ context.Context, _ processrun.Options, _ string, args ...string) (processrun.Result, error) {
			if !slices.Contains(args, "--user-agent") || !slices.Contains(args, "--referer") {
				t.Fatalf("expected user-agent and referer headers, got %v", args)
			}
			return processrun.Result{
				ExitCode: 0,
				Stdout:   `{"id":"tt_1","is_live":true,"live_status":"is_live","formats":[{"url":"https://a.invalid/audio.m3u8","vcodec":"none","height":0},{"url":"https://a.invalid/720.flv","ext":"flv","height":720,"tbr":1500},{"manifest_url":"https://a.invalid/1080.m3u8","protocol":"m3u8_native","height":1080,"tbr":3000}]}`,
			}, nil
		},
	}
	res, err = tt.Probe(context.Background(), "@demo_tt")
	if err != nil || !res.IsLive || res.StreamURL != "https://a.invalid/1080.m3u8" {
		t.Fatalf("expected 1080p m3u8 selected, got res=%+v err=%v", res, err)
	}

	// Instagram rate-limit / challenge must NEVER trigger cookie fallback.
	cookiePath := filepath.Join(t.TempDir(), "cookie.txt")
	if err := os.WriteFile(cookiePath, []byte("# netscape\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	ig := YTDLPLiveAdapter{
		TargetPlatform: "instagram",
		YTDLPPath:      "yt-dlp",
		CookieFile:     cookiePath,
		CookieFallback: true,
		Runner: func(_ context.Context, _ processrun.Options, _ string, _ ...string) (processrun.Result, error) {
			calls++
			return processrun.Result{ExitCode: 1, Stderr: "ERROR: HTTP Error 429: Too Many Requests"}, errors.New("429")
		},
	}
	if _, err := ig.Probe(context.Background(), "demo_ig"); err == nil || !strings.Contains(err.Error(), "rate_limited") {
		t.Fatalf("expected rate_limited error, got %v", err)
	}
	if calls != 1 {
		t.Fatalf("rate-limit must skip cookie fallback, got %d calls", calls)
	}
}
