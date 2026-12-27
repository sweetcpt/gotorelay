// Package media supervises bounded external media tools. Recording is separate
// from task routing: the caller must supply a durable sink before uploading.
package media

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"gotobot/internal/media/processrun"
)

const (
	defaultDiskReserve = int64(2) << 30
	defaultProbePeriod = 5 * time.Second
	streamlinkWeight   = 20
)

var (
	ErrLowDisk      = errors.New("insufficient disk space for recording")
	ErrDiskProbe    = errors.New("recording disk space could not be measured")
	ErrInvalidMedia = errors.New("recording output is not a stable nonempty regular file")
)

// CompletedRecording is a verified, still-owned local artifact. SHA256 is the
// hash of the full recorded file (not the Showroom live-session identifier).
// Task creators must persist the artifact and complete destination set in the
// same transaction before dispatch; acceptance is not a delivery receipt.
type CompletedRecording struct {
	OriginalPath, OriginalSHA256 string
	OriginalSize                 int64
	Site                         string
	Account                      string
	ContentID                    string
	Path                         string
	Size                         int64
	SHA256                       string
	DeleteAfterDelivery          bool
}

// RecordingSink is an integration boundary for a durable, idempotent SQLite
// task + artifact creation transaction. Implementations must not upload here.
type RecordingSink interface {
	AcceptRecording(context.Context, CompletedRecording) error
}

// RecordingJournal persists capture ownership before starting a process and
// stages a verified file before task submission. Submitted means accepted by
// the durable task ledger, not delivered to any remote target.
type RecordingJournalEntry struct {
	Recording CompletedRecording
	State     string
}

const (
	RecordingCapturing   = "capturing"
	RecordingReady       = "ready"
	RecordingSubmitted   = "submitted"
	RecordingInterrupted = "interrupted"
)

type RecordingJournal interface {
	GetRecording(context.Context, StreamlinkRequest) (RecordingJournalEntry, bool, error)
	ReserveRecording(context.Context, CompletedRecording) (bool, error)
	StageRecording(context.Context, CompletedRecording) error
	MarkRecordingSubmitted(context.Context, CompletedRecording) error
	InterruptRecording(context.Context, CompletedRecording) error
}

// Recorder is the small lifecycle boundary collectors depend on. Production
// can inject StreamlinkRecorder while offline tests use an in-memory fake.
type Recorder interface {
	Record(context.Context, StreamlinkRequest) (CompletedRecording, error)
}

type CommandRunner func(context.Context, processrun.Options, string, ...string) (processrun.Result, error)
type DiskProbe func(path string) (int64, error)

type StreamlinkRecorder struct {
	Executable string
	// YTDLPPath is used as a lightweight fallback when Executable (e.g. a
	// legacy venv streamlink binary) is missing or not on PATH.
	YTDLPPath string
	DataDir   string
	// OutputDir, when configured, is the same private root the task janitor
	// manages. Legacy layouts can use "temp" instead of the default "tmp".
	OutputDir        string
	Timeout          time.Duration
	DiskReserveBytes int64
	DiskProbeEvery   time.Duration
	ProbeDisk        DiskProbe
	Runner           CommandRunner
	Sink             RecordingSink
	Journal          RecordingJournal
}

type StreamlinkRequest struct {
	Site      string
	Account   string
	ContentID string
	URL       string
	Options   CaptureOptions
}

