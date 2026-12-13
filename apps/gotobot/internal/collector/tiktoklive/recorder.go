package tiktoklive

import (
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"gotobot/internal/media/processrun"
	"gotobot/internal/store/state"
)

type CommandRunner func(context.Context, processrun.Options, string, ...string) (processrun.Result, error)

// FFmpegRecorder writes transport-stream segments first. A separately
// finalized MP4 is produced only after the segment process stops, so an
// interrupted process leaves recoverable media instead of a broken container.
type FFmpegRecorder struct {
	FFmpegPath      string
	SegmentDuration time.Duration
	Timeout         time.Duration
	FinalizeTimeout time.Duration
	Runner          CommandRunner
}

func (r FFmpegRecorder) Record(ctx context.Context, info StreamInfo, session RecordingSession) (RecordingResult, error) {
	if strings.TrimSpace(r.FFmpegPath) == "" {
		return RecordingResult{}, errors.New("ffmpeg path is required")
	}
	if !isHTTPStreamURL(info.StreamURL) {
		return RecordingResult{}, errors.New("TikTok Live stream URL must be HTTP(S)")
	}
	if !filepath.IsAbs(session.Directory) {
		return RecordingResult{}, errors.New("TikTok Live session directory must be absolute")
	}
	if err := os.MkdirAll(session.Directory, 0o700); err != nil {
		return RecordingResult{}, errors.New("create TikTok Live recording directory")
	}
	pattern := filepath.Join(session.Directory, "segment-%05d.ts")
	existingSegments, err := collectSegments(pattern)
	if err != nil {
		return RecordingResult{}, err
	}
	args, err := r.segmentArgs(info, pattern, len(existingSegments))
	if err != nil {
		return RecordingResult{}, err
	}
	commandCtx := ctx
	var cancel context.CancelFunc
	if r.Timeout > 0 {
		commandCtx, cancel = context.WithTimeout(ctx, r.Timeout)
		defer cancel()
	}
	runner := r.Runner
	if runner == nil {
		runner = processrun.RunWithOptions
	}
	_, runErr := runner(commandCtx, processrun.Options{MaxStdoutBytes: 4 * 1024, MaxStderrBytes: 32 * 1024}, r.FFmpegPath, args...)
	segments, err := collectSegments(pattern)
	if err != nil {
		return RecordingResult{}, err
	}
	if runErr != nil {
		if len(segments) == 0 {
			return RecordingResult{}, errors.New("TikTok Live segment recording failed")
		}
		// An unexpected ffmpeg failure while the session context is still live
		// is retryable. Do not finalize a partial recording as if the stream had
		// ended; the next poll can reopen the same session and append segments.
		if ctx.Err() == nil && commandCtx.Err() == nil {
			return RecordingResult{Segments: segments}, errors.New("TikTok Live segment recording interrupted unexpectedly")
		}
	}
	return r.Finalize(context.Background(), session)
}

