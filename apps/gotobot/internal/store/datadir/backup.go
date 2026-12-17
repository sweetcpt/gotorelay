package datadir

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gotobot/internal/media"
)

// Backup modes.
const (
	BackupSlim = "slim"
	BackupFull = "full"
)

// BackupFile describes one durable file captured by a backup manifest.
type BackupFile struct {
	Path        string    `json:"path"`
	Destination string    `json:"destination"`
	Category    string    `json:"category"`
	Size        int64     `json:"size"`
	SHA256      string    `json:"sha256"`
	Mode        uint32    `json:"mode"`
	ModTime     time.Time `json:"mod_time"`
}

// BackupRedisInfo is compact queue evidence recorded in the manifest.
type BackupRedisInfo struct {
	State    string `json:"state"`
	Path     string `json:"path,omitempty"`
	KeyCount int    `json:"key_count"`
	Error    string `json:"error,omitempty"`
	Note     string `json:"note,omitempty"`
}

// BackupManifest is the authoritative inventory of a backup.
type BackupManifest struct {
	Schema            int              `json:"schema"`
	Tool              string           `json:"tool"`
	Mode              string           `json:"mode"`
	Service           string           `json:"service"`
	CreatedAt         time.Time        `json:"created_at"`
	SourceRoot        string           `json:"source_root"`
	SourceFingerprint string           `json:"source_fingerprint,omitempty"`
	Files             []BackupFile     `json:"files"`
	Excluded          []string         `json:"excluded,omitempty"`
	Redis             *BackupRedisInfo `json:"redis,omitempty"`
}

// BackupOptions configures snapshot creation.
type BackupOptions struct {
	Mode             string
	Service          string
	RequireQuiescent bool
	AllowActive      bool // skip the cross-file stability fence (explicit operator override)
}

// RestoreOptions configures restore/rollback. Writes require Apply=true; the
// task ledger is always merged so an old snapshot can never erase newer tasks
// or delivery receipts. Newer target files require AllowNewer.
type RestoreOptions struct {
	Apply          bool // explicit authorization to write
	Replace        bool
	DryRun         bool
	AllowConflicts bool
	AllowNewer     bool
	AllowActive    bool // skip the target stability probe (explicit operator override)
	FailAfter      int  // test hook: abort after N writes; 0 disables
	NoPathRewrite  bool // keep absolute path references from the backup
}

// RestoreReport is the result of a restore or rollback.
type RestoreReport struct {
	Schema         int      `json:"schema"`
	State          string   `json:"state"`
	BackupDir      string   `json:"backup_dir"`
	TargetRoot     string   `json:"target_root"`
	Copied         int      `json:"copied"`
	Merged         int      `json:"merged"`
	Skipped        int      `json:"skipped"`
	Overwritten    int      `json:"overwritten"`
	KeptExisting   []string `json:"kept_existing,omitempty"`
	Newer          []string `json:"newer_targets,omitempty"`
	Errors         []string `json:"errors,omitempty"`
	Verified       bool     `json:"verified"`
	Remaining      int      `json:"remaining_files"`
	LedgerAdded    int      `json:"ledger_records_added"`
	LedgerKept     int      `json:"ledger_records_kept"`
	LedgerExisting int      `json:"ledger_records_existing"`
	PathRewrite    bool     `json:"path_rewrite"`
	PathRewrites   int      `json:"path_rewrites"`
}

