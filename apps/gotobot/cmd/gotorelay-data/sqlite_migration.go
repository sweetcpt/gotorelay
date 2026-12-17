package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	gotobotconfig "gotobot/internal/config"
	"gotobot/internal/media"
	"gotobot/internal/store"
	"gotobot/internal/store/datadir"
)

type sqliteMigrationReport struct {
	State      string                   `json:"state"`
	Database   string                   `json:"database"`
	BackupDir  string                   `json:"backup_dir"`
	SourceRows map[store.LegacyKind]int `json:"source_rows"`
}

func runMigrateSQLite(args []string) error {
	fs := flag.NewFlagSet("migrate-sqlite", flag.ContinueOnError)
	dataDir := fs.String("data-dir", "", "unified data root containing legacy JSON state")
	configPath := fs.String("config", "", "optional config path used to locate platform session state")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*dataDir) == "" {
		return errors.New("migrate-sqlite requires --data-dir")
	}
	root, err := filepath.Abs(*dataDir)
	if err != nil {
		return err
	}
	layout := datadir.NewLayout(root)
	if err := layout.Ensure(); err != nil {
		return err
	}
	dbPath := filepath.Join(layout.StateDir, "gotorelay.db")
	sources, err := sqliteMigrationSources(root, *configPath)
	if err != nil {
		return err
	}
	if len(sources) == 0 {
		return errors.New("no legacy JSON state files found")
	}
	if info, err := os.Lstat(dbPath); err == nil {
		if !info.Mode().IsRegular() {
			return errors.New("existing migration database is not a regular file")
		}
		counts, err := verifyCompletedMigration(context.Background(), dbPath, sources)
		if err != nil {
			return fmt.Errorf("refusing to overwrite existing SQLite database: %w", err)
		}
		return writeJSON(sqliteMigrationReport{State: "already_complete", Database: dbPath, SourceRows: counts})
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := verifySQLiteMigrationSpace(layout.StateDir, sources); err != nil {
		return err
	}

	backup, err := store.SnapshotLegacy(context.Background(), layout.BackupsDir, sources)
	if err != nil {
		return fmt.Errorf("back up legacy state: %w", err)
	}
	return migrateSQLiteSnapshot(context.Background(), layout.StateDir, dbPath, backup)
}

