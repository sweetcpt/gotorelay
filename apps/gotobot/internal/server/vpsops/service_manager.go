package vpsops

import (
	"context"
	"strings"
)

type Config struct {
	ConfigPath       string
	ValidateConfig   func([]byte) error
	AllowedServices  []string
	ExecSafeEnabled  bool
	MonitorDUTargets []string
	RuntimeStats     func(context.Context) RuntimeStats
	Runner           CommandRunner
}

type Service struct {
	cfg             Config
	runner          CommandRunner
	allowedServices map[string]struct{}
}

func New(cfg Config) *Service {
	runner := cfg.Runner
	if runner == nil {
		runner = execCommandRunner{}
	}
	allowed := make(map[string]struct{})
	list := cfg.AllowedServices
	if len(list) == 0 {
		list = defaultAllowedServices
	}
	for _, s := range list {
		n := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(s), ".service"))
		if n != "" {
			allowed[n] = struct{}{}
		}
	}
	return &Service{
		cfg:             cfg,
		runner:          runner,
		allowedServices: allowed,
	}
}

func (s *Service) ExecSafeEnabled() bool { return s.cfg.ExecSafeEnabled }
