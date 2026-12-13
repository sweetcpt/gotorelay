// Command migration-preflight checks a normalized, private snapshot without
// changing configuration, ledgers, archives, services or source data.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"gotobot/internal/collector/migration"

	"gotobot/internal/media"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("migration-preflight", flag.ContinueOnError)
	flags.SetOutput(stderr)
	snapshotPath := flags.String("snapshot", "", "private normalized snapshot JSON")
	goConfigPath := flags.String("go-config", "", "read-only Go config copy")
	monitorConfigPath := flags.String("monitor-config", "", "read-only Monitor config copy")
	sourceRegistryPath := flags.String("source-registry", "", "read-only Source Registry copy")
	opsAccountsPath := flags.String("ops-accounts", "", "read-only delivery account/rules copy")
	legacySeenPath := flags.String("legacy-seen", "", "read-only Monitor seen journal copy")
	collectorStatePath := flags.String("collector-state", "", "read-only Go collector state copy")
	archivePath := flags.String("archive", "", "read-only Go Archive copy")
	taskLedgerPath := flags.String("task-ledger", "", "read-only Go task ledger copy")
	tiktokStatePath := flags.String("tiktok-state", "", "read-only TikTok state export, required when TikTok sources exist")
	stateCopyDir := flags.String("state-copy-dir", "", "directory containing read-only copies of configured state files")
	instagramPoolManifestPath := flags.String("instagram-pool-manifest", "", "read-only Instagram shared-pool manifest copy")
	instagramPoolStatePath := flags.String("instagram-pool-state", "", "read-only Instagram shared-pool state copy")
	drainSnapshotPath := flags.String("drain-snapshot", "", "private drain observation JSON")
	rollbackDir := flags.String("rollback-dir", "", "directory containing named rollback copies")
	dryRun := flags.Bool("dry-run", false, "required; validates only and never writes")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 || !*dryRun {
		printUsage(stderr)
		return 2
	}
	fileInputs := fileInputs{
		GoConfig: *goConfigPath, MonitorConfig: *monitorConfigPath, SourceRegistry: *sourceRegistryPath,
		OpsAccounts: *opsAccountsPath, LegacySeen: *legacySeenPath, CollectorState: *collectorStatePath,
		Archive: *archivePath, TaskLedger: *taskLedgerPath, TikTokState: *tiktokStatePath,
		StateCopyDir:          *stateCopyDir,
		InstagramPoolManifest: *instagramPoolManifestPath, InstagramPoolState: *instagramPoolStatePath,
		DrainSnapshot: *drainSnapshotPath, RollbackDir: *rollbackDir,
	}
	var snapshot migration.BatchSnapshot
	if *snapshotPath != "" {
		if fileInputs.provided() {
			fmt.Fprintln(stderr, "choose either -snapshot or read-only config/state file inputs")
			return 2
		}
		data, err := media.ReadBoundedFile(*snapshotPath, 32<<20)
		if err != nil {
			fmt.Fprintln(stderr, "cannot read migration snapshot")
			return 1
		}
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&snapshot); err != nil {
			fmt.Fprintln(stderr, "migration snapshot is invalid")
			return 1
		}
		var trailing any
		if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
			fmt.Fprintln(stderr, "migration snapshot has trailing data")
			return 1
		}
	} else {
		var err error
		snapshot, err = buildSnapshotFromFiles(fileInputs)
		if err != nil {
			fmt.Fprintln(stderr, "read-only migration inputs are incomplete or invalid")
			return 1
		}
	}
	report, err := migration.BuildBatchPreflight(snapshot)
	if err != nil {
		fmt.Fprintln(stderr, "migration snapshot failed validation")
		return 1
	}
	encoded, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		fmt.Fprintln(stderr, "cannot encode migration report")
		return 1
	}
	if _, err := fmt.Fprintln(stdout, string(encoded)); err != nil {
		fmt.Fprintln(stderr, "cannot write migration report")
		return 1
	}
	if !report.ReadyForCutover {
		return 3
	}
	return 0
}

func printUsage(stderr io.Writer) {
	fmt.Fprintln(stderr, "usage: migration-preflight -snapshot <private.json> -dry-run")
	fmt.Fprintln(stderr, "   or: migration-preflight -go-config <copy> -monitor-config <copy> -state-copy-dir <dir> -drain-snapshot <copy> -rollback-dir <dir> -dry-run")
}

func (in fileInputs) provided() bool {
	for _, value := range []string{in.GoConfig, in.MonitorConfig, in.SourceRegistry, in.OpsAccounts, in.LegacySeen, in.CollectorState, in.Archive, in.TaskLedger, in.TikTokState, in.StateCopyDir, in.InstagramPoolManifest, in.InstagramPoolState, in.DrainSnapshot, in.RollbackDir} {
		if strings.TrimSpace(value) != "" {
			return true
		}
	}
	return false
}
