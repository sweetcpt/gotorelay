package instagram

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gotobot/internal/collector"
	"gotobot/internal/collector/socialfeed"
	"gotobot/internal/store"
)

type sqliteFixtureRunner struct {
	manifest  string
	calls     int
	operation string
	target    string
	output    string
	failure   error
}

func (r *sqliteFixtureRunner) ManifestPath() string { return r.manifest }
func (r *sqliteFixtureRunner) RunInstagram(_ context.Context, source, operation string, interval time.Duration, exe string, args ...string) (string, error) {
	r.calls++
	r.operation = operation
	if source != "creator" || interval != 6*time.Hour || exe != "offline-gallery" {
		return "", errors.New("unexpected offline runner settings")
	}
	r.target = args[len(args)-1]
	found := false
	for _, arg := range args {
		if arg == "extractor.instagram.include=stories" {
			found = true
		}
	}
	if !found {
		return "", errors.New("not Stories-only")
	}
	return r.output, r.failure
}

func TestSQLitePoolCollectorUsesInjectedSharedRunnerAndStoriesOnly(t *testing.T) {
	runner := &sqliteFixtureRunner{manifest: filepath.Join(t.TempDir(), "pool.json"), output: `[3,"https://cdn.instagram.test/story.jpg",{"post_id":"reel","media_id":"201","extension":"jpg","type":"story"}]`}
	collector, err := NewCollector(Config{AccountID: "creator", TargetURL: "https://www.instagram.com/creator/", GalleryDLPath: "offline-gallery", PoolManifest: runner.manifest, PoolRunner: runner})
	if err != nil {
		t.Fatal(err)
	}
	first, err := collector.Fetch(context.Background(), collectors.CollectorState{})
	if err != nil {
		t.Fatal(err)
	}
	if runner.calls != 1 || runner.operation != "discover:creator:stories" || !strings.HasSuffix(runner.target, "/stories/creator/") || collector.SourceKey() != "instagram:creator" {
		t.Fatalf("wrong shared runtime path: calls=%d operation=%s target=%s", runner.calls, runner.operation, runner.target)
	}
	if len(first.Posts) != 0 || first.Cursor == "" {
		t.Fatalf("first discovery must establish baseline: %+v", first)
	}
}

func TestSQLitePoolCollectorClaimSkipAndRiskClass(t *testing.T) {
	runner := &sqliteFixtureRunner{manifest: filepath.Join(t.TempDir(), "pool.json"), failure: store.ErrPlatformSessionDiscoveryClaimed}
	collector, err := NewCollector(Config{AccountID: "creator", TargetURL: "https://www.instagram.com/creator/", GalleryDLPath: "offline-gallery", PoolManifest: runner.manifest, PoolRunner: runner})
	if err != nil {
		t.Fatal(err)
	}
	result, err := collector.Fetch(context.Background(), collectors.CollectorState{})
	if err != nil || len(result.Posts) != 0 || result.Cursor == "" {
		t.Fatalf("duplicate discovery was not treated as a deferred skip: %+v %v", result, err)
	}
	runner.failure = &fixturePoolOutcome{code: "rate_limited"}
	collector, err = NewCollector(Config{AccountID: "creator", TargetURL: "https://www.instagram.com/creator/", GalleryDLPath: "offline-gallery", PoolManifest: runner.manifest, PoolRunner: runner})
	if err != nil {
		t.Fatal(err)
	}
	_, err = collector.Fetch(context.Background(), collectors.CollectorState{})
	var sourceError *collectors.CollectorError
	if !errors.As(err, &sourceError) || sourceError.StatusCode != 429 {
		t.Fatalf("rate limit classification lost: %v", err)
	}
}

type fixturePoolOutcome struct{ code string }

func (e *fixturePoolOutcome) Error() string       { return "safe fixture outcome" }
func (e *fixturePoolOutcome) PoolOutcome() string { return e.code }

// Compile-time enforcement of the existing EntryLister contract.
var _ socialfeed.EntryLister = sqlitePoolLister{}