func migrateSQLiteSnapshot(ctx context.Context, stateDir, dbPath string, snapshot store.LegacySnapshot) (err error) {
	tmpFile, err := os.CreateTemp(stateDir, ".gotorelay.db.migrate-*")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	if err = tmpFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err = os.Remove(tmpPath); err != nil {
		return err
	}
	defer func() {
		_ = os.Remove(tmpPath)
		_ = os.Remove(tmpPath + "-wal")
		_ = os.Remove(tmpPath + "-shm")
	}()

	db, err := store.Open(ctx, tmpPath)
	if err != nil {
		return fmt.Errorf("open migration database: %w", err)
	}
	closed := false
	defer func() {
		if !closed {
			_ = db.Close()
		}
	}()
	counts, err := db.StageLegacy(ctx, snapshot.Sources)
	if err != nil {
		return fmt.Errorf("stage legacy state: %w", err)
	}
	for _, source := range snapshot.Sources {
		var projected int
		switch source.Kind {
		case store.LegacyTaskLedger:
			projected, err = db.ProjectLegacyTaskLedger(ctx)
		case store.LegacyArchive:
			projected, err = db.ProjectLegacyArchive(ctx)
		case store.LegacyReplayCache:
			projected, err = db.ProjectLegacyReplay(ctx)
		case store.LegacyReplayLedger:
			projected, err = db.ProjectLegacyReplayLedger(ctx)
		case store.LegacyOpsAccounts:
			projected, err = db.ProjectLegacyOpsAccounts(ctx)
		case store.LegacyInstagramPoolManifest:
			projected, err = db.ProjectLegacyInstagramPoolManifest(ctx)
		case store.LegacyInstagramPoolState:
			projected, err = db.ProjectLegacyInstagramPoolState(ctx)
		case store.LegacyCollectorState:
			projected, err = db.ProjectLegacyCollectorState(ctx)
		case store.LegacyPlatformSession:
			projected, err = db.ProjectLegacyPlatformSession(ctx)
		default:
			err = fmt.Errorf("unsupported migration source %q", source.Kind)
		}
		if err != nil {
			return fmt.Errorf("project %s: %w", source.Kind, err)
		}
		if projected != counts[source.Kind] {
			return fmt.Errorf("%s row count mismatch: source=%d projected=%d", source.Kind, counts[source.Kind], projected)
		}
	}
	if err = db.Close(); err != nil {
		return fmt.Errorf("close migration database: %w", err)
	}
	closed = true
	if err = os.Chmod(tmpPath, 0o600); err != nil {
		return fmt.Errorf("protect migration database: %w", err)
	}
	if _, err = os.Lstat(dbPath); err == nil {
		return fmt.Errorf("SQLite database appeared during migration: %s", dbPath)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// A link publishes the fully closed database without replacing an existing
	// destination, unlike rename on POSIX. Both paths are in the same directory.
	if err = os.Link(tmpPath, dbPath); err != nil {
		return fmt.Errorf("publish SQLite database: %w", err)
	}
	return writeJSON(sqliteMigrationReport{State: "complete", Database: dbPath, BackupDir: snapshot.Directory, SourceRows: counts})
}

// A repeat invocation is a read-only no-op only when every original dataset
// matches the completed projection. Never re-import into a live database.
func verifyCompletedMigration(ctx context.Context, path string, sources []store.LegacySource) (map[store.LegacyKind]int, error) {
	uriPath := filepath.ToSlash(path)
	if !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	u := url.URL{Scheme: "file", Path: uriPath, RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	defer db.Close()
	var total int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM legacy_sources").Scan(&total); err != nil {
		return nil, err
	}
	if total != len(sources) {
		return nil, errors.New("legacy source set differs from completed migration")
	}
	counts := make(map[store.LegacyKind]int, len(sources))
	for _, source := range sources {
		f, err := os.Open(source.Path)
		if err != nil {
			return nil, err
		}
		h := sha256.New()
		_, copyErr := media.CopyStream(ctx, h, f)
		if err := errors.Join(copyErr, f.Close()); err != nil {
			return nil, err
		}
		var digest string
		var count, actual int
		err = db.QueryRowContext(ctx, `SELECT s.sha256,s.record_count,
			(SELECT count(*) FROM legacy_records r WHERE r.source_kind=s.source_kind)
			FROM legacy_sources s JOIN legacy_projections p
			ON p.source_kind=s.source_kind AND p.sha256=s.sha256 AND p.record_count=s.record_count
			WHERE s.source_kind=?`, source.Kind).Scan(&digest, &count, &actual)
		if err != nil {
			return nil, err
		}
		if digest != hex.EncodeToString(h.Sum(nil)) || count != actual {
			return nil, fmt.Errorf("legacy %s differs from completed migration", source.Kind)
		}
		counts[source.Kind] = count
	}
	return counts, nil
}

func sqliteMigrationSources(root, explicitConfig string) ([]store.LegacySource, error) {
	stateDir := filepath.Join(root, "state")
	var sources []store.LegacySource
	for _, spec := range []struct {
		kind       store.LegacyKind
		candidates []string
	}{
		{store.LegacyTaskLedger, []string{filepath.Join(stateDir, "task-ledger.json"), filepath.Join(root, "task-ledger.json")}},
		{store.LegacyArchive, []string{filepath.Join(stateDir, "collector-archive.json"), filepath.Join(stateDir, "archive.json"), filepath.Join(root, "archive.json")}},
		{store.LegacyReplayCache, []string{filepath.Join(stateDir, "collector-replay-cache.json"), filepath.Join(stateDir, "replay-cache.json"), filepath.Join(root, "replay-cache.json")}},
	} {
		path, err := uniqueExistingFile(spec.kind, spec.candidates)
		if err != nil {
			return nil, err
		}
		if path != "" {
			sources = append(sources, store.LegacySource{Kind: spec.kind, Path: path})
		}
	}
	replayLedgerPath, err := configuredCollectorReplayLedger(root, explicitConfig)
	if err != nil {
		return nil, err
	}
	if replayLedgerPath != "" {
		info, statErr := os.Lstat(replayLedgerPath)
		if statErr == nil {
			if !info.Mode().IsRegular() {
				return nil, errors.New("collector replay ledger source is not a regular file")
			}
			sources = append(sources, store.LegacySource{Kind: store.LegacyReplayLedger, Path: replayLedgerPath})
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return nil, statErr
		}
	}
	opsAccountsPath, err := configuredOpsAccountsFile(root, explicitConfig)
	if err != nil {
		return nil, err
	}
	if opsAccountsPath != "" {
		info, statErr := os.Lstat(opsAccountsPath)
		if statErr == nil {
			if !info.Mode().IsRegular() {
				return nil, errors.New("ops accounts source is not a regular file")
			}
			sources = append(sources, store.LegacySource{Kind: store.LegacyOpsAccounts, Path: opsAccountsPath})
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return nil, statErr
		}
	}
	poolManifestPath, poolStatePath, err := configuredInstagramPoolPaths(root, explicitConfig)
	if err != nil {
		return nil, err
	}
	if poolManifestPath != "" {
		if info, statErr := os.Lstat(poolManifestPath); statErr == nil {
			if !info.Mode().IsRegular() {
				return nil, errors.New("Instagram pool manifest is not a regular file")
			}
			sources = append(sources, store.LegacySource{Kind: store.LegacyInstagramPoolManifest, Path: poolManifestPath})
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return nil, statErr
		}
	}
	if poolStatePath != "" {
		if info, statErr := os.Lstat(poolStatePath); statErr == nil {
			if !info.Mode().IsRegular() || info.Size() > 1<<20 {
				return nil, errors.New("Instagram pool state is not a regular file")
			}
			sources = append(sources, store.LegacySource{Kind: store.LegacyInstagramPoolState, Path: poolStatePath})
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return nil, statErr
		}
	}
	collectorStatePath, err := configuredCollectorState(root, explicitConfig)
	if err != nil {
		return nil, err
	}
	if collectorStatePath != "" {
		info, statErr := os.Lstat(collectorStatePath)
		if statErr == nil {
			if !info.Mode().IsRegular() {
				return nil, errors.New("collector state source is not a regular file")
			}
			sources = append(sources, store.LegacySource{Kind: store.LegacyCollectorState, Path: collectorStatePath})
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return nil, statErr
		}
	}
	sessionPath, err := configuredSessionState(root, explicitConfig)
	if err != nil {
		return nil, err
	}
	if sessionPath != "" {
		if info, statErr := os.Lstat(sessionPath); statErr == nil && info.Mode().IsRegular() {
			sources = append(sources, store.LegacySource{Kind: store.LegacyPlatformSession, Path: sessionPath})
		} else if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
			return nil, statErr
		}
	}
	return sources, nil
}

