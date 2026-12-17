package datadir

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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

// Migration categories. Every runtime file belongs to exactly one category so
// backups, migration reports and lifecycle cleanup share one taxonomy.
const (
	CategoryConfig      = "config"
	CategoryCredentials = "credentials"
	CategoryState       = "state"
	CategoryMedia       = "media"
	CategoryLogs        = "logs"
	CategoryCache       = "cache"
	CategoryTemporary   = "tmp"
	CategoryOther       = "other"
	CategoryExcluded    = "excluded"
)

// MigrationEntry is one file in a dry-run plan or an applied migration.
type MigrationEntry struct {
	SourcePath    string    `json:"source_path"`
	Destination   string    `json:"destination"`
	Category      string    `json:"category"`
	Size          int64     `json:"size"`
	SourceSize    int64     `json:"source_size"`
	SourceModTime time.Time `json:"source_mod_time"`
	SHA256        string    `json:"sha256"`
	Status        string    `json:"status"`
	Message       string    `json:"message,omitempty"`
}

// MigrationPlan is written to <target>/.gotorelay-migrate/manifest.json.
type MigrationPlan struct {
	Schema     int              `json:"schema"`
	Tool       string           `json:"tool"`
	CreatedAt  time.Time        `json:"created_at"`
	SourceRoot string           `json:"source_root"`
	TargetRoot string           `json:"target_root"`
	Service    string           `json:"service"`
	Entries    []MigrationEntry `json:"entries"`
	Conflicts  []string         `json:"conflicts,omitempty"`
	Skipped    []string         `json:"skipped,omitempty"`
}

// MigrationOptions controls plan/apply behavior. The zero value is safe:
// conflicts abort, no files are overwritten and the plan is hash-verified.
type MigrationOptions struct {
	OnConflict        string // fail (default), keep, overwrite
	DryRun            bool
	FailAfter         int  // test hook: abort after N file operations; 0 disables
	NoPathRewrite     bool // keep absolute path references untouched
	AllowActiveSource bool // skip the source stability probe (explicit override)
}

// MigrationReport is the observable result of an applied migration.
type MigrationReport struct {
	Schema         int              `json:"schema"`
	State          string           `json:"state"`
	SourceRoot     string           `json:"source_root"`
	TargetRoot     string           `json:"target_root"`
	Copied         int              `json:"copied"`
	Skipped        int              `json:"skipped"`
	Merged         int              `json:"merged"`
	Conflicts      []string         `json:"conflicts,omitempty"`
	Errors         []string         `json:"errors,omitempty"`
	Verified       bool             `json:"verified"`
	ManifestPath   string           `json:"manifest_path"`
	Entries        []MigrationEntry `json:"entries"`
	RemainingFiles int              `json:"remaining_files"`
	PathRewrite    bool             `json:"path_rewrite"`
	PathRewrites   int              `json:"path_rewrites"`
}

const migrationDirName = ".gotorelay-migrate"

