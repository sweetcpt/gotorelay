// Package datadir resolves and manages GotoRelay's unified runtime data
// directory. Program files stay in the installation directory; every mutable
// file (config, credentials, state, media, logs, cache, tmp, backups) lives
// under one data root so upgrades can replace the program without touching
// user data.
package datadir

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"gotobot/internal/media"
)

const (
	// EnvDataDir is the single environment variable that overrides the data
	// root for every GotoRelay component.
	EnvDataDir = "GOTORELAY_DATA_DIR"

	// SchemaVersion identifies the on-disk layout and migration manifests.
	SchemaVersion = 1
)

// Layout is the canonical unified directory tree.
type Layout struct {
	Root              string
	ConfigDir         string
	CredentialsDir    string
	StateDir          string
	MediaDir          string
	DownloadsDir      string
	CollectorMediaDir string
	LogsDir           string
	CacheDir          string
	TempDir           string
	BackupsDir        string
	MonitorDir        string
	ShowroomDir       string
	StreamlinkDir     string
}

// NewLayout derives every managed path from one root. The function never
// creates directories.
func NewLayout(root string) Layout {
	root = strings.TrimSpace(root)
	if root == "" {
		return Layout{}
	}
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	root = filepath.Clean(root)
	return Layout{
		Root:              root,
		ConfigDir:         filepath.Join(root, "config"),
		CredentialsDir:    filepath.Join(root, "credentials"),
		StateDir:          filepath.Join(root, "state"),
		MediaDir:          filepath.Join(root, "media"),
		DownloadsDir:      filepath.Join(root, "media", "downloads"),
		CollectorMediaDir: filepath.Join(root, "media", "collector"),
		LogsDir:           filepath.Join(root, "logs"),
		CacheDir:          filepath.Join(root, "cache"),
		TempDir:           filepath.Join(root, "tmp"),
		BackupsDir:        filepath.Join(root, "backups"),
		MonitorDir:        filepath.Join(root, "monitor"),
		ShowroomDir:       filepath.Join(root, "showroom"),
		StreamlinkDir:     filepath.Join(root, "streamlink"),
	}
}

// DirSpec describes one managed directory and its preferred permission.
type DirSpec struct {
	Path string
	Mode os.FileMode
}

// Directories lists the unified layout in creation order. Private directories
// hold credentials, tokens and ledgers; media directories stay readable so
// delivery tools can access them.
func (l Layout) Directories() []DirSpec {
	if l.Root == "" {
		return nil
	}
	return []DirSpec{
		{l.Root, 0o755},
		{l.ConfigDir, 0o700},
		{l.CredentialsDir, 0o700},
		{l.StateDir, 0o700},
		{l.BackupsDir, 0o700},
		{l.MonitorDir, 0o700},
		{l.ShowroomDir, 0o700},
		{l.StreamlinkDir, 0o700},
		{l.MediaDir, 0o755},
		{l.DownloadsDir, 0o755},
		{l.CollectorMediaDir, 0o755},
		{l.LogsDir, 0o755},
		{l.CacheDir, 0o755},
		{l.TempDir, 0o700},
	}
}

// Ensure creates the unified tree and tightens permissions on private
// directories. Existing files are never moved or removed.
func (l Layout) Ensure() error {
	if l.Root == "" {
		return fmt.Errorf("data directory root is empty")
	}
	for _, spec := range l.Directories() {
		if spec.Path == "" {
			continue
		}
		if err := os.MkdirAll(spec.Path, spec.Mode); err != nil {
			return fmt.Errorf("create %s: %w", spec.Path, err)
		}
		if err := os.Chmod(spec.Path, spec.Mode); err != nil && runtime.GOOS != "windows" {
			return fmt.Errorf("set permissions on %s: %w", spec.Path, err)
		}
	}
	return nil
}

// Options lets callers inject the process context for deterministic tests.
type Options struct {
	ExplicitRoot       string
	ConfigPath         string
	ConfigPathExplicit bool
	CWD                string
	ExecutableDir      string
}

// Resolution is the authoritative answer for "where does this process store
// its data and which configuration file should it load".
type Resolution struct {
	Layout       Layout
	ConfigPath   string
	Legacy       bool
	LegacyRoot   string
	Source       string
	ProgramDir   string
	Warnings     []string
	LegacyDetail LegacyLayout
}