func configuredInstagramPoolPaths(root, explicitConfig string) (string, string, error) {
	configPath := strings.TrimSpace(explicitConfig)
	if configPath == "" {
		configPath = filepath.Join(root, "config", "config.yaml")
	}
	manifestPath := ""
	if _, err := os.Stat(configPath); err == nil {
		cfg, err := gotobotconfig.LoadWithOptions(configPath, gotobotconfig.LoadOptions{DataDir: root})
		if err != nil {
			return "", "", fmt.Errorf("load config for Instagram pool migration: %w", err)
		}
		manifestPath = strings.TrimSpace(cfg.InstagramPoolManifest)
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", "", err
	}
	if manifestPath == "" {
		fallback := filepath.Join(root, "config", "instagram-pool-manifest.json")
		if _, err := os.Stat(fallback); err == nil {
			manifestPath = fallback
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", "", err
		}
	}
	if manifestPath == "" {
		return "", "", nil
	}
	manifestPath = filepath.Clean(manifestPath)
	info, err := os.Lstat(manifestPath)
	if errors.Is(err, os.ErrNotExist) {
		return manifestPath, "", nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return "", "", errors.New("Instagram pool manifest unavailable or unsafe")
	}
	raw, err := media.ReadBoundedFile(manifestPath, 1<<20)
	if err != nil {
		return "", "", err
	}
	var manifest struct {
		StateFile string `json:"state_file"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil || strings.TrimSpace(manifest.StateFile) == "" || !filepath.IsAbs(manifest.StateFile) {
		return "", "", errors.New("Instagram pool manifest state_file is invalid")
	}
	statePath := filepath.Clean(manifest.StateFile)
	if statePath == manifestPath {
		return "", "", errors.New("Instagram pool state_file cannot overwrite its manifest")
	}
	return manifestPath, statePath, nil
}

func configuredOpsAccountsFile(root, explicitConfig string) (string, error) {
	configPath := strings.TrimSpace(explicitConfig)
	if configPath == "" {
		configPath = filepath.Join(root, "config", "config.yaml")
	}
	if _, err := os.Stat(configPath); err == nil {
		cfg, err := gotobotconfig.LoadWithOptions(configPath, gotobotconfig.LoadOptions{DataDir: root})
		if err != nil {
			return "", fmt.Errorf("load config for ops account migration: %w", err)
		}
		if strings.TrimSpace(cfg.OpsAccountsFile) != "" {
			return filepath.Clean(cfg.OpsAccountsFile), nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	fallback := filepath.Join(root, "state", "ops-accounts.json")
	if _, err := os.Stat(fallback); err == nil {
		return fallback, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	return "", nil
}

func configuredCollectorReplayLedger(root, explicitConfig string) (string, error) {
	configPath := strings.TrimSpace(explicitConfig)
	if configPath == "" {
		configPath = filepath.Join(root, "config", "config.yaml")
	}
	if _, err := os.Stat(configPath); err == nil {
		cfg, err := gotobotconfig.LoadWithOptions(configPath, gotobotconfig.LoadOptions{DataDir: root})
		if err != nil {
			return "", fmt.Errorf("load config for collector replay migration: %w", err)
		}
		if strings.TrimSpace(cfg.CollectorReplayFile) != "" {
			return filepath.Clean(cfg.CollectorReplayFile), nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	fallback := filepath.Join(root, "state", "collector-replay.json")
	if _, err := os.Stat(fallback); err == nil {
		return fallback, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	return "", nil
}

func configuredCollectorState(root, explicitConfig string) (string, error) {
	configPath := strings.TrimSpace(explicitConfig)
	if configPath == "" {
		configPath = filepath.Join(root, "config", "config.yaml")
	}
	if _, err := os.Stat(configPath); err == nil {
		cfg, err := gotobotconfig.LoadWithOptions(configPath, gotobotconfig.LoadOptions{DataDir: root})
		if err != nil {
			return "", fmt.Errorf("load config for collector state migration: %w", err)
		}
		if strings.TrimSpace(cfg.CollectorStateFile) != "" {
			return filepath.Clean(cfg.CollectorStateFile), nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	fallback := filepath.Join(root, "state", "collector-state.json")
	if _, err := os.Stat(fallback); err == nil {
		return fallback, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	return "", nil
}

func uniqueExistingFile(kind store.LegacyKind, candidates []string) (string, error) {
	var found string
	for _, candidate := range candidates {
		info, err := os.Lstat(candidate)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("legacy %s source is not a regular file: %s", kind, candidate)
		}
		if found != "" && filepath.Clean(found) != filepath.Clean(candidate) {
			return "", fmt.Errorf("multiple legacy %s sources found; resolve ambiguity before migration", kind)
		}
		found = candidate
	}
	return found, nil
}

func configuredSessionState(root, explicitConfig string) (string, error) {
	configPath := strings.TrimSpace(explicitConfig)
	if configPath == "" {
		configPath = filepath.Join(root, "config", "config.yaml")
	}
	if _, err := os.Stat(configPath); err == nil {
		cfg, err := gotobotconfig.LoadWithOptions(configPath, gotobotconfig.LoadOptions{DataDir: root})
		if err != nil {
			return "", fmt.Errorf("load config for session migration: %w", err)
		}
		if strings.TrimSpace(cfg.InstagramSessionStateFile) != "" {
			return filepath.Clean(cfg.InstagramSessionStateFile), nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	fallback := filepath.Join(root, "state", "instagram-session.json")
	if _, err := os.Stat(fallback); err == nil {
		return fallback, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	return "", nil
}

func verifySQLiteMigrationSpace(targetDir string, sources []store.LegacySource) error {
	var sourceBytes int64
	for _, source := range sources {
		info, err := os.Stat(source.Path)
		if err != nil {
			return err
		}
		sourceBytes += info.Size()
	}
	free, err := freeDiskBytes(targetDir)
	if err != nil {
		return fmt.Errorf("check migration disk space: %w", err)
	}
	required := sourceBytes*3 + 16*1024*1024
	if free < required {
		return fmt.Errorf("insufficient disk space for SQLite migration: free=%d required=%d", free, required)
	}
	return nil
}