// CreateBackup captures a consistent snapshot. Every file is read once while
// hashing and its size/mtime are checked before and after the read; a file that
// changes mid-copy aborts the backup instead of recording a torn snapshot.
func CreateBackup(root, outDir string, opts BackupOptions) (manifest BackupManifest, err error) {
	manifest = BackupManifest{
		Schema:     SchemaVersion,
		Tool:       "gotorelay-data",
		Mode:       strings.ToLower(strings.TrimSpace(opts.Mode)),
		Service:    normalizeService(opts.Service),
		CreatedAt:  time.Now().UTC(),
		SourceRoot: filepath.Clean(root),
	}
	if manifest.Mode == "" {
		manifest.Mode = BackupSlim
	}
	if manifest.Mode != BackupSlim && manifest.Mode != BackupFull {
		return manifest, fmt.Errorf("unsupported backup mode %q", opts.Mode)
	}
	if !dirExists(root) {
		return manifest, fmt.Errorf("data root %s does not exist", root)
	}
	outDir = filepath.Clean(outDir)
	if outDir == "" || outDir == "." {
		return manifest, errors.New("backup output directory is required")
	}
	if _, statErr := os.Lstat(outDir); statErr == nil {
		return manifest, fmt.Errorf("backup output %s already exists; refusing to overwrite a previous backup", outDir)
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return manifest, statErr
	}
	files, _, err := collectBackupFiles(root, manifest.Mode, outDir, manifest.Service)
	if err != nil {
		return manifest, err
	}
	if len(files) == 0 {
		return manifest, errors.New("no durable runtime files found; refusing to write an empty backup")
	}
	release, lockErr := acquireOperationLock(root, "backup")
	if lockErr != nil {
		return manifest, lockErr
	}
	defer func() { _ = release() }()
	if !opts.AllowActive {
		wait := 200 * time.Millisecond
		if opts.RequireQuiescent {
			wait = 500 * time.Millisecond
		}
		if err := waitStableTree(root, false, wait); err != nil {
			return manifest, err
		}
	}
	// The early scan rejects invalid paths before creating the lock directory.
	// Select the actual backup files under the lock to include new arrivals.
	files, excluded, err := collectBackupFiles(root, manifest.Mode, outDir, manifest.Service)
	if err != nil {
		return manifest, err
	}
	if len(files) == 0 {
		return manifest, errors.New("no durable runtime files found; refusing to write an empty backup")
	}
	if err := os.MkdirAll(filepath.Dir(outDir), 0o700); err != nil {
		return manifest, err
	}
	if err := os.Mkdir(outDir, 0o700); err != nil {
		return manifest, err
	}
	complete := false
	defer func() {
		if !complete {
			_ = os.RemoveAll(outDir)
		}
	}()
	manifest.Excluded = excluded
	sourceFingerprint := backupFileFingerprint(files)
	for _, item := range files {
		sourcePath, joinErr := secureJoin(root, item.Path)
		if joinErr != nil {
			return manifest, joinErr
		}
		destinationPath, joinErr := secureJoin(outDir, filepath.ToSlash(filepath.Join("files", filepath.FromSlash(item.Path))))
		if joinErr != nil {
			return manifest, joinErr
		}
		meta, copyErr := snapshotCopyFile(sourcePath, destinationPath, modeForCategory(item.Category))
		if copyErr != nil {
			return manifest, fmt.Errorf("backup %s: %w", item.Path, copyErr)
		}
		meta.Path = item.Path
		meta.Destination = item.Destination
		meta.Category = item.Category
		manifest.Files = append(manifest.Files, meta)
	}
	afterFiles, _, err := collectBackupFiles(root, manifest.Mode, outDir, manifest.Service)
	if err != nil {
		return manifest, err
	}
	if backupFileFingerprint(afterFiles) != sourceFingerprint {
		return manifest, errors.New("source data changed across the backup; no manifest was produced, stop producers and retry")
	}
	manifest.SourceFingerprint = sourceFingerprint
	sort.Slice(manifest.Files, func(i, j int) bool { return manifest.Files[i].Path < manifest.Files[j].Path })
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return manifest, err
	}
	manifestPath, err := secureJoin(outDir, "manifest.json")
	if err != nil {
		return manifest, err
	}
	if err := writeFileAtomic(manifestPath, data, 0o600); err != nil {
		return manifest, err
	}
	complete = true
	return manifest, nil
}

