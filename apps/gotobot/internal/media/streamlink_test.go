package media

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gotobot/internal/media/processrun"
)

type recordingSink struct {
	mu      sync.Mutex
	records []CompletedRecording
	err     error
}

func (s *recordingSink) AcceptRecording(_ context.Context, record CompletedRecording) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	s.records = append(s.records, record)
	return nil
}

func (s *recordingSink) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.records)
}

func fixtureRecorder(t *testing.T, sink *recordingSink) StreamlinkRecorder {
	t.Helper()
	return StreamlinkRecorder{
		Executable: "streamlink", DataDir: t.TempDir(), Sink: sink,
		ProbeDisk:      func(string) (int64, error) { return 10 << 30, nil },
		DiskProbeEvery: time.Millisecond,
	}
}

func fixtureRequest() StreamlinkRequest {
	return StreamlinkRequest{Site: "showroom", Account: "fixture-room", ContentID: "fixture-live", URL: "https://example.org/live"}
}

func TestStreamlinkRecordsAndPersistsVerifiedMedia(t *testing.T) {
	sink := &recordingSink{}
	recorder := fixtureRecorder(t, sink)
	const content = "pretend transport-stream payload"
	recorder.Runner = func(ctx context.Context, opts processrun.Options, name string, args ...string) (processrun.Result, error) {
		if name != "streamlink" || opts.ResourceWeight != 20 || len(args) != 5 || args[0] != "--output" || args[2] != "--no-config" || args[3] != fixtureRequest().URL || args[4] != "best" {
			t.Fatalf("unexpected Streamlink invocation %q %#v %+v", name, args, opts)
		}
		if err := os.WriteFile(args[1], []byte(content), 0o600); err != nil {
			return processrun.Result{}, err
		}
		return processrun.Result{}, nil
	}
	record, err := recorder.Record(context.Background(), fixtureRequest())
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(content))
	if record.Size != int64(len(content)) || record.SHA256 != hex.EncodeToString(sum[:]) || sink.count() != 1 || !strings.HasPrefix(record.Path, filepath.Join(recorder.DataDir, "tmp", "recording-")) {
		t.Fatalf("unexpected completed recording %+v", record)
	}
}

func TestStreamlinkFailedExitNeverPersistsAndKeepsPartial(t *testing.T) {
	sink := &recordingSink{}
	recorder := fixtureRecorder(t, sink)
	recorder.Runner = func(_ context.Context, _ processrun.Options, name string, args ...string) (processrun.Result, error) {
		if name == "ffprobe" {
			return processrun.Result{}, errors.New("probe unavailable")
		}
		if err := os.WriteFile(args[1], []byte("partial"), 0o600); err != nil {
			t.Fatal(err)
		}
		return processrun.Result{ExitCode: 1}, errors.New("upstream disconnected")
	}
	record, err := recorder.Record(context.Background(), fixtureRequest())
	if err == nil || sink.count() != 0 {
		t.Fatalf("failure was treated as complete: %+v, %v", record, err)
	}
	if _, err := os.Stat(record.Path); err != nil {
		t.Fatalf("partial recording was not retained: %v", err)
	}
}

func TestStreamlinkCancellationStopsRunnerAndRetainsPartial(t *testing.T) {
	sink := &recordingSink{}
	recorder := fixtureRecorder(t, sink)
	ctx, cancel := context.WithCancel(context.Background())
	recorder.Runner = func(ctx context.Context, _ processrun.Options, _ string, args ...string) (processrun.Result, error) {
		if err := os.WriteFile(args[1], []byte("partial"), 0o600); err != nil {
			t.Fatal(err)
		}
		cancel()
		<-ctx.Done()
		return processrun.Result{}, ctx.Err()
	}
	record, err := recorder.Record(ctx, fixtureRequest())
	if !errors.Is(err, context.Canceled) || sink.count() != 0 {
		t.Fatalf("cancellation result %+v %v", record, err)
	}
	if _, err := os.Stat(record.Path); err != nil {
		t.Fatalf("partial recording lost: %v", err)
	}
}

func TestStreamlinkHardDeadline(t *testing.T) {
	sink := &recordingSink{}
	recorder := fixtureRecorder(t, sink)
	recorder.Timeout = 20 * time.Millisecond
	recorder.Runner = func(ctx context.Context, _ processrun.Options, _ string, _ ...string) (processrun.Result, error) {
		<-ctx.Done()
		return processrun.Result{}, ctx.Err()
	}
	_, err := recorder.Record(context.Background(), fixtureRequest())
	if !errors.Is(err, context.DeadlineExceeded) || sink.count() != 0 {
		t.Fatalf("timeout unexpectedly accepted: %v", err)
	}
}

