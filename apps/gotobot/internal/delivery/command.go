package delivery

import (
	"context"
	"fmt"
	"strings"
	"time"

	"gotobot/internal/media/processrun"
)

const maxCommandOutput = 4096

func runCommand(ctx context.Context, name string, args ...string) (string, error) {
	return runCommandWithEnv(ctx, nil, name, args...)
}

func runCommandWithEnv(ctx context.Context, env []string, name string, args ...string) (string, error) {
	result, err := processrun.RunWithOptions(ctx, processrun.Options{
		Env:              env,
		CombinedOutput:   true,
		MaxCombinedBytes: maxCommandOutput,
		ResourceWeight:   50,
	}, name, args...)
	text := strings.TrimSpace(result.Combined)
	if err != nil {
		// Uploaders may echo credential paths, signed source URLs, or headers.
		// Keep combined output available only on success for parsing public IDs.
		return "", fmt.Errorf("delivery command failed")
	}
	return text, nil
}

func commandContext(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout <= 0 {
		return parent, func() {}
	}
	return context.WithTimeout(parent, timeout)
}
