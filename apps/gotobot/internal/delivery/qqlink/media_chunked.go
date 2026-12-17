package qqlink

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"gotobot/internal/scheduler"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"time"

	"gotobot/internal/media"
)

const (
	qqMaxChunkedUpload int64 = 200 * 1024 * 1024
	qqMD510MLimit      int64 = 10002432
	qqUploadAttempts         = 4 // initial attempt plus three retries
)

type chunkPart struct {
	Index int
	URL   string
	Size  int64
}

type uploadRetryConfig struct {
	delay   time.Duration
	timeout time.Duration
}

func uploadDuration(raw json.RawMessage) time.Duration {
	if len(raw) == 0 {
		return 0
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if d, err := time.ParseDuration(s); err == nil {
			return d
		}
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return time.Duration(n) * time.Second
		}
	}
	var n int64
	if json.Unmarshal(raw, &n) == nil {
		return time.Duration(n) * time.Second
	}
	return 0
}

func parseUploadRetryConfig(raw json.RawMessage) uploadRetryConfig {
	cfg := uploadRetryConfig{delay: time.Second}
	var values map[string]json.RawMessage
	if json.Unmarshal(raw, &values) == nil {
		if d := uploadDuration(values["retry_delay"]); d > 0 {
			cfg.delay = d
		}
		cfg.timeout = uploadDuration(values["retry_timeout"])
	}
	if cfg.delay < time.Second {
		cfg.delay = time.Second
	}
	return cfg
}

// chunkStageError keeps diagnostics useful without exposing presigned URLs,
// request bodies, or upstream response text in the QQ LINK journal.
func chunkStageError(stage string, err error) error {
	if err == nil {
		return nil
	}
	var rejected *RejectedError
	if errors.As(err, &rejected) {
		if rejected.Stage == "upload" || rejected.Stage == "" {
			return &RejectedError{Stage: "chunk " + stage, HTTP: rejected.HTTP, Code: rejected.Code, RetryAfter: rejected.RetryAfter}
		}
		return rejected
	}
	return &RejectedError{Stage: "chunk " + stage}
}

func rawStringOrInt(raw json.RawMessage) (int64, error) {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strconv.ParseInt(s, 10, 64)
	}
	var n int64
	if json.Unmarshal(raw, &n) == nil {
		return n, nil
	}
	return 0, errors.New("invalid upload integer")
}

func hashMedia(ctx context.Context, f *os.File, size int64) (md5Hex, sha1Hex, md510mHex string, err error) {
	m := md5.New()
	s := sha1.New()
	var n int64
	if n, err = media.CopyStream(ctx, io.MultiWriter(m, s), io.NewSectionReader(f, 0, size)); err != nil || n != size {
		if err == nil {
			err = io.ErrUnexpectedEOF
		}
		return "", "", "", err
	}
	prefix := size
	if prefix > qqMD510MLimit {
		prefix = qqMD510MLimit
	}
	m10 := md5.New()
	if n, err = media.CopyStream(ctx, m10, io.NewSectionReader(f, 0, prefix)); err != nil || n != prefix {
		if err == nil {
			err = io.ErrUnexpectedEOF
		}
		return "", "", "", err
	}
	return hex.EncodeToString(m.Sum(nil)), hex.EncodeToString(s.Sum(nil)), hex.EncodeToString(m10.Sum(nil)), nil
}

func parseChunkParts(raw json.RawMessage, defaultSize int64) ([]chunkPart, error) {
	var values []map[string]json.RawMessage
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	if err := json.Unmarshal(raw, &values); err != nil {
		return nil, errors.New("invalid upload parts")
	}
	parts := make([]chunkPart, 0, len(values))
	for _, value := range values {
		var index int
		if err := json.Unmarshal(value["index"], &index); err != nil || index < 0 {
			return nil, errors.New("invalid upload part index")
		}
		var partURL string
		if json.Unmarshal(value["presigned_url"], &partURL) != nil || partURL == "" {
			return nil, errors.New("upload part URL missing")
		}
		size := defaultSize
		if rawSize, ok := value["block_size"]; ok {
			var err error
			size, err = rawStringOrInt(rawSize)
			if err != nil {
				return nil, err
			}
		}
		if size <= 0 {
			return nil, errors.New("invalid upload part size")
		}
		parts = append(parts, chunkPart{Index: index, URL: partURL, Size: size})
	}
	sort.Slice(parts, func(i, j int) bool { return parts[i].Index < parts[j].Index })
	return parts, nil
}

func validateChunkParts(parts []chunkPart, total int64) error {
	var sum int64
	for i, part := range parts {
		expectedIndex := i
		if len(parts) > 0 && parts[0].Index == 1 {
			expectedIndex = i + 1
		}
		if part.Index != expectedIndex || part.Size <= 0 {
			return errors.New("upload parts are incomplete or overlapping")
		}
		if part.Size > total-sum {
			return errors.New("upload part sizes exceed file size")
		}
		sum += part.Size
	}
	if sum != total {
		return errors.New("upload part sizes do not cover file")
	}
	return nil
}

