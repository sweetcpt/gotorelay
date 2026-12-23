package vpsops

import (
	"context"
	"errors"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

const RedactedValue = "<REDACTED>"

var (
	ErrInvalidArgument = errors.New("vpsops: invalid argument")
	ErrForbidden       = errors.New("vpsops: forbidden")
	ErrForbiddenField  = errors.New("vpsops: forbidden field")
	ErrNotFound        = errors.New("vpsops: not found")
	ErrUnavailable     = errors.New("vpsops: unavailable")
)

// CommandRunner abstracts local subprocess execution so tests never touch the host.
type CommandRunner interface {
	Run(ctx context.Context, name string, args ...string) (stdout string, stderr string, exitCode int, err error)
}

type execCommandRunner struct{}

func (execCommandRunner) Run(ctx context.Context, name string, args ...string) (string, string, int, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var outBuf, errBuf boundedBuffer
	outBuf.limit = 64 * 1024
	errBuf.limit = 16 * 1024
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	code := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			code = exitErr.ExitCode()
			return outBuf.String(), errBuf.String(), code, nil
		}
		return outBuf.String(), errBuf.String(), -1, err
	}
	return outBuf.String(), errBuf.String(), code, nil
}

type boundedBuffer struct {
	buf       strings.Builder
	limit     int
	truncated bool
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if b.limit <= 0 {
		b.limit = 64 * 1024
	}
	rem := b.limit - b.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			b.buf.Write(p[:rem])
			b.truncated = true
		} else {
			b.buf.Write(p)
		}
	} else {
		b.truncated = true
	}
	return len(p), nil
}

func (b *boundedBuffer) String() string {
	if b.truncated {
		return b.buf.String() + "\n...<truncated>"
	}
	return b.buf.String()
}

var sensitiveExactKeys = map[string]struct{}{
	"token":                             {},
	"api_hash":                          {},
	"mcp_token":                         {},
	"mcp_read_key":                      {},
	"mcp_write_token":                   {},
	"mcp_approval_token":                {},
	"api_token":                         {},
	"ops_password_hash":                 {},
	"ops_password_sha256":               {},
	"ops_event_token":                   {},
	"instagram_session_id":              {},
	"general_cookies":                   {},
	"youtube_cookies":                   {},
	"tiktok_cookies":                    {},
	"integration_token":                 {},
	"python_monitor_control_hmac_key":   {},
	"session_file":                      {},
	"session_phone":                     {},
	"proxy":                             {},
	"redis_password_env":                {},
	"ops_credentials_dir":               {},
	"instagram_cookies_dir":             {},
	"instagram_session_state_file":      {},
	"biliup_account_dir":                {},
	"acfun_account_dir":                 {},
	"y2a_cookie_root":                   {},
	"credential_ref":                    {},
	"cookie_ref":                        {},
	"username_ref":                      {},
	"password_ref":                      {},
	"collector_translation_api_key_ref": {},
}

// IsSensitiveKey returns true for any config key that holds or references
// credentials, tokens, cookies, passwords, or auth boundaries.
func IsSensitiveKey(key string) bool {
	k := strings.ToLower(strings.TrimSpace(key))
	if k == "" {
		return false
	}
	if _, ok := sensitiveExactKeys[k]; ok {
		return true
	}
	if dot := strings.LastIndex(k, "."); dot >= 0 {
		leaf := k[dot+1:]
		if _, ok := sensitiveExactKeys[leaf]; ok {
			return true
		}
		k = leaf
	}
	for _, sub := range []string{
		"token", "secret", "password", "passwd", "cookie",
		"api_hash", "hmac_key", "read_key", "private_key",
		"session_id", "session_file", "credential", "auth_header",
	} {
		if strings.Contains(k, sub) {
			return true
		}
	}
	return false
}

var (
	reAuthHeader   = regexp.MustCompile(`(?i)(authorization\s*[:=]\s*(?:bearer|basic)\s+)[^\s'",;]+`)
	reBearerInline = regexp.MustCompile(`(?i)\b(bearer\s+)[A-Za-z0-9._~+/=-]{8,}`)
	reKVSecret     = regexp.MustCompile(`(?i)\b((?:access_token|refresh_token|api_token|mcp_token|write_token|approval_token|integration_token|sessionid|session_id|cookie|set-cookie|password|passwd|secret|api_hash|cf-access-client-secret|x-mcp-token|x-mcp-write-token|x-mcp-client-token|x-auth-token)\s*[:=]\s*)([^\s'",;\r\n]+)`)
	reURLCreds     = regexp.MustCompile(`(https?://)([^:@/\s]+):([^@/\s]+)@`)
	reBotToken     = regexp.MustCompile(`\b[0-9]{7,12}:[A-Za-z0-9_-]{30,}\b`)
)

// RedactText strips tokens, cookies, passwords, auth headers, and URL credentials
// from logs and diagnostic output before returning to MCP callers.
func RedactText(raw string) string {
	if raw == "" {
		return ""
	}
	s := reAuthHeader.ReplaceAllString(raw, "${1}"+RedactedValue)
	s = reBearerInline.ReplaceAllString(s, "${1}"+RedactedValue)
	s = reKVSecret.ReplaceAllString(s, "${1}"+RedactedValue)
	s = reURLCreds.ReplaceAllString(s, "${1}<REDACTED>:<REDACTED>@")
	s = reBotToken.ReplaceAllString(s, RedactedValue)
	return s
}

func defaultTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, d)
}