// VerifyBackup checks manifest integrity and every stored file checksum.
func VerifyBackup(backupDir string) (BackupManifest, error) {
	var manifest BackupManifest
	manifestPath, joinErr := secureJoin(backupDir, "manifest.json")
	if joinErr != nil {
		return manifest, joinErr
	}
	data, err := media.ReadBoundedFile(manifestPath, media.MaxMetadataFileBytes)
	if err != nil {
		return manifest, fmt.Errorf("read backup manifest: %w", err)
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		return manifest, fmt.Errorf("parse backup manifest: %w", err)
	}
	if manifest.Schema != SchemaVersion || (manifest.Mode != BackupSlim && manifest.Mode != BackupFull) {
		return manifest, errors.New("unsupported backup manifest schema or mode")
	}
	issues := make([]string, 0)
	seen := map[string]bool{}
	seenDestinations := map[string]bool{}
	for _, file := range manifest.Files {
		if seen[file.Path] {
			issues = append(issues, file.Path+": duplicate manifest path")
			continue
		}
		seen[file.Path] = true
		destination := file.Destination
		if destination == "" {
			destination = file.Path
		}
		if _, err := validateDestination(destination); err != nil {
			issues = append(issues, err.Error())
			continue
		}
		if _, err := validateDestination(file.Path); err != nil {
			issues = append(issues, err.Error())
			continue
		}
		key := destinationKey(destination)
		if seenDestinations[key] {
			issues = append(issues, destination+": duplicate manifest destination")
			continue
		}
		seenDestinations[key] = true
		path, joinErr := secureJoin(backupDir, filepath.ToSlash(filepath.Join("files", filepath.FromSlash(file.Path))))
		if joinErr != nil {
			issues = append(issues, file.Path+": "+joinErr.Error())
			continue
		}
		info, err := os.Lstat(path)
		if err != nil {
			issues = append(issues, file.Path+": missing")
			continue
		}
		if !info.Mode().IsRegular() {
			issues = append(issues, file.Path+": not a regular file")
			continue
		}
		if info.Size() != file.Size {
			issues = append(issues, file.Path+": size differs")
			continue
		}
		sum, err := fileSHA256(path)
		if err != nil {
			issues = append(issues, file.Path+": "+err.Error())
			continue
		}
		if sum != file.SHA256 {
			issues = append(issues, file.Path+": checksum differs")
		}
	}
	if len(issues) > 0 {
		sort.Strings(issues)
		return manifest, errors.New(strings.Join(issues, "; "))
	}
	if manifest.Redis != nil && manifest.Redis.State == "complete" {
		redisPath, joinErr := secureJoin(backupDir, manifest.Redis.Path)
		if joinErr != nil {
			return manifest, fmt.Errorf("redis snapshot path is unsafe: %w", joinErr)
		}
		if _, err := VerifyRedisSnapshot(redisPath); err != nil {
			return manifest, fmt.Errorf("redis snapshot verification failed: %w", err)
		}
	}
	return manifest, nil
}

