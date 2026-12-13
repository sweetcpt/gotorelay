package missav

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestResolveUsesEnvFallback(t *testing.T) {
	t.Setenv("MISSAV_M3U8_URL", "https://cdn.example.com/live.m3u8")
	t.Setenv("MISSAV_REFERER", "https://missav.com/watch/example")

	result, err := Resolve(context.Background(), Options{
		URL: "https://missav.com/watch/example",
	})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if result.M3U8URL != "https://cdn.example.com/live.m3u8" {
		t.Fatalf("unexpected m3u8 url: %q", result.M3U8URL)
	}
	if result.Referer != "https://missav.com/watch/example" {
		t.Fatalf("unexpected referer: %q", result.Referer)
	}
}

func TestWrapCaptureErrorDoesNotExposeHelperOutput(t *testing.T) {
	err := wrapCaptureError(
		"missav browser capture failed",
		`{"m3u8_url":"https://cdn.example/video.m3u8?token=secret"}`,
		`cookie path C:\\private\\cookies.txt Authorization: Bearer secret`,
		errors.New("exit status 1"),
	)
	if err == nil {
		t.Fatal("wrapCaptureError returned nil")
	}
	for _, leaked := range []string{"token=secret", "cookies.txt", "Bearer secret", "cdn.example"} {
		if strings.Contains(err.Error(), leaked) {
			t.Fatalf("error leaked %q: %v", leaked, err)
		}
	}
}
