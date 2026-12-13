package site

import "testing"

func TestNormalizeMediaURLAcceptsHTTP(t *testing.T) {
	cases := map[string]string{
		"https://x.com/user/status/123":     "https://x.com/user/status/123",
		"http://example.com/a":              "http://example.com/a",
		"  https://youtu.be/abc  ":          "https://youtu.be/abc",
		"x.com/user/status/123":             "https://x.com/user/status/123",
		"www.youtube.com/watch?v=dQw4w9WgX": "https://www.youtube.com/watch?v=dQw4w9WgX",
	}
	for input, want := range cases {
		got, err := NormalizeMediaURL(input)
		if err != nil {
			t.Fatalf("NormalizeMediaURL(%q) unexpected error: %v", input, err)
		}
		if got != want {
			t.Fatalf("NormalizeMediaURL(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestNormalizeMediaURLRejectsUnsafeInput(t *testing.T) {
	cases := []string{
		"",
		"--exec=touch /tmp/pwn",
		"-o",
		"--config-locations=/etc/evil",
		"file:///etc/passwd",
		"ftp://example.com/a",
		"javascript:alert(1)",
		"not a url at all",
	}
	for _, input := range cases {
		if got, err := NormalizeMediaURL(input); err == nil {
			t.Fatalf("NormalizeMediaURL(%q) = %q, expected rejection", input, got)
		}
	}
}

func TestResolveGetPrefersMissAV(t *testing.T) {
	strategy := ResolveGet("https://missav.com/videos/example")
	if strategy.Tool != ToolMissAV {
		t.Fatalf("expected missav tool, got %q", strategy.Tool)
	}
	if strategy.URL != "https://missav.com/videos/example" {
		t.Fatalf("unexpected url: %q", strategy.URL)
	}
}

func TestIsMissAVURLRecognizesSupportedDomainsAndRejectsLookalikes(t *testing.T) {
	for _, rawURL := range []string{
		"https://missav.ws/videos/example",
		"https://www.missav.ai/videos/example",
		"https://missav.com/videos/example",
		"https://cdn.missav.live/videos/example",
	} {
		if !IsMissAVURL(rawURL) {
			t.Fatalf("supported MissAV URL rejected: %s", rawURL)
		}
	}
	for _, rawURL := range []string{"https://notmissav.com/videos/example", "https://missav.example/videos/example"} {
		if IsMissAVURL(rawURL) {
			t.Fatalf("unrelated URL accepted as MissAV: %s", rawURL)
		}
	}
}