// RestoreBackup restores a verified snapshot into a data root. Writes require
// Apply=true (the CLI defaults to a dry-run); the task ledger is merged
// record-by-record, and newer target files require AllowNewer.
func RestoreBackup(backupDir, targetRoot string, opts RestoreOptions) (RestoreReport, error) {
	report := RestoreReport{
		Schema:     SchemaVersion,
		BackupDir:  filepath.Clean(backupDir),
		TargetRoot: filepath.Clean(targetRoot),
	}
	manifest, err := VerifyBackup(backupDir)
	if err != nil {
		report.State = "verification-failed"
		report.Errors = append(report.Errors, err.Error())
		return report, err
	}
	if targetRoot == "" || targetRoot == "." {
		return report, errors.New("target data root is required")
	}
	dryRun := opts.DryRun || !opts.Apply
	rewritePaths := !opts.NoPathRewrite && !samePath(manifest.SourceRoot, targetRoot)
	report.PathRewrite = rewritePaths
	var release func() error
	if !dryRun {
		release, err = acquireOperationLock(targetRoot, "restore")
		if err != nil {
			report.State = "blocked"
			report.Errors = append(report.Errors, err.Error())
			return report, err
		}
		if !opts.AllowActive && dirExists(targetRoot) {
			if err := waitStableTree(targetRoot, true, 300*time.Millisecond); err != nil {
				report.State = "blocked"
				report.Errors = append(report.Errors, err.Error())
				return report, err
			}
		}
		defer func() { _ = release() }()
	}
	// Build the full plan first so conflicts can abort before any write.
	type restoreOp struct {
		file      BackupFile
		source    string
		target    string
		conflict  bool
		identical bool
		existed   bool
		newer     bool
	}
	ops := make([]restoreOp, 0, len(manifest.Files))
	seenDestinations := map[string]bool{}
	for _, file := range manifest.Files {
		destination := file.Destination
		if destination == "" {
			destination = file.Path
		}
		key := destinationKey(destination)
		if seenDestinations[key] {
			return report, fmt.Errorf("backup manifest contains duplicate destination %s", destination)
		}
		seenDestinations[key] = true
		target, joinErr := secureJoin(targetRoot, destination)
		if joinErr != nil {
			return report, joinErr
		}
		source, joinErr := secureJoin(backupDir, filepath.ToSlash(filepath.Join("files", filepath.FromSlash(file.Path))))
		if joinErr != nil {
			return report, joinErr
		}
		op := restoreOp{file: file, source: source, target: target}
		if info, statErr := os.Lstat(target); statErr == nil {
			op.existed = true
			if !info.Mode().IsRegular() {
				op.conflict = true
			} else if isLedgerPath(destination) {
				// Ledger merge is always safe; do not count it as a conflict.
				op.conflict = false
			} else {
				sum, hashErr := fileSHA256(target)
				if hashErr != nil {
					return report, hashErr
				}
				if sum == file.SHA256 {
					op.identical = true
				} else {
					op.newer = info.ModTime().After(manifest.CreatedAt)
					if op.newer {
						report.Newer = appendUnique(report.Newer, destination)
					}
					if !opts.Replace || (op.newer && !opts.AllowNewer) {
						op.conflict = true
					}
				}
			}
		}
		if op.conflict && !opts.AllowConflicts {
			report.KeptExisting = appendUnique(report.KeptExisting, destination)
		}
		ops = append(ops, op)
	}
	if len(report.Newer) > 0 && !opts.AllowNewer {
		report.State = "blocked"
		report.Errors = append(report.Errors, "newer business state exists in the target; review it and rerun with --allow-newer after explicit authorization")
		return report, errors.New("restore blocked by newer target files")
	}
	if len(report.KeptExisting) > 0 && !opts.AllowConflicts {
		report.State = "blocked"
		report.Errors = append(report.Errors, "destination files differ; rerun with --replace or --allow-conflicts after review")
		return report, errors.New("restore blocked by existing files")
	}
	if dryRun {
		report.State = "dry-run"
		for _, op := range ops {
			switch {
			case op.identical:
				report.Skipped++
			case op.conflict:
				report.KeptExisting = appendUnique(report.KeptExisting, op.file.Destination)
			case isLedgerPath(op.file.Destination):
				report.Merged++
			default:
				report.Remaining++
			}
		}
		return report, nil
	}
	operations := 0
	report.State = "restoring"
	for _, op := range ops {
		if opts.FailAfter > 0 && operations >= opts.FailAfter {
			report.State = "interrupted"
			report.Errors = append(report.Errors, fmt.Sprintf("test hook interrupted after %d writes", operations))
			return report, errors.New("restore interrupted")
		}
		if op.identical {
			if rewritePaths && rewritableCategory(op.file.Category) {
				_, _, changed, rewriteErr := rewriteFileInPlaceForService(op.target, manifest.SourceRoot, targetRoot, manifest.Service, false)
				if rewriteErr != nil {
					report.Errors = append(report.Errors, op.file.Destination+": "+rewriteErr.Error())
					report.State = "failed"
					return report, rewriteErr
				}
				if changed {
					report.PathRewrites++
				}
			}
			report.Skipped++
			continue
		}
		if isLedgerPath(op.file.Destination) {
			stats, err := mergeLedgerFile(op.source, op.target)
			if err != nil {
				report.Errors = append(report.Errors, op.file.Destination+": "+err.Error())
				report.State = "failed"
				return report, err
			}
			report.Merged++
			report.LedgerAdded += stats.Added
			report.LedgerKept += stats.Kept
			report.LedgerExisting = stats.Existing
			operations++
			if rewritePaths {
				_, _, changed, rewriteErr := rewriteFileInPlaceForService(op.target, manifest.SourceRoot, targetRoot, manifest.Service, false)
				if rewriteErr != nil {
					report.Errors = append(report.Errors, op.file.Destination+": "+rewriteErr.Error())
					report.State = "failed"
					return report, rewriteErr
				}
				if changed {
					report.PathRewrites++
				}
			}
			continue
		}
		if op.conflict {
			report.KeptExisting = appendUnique(report.KeptExisting, op.file.Destination)
			report.Skipped++
			continue
		}
		mode := os.FileMode(op.file.Mode)
		if mode == 0 {
			mode = modeForCategory(op.file.Category)
		}
		_, err := copyFileStable(op.source, op.target, mode, op.file.SHA256)
		if err != nil {
			report.Errors = append(report.Errors, op.file.Destination+": "+err.Error())
			report.State = "failed"
			return report, err
		}
		if rewritePaths && rewritableCategory(op.file.Category) {
			_, _, changed, rewriteErr := rewriteFileInPlaceForService(op.target, manifest.SourceRoot, targetRoot, manifest.Service, false)
			if rewriteErr != nil {
				report.Errors = append(report.Errors, op.file.Destination+": "+rewriteErr.Error())
				report.State = "failed"
				return report, rewriteErr
			}
			if changed {
				report.PathRewrites++
			}
		}
		if op.existed {
			report.Overwritten++
		} else {
			report.Copied++
		}
		operations++
	}
	if _, err := VerifyBackup(backupDir); err != nil {
		report.State = "verification-failed"
		report.Errors = append(report.Errors, "backup changed during restore: "+err.Error())
		return report, err
	}
	if err := verifyRestored(backupDir, manifest, targetRoot, rewritePaths); err != nil {
		report.State = "verification-failed"
		report.Errors = append(report.Errors, err.Error())
		return report, err
	}
	report.Verified = true
	report.State = "complete"
	return report, nil
}

