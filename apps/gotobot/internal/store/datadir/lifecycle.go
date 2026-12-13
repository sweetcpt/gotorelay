package datadir

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"gotobot/internal/media"
)

func runtimeIsWindows() bool { return runtime.GOOS == "windows" }

func newSHA256() hash.Hash { return sha256.New() }

func hexSum(hasher hash.Hash) string { return hex.EncodeToString(hasher.Sum(nil)) }

// Default retention for managed volatile data. Media and the task ledger are
// never touched by lifecycle cleanup.
const (
	DefaultCacheRetention = 7 * 24 * time.Hour
	DefaultLogRetention   = 14 * 24 * time.Hour
	DefaultTempRetention  = 24 * time.Hour
)

// LifecycleOptions controls retention cleanup. Destructive operation requires
// DryRun=false; the CLI requires an explicit --apply flag.
type LifecycleOptions struct {
	CacheRetention time.Duration
	LogRetention   time.Duration
	TempRetention  time.Duration
	IncludeTemp    bool
	AllowActive    bool // skip the tmp stability probe (explicit override)
	DryRun         bool
	Now            time.Time
}

// LifecycleFile is one retained or removed candidate.
type LifecycleFile struct {
	Path     string    `json:"path"`
	Category string    `json:"category"`
	Size     int64     `json:"size"`
	ModTime  time.Time `json:"mod_time"`
	Reason   string    `json:"reason,omitempty"`
}

// LifecycleReport is machine-readable evidence for cleanup runs.
type LifecycleReport struct {
	Schema        int             `json:"schema"`
	State         string          `json:"state"`
	DryRun        bool            `json:"dry_run"`
	Removed       []LifecycleFile `json:"removed,omitempty"`
	KeptProtected []LifecycleFile `json:"kept_protected,omitempty"`
	Skipped       []LifecycleFile `json:"skipped,omitempty"`
	BytesFreed    int64           `json:"bytes_freed"`
	Errors        []string        `json:"errors,omitempty"`
}

// Cleanup expires old cache and log files (and optionally tmp files) while
// never touching state, credentials, media, or files still referenced by the
// task ledger.
func Cleanup(layout Layout, opts LifecycleOptions) (LifecycleReport, error) {
	report := LifecycleReport{Schema: SchemaVersion, DryRun: opts.DryRun, State: "planned"}
	if layout.Root == "" {
		return report, errors.New("data directory root is empty")
	}
	if opts.Now.IsZero() {
		opts.Now = time.Now().UTC()
	}
	if opts.CacheRetention <= 0 {
		opts.CacheRetention = DefaultCacheRetention
	}
	if opts.LogRetention <= 0 {
		opts.LogRetention = DefaultLogRetention
	}
	if opts.TempRetention <= 0 {
		opts.TempRetention = DefaultTempRetention
	}
	if !opts.DryRun {
		release, lockErr := acquireOperationLock(layout.Root, "lifecycle")
		if lockErr != nil {
			report.State = "blocked"
			report.Errors = append(report.Errors, lockErr.Error())
			return report, lockErr
		}
		defer func() { _ = release() }()
	}
	guardTemporaryMedia := opts.IncludeTemp && dirExists(layout.TempDir)
	protected, protectedDirs, err := ledgerProtectedArtifacts(layout, guardTemporaryMedia)
	if err != nil {
		report.State = "blocked"
		report.Errors = append(report.Errors, err.Error())
		return report, err
	}
	if !opts.DryRun && guardTemporaryMedia && !opts.AllowActive {
		if err := waitStableTree(layout.TempDir, true, 300*time.Millisecond); err != nil {
			report.State = "blocked"
			report.Errors = append(report.Errors, err.Error())
			return report, err
		}
	}
	type target struct {
		root     string
		category string
		cutoff   time.Time
	}
	targets := []target{
		{layout.CacheDir, CategoryCache, opts.Now.Add(-opts.CacheRetention)},
		{layout.LogsDir, CategoryLogs, opts.Now.Add(-opts.LogRetention)},
	}
	if opts.IncludeTemp {
		targets = append(targets, target{layout.TempDir, CategoryTemporary, opts.Now.Add(-opts.TempRetention)})
	}
	for _, item := range targets {
		if !dirExists(item.root) {
			continue
		}
		recentDirs := map[string]bool{}
		if item.category == CategoryTemporary {
			recentDirs = recentActivityDirs(item.root, item.cutoff)
		}
		walkErr := filepath.WalkDir(item.root, func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				report.Errors = append(report.Errors, err.Error())
				return nil
			}
			if entry.Type()&os.ModeSymlink != 0 {
				report.Skipped = append(report.Skipped, LifecycleFile{Path: path, Category: item.category, Reason: "symlink"})
				if entry.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if entry.IsDir() {
				return nil
			}
			info, infoErr := entry.Info()
			if infoErr != nil {
				report.Errors = append(report.Errors, infoErr.Error())
				return nil
			}
			if !info.Mode().IsRegular() {
				return nil
			}
			if shouldSkipBackupFile(entry.Name()) {
				report.Skipped = append(report.Skipped, LifecycleFile{Path: path, Category: item.category, Size: info.Size(), ModTime: info.ModTime().UTC(), Reason: "lock or temporary file"})
				return nil
			}
			clean := filepath.Clean(path)
			if protected[clean] || insideAnyDir(clean, protectedDirs) {
				report.KeptProtected = append(report.KeptProtected, LifecycleFile{Path: path, Category: item.category, Size: info.Size(), ModTime: info.ModTime().UTC(), Reason: "referenced by task ledger"})
				return nil
			}
			if item.category == CategoryTemporary && insideAnyDir(clean, recentDirs) {
				report.KeptProtected = append(report.KeptProtected, LifecycleFile{Path: path, Category: item.category, Size: info.Size(), ModTime: info.ModTime().UTC(), Reason: "directory has recent activity"})
				return nil
			}
			if !info.ModTime().Before(item.cutoff) {
				report.Skipped = append(report.Skipped, LifecycleFile{Path: path, Category: item.category, Size: info.Size(), ModTime: info.ModTime().UTC(), Reason: "within retention"})
				return nil
			}
			record := LifecycleFile{Path: path, Category: item.category, Size: info.Size(), ModTime: info.ModTime().UTC(), Reason: "retention expired"}
			if !opts.DryRun {
				rel, relErr := filepath.Rel(layout.Root, path)
				if relErr != nil {
					report.Errors = append(report.Errors, relErr.Error())
					return nil
				}
				if _, secureErr := secureJoin(layout.Root, rel); secureErr != nil {
					report.Errors = append(report.Errors, secureErr.Error())
					return nil
				}
				if removeErr := os.Remove(path); removeErr != nil {
					report.Errors = append(report.Errors, removeErr.Error())
					return nil
				}
				removeEmptyParents(filepath.Dir(path), item.root)
			}
			report.Removed = append(report.Removed, record)
			report.BytesFreed += info.Size()
			return nil
		})
		if walkErr != nil {
			report.Errors = append(report.Errors, walkErr.Error())
		}
	}
	sort.Slice(report.Removed, func(i, j int) bool { return report.Removed[i].Path < report.Removed[j].Path })
	sort.Slice(report.KeptProtected, func(i, j int) bool { return report.KeptProtected[i].Path < report.KeptProtected[j].Path })
	if len(report.Errors) > 0 {
		report.State = "partial"
		return report, errors.New("lifecycle cleanup completed with errors")
	}
	if opts.DryRun {
		report.State = "dry-run"
	} else {
		report.State = "complete"
	}
	return report, nil
}

