package collectors

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"gotobot/internal/media"
)

type MediaDownloader struct {
	client   *http.Client
	maxBytes int64
}

func NewMediaDownloader(client *http.Client, maxBytes int64) *MediaDownloader {
	if client == nil {
		client = &http.Client{}
	}
	if maxBytes <= 0 || maxBytes == math.MaxInt64 {
		maxBytes = 4 << 30
	}
	return &MediaDownloader{client: client, maxBytes: maxBytes}
}

func (d *MediaDownloader) Download(ctx context.Context, rawURL, destination string) error {
	return d.DownloadWithHeaders(ctx, rawURL, destination, nil)
}

// DownloadWithHeaders atomically publishes one HTTP(S) artifact. Headers are
// intended for non-secret origin hints such as User-Agent/Referer; callers must
// not pass credentials that could be persisted elsewhere.
func (d *MediaDownloader) DownloadWithHeaders(ctx context.Context, rawURL, destination string, headers http.Header) error {
	if d == nil || d.client == nil {
		return errors.New("media downloader is not configured")
	}
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("media URL must be an absolute HTTP(S) URL")
	}
	destination = filepath.Clean(strings.TrimSpace(destination))
	if destination == "." || destination == "" || !filepath.IsAbs(destination) {
		return errors.New("media destination must be absolute")
	}
	if err := ensureNoSymlinkAncestors(filepath.Dir(destination)); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
		return fmt.Errorf("create media directory: %w", err)
	}
	if err := ensureNoSymlinkAncestors(filepath.Dir(destination)); err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return fmt.Errorf("build media request: %w", err)
	}
	for key, values := range headers {
		for _, value := range values {
			if strings.ContainsAny(key+value, "\r\n") {
				return errors.New("media request header is invalid")
			}
			req.Header.Add(key, value)
		}
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return fmt.Errorf("download media: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("download media: HTTP %d", resp.StatusCode)
	}

	tmp, err := os.CreateTemp(filepath.Dir(destination), ".media-*.part")
	if err != nil {
		return fmt.Errorf("create media temporary file: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("protect media temporary file: %w", err)
	}
	n, copyErr := media.CopyStream(ctx, tmp, io.LimitReader(resp.Body, d.maxBytes+1))
	closeErr := tmp.Close()
	if copyErr != nil {
		return fmt.Errorf("write media: %w", copyErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close media temporary file: %w", closeErr)
	}
	if n > d.maxBytes {
		return fmt.Errorf("media exceeds maximum size of %d bytes", d.maxBytes)
	}
	if info, err := os.Lstat(destination); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return errors.New("media destination is a symlink")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect media destination: %w", err)
	}
	if err := os.Rename(tmpName, destination); err != nil {
		return fmt.Errorf("publish media atomically: %w", err)
	}
	return nil
}