func verifyRestored(backupDir string, manifest BackupManifest, targetRoot string, rewritePaths bool) error {
	issues := make([]string, 0)
	for _, file := range manifest.Files {
		destination := file.Destination
		if destination == "" {
			destination = file.Path
		}
		target := filepath.Join(targetRoot, filepath.FromSlash(destination))
		if isLedgerPath(destination) {
			source := filepath.Join(backupDir, "files", filepath.FromSlash(file.Path))
			if err := ledgerContains(target, source); err != nil {
				issues = append(issues, destination+": "+err.Error())
			}
			continue
		}
		source := filepath.Join(backupDir, "files", filepath.FromSlash(file.Path))
		want := file.SHA256
		if rewritePaths && rewritableCategory(file.Category) {
			if expected, err := expectedRestoredHash(source, manifest.SourceRoot, targetRoot, manifest.Service, true); err == nil {
				want = expected
			}
		}
		sum, err := fileSHA256(target)
		if err != nil {
			issues = append(issues, destination+": "+err.Error())
			continue
		}
		if sum != want {
			issues = append(issues, destination+": checksum differs")
		}
	}
	if len(issues) > 0 {
		sort.Strings(issues)
		return errors.New(strings.Join(issues, "; "))
	}
	return nil
}

// Rollback restores a full or slim snapshot with replace semantics while still
// merging the task ledger, preserving newer tasks and delivery receipts.
func Rollback(backupDir, targetRoot string) (RestoreReport, error) {
	return RestoreBackup(backupDir, targetRoot, RestoreOptions{Apply: true, Replace: true})
}