// BuildMigrationPlan scans a legacy root and maps each file into the unified
// tree. It never writes to the source or target.
func BuildMigrationPlan(sourceRoot, targetRoot, service string) (MigrationPlan, error) {
	var plan MigrationPlan
	sourceRoot = filepath.Clean(strings.TrimSpace(sourceRoot))
	targetRoot = filepath.Clean(strings.TrimSpace(targetRoot))
	if sourceRoot == "" || sourceRoot == "." {
		return plan, errors.New("source root is required")
	}
	if targetRoot == "" || targetRoot == "." {
		return plan, errors.New("target root is required")
	}
	if !dirExists(sourceRoot) {
		return plan, fmt.Errorf("source root %s does not exist", sourceRoot)
	}
	if samePath(sourceRoot, targetRoot) {
		return plan, errors.New("source and target data directories must differ")
	}
	service = normalizeService(service)
	plan = MigrationPlan{
		Schema:     SchemaVersion,
		Tool:       "gotorelay-data",
		CreatedAt:  time.Now().UTC(),
		SourceRoot: sourceRoot,
		TargetRoot: targetRoot,
		Service:    service,
	}
	destinationIndexes := map[string]int{}
	walkErr := filepath.WalkDir(sourceRoot, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, relErr := filepath.Rel(sourceRoot, path)
		if relErr != nil {
			return relErr
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			if entry.IsDir() {
				plan.Skipped = append(plan.Skipped, rel+" (symlink directory)")
				return filepath.SkipDir
			}
			plan.Skipped = append(plan.Skipped, rel+" (symlink file)")
			return nil
		}
		if entry.IsDir() {
			insideTarget := samePath(path, targetRoot) || within(path, targetRoot)
			if shouldSkipMigrationDir(rel) || insideTarget {
				plan.Skipped = append(plan.Skipped, rel+"/")
				return filepath.SkipDir
			}
			return nil
		}
		if shouldSkipMigrationFile(filepath.Base(rel)) {
			plan.Skipped = append(plan.Skipped, rel)
			return nil
		}
		destination, category, mapErr := MapLegacyPath(service, rel)
		if mapErr != nil {
			return mapErr
		}
		if destination == "" {
			plan.Skipped = append(plan.Skipped, rel+" (not runtime data)")
			return nil
		}
		sourcePath := filepath.Join(sourceRoot, filepath.FromSlash(rel))
		if !PathInside(sourcePath, sourceRoot) {
			return fmt.Errorf("source path escapes source root: %s", rel)
		}
		targetPath, joinErr := secureJoin(targetRoot, destination)
		if joinErr != nil {
			return joinErr
		}
		info, statErr := os.Stat(sourcePath)
		if statErr != nil {
			return statErr
		}
		if !info.Mode().IsRegular() {
			plan.Skipped = append(plan.Skipped, rel+" (not a regular file)")
			return nil
		}
		sum, hashErr := fileSHA256(sourcePath)
		if hashErr != nil {
			return hashErr
		}
		item := MigrationEntry{
			SourcePath:    rel,
			Destination:   destination,
			Category:      category,
			Size:          info.Size(),
			SourceSize:    info.Size(),
			SourceModTime: info.ModTime().UTC(),
			SHA256:        sum,
			Status:        "planned",
		}
		key := destinationKey(destination)
		if previousIndex, exists := destinationIndexes[key]; exists {
			previous := &plan.Entries[previousIndex]
			previous.Status = "conflict"
			previous.Message = fmt.Sprintf("destination is also mapped from %s", rel)
			item.Status = "conflict"
			item.Message = fmt.Sprintf("destination is also mapped from %s", previous.SourcePath)
			plan.Conflicts = append(plan.Conflicts, fmt.Sprintf("%s: multiple source files map to the same destination (%s, %s)", destination, previous.SourcePath, rel))
		} else {
			destinationIndexes[key] = len(plan.Entries)
		}
		if item.Status != "conflict" {
			if err := inspectMigrationTarget(&item, sourcePath, targetPath, plan, true); err != nil {
				return err
			}
			if item.Status == "conflict" {
				plan.Conflicts = append(plan.Conflicts, destination+": "+item.Message)
			}
		}
		plan.Entries = append(plan.Entries, item)
		return nil
	})
	if walkErr != nil {
		return plan, walkErr
	}
	sort.Slice(plan.Entries, func(i, j int) bool { return plan.Entries[i].Destination < plan.Entries[j].Destination })
	sort.Strings(plan.Conflicts)
	sort.Strings(plan.Skipped)
	return plan, nil
}

func inspectMigrationTarget(item *MigrationEntry, sourcePath, targetPath string, plan MigrationPlan, rewrite bool) error {
	item.Status, item.Message = "planned", ""
	targetInfo, targetErr := os.Lstat(targetPath)
	switch {
	case errors.Is(targetErr, os.ErrNotExist):
	case targetErr != nil:
		return targetErr
	case targetInfo.IsDir():
		item.Status = "conflict"
		item.Message = "destination is a directory"
	case !targetInfo.Mode().IsRegular():
		item.Status = "conflict"
		item.Message = "destination is not a regular file"
	default:
		targetSum, sumErr := fileSHA256(targetPath)
		if sumErr != nil {
			return sumErr
		}
		if targetSum == item.SHA256 {
			item.Status = "skip-identical"
		} else if isLedgerPath(item.Destination) {
			if err := ledgerContains(targetPath, sourcePath); err == nil {
				item.Status = "skip-identical"
				item.SHA256 = targetSum
				item.Message = "destination already contains every migrated ledger record"
			} else {
				item.Status = "merge-pending"
			}
		} else if rewrite && rewritableCategory(item.Category) {
			expected, expectedErr := expectedRestoredHash(sourcePath, plan.SourceRoot, plan.TargetRoot, plan.Service, true)
			if expectedErr == nil && targetSum == expected {
				item.Status = "skip-identical"
				item.SHA256 = targetSum
				item.Message = "destination already contains rebound absolute paths"
			} else {
				item.Status = "conflict"
				item.Message = "destination exists with different content"
			}
		} else {
			item.Status = "conflict"
			item.Message = "destination exists with different content"
		}
	}
	return nil
}

