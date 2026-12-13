package datadir

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// secureJoin resolves a relative destination inside root and rejects absolute
// paths, parent traversal, and symlinked components below root. The data root
// itself may be a symlinked mount; only deeper components are rejected.
func secureJoin(root, rel string) (string, error) {
	if strings.TrimSpace(root) == "" {
		return "", errors.New("empty root")
	}
	root = filepath.Clean(root)
	clean, err := validateDestination(rel)
	if err != nil {
		return "", err
	}
	target := filepath.Join(root, clean)
	if !PathInside(target, root) || samePath(target, root) {
		return "", fmt.Errorf("destination escapes the root: %s", rel)
	}
	current := root
	for _, part := range strings.Split(clean, string(filepath.Separator)) {
		if part == "" || part == "." {
			continue
		}
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			break
		}
		if err != nil {
			return "", fmt.Errorf("inspect destination component %s: %w", current, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("destination component is a symlink: %s", current)
		}
	}
	return target, nil
}

func validateDestination(rel string) (string, error) {
	path := filepath.FromSlash(rel)
	if rel == "" || filepath.IsAbs(path) || filepath.VolumeName(path) != "" {
		return "", fmt.Errorf("invalid relative path: %q", rel)
	}
	for _, part := range strings.Split(path, string(filepath.Separator)) {
		switch part {
		case "..":
			return "", fmt.Errorf("parent traversal is not allowed: %q", rel)
		case "", ".":
			continue
		}
		if runtimeIsWindows() {
			stem, _, _ := strings.Cut(part, ".")
			stem = strings.ToUpper(strings.TrimRight(stem, " "))
			device := stem == "CON" || stem == "PRN" || stem == "AUX" || stem == "NUL" || stem == "CONIN$" || stem == "CONOUT$"
			prefix := strings.HasPrefix(stem, "COM") || strings.HasPrefix(stem, "LPT")
			if device || (prefix && strings.ContainsAny(stem[3:], "123456789¹²³") && len([]rune(stem[3:])) == 1) ||
				strings.TrimRight(part, ". ") != part || strings.ContainsAny(part, `<>:"|?*`) {
				return "", fmt.Errorf("invalid Windows path component: %q", part)
			}
		}
	}
	clean := filepath.Clean(path)
	if clean == "." {
		return "", fmt.Errorf("invalid relative path: %q", rel)
	}
	return clean, nil
}

// acquireOperationLock prevents migration, backup, restore and lifecycle
// operations from touching the same data root concurrently. All callers share
// one fixed root.lock; the operation name is diagnostic only.
func acquireOperationLock(root, operation string) (func() error, error) {
	if strings.TrimSpace(root) == "" {
		return nil, errors.New("operation lock root is empty")
	}
	operation = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '-'
	}, operation)
	if operation == "" {
		operation = "operation"
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, fmt.Errorf("create data root: %w", err)
	}
	dataRoot, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer dataRoot.Close()
	const lockDir = ".gotorelay-locks"
	if err := dataRoot.Mkdir(lockDir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, fmt.Errorf("create operation lock directory: %w", err)
	}
	info, err := dataRoot.Lstat(lockDir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("operation lock directory must be a real directory")
	}
	locks, err := dataRoot.OpenRoot(lockDir)
	if err != nil {
		return nil, err
	}
	opened, err := locks.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		locks.Close()
		return nil, errors.New("operation lock directory changed while opening it")
	}
	const lockFile = "root.lock"
	file, err := locks.OpenFile(lockFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		locks.Close()
		if errors.Is(err, os.ErrExist) {
			return nil, fmt.Errorf("another data-directory operation holds %s; wait for it to finish or verify that the lock is stale before removing it", filepath.Join(root, lockDir, lockFile))
		}
		return nil, fmt.Errorf("create operation lock: %w", err)
	}
	release := func() error {
		return errors.Join(locks.Remove(lockFile), locks.Close())
	}
	if _, err := fmt.Fprintf(file, "pid=%d operation=%s started=%s\n", os.Getpid(), operation, time.Now().UTC().Format(time.RFC3339)); err != nil {
		file.Close()
		_ = release()
		return nil, err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		_ = release()
		return nil, err
	}
	if err := file.Close(); err != nil {
		_ = release()
		return nil, err
	}
	return release, nil
}

// pathStamp captures one path's observable metadata.
type pathStamp struct {
	Path    string
	Size    int64
	ModTime time.Time
}

func collectPathStamps(paths []string) ([]pathStamp, error) {
	stamps := make([]pathStamp, 0, len(paths))
	for _, path := range paths {
		info, err := os.Lstat(path)
		if err != nil {
			return nil, fmt.Errorf("stamp %s: %w", path, err)
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("stamp %s: not a regular file", path)
		}
		stamps = append(stamps, pathStamp{Path: filepath.Clean(path), Size: info.Size(), ModTime: info.ModTime().UTC()})
	}
	sort.Slice(stamps, func(i, j int) bool { return stamps[i].Path < stamps[j].Path })
	return stamps, nil
}

func stampDigest(stamps []pathStamp) string {
	hasher := newSHA256()
	for _, stamp := range stamps {
		_, _ = hasher.Write([]byte(fmt.Sprintf("%s|%d|%d\n", stamp.Path, stamp.Size, stamp.ModTime.UnixNano())))
	}
	return hexSum(hasher)
}

// backupFileFingerprint detects cross-file changes between the collection and
// copy phases of a backup.
func backupFileFingerprint(files []BackupFile) string {
	stamps := make([]pathStamp, 0, len(files))
	for _, file := range files {
		stamps = append(stamps, pathStamp{Path: file.Path, Size: file.Size, ModTime: file.ModTime})
	}
	sort.Slice(stamps, func(i, j int) bool { return stamps[i].Path < stamps[j].Path })
	return stampDigest(stamps)
}

// waitStablePaths samples metadata twice and fails when any file changes.
func waitStablePaths(paths []string, wait time.Duration) error {
	first, err := collectPathStamps(paths)
	if err != nil {
		return err
	}
	time.Sleep(wait)
	second, err := collectPathStamps(paths)
	if err != nil {
		return err
	}
	if stampDigest(first) != stampDigest(second) {
		return errors.New("source files changed during the consistency probe; stop producers and retry")
	}
	return nil
}

// treeStamp captures the durable parts of a data tree without reading media.
func treeStamp(root string, includeTemp bool) (string, error) {
	if !dirExists(root) {
		return "missing", nil
	}
	records := make([]string, 0)
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			name := strings.ToLower(entry.Name())
			switch name {
			case "backups", "cache", "logs", ".gotorelay-locks", "__pycache__", "node_modules", "venv", ".venv":
				return filepath.SkipDir
			case "tmp":
				if !includeTemp {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			return infoErr
		}
		records = append(records, fmt.Sprintf("%s|%d|%d", filepath.Clean(path), info.Size(), info.ModTime().UnixNano()))
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(records)
	hasher := newSHA256()
	for _, record := range records {
		_, _ = hasher.Write([]byte(record + "\n"))
	}
	return hexSum(hasher), nil
}

// waitStableTree detects active writers across the durable data tree.
func waitStableTree(root string, includeTemp bool, wait time.Duration) error {
	first, err := treeStamp(root, includeTemp)
	if err != nil {
		return err
	}
	time.Sleep(wait)
	second, err := treeStamp(root, includeTemp)
	if err != nil {
		return err
	}
	if first != second {
		return errors.New("the data directory changed during the consistency probe; stop producers or use the explicit allow-active override")
	}
	return nil
}