func collectBackupFiles(root, mode, outDir, service string) ([]BackupFile, []string, error) {
	var files []BackupFile
	excluded := map[string]bool{
		"backups": true, "tmp": mode != BackupFull, migrationDirName: true, ".gotorelay-locks": true,
		"cache":        mode != BackupFull,
		"node_modules": true, "__pycache__": true, ".git": true, "venv": true, ".venv": true,
	}
	protected := map[string]bool{}
	protectedDirs := map[string]bool{}
	if mode == BackupFull {
		var protectErr error
		protected, protectedDirs, protectErr = ledgerProtectedArtifacts(NewLayout(root), false)
		if protectErr != nil {
			return nil, nil, protectErr
		}
	}
	var excludedPaths []string
	destinationSources := map[string]string{}
	outDir = filepath.Clean(outDir)
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return relErr
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		if samePath(path, outDir) || within(path, outDir) {
			excludedPaths = append(excludedPaths, rel+"/ (backup output)")
			return filepath.SkipDir
		}
		if entry.Type()&os.ModeSymlink != 0 {
			excludedPaths = append(excludedPaths, rel+" (symlink)")
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() {
			lower := strings.ToLower(entry.Name())
			if excluded[lower] {
				excludedPaths = append(excludedPaths, rel+"/")
				return filepath.SkipDir
			}
			return nil
		}
		base := filepath.Base(rel)
		if shouldSkipBackupFile(base) {
			excludedPaths = append(excludedPaths, rel)
			return nil
		}
		inTemp := strings.HasPrefix(filepath.ToSlash(rel), "tmp/")
		if inTemp {
			if mode != BackupFull {
				excludedPaths = append(excludedPaths, rel)
				return nil
			}
			clean := filepath.Clean(path)
			if !protected[clean] && !insideAnyDir(clean, protectedDirs) {
				excludedPaths = append(excludedPaths, rel+" (unreferenced temporary file)")
				return nil
			}
		}
		category := classifyDataPath(service, rel)
		if inTemp && category == CategoryExcluded {
			category = CategoryTemporary
		}
		if category == CategoryExcluded {
			excludedPaths = append(excludedPaths, rel)
			return nil
		}
		if mode == BackupSlim && !slimCategory(category) {
			return nil
		}
		info, statErr := os.Stat(path)
		if statErr != nil {
			return statErr
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		destination, _, mapErr := MapLegacyPath(service, rel)
		if mapErr != nil {
			return mapErr
		}
		if destination == "" {
			destination = rel
		}
		if _, err := validateDestination(destination); err != nil {
			return err
		}
		if _, err := validateDestination(rel); err != nil {
			return err
		}
		key := destinationKey(destination)
		if previous, exists := destinationSources[key]; exists {
			return fmt.Errorf("multiple source files map to backup destination %s: %s and %s", destination, previous, rel)
		}
		destinationSources[key] = rel
		files = append(files, BackupFile{Path: rel, Destination: destination, Category: category, Size: info.Size(), ModTime: info.ModTime().UTC()})
		return nil
	})
	if err != nil {
		return nil, excludedPaths, err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	sort.Strings(excludedPaths)
	return files, excludedPaths, nil
}

func classifyDataPath(service, rel string) string {
	lower := strings.ToLower(filepath.ToSlash(rel))
	base := strings.ToLower(filepath.Base(filepath.FromSlash(rel)))
	if strings.HasPrefix(lower, "backups/") || strings.HasPrefix(lower, "tmp/") || strings.HasPrefix(lower, ".gotorelay-migrate/") {
		return CategoryExcluded
	}
	if strings.HasPrefix(lower, "cache/") {
		return CategoryCache
	}
	if strings.HasPrefix(lower, "credentials/") || strings.HasPrefix(lower, "state/ops-credentials/") ||
		isCookieFile(base) || strings.HasPrefix(lower, "cookies/") || strings.Contains(lower, "/cookies/") ||
		strings.Contains(lower, "profiles/") {
		return CategoryCredentials
	}
	if strings.HasPrefix(lower, "logs/") || strings.HasSuffix(lower, ".log") {
		return CategoryLogs
	}
	if service != "gotobot" {
		if _, category, err := MapLegacyPath(service, rel); err == nil && category != CategoryOther {
			return category
		}
	}
	if strings.HasPrefix(lower, "media/") || strings.HasPrefix(lower, "downloads/") ||
		strings.HasPrefix(lower, "collector-media/") || strings.HasPrefix(lower, "recordings/") ||
		strings.HasPrefix(lower, "videos/") || strings.Contains(lower, "videos/") && strings.HasPrefix(lower, "showroom/") {
		return CategoryMedia
	}
	if strings.HasPrefix(lower, "state/") || maybeReceiptFile(base) {
		return CategoryState
	}
	if strings.HasPrefix(lower, "config/") || base == "config.yaml" || base == "config.json" ||
		strings.HasSuffix(base, "_config.yaml") || strings.HasSuffix(base, "_config.json") {
		return CategoryConfig
	}
	if strings.HasPrefix(lower, "monitor/") || strings.HasPrefix(lower, "showroom/") || strings.HasPrefix(lower, "streamlink/") {
		return classifyServiceSubpath(rel)
	}
	if _, category, err := MapLegacyPath(service, rel); err == nil && category != CategoryOther {
		return category
	}
	return CategoryOther
}

func maybeReceiptFile(base string) bool {
	switch base {
	case "upload_successes.jsonl", "upload_failures.jsonl", "upload_intents.jsonl",
		"tg_sent.json", "seen.json", "state.json", "dashboard.json",
		"base_urls.json", "people.json", "queue.json",
		".showroom-delivery-pipeline-v1.json", ".showroom-delivery-success-v1.json",
		".showroom-netdisk-progress-v1.json", ".showroom-gdrive-progress-v1.json":
		return true
	}
	return strings.HasSuffix(base, "-ledger.json")
}

func slimCategory(category string) bool {
	return category == CategoryConfig || category == CategoryCredentials || category == CategoryState
}

func shouldSkipBackupFile(base string) bool {
	lower := strings.ToLower(base)
	if strings.HasSuffix(lower, ".tmp") || strings.HasSuffix(lower, ".lock") ||
		lower == ".upload_lock" || lower == ".monitor-lock" || lower == ".pool-lock" ||
		lower == ".showroom-upload-heartbeat.json" || lower == ".ds_store" ||
		strings.HasSuffix(lower, ".pyc") {
		return true
	}
	return false
}

// snapshotCopyFile streams src into a private backup file and captures stable
// metadata. It detects concurrent modification and refuses a torn copy.
func snapshotCopyFile(src, dst string, mode os.FileMode) (BackupFile, error) {
	before, err := os.Stat(src)
	if err != nil {
		return BackupFile{}, err
	}
	if !before.Mode().IsRegular() {
		return BackupFile{}, errors.New("source is not a regular file")
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return BackupFile{}, err
	}
	in, err := os.Open(src)
	if err != nil {
		return BackupFile{}, err
	}
	defer in.Close()
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".gotorelay-backup-*")
	if err != nil {
		return BackupFile{}, err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	hasher, written, err := copyHash(tmp, in)
	if err != nil {
		tmp.Close()
		return BackupFile{}, err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return BackupFile{}, err
	}
	if err := tmp.Close(); err != nil {
		return BackupFile{}, err
	}
	after, err := os.Stat(src)
	if err != nil {
		return BackupFile{}, err
	}
	if after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		return BackupFile{}, errors.New("source changed while creating the snapshot")
	}
	if err := os.Chmod(tmpPath, mode); err != nil && !runtimeIsWindows() {
		return BackupFile{}, err
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		return BackupFile{}, err
	}
	return BackupFile{
		Size:    written,
		SHA256:  hasher,
		Mode:    uint32(mode),
		ModTime: before.ModTime().UTC(),
	}, nil
}