func TestStreamlinkDiskGuardBeforeAndDuringRecord(t *testing.T) {
	sink := &recordingSink{}
	recorder := fixtureRecorder(t, sink)
	recorder.ProbeDisk = func(string) (int64, error) { return 10, nil }
	called := false
	recorder.Runner = func(context.Context, processrun.Options, string, ...string) (processrun.Result, error) {
		called = true
		return processrun.Result{}, nil
	}
	if _, err := recorder.Record(context.Background(), fixtureRequest()); !errors.Is(err, ErrLowDisk) || called {
		t.Fatalf("low disk admission allowed: %v", err)
	}
	checks := 0
	recorder.ProbeDisk = func(string) (int64, error) {
		checks++
		if checks == 1 {
			return 10 << 30, nil
		}
		return 1, nil
	}
	recorder.Runner = func(ctx context.Context, _ processrun.Options, _ string, args ...string) (processrun.Result, error) {
		if err := os.WriteFile(args[1], []byte("partial"), 0o600); err != nil {
			t.Fatal(err)
		}
		<-ctx.Done()
		return processrun.Result{}, ctx.Err()
	}
	record, err := recorder.Record(context.Background(), fixtureRequest())
	if !errors.Is(err, ErrLowDisk) || sink.count() != 0 {
		t.Fatalf("running low disk not stopped: %v", err)
	}
	if _, err := os.Stat(record.Path); err != nil {
		t.Fatalf("recording was not preserved: %v", err)
	}
}

func TestStreamlinkRefusesEmptyOutputAndPersistenceError(t *testing.T) {
	sink := &recordingSink{}
	recorder := fixtureRecorder(t, sink)
	recorder.Runner = func(context.Context, processrun.Options, string, ...string) (processrun.Result, error) {
		return processrun.Result{}, nil
	}
	if _, err := recorder.Record(context.Background(), fixtureRequest()); err == nil || sink.count() != 0 {
		t.Fatalf("empty output was accepted: %v", err)
	}
	sink.err = errors.New("sqlite unavailable")
	recorder.Runner = func(_ context.Context, _ processrun.Options, _ string, args ...string) (processrun.Result, error) {
		return processrun.Result{}, os.WriteFile(args[1], []byte("valid"), 0o600)
	}
	record, err := recorder.Record(context.Background(), fixtureRequest())
	if err == nil || !strings.Contains(err.Error(), "persist") || sink.count() != 0 {
		t.Fatalf("sink failure was accepted: %v", err)
	}
	if _, err := os.Stat(record.Path); err != nil {
		t.Fatalf("uncommitted artifact must stay: %v", err)
	}
}

func TestGenericCaptureProfileAndOptions(t *testing.T) {
	req := fixtureRequest()
	req.Site = "streamlink"
	req.URL = "https://live.nicovideo.jp/watch/lv1"
	dir := t.TempDir()
	path := filepath.Join(dir, "private.conf")
	if err := os.WriteFile(path, []byte("fixture-only"), 0600); err != nil {
		t.Fatal(err)
	}
	req.Options = CaptureOptions{Quality: "720p", AuthProfile: "private", ProfileDir: dir, RetryOpenAttempts: 3, RetryStreamsSeconds: 15, NiconicoTimeshiftOffset: "1h30m"}
	args, err := req.captureArgs()
	if err != nil || strings.Join(args, " ") != "--config "+path+" --retry-streams 15 --retry-max 0 --retry-open 3 --niconico-timeshift-offset 1h30m "+req.URL+" 720p" {
		t.Fatalf("unexpected args %q %v", args, err)
	}
	req.URL = "https://nicovideo.jp.example.org/live"
	args, err = req.captureArgs()
	if err != nil || strings.Contains(strings.Join(args, " "), "timeshift") {
		t.Fatal("offset escaped origin")
	}
	for _, o := range []CaptureOptions{{Quality: "--player"}, {AuthProfile: "../private", ProfileDir: dir}, {AuthProfile: "missing", ProfileDir: dir}, {RetryOpenAttempts: -1}, {NiconicoTimeshiftOffset: "--config"}} {
		req.Options = o
		if _, err := req.captureArgs(); err == nil {
			t.Fatal("unsafe option accepted")
		}
	}
}

func TestInterruptedCaptureEvidence(t *testing.T) {
	sink := &recordingSink{}
	r := fixtureRecorder(t, sink)
	r.Runner = func(_ context.Context, _ processrun.Options, name string, args ...string) (processrun.Result, error) {
		if name == "ffprobe" {
			return processrun.Result{Stdout: "video\naudio\n"}, nil
		}
		if err := os.WriteFile(args[1], []byte("partial"), 0600); err != nil {
			t.Fatal(err)
		}
		return processrun.Result{ExitCode: 1, Stderr: "private fixture: read timed out"}, errors.New("exit status 1")
	}
	rec, err := r.Record(t.Context(), fixtureRequest())
	if err == nil || !strings.Contains(err.Error(), "reason=timeout") || !strings.Contains(err.Error(), "media=audio_video") || strings.Contains(err.Error(), "private fixture") || rec.Size != 7 || sink.count() != 0 {
		t.Fatalf("unexpected result: %v size=%d", err, rec.Size)
	}
}