// ApplyMigration copies the plan with per-file verification. Re-running after
// an interruption is safe: identical files are skipped and the manifest is
// rewritten after every completed operation.
func ApplyMigration(plan MigrationPlan, opts MigrationOptions) (MigrationReport, error) {
	report := MigrationReport{
		Schema:       SchemaVersion,
		State:        "dry-run",
		SourceRoot:   plan.SourceRoot,
		TargetRoot:   plan.TargetRoot,
		ManifestPath: filepath.Join(plan.TargetRoot, migrationDirName, "manifest.json"),
		PathRewrite:  !opts.NoPathRewrite && !samePath(plan.SourceRoot, plan.TargetRoot),
	}
	if opts.OnConflict == "" {
		opts.OnConflict = "fail"
	}
	switch opts.OnConflict {
	case "fail", "keep", "overwrite":
	default:
		return report, fmt.Errorf("unsupported conflict policy %q", opts.OnConflict)
	}
	destinations := map[string]string{}
	for _, item := range plan.Entries {
		if _, err := validateDestination(item.Destination); err != nil {
			report.State = "blocked"
			return report, err
		}
		key := destinationKey(item.Destination)
		if previous, exists := destinations[key]; exists {
			report.State = "blocked"
			report.Conflicts = append([]string(nil), plan.Conflicts...)
			err := fmt.Errorf("multiple source files map to destination %s: %s and %s", item.Destination, previous, item.SourcePath)
			report.Errors = append(report.Errors, err.Error())
			return report, err
		}
		destinations[key] = item.SourcePath
	}
	if !opts.DryRun && opts.OnConflict == "fail" && len(plan.Conflicts) > 0 {
		report.State = "blocked"
		report.Conflicts = append([]string(nil), plan.Conflicts...)
		report.Errors = append(report.Errors, "conflicting destinations detected; choose --on-conflict=keep or overwrite after review")
		return report, errors.New("migration blocked by destination conflicts")
	}
	if opts.DryRun {
		report.Entries = append([]MigrationEntry(nil), plan.Entries...)
		report.Conflicts = append([]string(nil), plan.Conflicts...)
		for _, item := range plan.Entries {
			switch item.Status {
			case "skip-identical":
				report.Skipped++
			case "conflict":
				report.Conflicts = appendUnique(report.Conflicts, item.Destination)
			default:
				report.RemainingFiles++
			}
		}
		return report, nil
	}
	release, lockErr := acquireOperationLock(plan.TargetRoot, "migrate")
	if lockErr != nil {
		report.State = "blocked"
		report.Errors = append(report.Errors, lockErr.Error())
		return report, lockErr
	}
	defer func() { _ = release() }()
	if !opts.AllowActiveSource {
		sources := make([]string, 0, len(plan.Entries))
		for _, item := range plan.Entries {
			sourcePath, joinErr := secureJoin(plan.SourceRoot, item.SourcePath)
			if joinErr != nil {
				return report, joinErr
			}
			sources = append(sources, sourcePath)
		}
		if err := waitStablePaths(sources, 200*time.Millisecond); err != nil {
			report.State = "blocked"
			report.Errors = append(report.Errors, err.Error())
			return report, err
		}
	}
	plan.Entries = append([]MigrationEntry(nil), plan.Entries...)
	for i := range plan.Entries {
		item := &plan.Entries[i]
		source, err := secureJoin(plan.SourceRoot, item.SourcePath)
		if err != nil {
			return report, err
		}
		target, err := secureJoin(plan.TargetRoot, item.Destination)
		if err != nil {
			return report, err
		}
		if item.Status == "skip-identical" {
			// A prior match can carry the target hash after rewriting or merging.
			item.SHA256, err = fileSHA256(source)
			if err != nil {
				return report, err
			}
		}
		if err := inspectMigrationTarget(item, source, target, plan, report.PathRewrite); err != nil {
			return report, err
		}
		if item.Status == "conflict" && opts.OnConflict == "fail" {
			report.State = "blocked"
			report.Conflicts = append(report.Conflicts, item.Destination+": "+item.Message)
			return report, errors.New("migration blocked by destination conflicts")
		}
	}
	report.State = "applying"
	operations := 0
	for index := range plan.Entries {
		item := &plan.Entries[index]
		if item.Status == "skip-identical" {
			report.Skipped++
			continue
		}
		if opts.OnConflict == "keep" && item.Status == "conflict" {
			report.Conflicts = appendUnique(report.Conflicts, item.Destination)
			report.Skipped++
			continue
		}
		if opts.FailAfter > 0 && operations >= opts.FailAfter {
			report.State = "interrupted"
			report.Errors = append(report.Errors, fmt.Sprintf("test hook interrupted after %d operations", operations))
			_ = writeMigrationPlan(plan)
			return report, errors.New("migration interrupted")
		}
		sourcePath, joinErr := secureJoin(plan.SourceRoot, item.SourcePath)
		if joinErr != nil {
			return report, joinErr
		}
		targetPath, joinErr := secureJoin(plan.TargetRoot, item.Destination)
		if joinErr != nil {
			return report, joinErr
		}
		if isLedgerPath(item.Destination) {
			if _, err := mergeLedgerFile(sourcePath, targetPath); err != nil {
				report.Errors = append(report.Errors, item.Destination+": "+err.Error())
				report.State = "failed"
				_ = writeMigrationPlan(plan)
				return report, err
			}
			item.Status = "merged"
			report.Merged++
			operations++
			if report.PathRewrite {
				_, _, changed, rewriteErr := rewriteFileInPlaceForService(targetPath, plan.SourceRoot, plan.TargetRoot, plan.Service, false)
				if rewriteErr != nil {
					report.Errors = append(report.Errors, item.Destination+": "+rewriteErr.Error())
					report.State = "failed"
					_ = writeMigrationPlan(plan)
					return report, rewriteErr
				}
				if changed {
					report.PathRewrites++
				}
			}
		} else {
			mode := modeForCategory(item.Category)
			size, err := copyFileStable(sourcePath, targetPath, mode, item.SHA256)
			if err != nil {
				report.Errors = append(report.Errors, item.Destination+": "+err.Error())
				report.State = "failed"
				_ = writeMigrationPlan(plan)
				return report, err
			}
			item.Status = "copied"
			item.Size = size
			report.Copied++
			operations++
			if report.PathRewrite && rewritableCategory(item.Category) {
				replacements, newHash, changed, rewriteErr := rewriteFileInPlaceForService(targetPath, plan.SourceRoot, plan.TargetRoot, plan.Service, false)
				if rewriteErr != nil {
					report.Errors = append(report.Errors, item.Destination+": "+rewriteErr.Error())
					report.State = "failed"
					_ = writeMigrationPlan(plan)
					return report, rewriteErr
				}
				if changed {
					item.Status = "rewritten"
					item.SHA256 = newHash
					item.Message = fmt.Sprintf("%d absolute path references rebased", replacements)
					report.PathRewrites++
				}
			}
		}
		if err := writeMigrationPlan(plan); err != nil {
			return report, err
		}
	}
	report.Entries = append([]MigrationEntry(nil), plan.Entries...)
	if err := verifySourceMetadata(plan); err != nil {
		report.State = "source-changed"
		report.Errors = append(report.Errors, err.Error())
		_ = writeMigrationPlan(plan)
		return report, err
	}
	verified, verifyErr := VerifyMigration(plan)
	if verifyErr != nil {
		report.State = "verification-failed"
		report.Errors = append(report.Errors, verifyErr.Error())
		return report, verifyErr
	}
	report.Verified = verified
	report.State = "complete"
	plan.Schema = SchemaVersion
	if err := writeMigrationPlan(plan); err != nil {
		return report, err
	}
	return report, nil
}

