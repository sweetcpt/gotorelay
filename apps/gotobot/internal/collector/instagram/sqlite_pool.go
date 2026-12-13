package instagram

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"gotobot/internal/collector"
	"gotobot/internal/collector/socialfeed"
	"gotobot/internal/store"
)

type sqlitePoolLister struct {
	runner                    InstagramPoolRunner
	source, stream, galleryDL string
	interval, low, high       time.Duration
}

func (l sqlitePoolLister) List(ctx context.Context, target string, limit int) ([]socialfeed.Entry, error) {
	if l.runner == nil || l.galleryDL == "" {
		return nil, errors.New("Instagram SQLite runner unavailable")
	}
	args, err := socialfeed.BuildGalleryDLArgs("instagram", target, "", limit)
	if err != nil {
		return nil, err
	}
	include := "posts,reels"
	if l.stream == StreamStories {
		include = "stories"
	}
	for i := range args {
		if strings.HasPrefix(args[i], "extractor.instagram.include=") {
			args[i] = "extractor.instagram.include=" + include
		}
		if strings.HasPrefix(args[i], "sleep-request=") {
			args[i] = fmt.Sprintf("sleep-request=%g-%g", l.low.Seconds(), l.high.Seconds())
		}
	}
	source := strings.ToLower(strings.TrimSpace(l.source))
	operation := "discover:" + source + ":" + l.stream
	raw, err := l.runner.RunInstagram(ctx, source, operation, l.interval, l.galleryDL, args...)
	if errors.Is(err, store.ErrPlatformSessionDiscoveryClaimed) {
		return nil, socialfeed.ErrInstagramDiscoveryAlreadyClaimed
	}
	if err != nil {
		var outcome interface{ PoolOutcome() string }
		if errors.As(err, &outcome) {
			status := 0
			switch outcome.PoolOutcome() {
			case "rate_limited":
				status = 429
			case "auth_expired":
				status = 401
			case "access_denied", "challenge":
				status = 403
			}
			if status != 0 {
				return nil, &collectors.CollectorError{StatusCode: status, Err: errors.New("instagram_story_pool_" + outcome.PoolOutcome())}
			}
		}
		return nil, errors.New("instagram_story_pool_discovery_failed")
	}
	return socialfeed.ParseInstagramGalleryOutput(raw, limit)
}