type configProbe struct {
	DataDir string `yaml:"data_dir"`
}

// Resolve determines the data root without creating anything. Precedence:
// explicit flag, GOTORELAY_DATA_DIR, config data_dir, recognized legacy layout,
// platform default.
func Resolve(opts Options) (Resolution, error) {
	cwd := opts.CWD
	if cwd == "" {
		got, err := os.Getwd()
		if err != nil {
			return Resolution{}, fmt.Errorf("determine working directory: %w", err)
		}
		cwd = got
	}
	exeDir := opts.ExecutableDir
	if exeDir == "" {
		exe, err := os.Executable()
		if err == nil {
			exeDir = filepath.Dir(exe)
		}
	}
	var resolution Resolution
	resolution.ProgramDir = exeDir

	configPath := strings.TrimSpace(opts.ConfigPath)
	if configPath != "" && !filepath.IsAbs(configPath) {
		configPath = filepath.Join(cwd, configPath)
	}

	root := strings.TrimSpace(opts.ExplicitRoot)
	source := ""
	if root != "" {
		source = "flag"
	}
	if root == "" {
		if envRoot := strings.TrimSpace(os.Getenv(EnvDataDir)); envRoot != "" {
			root = envRoot
			source = "env"
		}
	}
	if root == "" && configPath != "" {
		if data, err := media.ReadBoundedFile(configPath, media.MaxMetadataFileBytes); err == nil {
			var probe configProbe
			if yaml.Unmarshal(data, &probe) == nil && strings.TrimSpace(probe.DataDir) != "" {
				root = strings.TrimSpace(probe.DataDir)
				source = "config"
			}
		}
	}
	if root == "" {
		legacy := DetectLegacyRoots(cwd, exeDir, filepath.Dir(configPath))
		if legacy.Found {
			root = legacy.Root
			source = "legacy"
			resolution.Legacy = true
			resolution.LegacyRoot = legacy.Root
			resolution.LegacyDetail = legacy
		}
	}
	if root == "" {
		defaultRoot, err := DefaultRoot()
		if err != nil {
			return Resolution{}, err
		}
		root = defaultRoot
		source = "default"
	}
	if !filepath.IsAbs(root) {
		root = filepath.Join(cwd, root)
	}
	root = filepath.Clean(root)
	resolution.Layout = NewLayout(root)
	resolution.Source = source

	if configPath == "" {
		configPath = resolveConfigPath(resolution.Layout, opts.ConfigPathExplicit)
	}
	resolution.ConfigPath = configPath

	if !resolution.Legacy {
		for _, warning := range overlapWarnings(resolution.Layout.Root, exeDir) {
			resolution.Warnings = append(resolution.Warnings, warning)
		}
	}
	return resolution, nil
}

func resolveConfigPath(layout Layout, explicit bool) string {
	unified := filepath.Join(layout.ConfigDir, "config.yaml")
	rootLevel := filepath.Join(layout.Root, "config.yaml")
	if explicit {
		return unified
	}
	if fileExists(unified) {
		return unified
	}
	if fileExists(rootLevel) {
		return rootLevel
	}
	return unified
}

func overlapWarnings(root, programDir string) []string {
	if root == "" || programDir == "" {
		return nil
	}
	root = filepath.Clean(root)
	programDir = filepath.Clean(programDir)
	if samePath(root, programDir) || within(root, programDir) || within(programDir, root) {
		return []string{
			fmt.Sprintf("data directory %s overlaps the program directory %s; keep runtime data outside the install tree so upgrades cannot overwrite it", root, programDir),
		}
	}
	return nil
}

// DefaultRoot returns the platform data location used for fresh installs.
func DefaultRoot() (string, error) {
	switch runtime.GOOS {
	case "windows":
		if local := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); local != "" {
			return filepath.Join(local, "GotoRelay"), nil
		}
		if appData := strings.TrimSpace(os.Getenv("APPDATA")); appData != "" {
			return filepath.Join(appData, "GotoRelay"), nil
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve user home for data directory: %w", err)
		}
		return filepath.Join(home, "GotoRelay"), nil
	case "darwin":
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve user home for data directory: %w", err)
		}
		return filepath.Join(home, "Library", "Application Support", "GotoRelay"), nil
	default:
		if xdg := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); xdg != "" {
			return filepath.Join(xdg, "gotorelay"), nil
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve user home for data directory: %w", err)
		}
		if filepath.Clean(home) == "/root" {
			return "/var/lib/gotorelay", nil
		}
		return filepath.Join(home, ".local", "share", "gotorelay"), nil
	}
}

