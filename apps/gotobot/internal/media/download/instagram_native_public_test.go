package download

import (
	"context"
	"gotobot/internal/scheduler/tasks"
	"gotobot/internal/security/cookiepool"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
		{tasks.KindGet, false, false, post, false}, {tasks.KindGet, false, false, reel, false},
		{tasks.KindGet, true, true, post, false}, {tasks.KindForward, true, false, reel, false},
		{tasks.KindGet, true, false, "https://www.instagram.com/stories/person/123/", false},
		{tasks.KindGet, true, false, "https://www.instagram.com/person/", false},
	} {
		if got := useNativePublicInstagram(tasks.Task{Kind: c.kind, TelegramPublicInstagram: c.manual, MCPScoped: c.scoped}, c.url); got != c.want {
			t.Fatalf("unexpected routing for %+v", c)
		}
	}
}

func TestNativeInstagramLegacyRecoveryRequiresGeneration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.json")
	newGate := func(generation int) *instagramSessionGate {
		gate, err := newInstagramSessionGate(path, "test", generation, time.Millisecond, time.Millisecond)
		if err != nil {
			t.Fatal(err)
		}
		return gate
	}
	ctx := context.Background()
	first := newGate(0)
	if err := first.acquire(ctx); err != nil {
		t.Fatal(err)
	}
	if err := first.pause(cookiepool.OutcomeRiskStop); err != nil {
		t.Fatal(err)
	}
	first.release()
	for _, tc := range []struct {
		generation int
		want       string
	}{
		{0, "requires explicit manual recovery"},
		// No configured client: reaching its check proves the gate recovered; no network call.
		{1, "public downloader is unavailable"},
		{0, "older than persisted state"},
	} {
		gate := newGate(tc.generation)
		d := Downloader{instagramGate: gate}
		_, err := d.runNativePublicInstagram(ctx, "https://www.instagram.com/p/FIXTURE/", tasks.Task{})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%d: %v", tc.generation, err)
		}
	}
}
