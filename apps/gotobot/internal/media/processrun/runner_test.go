package processrun

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestRunCapturesSeparateOutput(t *testing.T) {
	result, err := runHelper(t, context.Background(), Options{}, "output")
	if err != nil {
		t.Fatalf("RunWithOptions() error = %v", err)
	}
	if result.Stdout != "stdout-value" {
		t.Fatalf("stdout = %q", result.Stdout)
	}
	if result.Stderr != "stderr-value" {
		t.Fatalf("stderr = %q", result.Stderr)
	}
	if result.ExitCode != 0 {
		t.Fatalf("exit code = %d, want 0", result.ExitCode)
	}
}

func TestRunCombinedOutputIsBoundedTail(t *testing.T) {
	const limit = 32
	result, err := runHelper(t, context.Background(), Options{
		CombinedOutput:   true,
		MaxCombinedBytes: limit,
	}, "large-output")
	if err != nil {
		t.Fatalf("RunWithOptions() error = %v", err)
	}
	if len(result.Combined) > limit {
		t.Fatalf("combined output length = %d, want <= %d", len(result.Combined), limit)
	}
	if !strings.HasSuffix(result.Combined, "FINAL-OUTPUT") {
		t.Fatalf("combined output does not retain tail: %q", result.Combined)
	}
}

func TestRunClassifiesExitError(t *testing.T) {
	result, err := runHelper(t, context.Background(), Options{}, "exit", "7")
	if err == nil {
		t.Fatal("RunWithOptions() error = nil")
	}
	var processErr *Error
	if !errors.As(err, &processErr) {
		t.Fatalf("error type = %T, want *Error", err)
	}
	if processErr.Kind != ErrorExit {
		t.Fatalf("kind = %q, want %q", processErr.Kind, ErrorExit)
	}
	if processErr.ExitCode != 7 || result.ExitCode != 7 {
		t.Fatalf("exit codes = error:%d result:%d, want 7", processErr.ExitCode, result.ExitCode)
	}
}

func TestRunDeadlineStopsProcess(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	started := time.Now()
	_, err := runHelper(t, ctx, Options{WaitDelay: time.Second}, "sleep", "10s")
	if err == nil {
		t.Fatal("RunWithOptions() error = nil")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want context deadline exceeded", err)
	}
	var processErr *Error
	if !errors.As(err, &processErr) || processErr.Kind != ErrorTimeout {
		t.Fatalf("error = %#v, want timeout process error", err)
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("canceled process returned after %s", elapsed)
	}
}

func TestRunRejectsEmptyCommand(t *testing.T) {
	_, err := Run(context.Background(), "")
	if err == nil {
		t.Fatal("Run() error = nil")
	}
	var processErr *Error
	if !errors.As(err, &processErr) || processErr.Kind != ErrorStart {
		t.Fatalf("error = %#v, want start error", err)
	}
}

func TestRunReportsOutputActivity(t *testing.T) {
	var chunks []string
	result, err := runHelper(t, context.Background(), Options{
		CombinedOutput: true,
		OnOutput:       func(chunk []byte) { chunks = append(chunks, string(chunk)) },
	}, "progress")
	if err != nil {
		t.Fatalf("RunWithOptions() error = %v", err)
	}
	if result.Combined == "" {
		t.Fatal("combined output is empty")
	}
	joined := strings.Join(chunks, "")
	if !strings.Contains(joined, "10%") || !strings.Contains(joined, "100%") {
		t.Fatalf("activity callback missed progress chunks: %q", joined)
	}
}

func runHelper(t *testing.T, ctx context.Context, options Options, arguments ...string) (Result, error) {
	t.Helper()
	options.Env = append(os.Environ(), "GO_PROCESSRUN_HELPER=1")
	args := append([]string{"-test.run=TestProcessRunHelper", "--"}, arguments...)
	return RunWithOptions(ctx, options, os.Args[0], args...)
}

func TestProcessRunHelper(t *testing.T) {
	if os.Getenv("GO_PROCESSRUN_HELPER") != "1" {
		return
	}
	separator := -1
	for i, arg := range os.Args {
		if arg == "--" {
			separator = i
			break
		}
	}
	if separator < 0 || separator+1 >= len(os.Args) {
		os.Exit(2)
	}
	args := os.Args[separator+1:]

	switch args[0] {
	case "output":
		_, _ = os.Stdout.WriteString("stdout-value")
		_, _ = os.Stderr.WriteString("stderr-value")
	case "progress":
		// Several separate writes so the OnOutput callback sees multiple
		// chunks instead of one merged buffer.
		for _, line := range []string{"10%\n", "45.5%\n", "100%\n"} {
			_, _ = os.Stdout.WriteString(line)
		}
	case "large-output":
		_, _ = os.Stdout.WriteString(strings.Repeat("x", 2048) + "FINAL-OUTPUT")
	case "exit":
		code, _ := strconv.Atoi(args[1])
		os.Exit(code)
	case "sleep":
		duration, err := time.ParseDuration(args[1])
		if err != nil {
			_, _ = fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		time.Sleep(duration)
	default:
		os.Exit(2)
	}
	os.Exit(0)
}
