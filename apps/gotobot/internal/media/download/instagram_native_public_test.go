package download

import (
	"context"
	"gotobot/internal/config/site"
	"gotobot/internal/scheduler/tasks"
	"testing"
)

func TestNativeInstagramOnlyManualGet(t *testing.T) {
	post := "https://www.instagram.com/p/XYZ123/"
	reel := "https://www.instagram.com/reel/XYZ123/"
	for _, c := range []struct {
		kind           tasks.Kind
		manual, scoped bool
		url            string
		want           bool
	}{
		{tasks.KindGet, true, false, post, true}, {tasks.KindGet, true, false, reel, true},
		// Public, resolvable Instagram URLs use the cookie-free native resolver
		// even when the TelegramPublicInstagram provenance flag is absent, so
		// API/forward tasks never fall through to the fixed single-cookie scope.
		{tasks.KindGet, false, false, post, true}, {tasks.KindGet, false, false, reel, true},
		{tasks.KindGet, true, true, post, false}, {tasks.KindForward, true, false, reel, false},
		{tasks.KindGet, true, false, "https://www.instagram.com/stories/person/123/", true},
		{tasks.KindGet, true, false, "https://www.instagram.com/stories/highlights/180123/", true},
		{tasks.KindGet, true, false, "https://www.instagram.com/share/reel/BA123/", true},
		{tasks.KindGet, true, false, "https://www.instagram.com/person/", false},
	} {
		if got := useNativePublicInstagram(tasks.Task{Kind: c.kind, TelegramPublicInstagram: c.manual, MCPScoped: c.scoped}, c.url); got != c.want {
			t.Fatalf("unexpected routing for %+v", c)
		}
	}
	if useNativePublicInstagram(tasks.Task{Kind: tasks.KindGet, ProducerID: site.MCPMediaProducer}, post) {
		t.Fatal("MCP media producer must not use the native public resolver")
	}
}

func TestPublicInstagramSkipsCookiePool(t *testing.T) {
	d := &Downloader{}
	d.cfg.InstagramPoolManifest = "unavailable"
	_, err := d.downloadURL(context.Background(), site.Strategy{URL: "https://www.instagram.com/p/XYZ123/"}, tasks.Task{Kind: tasks.KindGet, TelegramPublicInstagram: true}, 0)
	if err == nil || err.Error() != "Instagram public downloader is unavailable" {
		t.Fatalf("did not reach public client: %v", err)
	}
}