// LegacyLayout describes a recognized pre-unification installation.
type LegacyLayout struct {
	Found             bool     `json:"found"`
	Root              string   `json:"root"`
	Score             int      `json:"score"`
	Markers           []string `json:"markers,omitempty"`
	ConfigPath        string   `json:"config_path,omitempty"`
	StateDir          string   `json:"state_dir,omitempty"`
	TempDir           string   `json:"temp_dir,omitempty"`
	DownloadsDir      string   `json:"downloads_dir,omitempty"`
	CollectorMediaDir string   `json:"collector_media_dir,omitempty"`
	LogsDir           string   `json:"logs_dir,omitempty"`
	CacheDir          string   `json:"cache_dir,omitempty"`
}

// DetectLegacy inspects one root for pre-unification layout markers.
func DetectLegacy(root string) LegacyLayout {
	var result LegacyLayout
	if root == "" {
		return result
	}
	root = filepath.Clean(root)
	if !dirExists(root) {
		return result
	}
	if IsUnifiedLayout(root) {
		return result
	}
	result.Root = root
	result.ConfigPath = firstExisting(
		filepath.Join(root, "config.yaml"),
		filepath.Join(root, "config.json"),
		filepath.Join(root, "config", "config.json"),
	)
	result.StateDir = filepath.Join(root, "state")
	result.TempDir = firstExistingDir(filepath.Join(root, "temp"), filepath.Join(root, "tmp"))
	result.DownloadsDir = filepath.Join(root, "downloads")
	result.CollectorMediaDir = filepath.Join(root, "collector-media")
	result.LogsDir = filepath.Join(root, "logs")
	result.CacheDir = filepath.Join(root, "cache")

	score := 0
	mark := func(condition bool, weight int, marker string) {
		if !condition {
			return
		}
		score += weight
		result.Markers = append(result.Markers, marker)
	}
	mark(fileExists(filepath.Join(root, "state", "task-ledger.json")), 10, "state/task-ledger.json")
	mark(dirNonEmpty(result.StateDir), 4, "state/")
	mark(dirExists(result.TempDir), 3, filepath.Base(result.TempDir)+"/")
	mark(dirExists(result.DownloadsDir), 3, "downloads/")
	mark(dirExists(result.CollectorMediaDir), 3, "collector-media/")
	mark(dirExists(result.LogsDir), 2, "logs/")
	mark(result.ConfigPath != "", 2, "config file")
	mark(dirExists(filepath.Join(root, "recordings")), 2, "recordings/")
	mark(dirExists(filepath.Join(root, "config", "videos")), 2, "config/videos/")
	mark(dirExists(filepath.Join(root, "videos")), 2, "videos/")
	mark(fileExists(filepath.Join(root, "monitor", "config.yaml")), 2, "monitor/config.yaml")
	mark(fileExists(filepath.Join(root, "showroom", "config.json")), 2, "showroom/config.json")
	mark(fileExists(filepath.Join(root, "streamlink", "config.json")), 2, "streamlink/config.json")
	mark(fileExists(filepath.Join(root, "state", "session.json")), 2, "state/session.json")
	result.Score = score
	result.Found = score >= 2
	sort.Strings(result.Markers)
	return result
}

// DetectLegacyRoots returns the highest-scoring legacy root among candidates.
func DetectLegacyRoots(roots ...string) LegacyLayout {
	seen := map[string]bool{}
	var best LegacyLayout
	for _, root := range roots {
		root = strings.TrimSpace(root)
		if root == "" {
			continue
		}
		abs, err := filepath.Abs(root)
		if err != nil {
			continue
		}
		abs = filepath.Clean(abs)
		if seen[abs] {
			continue
		}
		seen[abs] = true
		candidate := DetectLegacy(abs)
		if candidate.Found && candidate.Score > best.Score {
			best = candidate
		}
	}
	return best
}