// VerifyMigration re-reads every destination and compares it with the planned
// source hash. Merged ledgers are checked by record containment instead of an
// exact hash, because the target may legitimately contain newer records.
func VerifyMigration(plan MigrationPlan) (bool, error) {
	var issues []string
	for _, item := range plan.Entries {
		targetPath, err := secureJoin(plan.TargetRoot, item.Destination)
		if err != nil {
			return false, err
		}
		switch item.Status {
		case "skip-identical", "copied", "rewritten":
			sum, err := fileSHA256(targetPath)
			if err != nil {
				issues = append(issues, item.Destination+": "+err.Error())
				continue
			}
			if sum != item.SHA256 {
				issues = append(issues, item.Destination+": checksum differs")
			}
		case "merged":
			sourcePath := filepath.Join(plan.SourceRoot, filepath.FromSlash(item.SourcePath))
			if err := ledgerContains(targetPath, sourcePath); err != nil {
				issues = append(issues, item.Destination+": "+err.Error())
			}
		}
	}
	if len(issues) > 0 {
		sort.Strings(issues)
		return false, errors.New(strings.Join(issues, "; "))
	}
	return true, nil
}

// MapLegacyPath maps a path relative to a legacy service root into the unified
// layout. Unknown paths are preserved under their original name so no user data
// is dropped.
func MapLegacyPath(service, rel string) (destination, category string, err error) {
	destination, category, err = mapLegacyPath(service, rel)
	if err != nil {
		return "", "", err
	}
	lower := strings.ToLower(filepath.ToSlash(rel))
	base := strings.ToLower(filepath.Base(filepath.FromSlash(rel)))
	if isCookieFile(base) || strings.HasPrefix(lower, "cookies/") || strings.Contains(lower, "/cookies/") {
		category = CategoryCredentials
	}
	return destination, category, nil
}

