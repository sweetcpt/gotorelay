package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gotobot/internal/config"
	"gotobot/internal/media"
	"gotobot/internal/scheduler/taskqueue"
	"gotobot/internal/scheduler/tasks"
	"gotobot/internal/store"
)

func newTaskRuntime(cfg config.Config, db *store.Store) (*tasks.Ledger, *taskqueue.Dispatcher, *taskqueue.LocalBackend, error) {
	switch strings.ToLower(strings.TrimSpace(cfg.QueueBackend)) {
	case "", "local", "sqlite":
	default:
		return nil, nil, nil, errors.New("legacy queue backend requires offline cutover: stop old consumers, migrate ledger and reconcile outstanding external deliveries before setting queue_backend=sqlite")
	}
	ledger, err := tasks.NewSQLiteLedger(db)
	if err != nil {
		return nil, nil, nil, err
	}
	dispatcher, backend := taskqueue.NewSQLiteRuntime(ledger, cfg.QueueCapacity, cfg.QueueConcurrency, cfg.QueueDispatchInterval)
	return ledger, dispatcher, backend, nil
}

func openRuntimeStore(cfg config.Config) (*store.Store, error) {
	if strings.TrimSpace(cfg.StateDir) == "" {
		return nil, errors.New("SQLite runtime requires a configured state directory")
	}
	stateDir := filepath.Clean(cfg.StateDir)
	dbPath := filepath.Join(stateDir, "gotorelay.db")
	existing := false
	if info, err := os.Lstat(dbPath); err == nil {
		existing = true
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("SQLite database path is not a regular file: %s", dbPath)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("inspect SQLite database: %w", err)
	}
	poolStatePath, err := legacyInstagramPoolStatePath(cfg.InstagramPoolManifest)
	if err != nil {
		return nil, err
	}
	candidates := []store.LegacySource{
		{Kind: store.LegacyTaskLedger, Path: taskLedgerStatePath(cfg)},
		{Kind: store.LegacyTaskLedger, Path: filepath.Join(filepath.Dir(stateDir), "task-ledger.json")},
		{Kind: store.LegacyArchive, Path: cfg.CollectorArchiveFile},
		{Kind: store.LegacyReplayCache, Path: cfg.CollectorReplayCacheFile},
		{Kind: store.LegacyReplayLedger, Path: cfg.CollectorReplayFile},
		{Kind: store.LegacyOpsAccounts, Path: cfg.OpsAccountsFile},
		{Kind: store.LegacyCollectorState, Path: cfg.CollectorStateFile},
		{Kind: store.LegacyArchive, Path: filepath.Join(stateDir, "collector-archive.json")},
		{Kind: store.LegacyReplayCache, Path: filepath.Join(stateDir, "collector-replay-cache.json")},
		{Kind: store.LegacyArchive, Path: filepath.Join(stateDir, "archive.json")},
		{Kind: store.LegacyReplayCache, Path: filepath.Join(stateDir, "replay-cache.json")},
		{Kind: store.LegacyReplayLedger, Path: filepath.Join(stateDir, "collector-replay.json")},
		{Kind: store.LegacyOpsAccounts, Path: filepath.Join(stateDir, "ops-accounts.json")},
		{Kind: store.LegacyArchive, Path: filepath.Join(filepath.Dir(stateDir), "archive.json")},
		{Kind: store.LegacyReplayCache, Path: filepath.Join(filepath.Dir(stateDir), "replay-cache.json")},
		{Kind: store.LegacyReplayLedger, Path: filepath.Join(filepath.Dir(stateDir), "collector-replay.json")},
		{Kind: store.LegacyOpsAccounts, Path: filepath.Join(filepath.Dir(stateDir), "ops-accounts.json")},
		{Kind: store.LegacyPlatformSession, Path: cfg.InstagramSessionStateFile},
		{Kind: store.LegacyInstagramPoolManifest, Path: cfg.InstagramPoolManifest},
		{Kind: store.LegacyInstagramPoolState, Path: poolStatePath},
	}
	seen := make(map[string]struct{}, len(candidates))
	var sources []store.LegacySource
	for _, source := range candidates {
		if strings.TrimSpace(source.Path) == "" {
			continue
		}
		path := filepath.Clean(source.Path)
		if _, ok := seen[path]; ok {
			continue
		}
		seen[path] = struct{}{}
		info, statErr := os.Lstat(path)
		if errors.Is(statErr, os.ErrNotExist) {
			continue
		}
		if statErr != nil {
			return nil, fmt.Errorf("inspect legacy state %s: %w", path, statErr)
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("legacy state is not a regular file: %s", path)
		}
		if source.Kind == store.LegacyInstagramPoolState && info.Size() > 1<<20 {
			return nil, fmt.Errorf("legacy Instagram pool state exceeds size limit: %s", path)
		}
		if existing {
			sources = append(sources, store.LegacySource{Kind: source.Kind, Path: path})
			continue
		}
		return nil, fmt.Errorf("legacy JSON state requires offline migration before SQLite startup; run gotorelay-data migrate-sqlite --data-dir %s", filepath.Dir(stateDir))
	}
	db, err := store.OpenRuntime(context.Background(), dbPath)
	if err != nil {
		return nil, fmt.Errorf("open SQLite runtime store: %w", err)
	}
	for _, source := range sources {
		if err := db.VerifyLegacySource(context.Background(), source); err != nil {
			db.Close()
			return nil, fmt.Errorf("offline migrate-sqlite required: %w", err)
		}
	}
	return db, nil
}

func legacyInstagramPoolStatePath(manifestPath string) (string, error) {
	manifestPath = strings.TrimSpace(manifestPath)
	if manifestPath == "" {
		return "", nil
	}
	info, err := os.Lstat(manifestPath)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() > 1<<20 {
		return "", errors.New("Instagram pool manifest is unavailable or unsafe")
	}
	raw, err := media.ReadBoundedFile(manifestPath, 1<<20)
	if err != nil {
		return "", err
	}
	var manifest struct {
		StateFile string `json:"state_file"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil || strings.TrimSpace(manifest.StateFile) == "" || !filepath.IsAbs(manifest.StateFile) {
		return "", errors.New("Instagram pool manifest state_file is invalid")
	}
	statePath := filepath.Clean(manifest.StateFile)
	if statePath == filepath.Clean(manifestPath) {
		return "", errors.New("Instagram pool state_file cannot overwrite its manifest")
	}
	return statePath, nil
}
