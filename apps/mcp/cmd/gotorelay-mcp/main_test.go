package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gotorelay/mcp/internal/mcpapi"
)

func TestDiscoverServerWithRetry_FirstAttemptSuccess(t *testing.T) {
	calls := 0
	want := &mcp.Server{}
	got, err := discoverServerWithRetry(context.Background(), 3, time.Millisecond, func(_ context.Context) (*mcp.Server, error) {
		calls++
		return want, nil
	}, nil)
	if err != nil || got != want || calls != 1 {
		t.Fatalf("got (%p, %v) calls=%d, want (%p, nil) calls=1", got, err, calls, want)
	}
}

func TestDiscoverServerWithRetry_RecoversAfterTransientFailure(t *testing.T) {
	calls := 0
	var logs []string
	want := &mcp.Server{}
	got, err := discoverServerWithRetry(context.Background(), 4, time.Millisecond, func(_ context.Context) (*mcp.Server, error) {
		calls++
		if calls < 3 {
			return nil, fmt.Errorf("wrapped: %w", mcpapi.ErrUnavailable)
		}
		return want, nil
	}, func(format string, args ...any) {
		logs = append(logs, fmt.Sprintf(format, args...))
	})
	if err != nil || got != want || calls != 3 {
		t.Fatalf("got (%p, %v) calls=%d, want (%p, nil) calls=3", got, err, calls, want)
	}
	if len(logs) != 2 || !strings.Contains(logs[0], "UPSTREAM_UNAVAILABLE") {
		t.Fatalf("unexpected logs: %v", logs)
	}
}

func TestDiscoverServerWithRetry_ExhaustsRetries(t *testing.T) {
	calls := 0
	_, err := discoverServerWithRetry(context.Background(), 3, time.Millisecond, func(_ context.Context) (*mcp.Server, error) {
		calls++
		return nil, mcpapi.ErrTimeout
	}, nil)
	if !errors.Is(err, mcpapi.ErrTimeout) || calls != 3 {
		t.Fatalf("got err=%v calls=%d, want ErrTimeout after 3 calls", err, calls)
	}
}

func TestDiscoverServerWithRetry_FailsFastOn401And403(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  *mcpapi.SafeError
		code string
	}{
		{name: "401", err: mcpapi.ErrUnauthenticated, code: "UNAUTHENTICATED"},
		{name: "403", err: mcpapi.ErrForbidden, code: "FORBIDDEN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			var logBuf strings.Builder
			_, err := discoverServerWithRetry(context.Background(), 6, 5*time.Second, func(_ context.Context) (*mcp.Server, error) {
				calls++
				return nil, fmt.Errorf("write capability discovery failed: %w", tc.err)
			}, func(format string, args ...any) {
				fmt.Fprintf(&logBuf, format, args...)
			})
			if !errors.Is(err, tc.err) {
				t.Fatalf("got err=%v, want %v", err, tc.err)
			}
			if calls != 1 {
				t.Fatalf("permanent auth error retried %d times, want 1", calls)
			}
			if !strings.Contains(logBuf.String(), tc.code) {
				t.Fatalf("expected safe category %s in logs, got %q", tc.code, logBuf.String())
			}
		})
	}
}

func TestDiscoverServerWithRetry_RespectsContextCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	_, err := discoverServerWithRetry(ctx, 6, 5*time.Second, func(_ context.Context) (*mcp.Server, error) {
		calls++
		cancel()
		return nil, mcpapi.ErrUnavailable
	}, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got err=%v, want context.Canceled", err)
	}
	if calls != 1 {
		t.Fatalf("calls=%d, want 1", calls)
	}
}