func copyHash(dst io.Writer, src io.Reader) (string, int64, error) {
	hasher := newSHA256()
	written, err := media.CopyStream(context.Background(), io.MultiWriter(dst, hasher), src)
	if err != nil {
		return "", 0, err
	}
	return hexSum(hasher), written, nil
}

func requireStableTree(root string, wait time.Duration) error {
	first, err := treeFingerprint(root)
	if err != nil {
		return err
	}
	time.Sleep(wait)
	second, err := treeFingerprint(root)
	if err != nil {
		return err
	}
	if first != second {
		return errors.New("data directory changed during the consistency check; stop producers and retry the backup")
	}
	return nil
}

func treeFingerprint(root string) (string, error) {
	records := make([]string, 0)
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			name := strings.ToLower(entry.Name())
			if name == "backups" || name == "tmp" || name == migrationDirName || name == "cache" || name == "logs" {
				return filepath.SkipDir
			}
			return nil
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			return infoErr
		}
		records = append(records, fmt.Sprintf("%s|%d|%d", path, info.Size(), info.ModTime().UnixNano()))
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(records)
	sum := newSHA256()
	for _, record := range records {
		_, _ = sum.Write([]byte(record + "\n"))
	}
	return hexSum(sum), nil
}

// LedgerMergeStats reports record-level merge decisions.
type LedgerMergeStats struct {
	Existing int `json:"existing"`
	Snapshot int `json:"snapshot"`
	Added    int `json:"added"`
	Kept     int `json:"kept"`
}

// MergeLedgerJSON merges a ledger snapshot into the current ledger. Existing
// records always win; snapshot-only records are appended. Corrupt input is an
// error, never an excuse to drop history.
func MergeLedgerJSON(existing, snapshot []byte) ([]byte, LedgerMergeStats, error) {
	var stats LedgerMergeStats
	snapshotRecords, err := decodeLedger(snapshot)
	if err != nil {
		return nil, stats, fmt.Errorf("snapshot ledger is invalid: %w", err)
	}
	stats.Snapshot = len(snapshotRecords)
	if len(strings.TrimSpace(string(existing))) == 0 {
		stats.Added = len(snapshotRecords)
		return snapshot, stats, nil
	}
	existingRecords, err := decodeLedger(existing)
	if err != nil {
		return nil, stats, fmt.Errorf("existing ledger is invalid: %w", err)
	}
	stats.Existing = len(existingRecords)
	ids := make(map[string]bool, len(existingRecords))
	for _, record := range existingRecords {
		id, err := recordID(record)
		if err != nil {
			return nil, stats, err
		}
		if ids[id] {
			return nil, stats, fmt.Errorf("existing ledger contains duplicate record id %q", id)
		}
		ids[id] = true
	}
	added := 0
	for _, record := range snapshotRecords {
		id, err := recordID(record)
		if err != nil {
			return nil, stats, err
		}
		if ids[id] {
			stats.Kept++
			continue
		}
		existingRecords = append(existingRecords, record)
		ids[id] = true
		added++
	}
	stats.Added = added
	if added == 0 {
		return existing, stats, nil
	}
	merged, err := json.MarshalIndent(existingRecords, "", "  ")
	if err != nil {
		return nil, stats, err
	}
	return merged, stats, nil
}