func mapLegacyPath(service, rel string) (destination, category string, err error) {
	rel = filepath.ToSlash(filepath.Clean(rel))
	if rel == "" || rel == "." || strings.HasPrefix(rel, "../") || strings.HasPrefix(rel, "/") || rel == ".." {
		return "", "", fmt.Errorf("unsafe relative path %q", rel)
	}
	service = normalizeService(service)
	lower := strings.ToLower(rel)
	switch service {
	case "gotobot":
		switch {
		case rel == "config.yaml":
			return "config/config.yaml", CategoryConfig, nil
		case rel == "config.json":
			return "state/config.json", CategoryState, nil
		case strings.HasPrefix(rel, "state/ops-credentials/"):
			return "credentials/ops/" + strings.TrimPrefix(rel, "state/ops-credentials/"), CategoryCredentials, nil
		case strings.HasPrefix(rel, "state/"):
			return rel, CategoryState, nil
		case strings.HasPrefix(rel, "temp/"):
			return "tmp/" + strings.TrimPrefix(rel, "temp/"), CategoryTemporary, nil
		case strings.HasPrefix(rel, "tmp/"):
			return rel, CategoryTemporary, nil
		case strings.HasPrefix(rel, "downloads/"):
			return "media/downloads/" + strings.TrimPrefix(rel, "downloads/"), CategoryMedia, nil
		case strings.HasPrefix(rel, "collector-media/"):
			return "media/collector/" + strings.TrimPrefix(rel, "collector-media/"), CategoryMedia, nil
		case strings.HasPrefix(rel, "recordings/"):
			return "media/recordings/" + strings.TrimPrefix(rel, "recordings/"), CategoryMedia, nil
		case strings.HasPrefix(rel, "logs/"):
			return rel, CategoryLogs, nil
		case strings.HasPrefix(rel, "cache/"):
			return rel, CategoryCache, nil
		case strings.HasPrefix(rel, "config/"):
			return rel, CategoryConfig, nil
		case strings.HasPrefix(rel, "credentials/"):
			return rel, CategoryCredentials, nil
		case strings.HasPrefix(rel, "media/"):
			return rel, CategoryMedia, nil
		case strings.HasPrefix(rel, "monitor/"):
			return rel, CategoryConfig, nil
		case strings.HasPrefix(rel, "showroom/"):
			return rel, classifyServiceSubpath(rel), nil
		case strings.HasPrefix(rel, "streamlink/"):
			return rel, classifyServiceSubpath(rel), nil
		}
	case "monitor":
		if rel == "config.yaml" {
			return "monitor/config.yaml", CategoryConfig, nil
		}
		return "monitor/" + rel, classifyMonitorPath(rel), nil
	case "showroom":
		if rel == "config.json" || rel == "config/config.json" {
			return "showroom/config.json", CategoryConfig, nil
		}
		rel = strings.TrimPrefix(rel, "config/")
		return "showroom/" + rel, classifyShowroomPath(rel), nil
	case "streamlink":
		if rel == "config.json" {
			return "streamlink/config.json", CategoryConfig, nil
		}
		return "streamlink/" + rel, classifyStreamlinkPath(rel), nil
	}
	// Unknown root: keep the relative path and let full backups capture it.
	if strings.HasPrefix(lower, "logs/") || strings.HasSuffix(lower, ".log") {
		return rel, CategoryLogs, nil
	}
	if strings.HasPrefix(lower, "cache/") {
		return rel, CategoryCache, nil
	}
	return rel, CategoryOther, nil
}