// Record writes <data-dir>/tmp/recording-*/recording.ts. Every failed or
// interrupted attempt retains its file for explicit recovery; the caller must
// never infer delivery or authorize cleanup from a successful command exit.
func (r StreamlinkRecorder) Record(ctx context.Context, req StreamlinkRequest) (result CompletedRecording, err error) {
	if ctx == nil {
		return CompletedRecording{}, errors.New("recording context is required")
	}
	if err := ctx.Err(); err != nil {
		return CompletedRecording{}, err
	}
	if (strings.TrimSpace(r.Executable) == "" && strings.TrimSpace(r.YTDLPPath) == "") || !filepath.IsAbs(r.DataDir) || r.Sink == nil {
		return CompletedRecording{}, errors.New("recording executable (or yt-dlp fallback), absolute data directory and durable sink are required")
	}
	if err := ValidateStreamlinkRequest(req); err != nil {
		return CompletedRecording{}, err
	}
	if r.Journal != nil {
		existing, found, lookupErr := r.Journal.GetRecording(ctx, req)
		if lookupErr != nil {
			return CompletedRecording{}, lookupErr
		}
		if found {
			switch existing.State {
			case RecordingSubmitted:
				return existing.Recording, nil
			case RecordingReady:
				// A crash after capture or a failed submit never records the
				// session again. Recheck the exact bytes before resuming.
				return existing.Recording, r.ResumeRecording(ctx, existing.Recording)
			default:
				return existing.Recording, errors.New("recording capture is active or interrupted; retained media requires explicit review")
			}
		}
	}
	args, err := req.captureArgs()
	if err != nil {
		return CompletedRecording{}, err
	}
	probe := r.ProbeDisk
	if probe == nil {
		probe = diskAvailable
	}
	reserve := r.DiskReserveBytes
	if reserve <= 0 {
		reserve = defaultDiskReserve
	}
	root := filepath.Join(r.DataDir, "tmp")
	if r.OutputDir != "" {
		if !filepath.IsAbs(r.OutputDir) {
			return CompletedRecording{}, errors.New("recording output directory must be absolute")
		}
		root = r.OutputDir
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return CompletedRecording{}, fmt.Errorf("prepare recording directory: %w", err)
	}
	if err := checkDisk(root, probe, reserve); err != nil {
		return CompletedRecording{}, err
	}
	dir, err := os.MkdirTemp(root, "recording-")
	if err != nil {
		return CompletedRecording{}, fmt.Errorf("reserve recording directory: %w", err)
	}
	stem := "recording"
	if req.Site == "showroom" {
		stem = ShowroomRecordingStem(req.Account, time.Now())
	}
	path := filepath.Join(dir, stem+".ts")
	result = CompletedRecording{Site: req.Site, Account: req.Account, ContentID: req.ContentID, Path: path, DeleteAfterDelivery: req.Options.DeleteAfterDelivery}
	if r.Journal != nil {
		reserved, reserveErr := r.Journal.ReserveRecording(ctx, result)
		if reserveErr != nil || !reserved {
			// This directory is new and empty; no media exists yet.
			_ = os.Remove(dir)
			if reserveErr != nil {
				return result, reserveErr
			}
			return result, errors.New("recording session already reserved")
		}
		defer func() {
			if err != nil {
				// A cancellation must not release ownership or silently turn
				// a partial capture into a fresh recording.
				cleanupCtx, done := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				defer done()
				err = errors.Join(err, r.Journal.InterruptRecording(cleanupCtx, result))
			}
		}()
	}
	commandCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	if r.Timeout > 0 {
		var deadlineCancel context.CancelFunc
		commandCtx, deadlineCancel = context.WithTimeout(commandCtx, r.Timeout)
		defer deadlineCancel()
	}
	period := r.DiskProbeEvery
	if period <= 0 {
		period = defaultProbePeriod
	}
	monitorDone := make(chan struct{})
	go func() {
		defer close(monitorDone)
		ticker := time.NewTicker(period)
		defer ticker.Stop()
		for {
			select {
			case <-commandCtx.Done():
				return
			case <-ticker.C:
				if err := checkDisk(dir, probe, reserve); err != nil {
					cancel(err)
					return
				}
			}
		}
	}()
	runner := r.Runner
	if runner == nil {
		runner = processrun.RunWithOptions
	}
	var output processrun.Result
	var runErr error
	if r.hasExecutable() {
		output, runErr = runner(commandCtx, processrun.Options{
			ResourceWeight: streamlinkWeight, MaxStdoutBytes: 4 * 1024, MaxStderrBytes: 32 * 1024,
		}, r.Executable, append([]string{"--output", path}, args...)...)
	} else if ytdlp := strings.TrimSpace(r.YTDLPPath); ytdlp != "" {
		ytArgs := []string{"--ignore-config", "--no-warnings", "--no-playlist", "--hls-use-mpegts", "-f", "best", "-o", path, "--", strings.TrimSpace(req.URL)}
		output, runErr = runner(commandCtx, processrun.Options{
			ResourceWeight: streamlinkWeight, MaxStdoutBytes: 4 * 1024, MaxStderrBytes: 32 * 1024,
		}, ytdlp, ytArgs...)
	} else {
		runErr = errors.New("streamlink executable not found and no yt-dlp fallback configured")
	}
	if runErr == nil && req.Options.RemuxToMP4 {
		runErr = checkDisk(dir, probe, reserve)
		if runErr == nil {
			var original fileDigest
			original, runErr = hashRecording(commandCtx, path)
			if runErr == nil {
				exe := req.Options.FFmpegPath
				if exe == "" {
					exe = "ffmpeg"
				}
				dest := filepath.Join(dir, stem+".mp4")
				_, remuxErr := runner(commandCtx, processrun.Options{ResourceWeight: 60, MaxStdoutBytes: 4096, MaxStderrBytes: 32768}, exe, LosslessRemuxArgs(path, dest)...)
				// Match the legacy TS fallback on a failed remux. Never delete the
				// original or publish partial output after cancellation or low disk.
				if remuxErr == nil {
					result.OriginalPath, result.OriginalSize, result.OriginalSHA256 = path, original.Size, original.SHA256
					result.Path = dest
				}
			}
		}
	}
	commandCause := context.Cause(commandCtx)
	cancel(nil)
	<-monitorDone
	if commandCause != nil {
		return result, commandCause
	}
	if runErr != nil {
		if output.ExitCode > 0 {
			reason := captureExitReason(output.Stderr + " " + output.Stdout)
			media := "absent"
			if fi, statErr := os.Lstat(path); statErr == nil && fi.Mode().IsRegular() && fi.Size() > 0 {
				result.Size = fi.Size()
				media = probePartialCapture(ctx, runner, path)
			}
			return result, fmt.Errorf("%w: exit=%d reason=%s media=%s bytes=%d; review required", ErrCaptureInterrupted, output.ExitCode, reason, media, result.Size)
		}
		return result, fmt.Errorf("streamlink recording failed: %w", runErr)
	}
	if err := checkDisk(dir, probe, reserve); err != nil {
		return result, err
	}
	info, err := hashRecording(ctx, result.Path)
	if err != nil {
		return result, err
	}
	result.Size, result.SHA256 = info.Size, info.SHA256
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if r.Journal != nil {
		if err := r.Journal.StageRecording(ctx, result); err != nil {
			return result, fmt.Errorf("stage completed recording: %w", err)
		}
	}
	return result, r.submitRecording(ctx, result)
}

