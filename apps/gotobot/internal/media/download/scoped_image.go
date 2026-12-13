package download

import (
	"context"
	"gotobot/internal/media"
)

func (d *Downloader) validateScopedImage(ctx context.Context, path, ext string) error {
	return media.ValidateScopedImage(ctx, path, ext, d.cfg.FFprobePath, d.cfg.FFmpegPath)
}
