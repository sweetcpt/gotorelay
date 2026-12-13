package processrun

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestHeavyCommandWaitsForSharedBudgetAndCancels(t *testing.T) {
	release, err := processBudget.Acquire(context.Background(), 60)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, err = RunWithOptions(ctx, Options{}, "biliup")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected budget wait timeout, got %v", err)
	}
	var processErr *Error
	if !errors.As(err, &processErr) || processErr.Kind != ErrorTimeout {
		t.Fatalf("expected typed timeout, got %v", err)
	}
}

func TestFailedCommandReleasesBudget(t *testing.T) {
	_, err := Run(context.Background(), filepath.Join(t.TempDir(), "ffmpeg"))
	if err == nil {
		t.Fatal("missing executable unexpectedly started")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	release, err := processBudget.Acquire(ctx, 100)
	if err != nil {
		t.Fatalf("budget leaked after failure: %v", err)
	}
	release()
}

func TestCommandResourceWeights(t *testing.T) {
	for _, tc := range []struct {
		name string
		want int64
	}{{"ffmpeg", 60}, {"ffprobe.exe", 5}, {"biliup-rs", 50}, {"yt-dlp", 20}, {"streamlink", 20}, {"unrelated", 0}} {
		if got := commandWeight(tc.name); got != tc.want {
			t.Errorf("%s weight=%d want=%d", tc.name, got, tc.want)
		}
	}
}

func TestWrapperCanDeclareResourceWeight(t *testing.T) {
	release, err := processBudget.Acquire(context.Background(), 60)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, err = RunWithOptions(ctx, Options{ResourceWeight: 50}, "wrapper")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("wrapper bypassed budget: %v", err)
	}
}

func TestOverrideCannotLowerKnownCommandWeight(t *testing.T) {
	release, err := processBudget.Acquire(context.Background(), 50)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, err = RunWithOptions(ctx, Options{ResourceWeight: 1}, "ffmpeg")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("ffmpeg weight was lowered: %v", err)
	}
	var processErr *Error
	if !errors.As(err, &processErr) || processErr.ProcessErr != nil {
		t.Fatalf("command started before budget was available: %#v", processErr)
	}
}