var ErrCaptureInterrupted = errors.New("recording interrupted")

// Classify bounded tool output without logging private URLs or headers.
func captureExitReason(raw string) string {
	s := strings.ToLower(raw)
	switch {
	case strings.Contains(s, "timed out"), strings.Contains(s, "timeout"):
		return "timeout"
	case strings.Contains(s, "no playable streams"), strings.Contains(s, "no streams found"):
		return "no_streams"
	case strings.Contains(s, "no space left"):
		return "disk_full"
	case strings.Contains(s, "connection reset"), strings.Contains(s, "broken pipe"):
		return "connection_lost"
	case strings.Contains(s, "403 forbidden"):
		return "denied"
	}
	return "unknown"
}

// Stream presence is evidence for review, never proof of completion.
func probePartialCapture(ctx context.Context, runner CommandRunner, path string) string {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	res, err := runner(ctx, processrun.Options{ResourceWeight: 10, MaxStdoutBytes: 1024, MaxStderrBytes: 1024}, "ffprobe", "-v", "error", "-protocol_whitelist", "file", "-f", "mpegts", "-show_entries", "stream=codec_type", "-of", "csv=p=0", path)
	if err != nil {
		return "unverified"
	}
	audio, video := false, false
	for _, kind := range strings.Fields(res.Stdout) {
		switch kind {
		case "audio":
			audio = true
		case "video":
			video = true
		}
	}
	if audio && video {
		return "audio_video"
	}
	if video {
		return "video_only"
	}
	if audio {
		return "audio_only"
	}
	return "unverified"
}

