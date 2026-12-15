// Command gotorelay-data manages the unified GotoRelay runtime data directory:
// layout detection, migration, verified backups, restores/rollbacks and
// lifecycle cleanup. It never deletes source data unless the operator asks.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gotobot/internal/scheduler/tasks"
	"gotobot/internal/store/datadir"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "detect":
		err = runDetect(os.Args[2:])
	case "status":
		err = runStatus(os.Args[2:])
	case "init":
		err = runInit(os.Args[2:])
	case "migrate":
		err = runMigrate(os.Args[2:])
	case "migrate-sqlite":
		err = runMigrateSQLite(os.Args[2:])
	case "cleanup":
		err = runCleanup(os.Args[2:])
	case "backup":
		err = runBackup(os.Args[2:])
	case "verify":
		err = runVerify(os.Args[2:])
	case "restore":
		err = runRestore(os.Args[2:], false)
	case "rollback":
		err = runRestore(os.Args[2:], true)
	case "lifecycle":
		err = runLifecycle(os.Args[2:])
	case "help", "-h", "--help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", os.Args[1])
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "gotorelay-data:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `usage: gotorelay-data <command> [flags]

commands:
  detect      identify a legacy or unified data layout
  status      print the resolved data layout for a process context
  init        create the unified directory tree
  migrate     plan or apply a legacy-directory migration (dry-run by default)
  migrate-sqlite  back up and atomically import legacy JSON state into SQLite
  cleanup     run the guarded legacy task-artifact janitor during maintenance
  backup      create a slim or full verified snapshot
  verify      verify a backup manifest and every stored file
  restore     restore a snapshot, merging the task ledger
  rollback    restore a snapshot with replace semantics, merging the ledger
  lifecycle   expire old cache/log (and optional tmp) files

