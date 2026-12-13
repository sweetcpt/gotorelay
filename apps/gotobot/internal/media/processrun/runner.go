package processrun

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultMaxOutputBytes bounds each captured stream when the caller does not
	// provide a limit. External tools can be very verbose; retaining only the
	// tail keeps error diagnostics useful without allowing unbounded memory use.
	DefaultMaxOutputBytes = 64 * 1024
	defaultWaitDelay      = 5 * time.Second
)

// ErrorKind classifies a failed process execution without forcing callers to
// parse platform-specific error strings.
type ErrorKind string

const (
	ErrorStart    ErrorKind = "start"
	ErrorExit     ErrorKind = "exit"
	ErrorCanceled ErrorKind = "canceled"
	ErrorTimeout  ErrorKind = "timeout"
)

// Error describes a failed external command. Cause is suitable for errors.Is;
// ProcessErr preserves the error returned while waiting for the child process.
type Error struct {
	Kind       ErrorKind
	Command    string
	ExitCode   int
	Cause      error
	ProcessErr error
}

func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}

	var message string
	switch e.Kind {
	case ErrorStart:
		message = fmt.Sprintf("start %q failed", e.Command)
	case ErrorTimeout:
		message = fmt.Sprintf("command %q timed out", e.Command)
	case ErrorCanceled:
		message = fmt.Sprintf("command %q canceled", e.Command)
	default:
		if e.ExitCode >= 0 {
			message = fmt.Sprintf("command %q exited with code %d", e.Command, e.ExitCode)
		} else {
			message = fmt.Sprintf("command %q failed", e.Command)
		}
	}

	if e.Cause != nil {
		message += ": " + e.Cause.Error()
	}
	if e.ProcessErr != nil && !errors.Is(e.ProcessErr, e.Cause) {
		message += " (process: " + e.ProcessErr.Error() + ")"
	}
	return message
}

func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// Options controls process execution. A zero output limit uses
// DefaultMaxOutputBytes. Captured output is always bounded.
type Options struct {
	Dir string
	Env []string
	// ResourceWeight adds a minimum weight for wrappers or custom executables.
	// Zero selects the default for the command; allowed explicit weights are 1–100.
	ResourceWeight int64

	MaxStdoutBytes int
	MaxStderrBytes int

	// CombinedOutput sends stdout and stderr into one bounded tail buffer. This
	// matches exec.Cmd.CombinedOutput semantics closely enough for diagnostics,
	// while keeping memory bounded.
	CombinedOutput   bool
	MaxCombinedBytes int

	// OnOutput receives every raw chunk the child process writes to stdout or
	// stderr, as the chunks arrive. It enables liveness tracking for
	// long-running uploads whose only observable progress is process output.
	// Chunks may arrive interleaved and split mid-line; the callback must be
	// cheap and must never block.
	OnOutput func(chunk []byte)

	// WaitDelay bounds the time spent waiting for child I/O and descendant
	// processes after cancellation. Zero uses a conservative default.
	WaitDelay time.Duration
}

// Result contains bounded tails of process output and the final exit code.
// ExitCode is -1 when the process did not start or no exit status is available.
type Result struct {
	Stdout   string
	Stderr   string
	Combined string
	ExitCode int
}

// Run executes name directly without a shell using production-safe defaults.
func Run(ctx context.Context, name string, args ...string) (Result, error) {
	return RunWithOptions(ctx, Options{}, name, args...)
}

