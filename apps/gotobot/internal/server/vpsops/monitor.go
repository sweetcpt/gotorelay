package vpsops

import (
	"context"
	"runtime"
	"strings"
	"time"
)

type RuntimeStats struct {
	DiskGuardPauseThresholdGB float64 `json:"diskguard_pause_threshold_gb,omitempty"`
	CleanupAfter              string  `json:"cleanup_after,omitempty"`
	FailedArtifactRetention   string  `json:"failed_artifact_retention,omitempty"`
	ActiveTasks               int     `json:"active_tasks"`
	QueuedTasks               int     `json:"queued_tasks"`
	ActiveRecordings          int     `json:"active_recordings"`
}

type MonitorResult struct {
	ObservedAt   string       `json:"observed_at"`
	HostOS       string       `json:"host_os"`
	NumCPU       int          `json:"num_cpu"`
	DiskUsage    string       `json:"disk_usage"`
	TopDirUsage  string       `json:"top_dir_usage"`
	MemoryLoad   string       `json:"memory_load"`
	RuntimeStats RuntimeStats `json:"runtime_stats"`
	Notes        []string     `json:"notes,omitempty"`
}

func (s *Service) Monitor(ctx context.Context) (MonitorResult, error) {
	runCtx, cancel := defaultTimeout(ctx, 10*time.Second)
	defer cancel()

	res := MonitorResult{
		ObservedAt: time.Now().UTC().Format(time.RFC3339),
		HostOS:     runtime.GOOS + "/" + runtime.GOARCH,
		NumCPU:     runtime.NumCPU(),
	}
	if s.cfg.RuntimeStats != nil {
		res.RuntimeStats = s.cfg.RuntimeStats(runCtx)
	}

	if out, _, _, err := s.runner.Run(runCtx, "df", "-h"); err == nil {
		res.DiskUsage = strings.TrimSpace(RedactText(out))
	} else {
		res.Notes = append(res.Notes, "df unavailable on this host")
	}

	duTargets := s.cfg.MonitorDUTargets
	if len(duTargets) == 0 {
		duTargets = []string{"/opt", "/var"}
	}
	duArgs := append([]string{"-h", "--max-depth=2"}, duTargets...)
	if out, _, _, err := s.runner.Run(runCtx, "du", duArgs...); err == nil {
		res.TopDirUsage = strings.TrimSpace(RedactText(out))
	} else {
		res.Notes = append(res.Notes, "du --max-depth=2 unavailable on this host")
	}

	var memParts []string
	if out, _, _, err := s.runner.Run(runCtx, "uptime"); err == nil && strings.TrimSpace(out) != "" {
		memParts = append(memParts, strings.TrimSpace(RedactText(out)))
	}
	if out, _, _, err := s.runner.Run(runCtx, "free", "-m"); err == nil && strings.TrimSpace(out) != "" {
		memParts = append(memParts, strings.TrimSpace(RedactText(out)))
	}
	res.MemoryLoad = strings.Join(memParts, "\n")
	return res, nil
}