func (c *Client) putChunk(ctx context.Context, part chunkPart, f *os.File, offset int64, retry uploadRetryConfig) error {
	u, err := url.Parse(part.URL)
	if err != nil || u.Scheme != "https" {
		// Local httptest servers are allowed only when the QQ API base is also local.
		base, baseErr := url.Parse(c.base)
		if err != nil || baseErr != nil || base.Scheme != "http" || (base.Hostname() != "127.0.0.1" && base.Hostname() != "localhost") || u == nil || u.Scheme != "http" || (u.Hostname() != "127.0.0.1" && u.Hostname() != "localhost") {
			return errors.New("presigned upload URL must use HTTPS")
		}
	}
	for attempt := 0; attempt < qqUploadAttempts; attempt++ {
		reader := io.NewSectionReader(f, offset, part.Size)
		requestCtx := ctx
		cancel := func() {}
		if retry.timeout > 0 {
			requestCtx, cancel = context.WithTimeout(ctx, retry.timeout)
		}
		req, reqErr := http.NewRequestWithContext(requestCtx, http.MethodPut, part.URL, reader)
		if reqErr != nil {
			cancel()
			return errors.New("presigned upload request invalid")
		}
		req.ContentLength = part.Size
		resp, doErr := c.http.Do(req)
		cancel()
		wait := retry.delay
		if doErr == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
			_ = resp.Body.Close()
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				return nil
			}
			if resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != 408 && resp.StatusCode != 429 {
				return &RejectedError{Stage: "upload part", HTTP: resp.StatusCode}
			}
			if resp.StatusCode == http.StatusTooManyRequests {
				if seconds, parseErr := strconv.Atoi(resp.Header.Get("Retry-After")); parseErr == nil && time.Duration(seconds)*time.Second > wait {
					wait = time.Duration(seconds) * time.Second
				} else if when, parseErr := http.ParseTime(resp.Header.Get("Retry-After")); parseErr == nil && time.Until(when) > wait {
					wait = time.Until(when)
				}
			}
		} else if ctx.Err() != nil {
			return ctx.Err()
		}
		if attempt+1 < qqUploadAttempts {
			if backoff := retry.delay * time.Duration(1<<attempt); backoff > wait {
				wait = backoff
			}
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
	}
	return errors.New("QQ chunk upload result unknown")
}

// uploadChunked uploads a media file through QQ's prepare/part-finish/merge flow.
// It never asks QQ to publish the media as part of the upload.
func (c *Client) uploadChunked(ctx context.Context, o Operation, f *os.File, info os.FileInfo) (string, error) {
	if f == nil || info == nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > qqMaxChunkedUpload {
		return "", &RejectedError{Stage: "media size or type"}
	}
	name := filepath.Base(o.Path)
	if name == "." || name == "" || name == string(filepath.Separator) {
		name = "attachment.bin"
	}
	release, err := scheduler.Shared.Acquire(ctx, scheduler.TransferWeight)
	if err != nil {
		return "", err
	}
	defer release()
	md5Hex, sha1Hex, md510mHex, err := hashMedia(ctx, f, info.Size())
	if err != nil {
		return "", &RejectedError{Stage: "media read"}
	}
	prepareBody, _ := json.Marshal(map[string]any{
		"file_type": fileType(o.Type), "file_size": strconv.FormatInt(info.Size(), 10), "file_name": name,
		"md5": md5Hex, "sha1": sha1Hex, "md5_10m": md510mHex,
	})
	prepared, err := c.api(ctx, "upload", "/upload_prepare", bytes.NewReader(prepareBody), int64(len(prepareBody)))
	if err != nil {
		return "", chunkStageError("prepare", err)
	}
	var uploadID string
	if json.Unmarshal(prepared["upload_id"], &uploadID) != nil || uploadID == "" {
		return "", &RejectedError{Stage: "chunk prepare receipt"}
	}
	blockSize := int64(0)
	if raw := prepared["block_size"]; len(raw) != 0 {
		blockSize, err = rawStringOrInt(raw)
		if err != nil || blockSize <= 0 {
			return "", &RejectedError{Stage: "chunk prepare block size"}
		}
	}
	retry := parseUploadRetryConfig(prepared["upload_config"])
	parts, err := parseChunkParts(prepared["parts"], blockSize)
	if err != nil {
		return "", chunkStageError("prepare parts", err)
	}
	if err := validateChunkParts(parts, info.Size()); err != nil && len(parts) != 0 {
		return "", chunkStageError("prepare part sizes", err)
	}
	offset := int64(0)
	for _, part := range parts {
		if err := c.putChunk(ctx, part, f, offset, retry); err != nil {
			return "", chunkStageError("part", err)
		}
		partMD5, readErr := md5Section(ctx, f, offset, part.Size)
		if readErr != nil {
			return "", &RejectedError{Stage: "media read"}
		}
		finishBody, _ := json.Marshal(map[string]any{"upload_id": uploadID, "part_index": part.Index, "block_size": strconv.FormatInt(part.Size, 10), "md5": partMD5})
		if _, err := c.api(ctx, "upload", "/upload_part_finish", bytes.NewReader(finishBody), int64(len(finishBody))); err != nil {
			return "", chunkStageError("finish", err)
		}
		offset += part.Size
	}
	curInfo, statErr := f.Stat()
	if statErr != nil || !curInfo.Mode().IsRegular() || curInfo.Size() != info.Size() {
		return "", &RejectedError{Stage: "media size changed"}
	}
	mergeBody, _ := json.Marshal(map[string]any{"file_type": fileType(o.Type), "file_name": name, "upload_id": uploadID, "srv_send_msg": false})
	merged, err := c.api(ctx, "upload", "/files", bytes.NewReader(mergeBody), int64(len(mergeBody)))
	if err != nil {
		return "", chunkStageError("merge", err)
	}
	var fileInfo string
	_ = json.Unmarshal(merged["file_info"], &fileInfo)
	if fileInfo == "" {
		return "", &RejectedError{Stage: "chunk merge receipt"}
	}
	return fileInfo, nil
}

func md5Section(ctx context.Context, f *os.File, offset, size int64) (string, error) {
	h := md5.New()
	if n, err := media.CopyStream(ctx, h, io.NewSectionReader(f, offset, size)); err != nil {
		return "", err
	} else if n != size {
		return "", io.ErrUnexpectedEOF
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
