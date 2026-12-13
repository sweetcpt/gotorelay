package ops

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"gotobot/internal/media/processrun"
)

type sourceIdentityCommandCall struct {
	name    string
	args    []string
	options processrun.Options
}

func TestSourceIdentityResolverYouTubeHandleUsesYTDLP(t *testing.T) {
	var call sourceIdentityCommandCall
	resolver := NewExecSourceIdentityResolver(SourceIdentityResolverConfig{
		YTDLPPath:            "yt-dlp-test",
		YouTubeCookies:       "/safe/youtube-cookies.txt",
		YouTubeJSRuntime:     "node",
		YouTubeJSRuntimePath: "/usr/bin/node",
		Timeout:              20 * time.Second,
		Run: func(_ context.Context, options processrun.Options, name string, args ...string) (processrun.Result, error) {
			call = sourceIdentityCommandCall{name: name, args: append([]string(nil), args...), options: options}
			return processrun.Result{Stdout: `{"channel_id":"UC1234567890123456789012","channel":"すずきひとみ","channel_url":"https://www.youtube.com/@ArtistExample-13","uploader_id":"@ArtistExample-13"}`}, nil
		},
	})

	got, err := resolver.Resolve(context.Background(), PlatformYouTube, "@ArtistExample-13")
	if err != nil {
		t.Fatal(err)
	}
	if got.AccountID != "UC1234567890123456789012" {
		t.Fatalf("account id = %q", got.AccountID)
	}
	if got.Handle != "@ArtistExample-13" || got.DisplayName != "すずきひとみ" || !got.Verified || got.Provider != "yt-dlp" {
		t.Fatalf("resolution = %#v", got)
	}
	if call.name != "yt-dlp-test" {
		t.Fatalf("command = %q", call.name)
	}
	for _, required := range []string{"--ignore-config", "--dump-single-json", "--skip-download", "--flat-playlist", "--playlist-end", "--cookies", "/safe/youtube-cookies.txt", "--js-runtimes", "node:/usr/bin/node", "--"} {
		if !containsArg(call.args, required) {
			t.Fatalf("yt-dlp args missing %q: %#v", required, call.args)
		}
	}
	if last := call.args[len(call.args)-1]; last != "https://www.youtube.com/@ArtistExample-13" {
		t.Fatalf("last arg = %q", last)
	}
	if call.options.MaxStdoutBytes != 512*1024 || call.options.MaxStderrBytes != 64*1024 {
		t.Fatalf("output bounds = %#v", call.options)
	}
}

func TestSourceIdentityResolverYouTubeAcceptsChannelID(t *testing.T) {
	var gotURL string
	resolver := NewExecSourceIdentityResolver(SourceIdentityResolverConfig{
		YTDLPPath: "yt-dlp-test",
		Run: func(_ context.Context, _ processrun.Options, _ string, args ...string) (processrun.Result, error) {
			gotURL = args[len(args)-1]
			return processrun.Result{Stdout: `{"id":"UCabcdefghijklmnopqrstuv","title":"Channel"}`}, nil
		},
	})
	got, err := resolver.Resolve(context.Background(), PlatformYouTube, "UCabcdefghijklmnopqrstuv")
	if err != nil {
		t.Fatal(err)
	}
	if gotURL != "https://www.youtube.com/channel/UCabcdefghijklmnopqrstuv" || got.AccountID != "UCabcdefghijklmnopqrstuv" {
		t.Fatalf("url=%q resolution=%#v", gotURL, got)
	}
}

func TestSourceIdentityResolverRejectsYouTubeVideoURLs(t *testing.T) {
	resolver := NewExecSourceIdentityResolver(SourceIdentityResolverConfig{YTDLPPath: "yt-dlp-test"})
	for _, input := range []string{
		"https://www.youtube.com/watch?v=abc",
		"https://youtu.be/abc",
		"https://www.youtube.com/shorts/abc",
		"https://www.youtube.com/live/abc",
	} {
		_, err := resolver.Resolve(context.Background(), PlatformYouTube, input)
		var identityErr *SourceIdentityError
		if !errors.As(err, &identityErr) || identityErr.Kind != SourceIdentityInvalid {
			t.Fatalf("input %q error = %#v", input, err)
		}
	}
}

