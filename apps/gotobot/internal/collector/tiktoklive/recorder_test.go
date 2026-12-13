package tiktoklive

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gotobot/internal/media/processrun"
)

func TestFFmpegRecorderBuildsSegmentAndMuxArguments(t *testing.T) {
	recorder := FFmpegRecorder{FFmpegPath: "C:\\tools\\ffmpeg.exe", SegmentDuration: 30 * time.Second}
	segmentArgs, err := recorder.segmentArgs(StreamInfo{StreamURL: "https://stream.invalid/signed"}, "C:\\media\\session\\segment-%05d.ts", 0)
	if err != nil {
		t.Fatalf("segmentArgs: %v", err)
	}
	if len(segmentArgs) == 0 || segmentArgs[len(segmentArgs)-1] != "C:\\media\\session\\segment-%05d.ts" {
		t.Fatalf("segment args = %#v", segmentArgs)
	}
	for _, arg := range segmentArgs {
		if arg == "https://stream.invalid/signed" {
			continue
		}
		if arg == "cmd.exe" || arg == "/c" {
			t.Fatal("recorder attempted shell execution")
		}
	}
	concatArgs := recorder.concatArgs("C:\\media\\session\\segments.txt", "C:\\media\\session\\recording.mp4")
	if len(concatArgs) == 0 || concatArgs[len(concatArgs)-1] != "C:\\media\\session\\recording.mp4" {
		t.Fatalf("concat args = %#v", concatArgs)
	}
}

func TestFFmpegRecorderRejectsNonHTTPStreamURL(t *testing.T) {
	recorder := FFmpegRecorder{FFmpegPath: "ffmpeg"}
	if _, err := recorder.Record(context.Background(), StreamInfo{StreamURL: "file:///secret"}, RecordingSession{Directory: "C:\\media\\session"}); err == nil {
		t.Fatal("non-HTTP stream URL accepted")
	}
}

var _ = processrun.Result{}

func TestFFmpegRecorderUnexpectedFailureWithSegmentsIsRetryable(t *testing.T) {
	root := t.TempDir()
	session := RecordingSession{Directory: root}
	calls := 0
	recorder := FFmpegRecorder{FFmpegPath: "ffmpeg", Runner: func(_ context.Context, _ processrun.Options, _ string, args ...string) (processrun.Result, error) {
		calls++
		pattern := args[len(args)-1]
		segment := strings.Replace(pattern, "%05d", "00000", 1)
		if err := os.WriteFile(segment, []byte("partial"), 0o600); err != nil {
			t.Fatalf("write segment: %v", err)
		}
		return processrun.Result{ExitCode: 1}, errors.New("network interruption")
	}}
	result, err := recorder.Record(context.Background(), StreamInfo{StreamURL: "https://stream.invalid/live.m3u8"}, session)
	if err == nil || len(result.Segments) != 1 || result.MP4Path != "" {
		t.Fatalf("unexpected interruption must remain retryable: result=%#v err=%v", result, err)
	}
	if calls != 1 {
		t.Fatalf("unexpected failure must not finalize partial media, calls=%d", calls)
	}
}

func TestFFmpegRecorderFinalizeRecoversExistingSegments(t *testing.T) {
	root := t.TempDir()
	segment := filepath.Join(root, "segment-00000.ts")
	if err := os.WriteFile(segment, []byte("segment"), 0o600); err != nil {
		t.Fatalf("write segment: %v", err)
	}
	calls := 0
	recorder := FFmpegRecorder{FFmpegPath: "ffmpeg", Runner: func(_ context.Context, _ processrun.Options, _ string, args ...string) (processrun.Result, error) {
		calls++
		output := args[len(args)-1]
		if err := os.WriteFile(output, []byte("mp4"), 0o600); err != nil {
			t.Fatalf("write output: %v", err)
		}
		return processrun.Result{ExitCode: 0}, nil
	}}
	result, err := recorder.Finalize(context.Background(), RecordingSession{Directory: root})
	if err != nil || len(result.Segments) != 1 || result.MP4Path == "" || calls != 1 {
		t.Fatalf("Finalize = %#v, calls=%d, err=%v", result, calls, err)
	}
}

func TestCollectSegmentsExpandsFFmpegSequencePatternSafely(t *testing.T) {
	root := t.TempDir()
	for name, body := range map[string]string{
		"segment-00000.ts":        "one",
		"segment-00001.ts":        "two",
		"segment-not-a-number.ts": "ignore",
		"other-00002.ts":          "ignore",
		"segment-00002.mp4":       "ignore",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "segment-00003.ts"), nil, 0o600); err != nil {
		t.Fatalf("write empty segment: %v", err)
	}
	paths, err := collectSegments(filepath.Join(root, "segment-%05d.ts"))
	if err != nil {
		t.Fatalf("collectSegments: %v", err)
	}
	if len(paths) != 2 || filepath.Base(paths[0]) != "segment-00000.ts" || filepath.Base(paths[1]) != "segment-00001.ts" {
		t.Fatalf("paths = %#v", paths)
	}
}
