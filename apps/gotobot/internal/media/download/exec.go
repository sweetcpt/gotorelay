package download

import (
	"context"

	"gotobot/internal/media/processrun"
)

type ExecResult struct {
	Stdout string
	Stderr string
}

func runCommand(ctx context.Context, name string, args ...string) (ExecResult, error) {
	result, err := processrun.RunWithOptions(ctx, processrun.Options{
		MaxStdoutBytes: processrun.DefaultMaxOutputBytes,
		MaxStderrBytes: processrun.DefaultMaxOutputBytes,
	}, name, args...)
	return ExecResult{
		Stdout: result.Stdout,
		Stderr: result.Stderr,
	}, err
}

func RunExternal(ctx context.Context, name string, args ...string) (ExecResult, error) {
	return runCommand(ctx, name, args...)
}