func classifyServiceSubpath(rel string) string {
	lower := strings.ToLower(rel)
	switch {
	case strings.HasSuffix(lower, "config.json") || strings.HasSuffix(lower, "config.yaml"):
		return CategoryConfig
	case strings.Contains(lower, "videos/") || strings.Contains(lower, "recordings/") || strings.Contains(lower, "quarantine/"):
		return CategoryMedia
	case strings.Contains(lower, "profiles/"):
		return CategoryCredentials
	case strings.HasSuffix(lower, ".log") || strings.Contains(lower, "/logs/"):
		return CategoryLogs
	default:
		return CategoryState
	}
}

func classifyMonitorPath(rel string) string {
	lower := strings.ToLower(rel)
	switch {
	case strings.Contains(lower, "config.yaml") || strings.Contains(lower, "config.json"):
		return CategoryConfig
	case strings.Contains(lower, "cookies") || strings.Contains(lower, "session"):
		return CategoryCredentials
	default:
		return CategoryState
	}
}

func classifyShowroomPath(rel string) string {
	lower := strings.ToLower(rel)
	switch {
	case strings.HasSuffix(lower, ".log"):
		return CategoryLogs
	case strings.Contains(lower, "config.json"):
		return CategoryConfig
	case strings.Contains(lower, "videos/") || strings.Contains(lower, "recordings/"):
		return CategoryMedia
	default:
		return CategoryState
	}
}

func classifyStreamlinkPath(rel string) string {
	lower := strings.ToLower(rel)
	switch {
	case strings.HasSuffix(lower, "config.json"):
		return CategoryConfig
	case strings.Contains(lower, "recordings/") || strings.Contains(lower, "quarantine/"):
		return CategoryMedia
	case strings.Contains(lower, "profiles/") || strings.Contains(lower, "cookies"):
		return CategoryCredentials
	case strings.HasSuffix(lower, ".log"):
		return CategoryLogs
	default:
		return CategoryState
	}
}

func destinationKey(destination string) string {
	destination = filepath.ToSlash(filepath.Clean(filepath.FromSlash(destination)))
	if runtimeIsWindows() {
		return strings.ToLower(destination)
	}
	return destination
}

func normalizeService(service string) string {
	switch strings.ToLower(strings.TrimSpace(service)) {
	case "monitor", "idol-monitor":
		return "monitor"
	case "showroom", "showroom-recorder":
		return "showroom"
	case "streamlink", "streamlink-recorder":
		return "streamlink"
	default:
		return "gotobot"
	}
}

func shouldSkipMigrationDir(rel string) bool {
	for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
		switch strings.ToLower(part) {
		case ".git", "node_modules", "__pycache__", "venv", ".venv", "backups", migrationDirName, ".gotorelay-locks", ".codex-live-work", ".cache":
			return true
		}
	}
	return false
}

func shouldSkipMigrationFile(base string) bool {
	lower := strings.ToLower(base)
	if strings.HasSuffix(lower, ".tmp") || strings.HasSuffix(lower, ".lock") ||
		strings.HasSuffix(lower, ".pyc") || lower == ".ds_store" ||
		lower == ".upload_lock" || lower == ".monitor-lock" || lower == ".pool-lock" {
		return true
	}
	return false
}