// Finalize turns already-managed TS segments into the final MP4 without a
// stream URL. It is used both after an intentional stop and to recover a
// persisted recording session after a process restart.
func (r FFmpegRecorder) Finalize(ctx context.Context, session RecordingSession) (RecordingResult, error) {
	if strings.TrimSpace(r.FFmpegPath) == "" {
		return RecordingResult{}, errors.New("ffmpeg path is required")
	}
	if !filepath.IsAbs(session.Directory) {
		return RecordingResult{}, errors.New("TikTok Live session directory must be absolute")
	}
	pattern := filepath.Join(session.Directory, "segment-%05d.ts")
	segments, err := collectSegments(pattern)
	if err != nil {
		return RecordingResult{}, err
	}
	if len(segments) == 0 {
		return RecordingResult{}, errors.New("TikTok Live recording produced no segments")
	}
	listPath := filepath.Join(session.Directory, "segments.txt")
	if err := writeConcatList(listPath, segments); err != nil {
		return RecordingResult{}, err
	}
	outputPath := filepath.Join(session.Directory, "recording.mp4")
	if info, err := os.Stat(outputPath); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
		return RecordingResult{Segments: segments, MP4Path: outputPath}, nil
	}
	if err := os.Remove(outputPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return RecordingResult{Segments: segments}, errors.New("remove incomplete TikTok Live MP4")
	}
	runner := r.Runner
	if runner == nil {
		runner = processrun.RunWithOptions
	}
	finalCtx := ctx
	if finalCtx == nil || finalCtx.Err() != nil {
		finalCtx = context.Background()
	}
	finalizeTimeout := r.FinalizeTimeout
	if finalizeTimeout <= 0 {
		finalizeTimeout = 10 * time.Minute
	}
	var cancel context.CancelFunc
	finalCtx, cancel = context.WithTimeout(finalCtx, finalizeTimeout)
	defer cancel()
	if _, err := runner(finalCtx, processrun.Options{MaxStdoutBytes: 4 * 1024, MaxStderrBytes: 32 * 1024}, r.FFmpegPath, r.concatArgs(listPath, outputPath)...); err != nil {
		return RecordingResult{Segments: segments}, errors.New("TikTok Live MP4 finalization failed")
	}
	if info, err := os.Stat(outputPath); err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return RecordingResult{Segments: segments}, errors.New("TikTok Live MP4 output is unavailable")
	}
	return RecordingResult{Segments: segments, MP4Path: outputPath}, nil
}

func (r FFmpegRecorder) segmentArgs(info StreamInfo, pattern string, startNumber int) ([]string, error) {
	if !isHTTPStreamURL(info.StreamURL) {
		return nil, errors.New("TikTok Live stream URL must be HTTP(S)")
	}
	duration := r.SegmentDuration
	if duration <= 0 {
		duration = 10 * time.Minute
	}
	return []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-reconnect", "1", "-reconnect_streamed", "1", "-reconnect_delay_max", "10", "-i", info.StreamURL, "-c", "copy", "-f", "segment", "-segment_time", strconv.FormatInt(int64(duration/time.Second), 10), "-segment_start_number", strconv.Itoa(startNumber), "-reset_timestamps", "1", pattern}, nil
}

func (r FFmpegRecorder) concatArgs(listPath, outputPath string) []string {
	return []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-y", "-f", "concat", "-safe", "0", "-i", listPath, "-c", "copy", outputPath}
}

func collectSegments(pattern string) ([]string, error) {
	dir := filepath.Dir(pattern)
	base := filepath.Base(pattern)
	marker := "%05d"
	index := strings.Index(base, marker)
	if index < 0 {
		return nil, errors.New("invalid TikTok Live segment pattern")
	}
	prefix := base[:index]
	suffix := base[index+len(marker):]
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, errors.New("scan TikTok Live segments")
	}
	result := make([]string, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, suffix) {
			continue
		}
		number := strings.TrimSuffix(strings.TrimPrefix(name, prefix), suffix)
		if number == "" || !allDecimalDigits(number) {
			continue
		}
		path := filepath.Join(dir, name)
		info, err := os.Lstat(path)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Size() <= 0 {
			continue
		}
		result = append(result, path)
	}
	sort.Strings(result)
	return result, nil
}

func allDecimalDigits(value string) bool {
	for _, char := range value {
		if char < '0' || char > '9' {
			return false
		}
	}
	return value != ""
}

func writeConcatList(path string, segments []string) error {
	var builder strings.Builder
	for _, segment := range segments {
		value := strings.ReplaceAll(filepath.ToSlash(segment), "'", "'\\''")
		builder.WriteString("file '")
		builder.WriteString(value)
		builder.WriteString("'\n")
	}
	if err := state.AtomicWriteFile(path, []byte(builder.String()), 0o600); err != nil {
		return errors.New("write TikTok Live concat list")
	}
	return nil
}

func isHTTPStreamURL(raw string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && parsed.Host != "" && (parsed.Scheme == "http" || parsed.Scheme == "https")
}
