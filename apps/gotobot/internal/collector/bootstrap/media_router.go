package bootstrap

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	core "gotobot/internal/collector"
	"gotobot/internal/collector/tiktok"
	instagrammedia "gotobot/internal/media/instagram"
)

type platformMediaDownloader struct {
	direct          *core.MediaDownloader
	tiktok          map[string]*tiktok.MediaDownloader
	instagramPublic map[string]*instagrammedia.Client
}

func newPlatformMediaDownloader(direct *core.MediaDownloader) *platformMediaDownloader {
	return &platformMediaDownloader{direct: direct, tiktok: map[string]*tiktok.MediaDownloader{}, instagramPublic: map[string]*instagrammedia.Client{}}
}

func newPublicInstagramClient(maxBytes int64) *instagrammedia.Client {
	return instagrammedia.NewClient("", maxBytes)
}

func (d *platformMediaDownloader) registerPublicInstagram(account string, c *instagrammedia.Client) {
	d.instagramPublic[publicInstagramAccountKey(account)] = c
}

func publicInstagramAccountKey(account string) string {
	return strings.ToLower(strings.TrimPrefix(strings.TrimSpace(account), "@"))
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
	if strings.EqualFold(post.Source.Platform, "instagram") {
		if c := d.instagramPublic[publicInstagramAccountKey(post.Source.Account)]; c != nil {
			info := instagrammedia.ClassifyTarget(post.URL)
			if post.Kind != "instagram_story" || info.Kind != instagrammedia.KindStoryItem ||
				post.Source.ContentID != info.StoryID || media.ID != info.StoryID || media.URL != post.URL ||
				post.URL != "https://www.instagram.com/stories/"+info.Username+"/"+info.StoryID+"/" {
				return errors.New("unverified public Instagram Story media reference")
			}
			if err := os.MkdirAll(filepath.Dir(destination), 0700); err != nil {
				return err
			}
			return c.DownloadPublicStoryTo(ctx, post.URL, destination)
		}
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
