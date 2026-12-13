package processrun

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Evidence is the safe projection of a process invocation. Arbitrary arguments,
// executable paths, environment, and output never reach the observer.
type Evidence struct {
	Tool      string    `json:"tool"`
	Command   string    `json:"command"`
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at"`
	ExitCode  int       `json:"exit_code"`
	Result    string    `json:"result"`
	Stdout    string    `json:"stdout,omitempty"`
	Stderr    string    `json:"stderr,omitempty"`
	Combined  string    `json:"combined,omitempty"`
}

type observerKey struct{}

// WithObserver reports completed invocations in this context, including failures
// to launch. The observer is called after the child exits and output drains.
func WithObserver(ctx context.Context, observe func(Evidence)) context.Context {
	return context.WithValue(ctx, observerKey{}, observe)
}

func safeInvocation(name string, args []string, start time.Time, result Result, kind string) Evidence {
	tool := strings.ToLower(filepath.Base(name))
	tool = strings.TrimSuffix(tool, ".exe")
	switch tool {
	case "yt-dlp", "ffmpeg", "ffprobe", "streamlink", "gallery-dl", "python", "python3", "biliup", "biliup-rs", "rclone", "cmd", "bash", "sh", "powershell", "pwsh", "node":
	default:
		tool = "external process"
	}
	e := Evidence{
		Tool: tool, Command: tool, StartedAt: start, EndedAt: time.Now().UTC(),
		ExitCode: result.ExitCode, Result: kind,
		Stdout: safeDiagnostic(result.Stdout), Stderr: safeDiagnostic(result.Stderr), Combined: safeDiagnostic(result.Combined),
	}
	e.Command += safeArguments(tool, args)
	return e
}

// Only known option literals can be emitted. Even an unrecognizable,
// free-form option name can carry a secret, so veiling only values is unsafe.
func safeArguments(tool string, args []string) string {
	if len(args) == 0 {
		return ""
	}
	var display []string
	hidden := 0
	for _, arg := range args {
		if len(display) >= 8 {
			hidden++
			continue
		}
		switch tool + " " + arg {
		case "yt-dlp --no-playlist", "yt-dlp --skip-download", "yt-dlp --ignore-config", "yt-dlp --dump-single-json",
			"ffmpeg -hide_banner", "ffmpeg -nostdin", "ffmpeg -y", "ffmpeg -i",
			"ffprobe -show_entries", "ffprobe -print_format",
			"gallery-dl --no-download", "python -I", "python -B", "python3 -I", "python3 -B":
			display = append(display, arg)
		default:
			hidden++
		}
	}
	if hidden > 0 {
		display = append(display, "[hidden]", "("+strconv.Itoa(hidden)+")")
	}
	return " " + strings.Join(display, " ")
}

// Return fixed diagnostic labels, never substrings or interpolated tool text.
func safeDiagnostic(raw string) string {
	text := strings.ToLower(raw)
	switch {
	case strings.Contains(text, "http error 403") || strings.Contains(text, "403 forbidden"):
		return "HTTP 403"
	case strings.Contains(text, "http error 429") || strings.Contains(text, "too many requests"):
		return "HTTP 429"
	case strings.Contains(text, "http error 404") || strings.Contains(text, "404 not found"):
		return "HTTP 404"
	case strings.Contains(text, "no space left on device"):
		return "No space left on device"
	case strings.Contains(text, "invalid data found when processing input"):
		return "Invalid media input"
	default:
		return ""
	}
}