Run "gotorelay-data <command> -h" for command flags.`)
}

func runCleanup(args []string) error {
	fs := flag.NewFlagSet("cleanup", flag.ContinueOnError)
	ledgerPath := fs.String("ledger", "", "legacy JSON task-ledger.json path (must be authoritative and offline)")
	var roots []string
	fs.Func("root", "explicit bot-managed cleanup root (repeat for each allowed directory)", func(value string) error {
		value = strings.TrimSpace(value)
		if value == "" {
			return errors.New("cleanup root cannot be empty")
		}
		roots = append(roots, value)
		return nil
	})
	offlineConfirmed := fs.Bool("offline-confirmed", false, "confirm GotoBot, collectors, recorders and upload timers are stopped")
	resumeUnsafeRoot := fs.Bool("resume-unsafe-root", false, "wake only fingerprint-verified cleanup retries blocked by a previous root allowlist")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*ledgerPath) == "" || len(roots) == 0 {
		return errors.New("cleanup requires --ledger and at least one --root")
	}
	if !*offlineConfirmed {
		return errors.New("cleanup requires --offline-confirmed after stopping GotoBot, collectors, recorders and upload timers")
	}
	for _, root := range roots {
		if !filepath.IsAbs(root) {
			return errors.New("cleanup roots must be absolute paths")
		}
		info, err := os.Lstat(root)
		if err != nil {
			return fmt.Errorf("inspect cleanup root: %w", err)
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("cleanup roots must be existing non-symlink directories")
		}
	}
	ledgerInfo, err := os.Lstat(*ledgerPath)
	if err != nil {
		return fmt.Errorf("inspect task ledger: %w", err)
	}
	if !ledgerInfo.Mode().IsRegular() || ledgerInfo.Mode()&os.ModeSymlink != 0 {
		return errors.New("cleanup task ledger must be a regular non-symlink file")
	}
	if _, err := os.Lstat(filepath.Join(filepath.Dir(*ledgerPath), "gotorelay.db")); err == nil {
		return errors.New("refusing legacy JSON cleanup because a SQLite runtime database exists")
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("inspect SQLite runtime database: %w", err)
	}
	ledger, err := tasks.NewLedger(*ledgerPath)
	if err != nil {
		return fmt.Errorf("open legacy task ledger: %w", err)
	}
	janitor := tasks.NewJanitorWithRoots(ledger, roots, time.Minute)
	now := time.Now().UTC()
	woken := 0
	if *resumeUnsafeRoot {
		woken, err = janitor.WakeUnsafeRootRetries(now)
		if err != nil {
			return fmt.Errorf("wake verified cleanup retries: %w", err)
		}
	}
	cleanupErr := janitor.CleanExpired(now)
	state := "complete"
	if cleanupErr != nil {
		state = "partial"
	}
	counts := map[string]int{}
	for _, record := range ledger.Records() {
		counts[string(record.Status)]++
	}
	if err := writeJSON(map[string]any{
		"state": state, "woken_unsafe_root_retries": woken,
		"task_status_counts": counts,
	}); err != nil {
		return err
	}
	return cleanupErr
}

func writeJSON(value any) error {
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}

func runDetect(args []string) error {
	fs := flag.NewFlagSet("detect", flag.ContinueOnError)
	root := fs.String("root", "", "legacy root to inspect (default: current and executable directories)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	var result datadir.LegacyLayout
	if *root != "" {
		result = datadir.DetectLegacy(*root)
	} else {
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		exe, _ := os.Executable()
		result = datadir.DetectLegacyRoots(cwd, filepath.Dir(exe))
	}
	if err := writeJSON(struct {
		Schema int                  `json:"schema"`
		Legacy datadir.LegacyLayout `json:"legacy"`
		Paths  map[string]string    `json:"paths,omitempty"`
	}{datadir.SchemaVersion, result, pathsFor(result)}); err != nil {
		return err
	}
	if !result.Found {
		return errors.New("no legacy data layout detected")
	}
	return nil
}

func pathsFor(layout datadir.LegacyLayout) map[string]string {
	if !layout.Found {
		return nil
	}
	return datadir.LegacyServicePaths(layout.Root)
}

func runStatus(args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	dataDir := fs.String("data-dir", "", "explicit data root")
	configPath := fs.String("config", "", "explicit configuration path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	resolution, err := datadir.Resolve(datadir.Options{ExplicitRoot: *dataDir, ConfigPath: *configPath, ConfigPathExplicit: *configPath != ""})
	if err != nil {
		return err
	}
	return writeJSON(datadir.StatusOf(resolution))
}

func runInit(args []string) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	dataDir := fs.String("data-dir", "", "data root (default: GOTORELAY_DATA_DIR or platform default)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	resolution, err := datadir.Resolve(datadir.Options{ExplicitRoot: *dataDir})
	if err != nil {
		return err
	}
	if resolution.Legacy {
		return fmt.Errorf("refusing to initialize a unified layout over detected legacy root %s; run migrate instead", resolution.LegacyRoot)
	}
	if err := resolution.Layout.Ensure(); err != nil {
		return err
	}
	return writeJSON(map[string]any{"schema": datadir.SchemaVersion, "state": "initialized", "layout": resolution.Layout})
}

type migrateReportFile struct {
	Schema int                     `json:"schema"`
	State  string                  `json:"state"`
	Report datadir.MigrationReport `json:"report"`
}

func runMigrate(args []string) error {
	fs := flag.NewFlagSet("migrate", flag.ContinueOnError)
	from := fs.String("from", "", "legacy source root")
	to := fs.String("to", "", "unified target root")
	service := fs.String("service", "gotobot", "gotobot, monitor, showroom or streamlink")
	apply := fs.Bool("apply", false, "apply the migration (default: dry-run)")
	onConflict := fs.String("on-conflict", "fail", "fail, keep or overwrite")
	reportPath := fs.String("report", "", "optional path for a JSON report")
	failAfter := fs.Int("fail-after", 0, "test hook: interrupt after N file operations")
	allowActiveSource := fs.Bool("allow-active-source", false, "skip the source stability probe (explicit override)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *from == "" || *to == "" {
		return errors.New("migrate requires --from and --to")
	}
	plan, err := datadir.BuildMigrationPlan(*from, *to, *service)
	if err != nil {
		return err
	}
	if *apply {
		_, preflightErr := datadir.ApplyMigration(plan, datadir.MigrationOptions{OnConflict: *onConflict, DryRun: true})
		if preflightErr == nil && (len(plan.Conflicts) == 0 || *onConflict != "fail") {
			layout := datadir.NewLayout(*to)
			if err := layout.Ensure(); err != nil {
				return err
			}
		}
	}
	report, err := datadir.ApplyMigration(plan, datadir.MigrationOptions{
		OnConflict:        *onConflict,
		DryRun:            !*apply,
		FailAfter:         *failAfter,
		AllowActiveSource: *allowActiveSource,
	})
	wrapper := migrateReportFile{Schema: datadir.SchemaVersion, State: report.State, Report: report}
	if *reportPath != "" {
		if writeErr := writeJSONFile(*reportPath, wrapper); writeErr != nil {
			return writeErr
		}
	}
	if writeErr := writeJSON(wrapper); writeErr != nil {
		return writeErr
	}
	return err
}

func runBackup(args []string) error {
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	dataDir := fs.String("data-dir", "", "data root (default: GOTORELAY_DATA_DIR or platform default)")
	mode := fs.String("mode", datadir.BackupSlim, "slim (config/credentials/state) or full (also media/logs/cache)")
	out := fs.String("out", "", "backup output directory (default: <data>/backups/<timestamp>)")
	service := fs.String("service", "gotobot", "source service layout: gotobot, monitor, showroom or streamlink")
	quiescent := fs.Bool("require-quiescent", false, "use a longer stability probe before the backup")
	allowActive := fs.Bool("allow-active", false, "skip the cross-file stability fence (explicit override)")
	configPath := fs.String("config", "", "GotoBot config path (default: resolved data config)")
	fs.Bool("skip-redis", false, "deprecated compatibility flag")
	requireRedis := fs.Bool("require-redis", false, "require a legacy Redis snapshot (use the pre-cutover tool)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	resolution, err := resolveContext(*dataDir, *configPath)
	if err != nil {
		return err
	}
	root := resolution.Layout.Root
	if resolution.Legacy {
		root = resolution.LegacyRoot
	}
	outDir := *out
	if outDir == "" {
		outDir = filepath.Join(root, "backups", "gotorelay-"+time.Now().UTC().Format("20060102-150405"))
	}
	if *requireRedis {
		return errors.New("legacy Redis capture has retired; export queue evidence with the pre-cutover gotorelay-data backup --require-redis")
	}
	manifest, err := datadir.CreateBackup(root, outDir, datadir.BackupOptions{
		Mode: *mode, Service: *service, RequireQuiescent: *quiescent, AllowActive: *allowActive,
	})
	if err != nil {
		return err
	}
	return writeJSON(map[string]any{"schema": datadir.SchemaVersion, "state": "complete", "backup_dir": outDir, "manifest": manifest})
}

func runVerify(args []string) error {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	backupDir := fs.String("backup", "", "backup directory containing manifest.json")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *backupDir == "" {
		return errors.New("verify requires --backup")
	}
	manifest, err := datadir.VerifyBackup(*backupDir)
	if err != nil {
		return err
	}
	result := map[string]any{"schema": datadir.SchemaVersion, "state": "verified", "files": len(manifest.Files), "mode": manifest.Mode}
	if manifest.Redis != nil {
		result["redis"] = manifest.Redis
	}
	return writeJSON(result)
}

func runRestore(args []string, rollback bool) error {
	name := "restore"
	if rollback {
		name = "rollback"
	}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	backupDir := fs.String("backup", "", "backup directory containing manifest.json")
	dataDir := fs.String("data-dir", "", "data root (default: GOTORELAY_DATA_DIR or platform default)")
	replace := fs.Bool("replace", rollback, "replace existing non-ledger files")
	allowConflicts := fs.Bool("allow-conflicts", false, "keep existing conflicting files instead of aborting")
	allowNewer := fs.Bool("allow-newer", false, "overwrite target files newer than the backup after explicit review")
	allowActive := fs.Bool("allow-active", false, "skip the target stability probe (explicit override)")
	apply := fs.Bool("apply", false, "write changes (default: dry-run)")
	dryRun := fs.Bool("dry-run", false, "print the plan without writing")
	failAfter := fs.Int("fail-after", 0, "test hook: interrupt after N writes")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *apply && *dryRun {
		return errors.New("--apply and --dry-run are mutually exclusive")
	}
	if *backupDir == "" {
		return errors.New(name + " requires --backup")
	}
	root, err := resolveRoot(*dataDir)
	if err != nil {
		return err
	}
	report, err := datadir.RestoreBackup(*backupDir, root, datadir.RestoreOptions{
		Apply: *apply, Replace: *replace, DryRun: *dryRun || !*apply,
		AllowConflicts: *allowConflicts, AllowNewer: *allowNewer, AllowActive: *allowActive,
		FailAfter: *failAfter,
	})
	wrapper := map[string]any{"schema": datadir.SchemaVersion, "state": report.State, "report": report}
	if writeErr := writeJSON(wrapper); writeErr != nil {
		return writeErr
	}
	return err
}

func runLifecycle(args []string) error {
	fs := flag.NewFlagSet("lifecycle", flag.ContinueOnError)
	dataDir := fs.String("data-dir", "", "data root")
	cacheRetention := fs.Duration("cache-retention", datadir.DefaultCacheRetention, "cache retention")
	logRetention := fs.Duration("log-retention", datadir.DefaultLogRetention, "log retention")
	tempRetention := fs.Duration("temp-retention", datadir.DefaultTempRetention, "tmp retention when --include-tmp is set")
	includeTemp := fs.Bool("include-tmp", false, "also expire unreferenced tmp files")
	allowActive := fs.Bool("allow-active", false, "skip the tmp stability probe (explicit override)")
	apply := fs.Bool("apply", false, "delete expired files (default: dry-run)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	root, err := resolveRoot(*dataDir)
	if err != nil {
		return err
	}
	report, err := datadir.Cleanup(datadir.NewLayout(root), datadir.LifecycleOptions{
		CacheRetention: *cacheRetention,
		LogRetention:   *logRetention,
		TempRetention:  *tempRetention,
		IncludeTemp:    *includeTemp,
		AllowActive:    *allowActive,
		DryRun:         !*apply,
	})
	if err != nil {
		_ = writeJSON(report)
		return err
	}
	return writeJSON(report)
}

func resolveRoot(explicit string) (string, error) {
	resolution, err := resolveContext(explicit, "")
	if err != nil {
		return "", err
	}
	if resolution.Legacy {
		return resolution.LegacyRoot, nil
	}
	return resolution.Layout.Root, nil
}

func resolveContext(explicitData, explicitConfig string) (datadir.Resolution, error) {
	return datadir.Resolve(datadir.Options{
		ExplicitRoot:       explicitData,
		ConfigPath:         explicitConfig,
		ConfigPathExplicit: strings.TrimSpace(explicitConfig) != "",
	})
}

func writeJSONFile(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o600)
}