// ResumeRecording verifies the staged artifact before submitting it again.
func (r StreamlinkRecorder) ResumeRecording(ctx context.Context, recording CompletedRecording) error {
	info, err := hashRecording(ctx, recording.Path)
	if err != nil {
		return err
	}
	if info.Size != recording.Size || info.SHA256 != recording.SHA256 {
		return ErrInvalidMedia
	}
	if recording.OriginalPath != "" {
		original, err := hashRecording(ctx, recording.OriginalPath)
		if err != nil || original.Size != recording.OriginalSize || original.SHA256 != recording.OriginalSHA256 {
			return ErrInvalidMedia
		}
	}
	return r.submitRecording(ctx, recording)
}

func (r StreamlinkRecorder) submitRecording(ctx context.Context, result CompletedRecording) error {
	if err := r.Sink.AcceptRecording(ctx, result); err != nil {
		return fmt.Errorf("persist completed recording: %w", err)
	}
	if r.Journal != nil {
		return r.Journal.MarkRecordingSubmitted(ctx, result)
	}
	return nil
}

// ValidateStreamlinkRequest rejects malformed or credential-bearing source
// locators before a collector launches a background recording goroutine.
func ValidateStreamlinkRequest(req StreamlinkRequest) error {
	if !validIdentifier(req.Site) || !validIdentifier(req.Account) || !validIdentifier(req.ContentID) {
		return errors.New("recording source identity is required")
	}
	u, err := url.Parse(strings.TrimSpace(req.URL))
	if err != nil || u.Hostname() == "" || u.User != nil {
		return errors.New("recording URL must have a host and no embedded credentials")
	}
	switch u.Scheme {
	case "https", "http":
	case "hls", "hlsvariant", "dash":
		if req.Site != "streamlink" {
			return errors.New("unsupported recording protocol")
		}
	default:
		return errors.New("unsupported recording protocol")
	}
	return nil
}

func (r StreamlinkRecorder) hasExecutable() bool {
	exe := strings.TrimSpace(r.Executable)
	if exe == "" {
		return false
	}
	if r.Runner != nil {
		return true
	}
	if filepath.IsAbs(exe) {
		info, err := os.Stat(exe)
		return err == nil && !info.IsDir()
	}
	_, err := exec.LookPath(exe)
	return err == nil
}

func validIdentifier(s string) bool {
	return strings.TrimSpace(s) != "" && strings.TrimSpace(s) == s && len(s) <= 255
}

func checkDisk(path string, probe DiskProbe, reserve int64) error {
	free, err := probe(path)
	if err != nil || free < 0 {
		return ErrDiskProbe
	}
	if free < reserve {
		return ErrLowDisk
	}
	return nil
}

type fileDigest struct {
	Size   int64
	SHA256 string
}

func hashRecording(ctx context.Context, path string) (fileDigest, error) {
	initial, err := os.Lstat(path)
	if err != nil || !initial.Mode().IsRegular() {
		return fileDigest{}, ErrInvalidMedia
	}
	f, err := os.Open(path)
	if err != nil {
		return fileDigest{}, fmt.Errorf("open recorded media: %w", err)
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil || !os.SameFile(initial, before) || !before.Mode().IsRegular() || before.Size() <= 0 {
		return fileDigest{}, ErrInvalidMedia
	}
	h := sha256.New()
	total, err := CopyStream(ctx, h, f)
	if err != nil {
		return fileDigest{}, fmt.Errorf("read recorded media: %w", err)
	}
	after, err := os.Lstat(path)
	if err != nil || !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) || before.Size() != after.Size() || before.Size() != total {
		return fileDigest{}, ErrInvalidMedia
	}
	return fileDigest{Size: total, SHA256: hex.EncodeToString(h.Sum(nil))}, nil
}

// VerifyRecordingFile compares the delivery input to the frozen capture.
// Never replace the expected digest with one taken at upload time.
func VerifyRecordingFile(ctx context.Context, path string, size int64, sha string) error {
	info, err := hashRecording(ctx, path)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil || info.Size != size || info.SHA256 != sha {
		return ErrInvalidMedia
	}
	return nil
}