func decodeLedger(data []byte) ([]json.RawMessage, error) {
	var records []json.RawMessage
	if err := json.Unmarshal(data, &records); err != nil {
		return nil, err
	}
	if records == nil {
		return nil, errors.New("ledger is JSON null, not an array")
	}
	return records, nil
}

func recordID(record json.RawMessage) (string, error) {
	var probe struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(record, &probe); err != nil {
		return "", err
	}
	if strings.TrimSpace(probe.ID) == "" {
		return "", errors.New("ledger record has no id")
	}
	return probe.ID, nil
}

func ledgerContains(targetPath, snapshotPath string) error {
	ids := make(map[string]bool)
	if err := walkLedgerIDs(targetPath, func(id string) error {
		ids[id] = true
		return nil
	}); err != nil {
		return fmt.Errorf("target ledger is invalid: %w", err)
	}
	if err := walkLedgerIDs(snapshotPath, func(id string) error {
		if !ids[id] {
			return fmt.Errorf("ledger record %s is missing after restore", id)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("validate snapshot ledger after restore: %w", err)
	}
	return nil
}

func walkLedgerIDs(path string, visit func(string) error) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	return media.WalkJSONArray(file, func(_ int, record json.RawMessage) error {
		id, err := recordID(record)
		if err != nil {
			return err
		}
		return visit(id)
	})
}

func mergeLedgerFile(snapshotPath, targetPath string) (LedgerMergeStats, error) {
	var stats LedgerMergeStats
	snapshot, err := os.Open(snapshotPath)
	if err != nil {
		return stats, err
	}
	defer snapshot.Close()

	if info, err := os.Lstat(targetPath); err == nil {
		if !info.Mode().IsRegular() {
			return stats, errors.New("target ledger is not a regular file")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return stats, err
	}

	unchanged := errors.New("ledger is unchanged")
	err = writeAtomic(targetPath, 0o600, func(out *os.File) error {
		if _, err := io.WriteString(out, "["); err != nil {
			return err
		}
		writeRecord := func(record json.RawMessage) error {
			if stats.Existing+stats.Added != 0 {
				if _, err := io.WriteString(out, ","); err != nil {
					return err
				}
			}
			_, err := out.Write(record)
			return err
		}
		ids := make(map[string]bool)
		existing, err := os.Open(targetPath)
		missingOrEmpty := errors.Is(err, os.ErrNotExist)
		if err == nil {
			decodeErr := media.WalkJSONArray(existing, func(_ int, record json.RawMessage) error {
				id, err := recordID(record)
				if err != nil {
					return err
				}
				if ids[id] {
					return fmt.Errorf("existing ledger contains duplicate record id %q", id)
				}
				if err := writeRecord(record); err != nil {
					return err
				}
				ids[id] = true
				stats.Existing++
				return nil
			})
			_ = existing.Close()
			missingOrEmpty = errors.Is(decodeErr, io.EOF)
			if decodeErr != nil && !missingOrEmpty {
				return fmt.Errorf("existing ledger is invalid: %w", decodeErr)
			}
		} else if !missingOrEmpty {
			return err
		}
		if err := media.WalkJSONArray(snapshot, func(_ int, record json.RawMessage) error {
			stats.Snapshot++
			if !missingOrEmpty {
				id, err := recordID(record)
				if err != nil {
					return err
				}
				if ids[id] {
					stats.Kept++
					return nil
				}
				ids[id] = true
			}
			if err := writeRecord(record); err != nil {
				return err
			}
			stats.Added++
			return nil
		}); err != nil {
			return fmt.Errorf("snapshot ledger is invalid: %w", err)
		}
		if stats.Added == 0 && !missingOrEmpty {
			return unchanged
		}
		_, err = io.WriteString(out, "]")
		return err
	})
	if errors.Is(err, unchanged) {
		err = nil
	}
	return stats, err
}
