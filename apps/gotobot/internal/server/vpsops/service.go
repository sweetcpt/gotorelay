package vpsops

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var defaultAllowedServices = []string{
	"gotobot",
	"gotorelay-mcp",
	"showroom-recorder",
	"cloudflared",
}

var reValidUnitName = regexp.MustCompile(`^[A-Za-z0-9@._-]+$`)

type ServiceInput struct {
	Service string `json:"service"`
	Action  string `json:"action"` // status | logs | restart
	Lines   int    `json:"lines,omitempty"`
}

type ServiceResult struct {
	Service          string   `json:"service"`
	Action           string   `json:"action"`
	ExitCode         int      `json:"exit_code"`
	Output           string   `json:"output"`
	ActiveTasks      int      `json:"active_tasks,omitempty"`
	ActiveRecordings int      `json:"active_recordings,omitempty"`
	Warnings         []string `json:"warnings,omitempty"`
}

func (s *Service) normalizeAllowedService(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	name = strings.TrimSuffix(name, ".service")
	if name == "" || !reValidUnitName.MatchString(name) {
		return "", fmt.Errorf("%w: invalid service name", ErrForbidden)
	}
	if _, ok := s.allowedServices[strings.ToLower(name)]; !ok {
		return "", fmt.Errorf("%w: service %q is not in allowlist", ErrForbidden, name)
	}
	return name, nil
}

func (s *Service) ManageService(ctx context.Context, in ServiceInput) (ServiceResult, error) {
	unit, err := s.normalizeAllowedService(in.Service)
	if err != nil {
		return ServiceResult{}, err
	}
	action := strings.ToLower(strings.TrimSpace(in.Action))
	if action == "" {
		action = "status"
	}

	runCtx, cancel := defaultTimeout(ctx, 15*time.Second)
	defer cancel()

	var stdout, stderr string
	var exitCode int
	var warnings []string
	var activeTasks, activeRecs int

	switch action {
	case "status":
		stdout, stderr, exitCode, err = s.runner.Run(runCtx, "systemctl", "status", unit+".service", "--no-pager", "--lines=20")
	case "logs":
		lines := in.Lines
		if lines <= 0 {
			lines = 50
		}
		if lines > 200 {
			lines = 200
		}
		stdout, stderr, exitCode, err = s.runner.Run(runCtx, "journalctl", "-u", unit+".service", "-n", strconv.Itoa(lines), "--no-pager")
	case "restart":
		if s.cfg.RuntimeStats != nil {
			st := s.cfg.RuntimeStats(runCtx)
			activeTasks = st.ActiveTasks
			activeRecs = st.ActiveRecordings
			if activeTasks > 0 || activeRecs > 0 {
				warnings = append(warnings, fmt.Sprintf("restarted while active_tasks=%d active_recordings=%d", activeTasks, activeRecs))
			}
		}
		stdout, stderr, exitCode, err = s.runner.Run(runCtx, "systemctl", "restart", unit+".service")
	default:
		return ServiceResult{}, fmt.Errorf("%w: unsupported action %q (allowed: status, logs, restart)", ErrInvalidArgument, action)
	}
	if err != nil {
		return ServiceResult{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	combined := strings.TrimSpace(stdout)
	if strings.TrimSpace(stderr) != "" {
		if combined != "" {
			combined += "\n"
		}
		combined += strings.TrimSpace(stderr)
	}
	return ServiceResult{
		Service:          unit,
		Action:           action,
		ExitCode:         exitCode,
		Output:           RedactText(combined),
		ActiveTasks:      activeTasks,
		ActiveRecordings: activeRecs,
		Warnings:         warnings,
	}, nil
}