func isCookieFile(base string) bool {
	lower := strings.ToLower(base)
	if !strings.Contains(lower, "cookie") && !strings.Contains(lower, "cookies") {
		return false
	}
	return strings.HasSuffix(lower, ".txt") || strings.HasSuffix(lower, ".json") || strings.HasSuffix(lower, ".cookies")
}

func isLedgerPath(rel string) bool {
	base := strings.ToLower(filepath.Base(filepath.FromSlash(rel)))
	return base == "task-ledger.json" || strings.HasSuffix(base, "-ledger.json") && strings.Contains(rel, "state")
}

func rewritableCategory(category string) bool {
	return category == CategoryConfig || category == CategoryState || category == CategoryCredentials
}

func modeForCategory(category string) os.FileMode {
	switch category {
	case CategoryConfig, CategoryCredentials, CategoryState:
		return 0o600
	case CategoryMedia, CategoryLogs, CategoryCache, CategoryTemporary:
		return 0o644
	default:
		return 0o600
	}
}

func writeMigrationPlan(plan MigrationPlan) error {
	if plan.TargetRoot == "" {
		return errors.New("target root is empty")
	}
	manifestPath, err := secureJoin(plan.TargetRoot, migrationDirName+"/manifest.json")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(manifestPath), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(plan, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(manifestPath, data, 0o600)
}

func verifySourceMetadata(plan MigrationPlan) error {
	for _, item := range plan.Entries {
		sourcePath, err := secureJoin(plan.SourceRoot, item.SourcePath)
		if err != nil {
			return err
		}
		info, err := os.Lstat(sourcePath)
		if err != nil {
			return fmt.Errorf("source changed during migration: %s: %w", item.SourcePath, err)
		}
		if !info.Mode().IsRegular() || info.Size() != item.SourceSize || !info.ModTime().Equal(item.SourceModTime) {
			return fmt.Errorf("source changed during migration: %s", item.SourcePath)
		}
	}
	return nil
}

// copyFileStable copies src to dst while detecting concurrent modification.
func copyFileStable(src, dst string, mode os.FileMode, expectedHash string) (int64, error) {
	before, err := os.Stat(src)
	if err != nil {
		return 0, err
	}
	if !before.Mode().IsRegular() {
		return 0, fmt.Errorf("source is not a regular file: %s", src)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return 0, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".gotorelay-migrate-*")
	if err != nil {
		return 0, err
	}
	tmpPath := tmp.Name()
	defer func() {
		tmp.Close()
		os.Remove(tmpPath)
	}()
	hasher := sha256.New()
	sourceFile, err := os.Open(src)
	if err != nil {
		return 0, err
	}
	defer sourceFile.Close()
	written, err := media.CopyStream(context.Background(), io.MultiWriter(tmp, hasher), sourceFile)
	if err != nil {
		return 0, err
	}
	if err := tmp.Sync(); err != nil {
		return 0, err
	}
	if err := tmp.Close(); err != nil {
		return 0, err
	}
	if err := os.Chmod(tmpPath, mode); err != nil && !runtimeIsWindows() {
		return 0, err
	}
	after, err := os.Stat(src)
	if err != nil {
		return 0, err
	}
	if after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		return 0, fmt.Errorf("source changed while copying: %s", src)
	}
	if hex.EncodeToString(hasher.Sum(nil)) != expectedHash {
		return 0, fmt.Errorf("source checksum differs: %s", src)
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		return 0, err
	}
	return written, nil
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	return writeAtomic(path, mode, func(w *os.File) error {
		_, err := w.Write(data)
		return err
	})
}

func writeAtomic(path string, mode os.FileMode, write func(*os.File) error) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".gotorelay-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := write(tmp); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpPath, mode); err != nil && !runtimeIsWindows() {
		return err
	}
	return os.Rename(tmpPath, path)
}

func fileSHA256(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hasher := sha256.New()
	if _, err := media.CopyStream(context.Background(), hasher, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}

func appendUnique(items []string, item string) []string {
	for _, existing := range items {
		if existing == item {
			return items
		}
	}
	return append(items, item)
}
