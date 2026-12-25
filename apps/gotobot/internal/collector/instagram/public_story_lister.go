package instagram

import (
	"context"
	"errors"
	"time"

	"gotobot/internal/collector"
	"gotobot/internal/collector/socialfeed"
	instagrammedia "gotobot/internal/media/instagram"
)

type publicStoryLister struct{ client *instagrammedia.Client }

func (l publicStoryLister) List(ctx context.Context, target string, limit int) ([]socialfeed.Entry, error) {
	info := instagrammedia.ClassifyTarget(target)
	if l.client == nil || info.Kind != instagrammedia.KindStoryFull {
		return nil, errors.New("expected a public Instagram Stories URL")
	}
	stories, err := l.client.ListPublicStories(ctx, info.Username, limit)
	if errors.Is(err, instagrammedia.ErrPublicStoryRateLimited) {
		return nil, &collectors.CollectorError{StatusCode: 429, Err: instagrammedia.ErrPublicStoryRateLimited}
	}
	if err != nil {
		return nil, err
	}
	out := make([]socialfeed.Entry, 0, len(stories))
	for _, item := range stories {
		format := "jpg"
		if item.IsVideo {
			format = "mp4"
		}
		var publishedAt time.Time
		if item.TakenAt > 0 {
			publishedAt = time.Unix(item.TakenAt, 0).UTC()
		}
		out = append(out, socialfeed.Entry{ID: item.Code, Kind: "instagram_story", WebpageURL: item.URL,
			PublishedAt: publishedAt,
			Media:       []socialfeed.EntryMedia{{ID: item.Code, Type: format, URL: item.URL}}})
	}
	return out, nil
}
