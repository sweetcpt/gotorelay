package vpsops

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

type ExecSafeInput struct {
	Program string   `json:"program"`
	Args    []string `json:"args,omitempty"`
}

type ExecSafeResult struct {
	Program  string   `json:"program"`
	Args     []string `json:"args"`
	ExitCode int      `json:"exit_code"`
	Stdout   string   `json:"stdout"`
	Stderr   string   `json:"stderr,omitempty"`
}

var allowedExecPrograms = map[string]struct{}{
	"ss":         {},
	"ps":         {},
	"df":         {},
	"du":         {},
	"ls":         {},
	"tail":       {},
	"head":       {},
	"stat":       {},
	"uptime":     {},
	"free":       {},
	"uname":      {},
	"date":       {},
	"whoami":     {},
	"id":         {},
	"journalctl": {},
	"systemctl":  {},
	"sqlite3":    {},
}

var allowedSystemctlReadSubcommands = map[string]struct{}{
	"status":     {},
	"is-active":  {},
	"is-enabled": {},
	"list-units": {},
}

var (
	reShellMeta      = regexp.MustCompile(`[|;&` + "`" + `><\n\r\x00]|\$\(`)
	reSQLiteWriteSQL = regexp.MustCompile(`(?i)\b(insert|update|delete|drop|alter|create|replace|attach|detach|vacuum|reindex|begin|commit|rollback)\b|^\s*\.(shell|system|output|once|save|restore|import|read|open|clone)`)
)

func (s *Service) ExecSafe(ctx context.Context, in ExecSafeInput) (ExecSafeResult, error) {
	if !s.cfg.ExecSafeEnabled {
		return ExecSafeResult{}, fmt.Errorf("%w: vps_exec_safe is disabled (enable mcp_vps_exec_safe_enabled in config)", ErrForbidden)
	}
	prog := strings.TrimSpace(in.Program)
	if prog == "" {
		return ExecSafeResult{}, fmt.Errorf("%w: program is required", ErrInvalidArgument)
	}
	if strings.ContainsAny(prog, "/\\ \t") || reShellMeta.MatchString(prog) || filepath.Base(prog) != prog {
		return ExecSafeResult{}, fmt.Errorf("%w: shell syntax or path separators are forbidden in program", ErrForbidden)
	}
	if _, ok := allowedExecPrograms[prog]; !ok {
		return ExecSafeResult{}, fmt.Errorf("%w: program %q is not in vps_exec_safe allowlist", ErrForbidden, prog)
	}
	if len(in.Args) > 24 {
		return ExecSafeResult{}, fmt.Errorf("%w: too many arguments", ErrInvalidArgument)
	}
	for _, arg := range in.Args {
		if reShellMeta.MatchString(arg) {
			return ExecSafeResult{}, fmt.Errorf("%w: shell metacharacters are forbidden in arguments", ErrForbidden)
		}
	}
	if err := validateProgramArgs(prog, in.Args); err != nil {
		return ExecSafeResult{}, err
	}

	runCtx, cancel := defaultTimeout(ctx, 10*time.Second)
	defer cancel()

	stdout, stderr, exitCode, err := s.runner.Run(runCtx, prog, in.Args...)
	if err != nil {
		return ExecSafeResult{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	return ExecSafeResult{
		Program:  prog,
		Args:     in.Args,
		ExitCode: exitCode,
		Stdout:   RedactText(stdout),
		Stderr:   RedactText(stderr),
	}, nil
}

func validateProgramArgs(prog string, args []string) error {
	switch prog {
	case "systemctl":
		if len(args) == 0 {
			return fmt.Errorf("%w: systemctl requires a read-only subcommand", ErrForbidden)
		}
		if _, ok := allowedSystemctlReadSubcommands[args[0]]; !ok {
			return fmt.Errorf("%w: systemctl subcommand %q is forbidden in vps_exec_safe (use vps_service for restart)", ErrForbidden, args[0])
		}
	case "sqlite3":
		hasReadonly := false
		for _, a := range args {
			if a == "-readonly" {
				hasReadonly = true
			}
			if reSQLiteWriteSQL.MatchString(a) {
				return fmt.Errorf("%w: write/dot-command sqlite3 argument rejected", ErrForbidden)
			}
		}
		if !hasReadonly {
			return fmt.Errorf("%w: sqlite3 requires -readonly flag", ErrForbidden)
		}
	case "du":
		hasDepth := false
		for _, a := range args {
			if strings.HasPrefix(a, "--max-depth=") || a == "-d" || a == "-s" || a == "--summarize" {
				hasDepth = true
				break
			}
		}
		if !hasDepth {
			return fmt.Errorf("%w: du requires --max-depth=N, -d, or -s", ErrInvalidArgument)
		}
	}
	return nil
}