// RunWithOptions executes name directly without invoking a shell. Cancellation
// terminates the process tree through platform-specific helpers, and captured
// output is restricted to bounded tail buffers.
func RunWithOptions(ctx context.Context, options Options, name string, args ...string) (Result, error) {
	if ctx == nil {
		return Result{ExitCode: -1}, &Error{
			Kind:     ErrorStart,
			Command:  name,
			ExitCode: -1,
			Cause:    errors.New("nil context"),
		}
	}
	if strings.TrimSpace(name) == "" {
		return Result{ExitCode: -1}, &Error{
			Kind:     ErrorStart,
			Command:  name,
			ExitCode: -1,
			Cause:    errors.New("empty command name"),
		}
	}
	weight := options.ResourceWeight
	if weight < 0 || weight > 100 {
		return Result{ExitCode: -1}, &Error{Kind: ErrorStart, Command: name, ExitCode: -1, Cause: errors.New("invalid resource weight")}
	}
	if minimum := commandWeight(name); minimum > weight {
		weight = minimum
	}
	if weight != 0 {
		release, err := processBudget.Acquire(ctx, weight)
		if err != nil {
			kind := ErrorCanceled
			if errors.Is(err, context.DeadlineExceeded) {
				kind = ErrorTimeout
			}
			return Result{ExitCode: -1}, &Error{Kind: kind, Command: name, ExitCode: -1, Cause: err}
		}
		defer release()
	}

	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = options.Dir
	if options.Env != nil {
		cmd.Env = append([]string(nil), options.Env...)
	}
	configureCommand(cmd)
	cmd.Cancel = func() error {
		return terminateCommandTree(cmd)
	}
	cmd.WaitDelay = normalizedWaitDelay(options.WaitDelay)

	var stdout *tailBuffer
	var stderr *tailBuffer
	var combined *tailBuffer
	if options.CombinedOutput {
		combined = newTailBuffer(normalizedLimit(options.MaxCombinedBytes))
		if options.OnOutput != nil {
			cmd.Stdout = &activityWriter{inner: combined, on: options.OnOutput}
			cmd.Stderr = cmd.Stdout
		} else {
			cmd.Stdout = combined
			cmd.Stderr = combined
		}
	} else {
		stdout = newTailBuffer(normalizedLimit(options.MaxStdoutBytes))
		stderr = newTailBuffer(normalizedLimit(options.MaxStderrBytes))
		if options.OnOutput != nil {
			cmd.Stdout = &activityWriter{inner: stdout, on: options.OnOutput}
			cmd.Stderr = &activityWriter{inner: stderr, on: options.OnOutput}
		} else {
			cmd.Stdout = stdout
			cmd.Stderr = stderr
		}
	}

	observe, _ := ctx.Value(observerKey{}).(func(Evidence))
	started := time.Now().UTC()
	runErr := cmd.Run()
	result := Result{ExitCode: -1}
	if cmd.ProcessState != nil {
		result.ExitCode = cmd.ProcessState.ExitCode()
	}
	if combined != nil {
		result.Combined = combined.String()
	} else {
		result.Stdout = stdout.String()
		result.Stderr = stderr.String()
	}
	if runErr == nil {
		if observe != nil {
			observe(safeInvocation(name, args, started, result, "success"))
		}
		return result, nil
	}

	kind := ErrorExit
	cause := runErr
	processErr := error(nil)
	if ctxErr := ctx.Err(); ctxErr != nil {
		cause = ctxErr
		processErr = runErr
		if errors.Is(ctxErr, context.DeadlineExceeded) {
			kind = ErrorTimeout
		} else {
			kind = ErrorCanceled
		}
	} else if cmd.ProcessState == nil {
		kind = ErrorStart
	}

	if observe != nil {
		observe(safeInvocation(name, args, started, result, string(kind)))
	}
	return result, &Error{
		Kind:       kind,
		Command:    name,
		ExitCode:   result.ExitCode,
		Cause:      cause,
		ProcessErr: processErr,
	}
}

func normalizedLimit(limit int) int {
	if limit <= 0 {
		return DefaultMaxOutputBytes
	}
	return limit
}

func normalizedWaitDelay(delay time.Duration) time.Duration {
	if delay <= 0 {
		return defaultWaitDelay
	}
	return delay
}

// activityWriter forwards each write to a bounded buffer and reports the raw
// chunk to an observer. The observer runs inline with the process copy
// goroutine and must be cheap.
type activityWriter struct {
	inner io.Writer
	on    func(chunk []byte)
}

func (w *activityWriter) Write(p []byte) (int, error) {
	if w.on != nil {
		w.on(p)
	}
	return w.inner.Write(p)
}

type tailBuffer struct {
	mu   sync.Mutex
	buf  []byte
	next int
	full bool
}

func newTailBuffer(max int) *tailBuffer {
	return &tailBuffer{buf: make([]byte, max)}
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	written := len(p)
	if written == 0 {
		return 0, nil
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	if written >= len(b.buf) {
		copy(b.buf, p[written-len(b.buf):])
		b.next = 0
		b.full = true
		return written, nil
	}

	// Fill to the end, then wrap to overwrite the oldest bytes.
	copied := copy(b.buf[b.next:], p)
	b.next += copied
	if b.next == len(b.buf) {
		b.full = true
		b.next = copy(b.buf, p[copied:])
	}
	return written, nil
}

func (b *tailBuffer) String() string {
	if b == nil {
		return ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.full {
		return string(b.buf[:b.next])
	}
	if b.next == 0 {
		return string(b.buf)
	}

	var snapshot strings.Builder
	snapshot.Grow(len(b.buf))
	snapshot.Write(b.buf[b.next:])
	snapshot.Write(b.buf[:b.next])
	return snapshot.String()
}
