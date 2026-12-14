package media

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestStreamlinkCancellationTerminatesChildProcessGroup(t *testing.T) {
	sink := &recordingSink{}
	recorder := fixtureRecorder(t, sink)
	wrapper := filepath.Join(recorder.DataDir, "streamlink-fixture")
	script := `#!/bin/sh
printf partial > "$2"
sleep 120 &
child=$!
printf '%s
' "$child" > "$2.pid"
wait "$child"
`
	if err := os.WriteFile(wrapper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	recorder.Executable = wrapper

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	type outcome struct {
		recording CompletedRecording
		err       error
	}
	done := make(chan outcome, 1)
	go func() {
		recording, err := recorder.Record(ctx, fixtureRequest())
		done <- outcome{recording, err}
	}()

	var child string
	for child == "" && ctx.Err() == nil {
		err := filepath.WalkDir(recorder.DataDir, func(path string, entry os.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".pid") {
				return err
			}
			raw, err := os.ReadFile(path)
			child = strings.TrimSpace(string(raw))
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		if child == "" {
			time.Sleep(10 * time.Millisecond)
		}
	}
	cancel()
	result := <-done
	if child == "" || !errors.Is(result.err, context.Canceled) || sink.count() != 0 {
		t.Fatalf("child=%q recording error=%v submissions=%d", child, result.err, sink.count())
	}
	if raw, err := os.ReadFile(result.recording.Path); err != nil || string(raw) != "partial" {
		t.Fatalf("partial capture was not preserved: %q, %v", raw, err)
	}

	// A zombie is already dead and may be reaped asynchronously by Linux.
	stat := filepath.Join("/proc", child, "stat")
	for deadline := time.Now().Add(time.Second); time.Now().Before(deadline); {
		raw, err := os.ReadFile(stat)
		// Linux can return ESRCH rather than ENOENT when a process exits
		// during the /proc lookup. Both mean this child no longer exists.
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		if _, state, ok := strings.Cut(string(raw), ") "); ok && strings.HasPrefix(state, "Z ") {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("streamlink child %s survived recorder cancellation", child)
}