func TestSourceIdentityResolverRejectsInvalidYouTubeMetadataWithoutLeakingStderr(t *testing.T) {
	resolver := NewExecSourceIdentityResolver(SourceIdentityResolverConfig{
		YTDLPPath: "yt-dlp-test",
		Run: func(context.Context, processrun.Options, string, ...string) (processrun.Result, error) {
			return processrun.Result{Stderr: `secret cookie path C:\private\cookies.txt`}, errors.New("provider exploded with secret")
		},
	})
	_, err := resolver.Resolve(context.Background(), PlatformYouTube, "@valid-channel")
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "cookies") || strings.Contains(err.Error(), "private") {
		t.Fatalf("public error leaked provider details: %v", err)
	}
}

func TestSourceIdentityResolverXNormalizesAndUsesGalleryDL(t *testing.T) {
	var args []string
	resolver := NewExecSourceIdentityResolver(SourceIdentityResolverConfig{
		GalleryDLPath: "gallery-dl-test",
		Run: func(_ context.Context, _ processrun.Options, name string, values ...string) (processrun.Result, error) {
			if name != "gallery-dl-test" {
				t.Fatalf("name = %q", name)
			}
			args = append([]string(nil), values...)
			return processrun.Result{Stdout: `{"author":{"name":"示例成员10","username":"Sample_Creator","id":"1234567890123456789"},"username":"Sample_Creator"}`}, nil
		},
	})
	got, err := resolver.Resolve(context.Background(), PlatformX, "https://twitter.com/Sample_Creator?utm_source=test")
	if err != nil {
		t.Fatal(err)
	}
	if got.AccountID != "sample_creator" || got.Handle != "@Sample_Creator" || got.CanonicalURL != "https://x.com/Sample_Creator" {
		t.Fatalf("resolution = %#v", got)
	}
	if got.DisplayName != "示例成员10" || !got.Verified || got.Provider != "gallery-dl" ||
		got.PlatformUserID != "1234567890123456789" || got.AccountIDKind != "handle_alias" {
		t.Fatalf("verification = %#v", got)
	}
	for _, required := range []string{"--config-ignore", "--no-input", "--simulate", "--dump-json", "--range", "1", "--"} {
		if !containsArg(args, required) {
			t.Fatalf("gallery-dl args missing %q: %#v", required, args)
		}
	}
}

func TestSourceIdentityResolverSocialFallsBackWhenGalleryDLFails(t *testing.T) {
	resolver := NewExecSourceIdentityResolver(SourceIdentityResolverConfig{
		GalleryDLPath: "gallery-dl-test",
		Run: func(context.Context, processrun.Options, string, ...string) (processrun.Result, error) {
			return processrun.Result{}, errors.New("temporary login failure")
		},
	})
	got, err := resolver.Resolve(context.Background(), PlatformInstagram, "@idol.name")
	if err != nil {
		t.Fatal(err)
	}
	if got.AccountID != "idol.name" || got.Handle != "@idol.name" || got.Verified || got.Provider != "normalized" || got.Warning == "" {
		t.Fatalf("resolution = %#v", got)
	}
}

func TestSourceIdentityResolverNeverTreatsGalleryPostIDOrDisplayNameAsUserID(t *testing.T) {
	for _, reply := range []string{
		`{"id":987654321,"author":{"name":"Display Only","username":"demo"}}`,
		`{"id":987654321,"owner":{"username":"another","id":"999888777"}}`,
		`{"id":987654321,"owner":{"username":"demo","id":"not-numeric"}}`,
		`{"owner":{"username":"demo","id":"12345"}}` + "\n" + `{"owner":{"username":"demo","id":"54321"}}`,
	} {
		resolver := NewExecSourceIdentityResolver(SourceIdentityResolverConfig{
			GalleryDLPath: "gallery-dl-test",
			Run: func(context.Context, processrun.Options, string, ...string) (processrun.Result, error) {
				return processrun.Result{Stdout: reply}, nil
			},
		})
		value, err := resolver.Resolve(context.Background(), PlatformInstagram, "@demo")
		if err != nil {
			t.Fatal(err)
		}
		if value.Verified || value.PlatformUserID != "" || value.AccountID != "demo" ||
			value.AccountIDKind != "handle_alias" || value.Warning == "" {
			t.Fatalf("provider response without matching owner ID must not verify profile: %#v", value)
		}
	}
}