// IsUnifiedLayout reports whether root already contains the unified tree.
func IsUnifiedLayout(root string) bool {
	if root == "" {
		return false
	}
	if fileExists(filepath.Join(root, "config", "config.yaml")) {
		return true
	}
	if fileExists(filepath.Join(root, "config", "config.json")) &&
		(dirExists(filepath.Join(root, "showroom")) || dirExists(filepath.Join(root, "streamlink")) || dirExists(filepath.Join(root, "monitor"))) {
		return true
	}
	return dirExists(filepath.Join(root, "media")) &&
		dirExists(filepath.Join(root, "tmp")) &&
		dirExists(filepath.Join(root, "state"))
}

// LegacyServicePaths derives the service paths a legacy detector found. It is
// used by the migration CLI to present a complete dry-run plan.
func LegacyServicePaths(root string) map[string]string {
	return map[string]string{
		"config":     firstExisting(filepath.Join(root, "config.yaml"), filepath.Join(root, "config.json"), filepath.Join(root, "config", "config.json")),
		"state":      filepath.Join(root, "state"),
		"temp":       firstExistingDir(filepath.Join(root, "temp"), filepath.Join(root, "tmp")),
		"downloads":  filepath.Join(root, "downloads"),
		"collector":  filepath.Join(root, "collector-media"),
		"logs":       filepath.Join(root, "logs"),
		"cache":      filepath.Join(root, "cache"),
		"monitor":    firstExisting(filepath.Join(root, "monitor", "config.yaml"), filepath.Join(root, "idol-monitor", "config.yaml")),
		"showroom":   firstExisting(filepath.Join(root, "showroom", "config.json"), filepath.Join(root, "showroom-recorder", "config", "config.json"), filepath.Join(root, "config.json"), filepath.Join(root, "config", "config.json")),
		"streamlink": firstExisting(filepath.Join(root, "streamlink", "config.json"), filepath.Join(root, "streamlink-recorder", "config.json")),
	}
}

// Status is a diagnostics-friendly view of a resolved data directory.
type Status struct {
	Schema      int      `json:"schema"`
	Root        string   `json:"root"`
	Source      string   `json:"source"`
	Legacy      bool     `json:"legacy"`
	LegacyRoot  string   `json:"legacy_root,omitempty"`
	ConfigPath  string   `json:"config_path"`
	ProgramDir  string   `json:"program_dir,omitempty"`
	Warnings    []string `json:"warnings,omitempty"`
	Layout      Layout   `json:"layout"`
	Markers     []string `json:"legacy_markers,omitempty"`
	LegacyScore int      `json:"legacy_score,omitempty"`
}

// StatusOf converts a resolution into a machine-readable report.
func StatusOf(resolution Resolution) Status {
	return Status{
		Schema:      SchemaVersion,
		Root:        resolution.Layout.Root,
		Source:      resolution.Source,
		Legacy:      resolution.Legacy,
		LegacyRoot:  resolution.LegacyRoot,
		ConfigPath:  resolution.ConfigPath,
		ProgramDir:  resolution.ProgramDir,
		Warnings:    resolution.Warnings,
		Layout:      resolution.Layout,
		Markers:     resolution.LegacyDetail.Markers,
		LegacyScore: resolution.LegacyDetail.Score,
	}
}

func fileExists(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

func dirExists(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Lstat(path)
	return err == nil && info.IsDir()
}

func dirNonEmpty(path string) bool {
	if !dirExists(path) {
		return false
	}
	entries, err := os.ReadDir(path)
	return err == nil && len(entries) > 0
}

func firstExisting(paths ...string) string {
	for _, path := range paths {
		if fileExists(path) {
			return path
		}
	}
	return ""
}

func firstExistingDir(paths ...string) string {
	for _, path := range paths {
		if dirExists(path) {
			return path
		}
	}
	return ""
}

func within(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func samePath(a, b string) bool {
	return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
}

// PathInside reports whether path is inside root (root itself counts).
func PathInside(path, root string) bool {
	if path == "" || root == "" {
		return false
	}
	return samePath(path, root) || within(filepath.Clean(path), filepath.Clean(root))
}
