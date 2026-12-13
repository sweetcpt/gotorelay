package bootstrap

import (
	"context"
	"errors"
	"strings"

	core "gotobot/internal/collector"
	"gotobot/internal/collector/tiktok"
)

type platformMediaDownloader struct {
	direct *core.MediaDownloader
	tiktok map[string]*tiktok.MediaDownloader
}

func newPlatformMediaDownloader(direct *core.MediaDownloader) *platformMediaDownloader {
	return &platformMediaDownloader{direct: direct, tiktok: map[string]*tiktok.MediaDownloader{}}
}

func (d *platformMediaDownloader) registerTikTok(sourceKey string, downloader *tiktok.MediaDownloader) {
	if d == nil || downloader == nil {
		return
	}
	d.tiktok[strings.ToLower(strings.TrimSpace(sourceKey))] = downloader
}

func (d *platformMediaDownloader) DownloadPostMedia(ctx context.Context, post core.CollectedPost, media core.MediaCandidate, destination string) error {
	if d == nil || d.direct == nil {
		return errors.New("platform media downloader is not configured")
	}
	if strings.EqualFold(post.Source.Platform, "tiktok") && isTikTokVideoCandidate(media) {
		key := "tiktok:" + strings.ToLower(strings.TrimPrefix(strings.TrimSpace(post.Source.Account), "@"))
		if downloader := d.tiktok[key]; downloader != nil {
			return downloader.Download(ctx, post.URL, destination)
		}
		return errors.New("TikTok HD media downloader is not configured for source")
	}
	if strings.TrimSpace(media.URL) == "" {
		return errors.New("media candidate is unavailable")
	}
	return d.direct.Download(ctx, media.URL, destination)
}

func isTikTokVideoCandidate(media core.MediaCandidate) bool {
	typeName := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(media.Type), "."))
	switch typeName {
	case "jpg", "jpeg", "png", "webp", "gif", "avif", "thumbnail":
		return false
	default:
		return true
	}
}