func TestSourceIdentityResolverRejectsSocialPostAndReservedPaths(t *testing.T) {
	resolver := NewExecSourceIdentityResolver(SourceIdentityResolverConfig{})
	inputs := []struct {
		platform AccountPlatform
		input    string
	}{
		{PlatformX, "https://x.com/user/status/123"},
		{PlatformX, "home"},
		{PlatformInstagram, "https://www.instagram.com/reel/abc/"},
		{PlatformInstagram, "stories"},
	}
	for _, test := range inputs {
		_, err := resolver.Resolve(context.Background(), test.platform, test.input)
		var identityErr *SourceIdentityError
		if !errors.As(err, &identityErr) || identityErr.Kind != SourceIdentityInvalid {
			t.Fatalf("%s %q error = %#v", test.platform, test.input, err)
		}
	}
}

func TestSourceIdentityResolverUsesLocalCatalogBeforeNetwork(t *testing.T) {
	calls := 0
	resolver := NewExecSourceIdentityResolver(SourceIdentityResolverConfig{
		YTDLPPath: "yt-dlp-test",
		Catalog: func() ([]SourceOption, error) {
			return []SourceOption{{
				Platform:      PlatformYouTube,
				PlatformLabel: "YouTube",
				AccountID:     "UC1234567890123456789012",
				Handle:        "@ArtistExample-13",
				DisplayName:   "すずきひとみ",
				Enabled:       true,
			}}, nil
		},
		Run: func(context.Context, processrun.Options, string, ...string) (processrun.Result, error) {
			calls++
			return processrun.Result{}, nil
		},
	})
	got, err := resolver.Resolve(context.Background(), PlatformYouTube, "@ArtistExample-13")
	if err != nil {
		t.Fatal(err)
	}
	if calls != 0 || got.Provider != "local-catalog" || got.AccountID != "UC1234567890123456789012" ||
		got.Verified || got.PlatformUserID != "" || got.AccountIDKind != "existing_routing_key" {
		t.Fatalf("calls=%d got=%#v", calls, got)
	}
}

func TestSourceIdentityResolverShowroomAndStreamlinkRequireConfiguredTargets(t *testing.T) {
	resolver := NewExecSourceIdentityResolver(SourceIdentityResolverConfig{
		Catalog: func() ([]SourceOption, error) {
			return []SourceOption{
				{Platform: PlatformShowroom, AccountID: "room-key", Handle: "room-key", DisplayName: "Room"},
				{Platform: PlatformStreamlink, AccountID: "nico-one", Handle: "https://live.nicovideo.jp/watch/lv1", DisplayName: "Nico"},
			}, nil
		},
	})
	showroom, err := resolver.Resolve(context.Background(), PlatformShowroom, "https://www.showroom-live.com/r/room-key")
	if err != nil || showroom.AccountID != "room-key" || showroom.Provider != "local-catalog" {
		t.Fatalf("showroom=%#v err=%v", showroom, err)
	}
	streamlink, err := resolver.Resolve(context.Background(), PlatformStreamlink, "https://live.nicovideo.jp/watch/lv1?from=share")
	if err != nil || streamlink.AccountID != "nico-one" {
		t.Fatalf("streamlink=%#v err=%v", streamlink, err)
	}
	_, err = resolver.Resolve(context.Background(), PlatformShowroom, "missing-room")
	var identityErr *SourceIdentityError
	if !errors.As(err, &identityErr) || identityErr.Kind != SourceIdentityNotFound {
		t.Fatalf("missing showroom error = %#v", err)
	}
}

