package ops

import (
	"testing"

	"gotobot/internal/scheduler/tasks"
)

func TestRouteSourcePlatformRejectsUnknownSource(t *testing.T) {
	platform := RouteSourcePlatform(tasks.RouteSource{Site: "unknown.example"})
	if platform != "" {
		t.Fatalf("unknown source mapped to %q, want empty", platform)
	}
}

func TestRouteSourcePlatformRecognizesSupportedSources(t *testing.T) {
	tests := []struct {
		site string
		want AccountPlatform
	}{
		{site: "showroom", want: PlatformShowroom},
		{site: "x.com", want: PlatformX},
		{site: "twitter", want: PlatformX},
		{site: "instagram.com", want: PlatformInstagram},
		{site: "youtube.com", want: PlatformYouTube},
		{site: "streamlink", want: PlatformStreamlink},
	}
	for _, test := range tests {
		if got := RouteSourcePlatform(tasks.RouteSource{Site: test.site}); got != test.want {
			t.Fatalf("site %q mapped to %q, want %q", test.site, got, test.want)
		}
	}
}

func TestUnifiedRouteProviderReturnsEmptyRouteForUnknownPlatform(t *testing.T) {
	route := NewUnifiedRouteProvider(nil, nil).SourceRouteSnapshot("unknown", "group", "account")
	if len(route.Deliveries) != 0 {
		t.Fatalf("unknown platform deliveries = %#v", route.Deliveries)
	}
}