func removeEmptyParents(dir, stop string) {
	stop = filepath.Clean(stop)
	for {
		dir = filepath.Clean(dir)
		if dir == stop || !PathInside(dir, stop) || samePath(dir, stop) {
			return
		}
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) > 0 {
			return
		}
		if err := os.Remove(dir); err != nil {
			return
		}
		dir = filepath.Dir(dir)
	}
}

// ledgerProtectedPaths extracts every artifact/media path mentioned by the
// task ledger. Cleanup must never delete unfinished delivery media.
func ledgerProtectedPaths(layout Layout) (map[string]bool, error) {
	files, _, err := ledgerProtectedArtifacts(layout, false)
	return files, err
}

func ledgerProtectedArtifacts(layout Layout, required bool) (files map[string]bool, dirs map[string]bool, err error) {
	files = make(map[string]bool)
	dirs = make(map[string]bool)
	ledgerPath, err := secureJoin(layout.Root, filepath.Join("state", "task-ledger.json"))
	if err != nil {
		return files, dirs, err
	}
	file, err := os.Open(ledgerPath)
	if errors.Is(err, os.ErrNotExist) && !required {
		return files, dirs, nil
	}
	if err != nil {
		return files, dirs, fmt.Errorf("read task ledger for cleanup protection: %w", err)
	}
	defer file.Close()
	type protectedRecord struct {
		ArtifactPaths []string `json:"artifact_paths"`
		Artifacts     []struct {
			Path string `json:"path"`
		} `json:"artifacts"`
		Task struct {
			MediaPaths []string `json:"media_paths"`
			MediaPath  string   `json:"media_path"`
		} `json:"task"`
	}
	tempRoot := filepath.Clean(layout.TempDir)
	add := func(path string) {
		path = strings.TrimSpace(path)
		if path == "" {
			return
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(layout.Root, path)
		}
		clean := filepath.Clean(path)
		files[clean] = true
		if tempRoot != "" && PathInside(clean, tempRoot) && !samePath(clean, tempRoot) {
			for dir := filepath.Dir(clean); PathInside(dir, tempRoot) && !samePath(dir, tempRoot); dir = filepath.Dir(dir) {
				dirs[dir] = true
			}
		}
	}
	if err := media.WalkJSONArray(file, func(_ int, record protectedRecord) error {
		for _, path := range record.ArtifactPaths {
			add(path)
		}
		for _, artifact := range record.Artifacts {
			add(artifact.Path)
		}
		for _, path := range record.Task.MediaPaths {
			add(path)
		}
		add(record.Task.MediaPath)
		return nil
	}); err != nil {
		return nil, nil, fmt.Errorf("read task ledger for cleanup protection: %w", err)
	}
	return files, dirs, nil
}

func insideAnyDir(path string, dirs map[string]bool) bool {
	for dir := range dirs {
		if PathInside(path, dir) && !samePath(path, dir) {
			return true
		}
	}
	return false
}

// recentActivityDirs protects old siblings when a task directory still has a
// recently written file, even if that specific path is not yet in the ledger.
func recentActivityDirs(root string, cutoff time.Time) map[string]bool {
	dirs := map[string]bool{}
	if !dirExists(root) {
		return dirs
	}
	_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		info, infoErr := entry.Info()
		if infoErr != nil || !info.Mode().IsRegular() || info.ModTime().Before(cutoff) {
			return nil
		}
		for dir := filepath.Dir(path); PathInside(dir, root) && !samePath(dir, root); dir = filepath.Dir(dir) {
			dirs[dir] = true
		}
		return nil
	})
	return dirs
}