func TestSourceIdentityResolverLocalCatalogDoesNotTurnContentURLsIntoAccounts(t *testing.T) {
	resolver := NewExecSourceIdentityResolver(SourceIdentityResolverConfig{
		Catalog: func() ([]SourceOption, error) {
			return []SourceOption{
				{Platform: PlatformX, AccountID: "idol", Handle: "@idol", DisplayName: "Idol"},
				{Platform: PlatformYouTube, AccountID: "UC1234567890123456789012", Handle: "@watch", DisplayName: "Watch"},
			}, nil
		},
	})
	for _, test := range []struct {
		platform AccountPlatform
		input    string
	}{
		{PlatformX, "https://x.com/idol/status/123"},
		{PlatformYouTube, "https://www.youtube.com/watch?v=abc"},
	} {
		_, err := resolver.Resolve(context.Background(), test.platform, test.input)
		var identityErr *SourceIdentityError
		if !errors.As(err, &identityErr) || identityErr.Kind != SourceIdentityInvalid {
			t.Fatalf("%s %q error = %#v", test.platform, test.input, err)
		}
	}
}

func TestSourceIdentityResolverInputSecurity(t *testing.T) {
	resolver := NewExecSourceIdentityResolver(SourceIdentityResolverConfig{})
	for _, input := range []string{"", "-flag", "file:///etc/passwd", "https://user:pass@x.com/name", "https://evil.example/name", "name\x00evil"} {
		_, err := resolver.Resolve(context.Background(), PlatformX, input)
		var identityErr *SourceIdentityError
		if !errors.As(err, &identityErr) || identityErr.Kind != SourceIdentityInvalid {
			t.Fatalf("input %q error = %#v", input, err)
		}
	}
}

func TestSourceIdentityResolverBusyDoesNotQueueUnlimitedCommands(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	resolver := NewExecSourceIdentityResolver(SourceIdentityResolverConfig{
		YTDLPPath:     "yt-dlp-test",
		MaxConcurrent: 1,
		Run: func(context.Context, processrun.Options, string, ...string) (processrun.Result, error) {
			close(entered)
			<-release
			return processrun.Result{Stdout: `{"channel_id":"UC1234567890123456789012","channel":"One"}`}, nil
		},
	})
	firstDone := make(chan error, 1)
	go func() {
		_, err := resolver.Resolve(context.Background(), PlatformYouTube, "@first-channel")
		firstDone <- err
	}()
	<-entered
	_, err := resolver.Resolve(context.Background(), PlatformYouTube, "@second-channel")
	var identityErr *SourceIdentityError
	if !errors.As(err, &identityErr) || identityErr.Kind != SourceIdentityBusy {
		t.Fatalf("busy error = %#v", err)
	}
	close(release)
	if err := <-firstDone; err != nil {
		t.Fatal(err)
	}
}

func TestNormalizeYouTubeIdentityCases(t *testing.T) {
	cases := map[string][2]string{
		"@Handle": {"https://www.youtube.com/@Handle", "@Handle"},
		"Handle":  {"https://www.youtube.com/@Handle", "@Handle"},
		"https://youtube.com/@Handle/about?view=1":                 {"https://www.youtube.com/@Handle", "@Handle"},
		"https://www.youtube.com/channel/UCabcdefghijklmnopqrstuv": {"https://www.youtube.com/channel/UCabcdefghijklmnopqrstuv", ""},
	}
	for input, want := range cases {
		gotURL, gotHandle, err := normalizeYouTubeIdentity(input)
		if err != nil {
			t.Fatalf("%q: %v", input, err)
		}
		if !reflect.DeepEqual([2]string{gotURL, gotHandle}, want) {
			t.Fatalf("%q = %q,%q want %q,%q", input, gotURL, gotHandle, want[0], want[1])
		}
	}
}

func containsArg(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}
