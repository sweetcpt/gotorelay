package ops

import (
	"gotobot/internal/media"

	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
	"gotobot/internal/config/site"
	"gotobot/internal/media/processrun"
	"gotobot/internal/security/cookiepool"
	storepkg "gotobot/internal/store"
)

// CookieManagerConfig describes every cookie path that the integrated worker
// can actually consume. Paths are never returned to the WebUI.
type CookieManagerConfig struct {
	CheckTargetsFile      string
	HealthStatePath       string
	GeneralCookies        string
	InstagramCookiesDir   string
	InstagramPoolActive   bool
	InstagramPoolManifest string
	InstagramPoolScript   string
	InstagramPoolPython   string
	InstagramPoolStore    *storepkg.Store
	YouTubeCookies        string
	TikTokCookies         string
	LegacyConfigFile      string
	GalleryDLPath         string
	YTDLPPath             string
	YouTubeJSRuntime      string
	Runner                CookieCommandRunner
}

// CookieCommandRunner is injectable so the check path can be tested without
// contacting a provider. Production uses the configured gallery-dl/yt-dlp.
type CookieCommandRunner interface {
	Run(context.Context, string, ...string) (exitCode int, stdout, stderr string, err error)
}

type CookieInputCommandRunner interface {
	RunInput(context.Context, string, []byte, ...string) (exitCode int, stdout, stderr string, err error)
}

type CookieCheckResult struct {
	SampleSource string    `json:"sample_source,omitempty"`
	ID           string    `json:"id"`
	TargetID     string    `json:"target_id"`
	SlotID       string    `json:"slot_id,omitempty"`
	Platform     string    `json:"platform"`
	Status       string    `json:"status"`
	Message      string    `json:"message"`
	CheckedAt    time.Time `json:"checked_at"`
}

// CookieEntry is the redacted representation shown in the panel.
type CookieEntry struct {
	ID               string                           `json:"id"`
	TargetID         string                           `json:"target_id"`
	SlotID           string                           `json:"slot_id,omitempty"`
	Name             string                           `json:"name,omitempty"`
	Platform         string                           `json:"platform"`
	Label            string                           `json:"label"`
	SharedBy         []string                         `json:"shared_by,omitempty"`
	Kind             string                           `json:"kind"`
	FileName         string                           `json:"file_name"`
	FallbackFileName string                           `json:"fallback_file_name,omitempty"`
	SizeBytes        int64                            `json:"size_bytes"`
	UpdatedAt        time.Time                        `json:"updated_at,omitempty"`
	Present          bool                             `json:"present"`
	FormatValid      bool                             `json:"format_valid"`
	BackupFileName   string                           `json:"backup_file_name,omitempty"`
	UsingFallback    bool                             `json:"using_fallback,omitempty"`
	CanCheck         bool                             `json:"can_check"`
	CanDelete        bool                             `json:"can_delete"`
	CheckTarget      string                           `json:"check_target,omitempty"`
	UsageScopes      []string                         `json:"usage_scopes,omitempty"`
	CompatibleScopes []string                         `json:"compatible_scopes,omitempty"`
	UsageStates      map[string]cookiepool.UsageState `json:"usage_states,omitempty"`
	LoginSupported   bool                             `json:"login_supported"`
	LoginStatus      string                           `json:"login_status"`
	LoginMessage     string                           `json:"login_message"`
	LoginCheckedAt   time.Time                        `json:"login_checked_at,omitempty"`
	PoolManaged      bool                             `json:"pool_managed,omitempty"`
	PoolStatus       string                           `json:"pool_status,omitempty"`
	PoolGeneration   int                              `json:"pool_generation,omitempty"`
	PoolBindings     []string                         `json:"pool_bindings,omitempty"`
	CanReplace       bool                             `json:"can_replace"`
}

type cookieTarget struct {
	id           string
	platform     string
	label        string
	sharedBy     []string
	path         string
	fallbackPath string
	namedDir     string
	directory    bool
	domains      []string
	checkTarget  string
	tool         string
	poolManaged  bool
}

// CookieManager keeps old file locations as the source of truth while
// providing one safe management surface for the WebUI.
type CookieManager struct {
	checkTargetsFile      string
	checkTargetsErr       error
	checkTargets          map[string]string
	recentCheckURL        func(platform string) string
	mu                    sync.Mutex
	targets               map[string]cookieTarget
	ytdlp                 string
	youtubeJSRuntime      string
	runner                CookieCommandRunner
	pool                  *cookiepool.Pool
	instagramPoolActive   bool
	instagramPoolManifest string
	instagramPoolScript   string
	instagramPoolPython   string
	instagramPoolStore    *storepkg.Store
	health                *cookieHealthStore
	loginHTTP             *http.Client
}

func newIndependentCookieTarget(id, label, path, fallbackPath string, domains []string, checkTarget, tool string) cookieTarget {
	return cookieTarget{id: id, platform: id, label: label, path: path, fallbackPath: fallbackPath, namedDir: deriveNamedCookieDir(path), domains: domains, checkTarget: checkTarget, tool: tool}
}

func deriveSiteCookiePath(generalPath, fileName string) string {
	generalPath = strings.TrimSpace(generalPath)
	if generalPath == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(generalPath), fileName)
}

func effectiveCookiePath(target cookieTarget) string {
	if strings.TrimSpace(target.path) != "" {
		if info, err := os.Stat(target.path); err == nil && info.Mode().IsRegular() {
			return target.path
		}
	}
	if strings.TrimSpace(target.fallbackPath) != "" {
		if info, err := os.Stat(target.fallbackPath); err == nil && info.Mode().IsRegular() {
			return target.fallbackPath
		}
	}
	return target.path
}

func deriveNamedCookieDir(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	ext := filepath.Ext(path)
	if ext == "" {
		return path
	}
	return strings.TrimSuffix(path, ext)
}

func safeCookieName(value string) bool {
	if value == "" || len(value) > 64 {
		return false
	}
	for _, r := range value {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_' {
			return false
		}
	}
	return true
}

func namedCookiePath(target cookieTarget, name string) (string, error) {
	name = strings.TrimSpace(name)
	if !safeCookieName(name) || target.namedDir == "" {
		return "", fmt.Errorf("invalid cookie name")
	}
	return filepath.Join(target.namedDir, name+".cookies"), nil
}

func NewCookieManager(cfg CookieManagerConfig) (*CookieManager, error) {
	instagramDir := strings.TrimSpace(cfg.InstagramCookiesDir)
	poolManifest := strings.TrimSpace(cfg.InstagramPoolManifest)
	if cfg.InstagramPoolActive && poolManifest != "" {
		manifest, err := loadInstagramPoolManifest(poolManifest)
		if err != nil {
			return nil, err
		}
		if instagramDir != "" && !samePath(instagramDir, manifest.CookieDir) {
			return nil, fmt.Errorf("Instagram cookie directory conflicts with the shared-pool manifest")
		}
		instagramDir = manifest.CookieDir
	}
	runner := cfg.Runner
	if runner == nil {
		runner = systemCookieCommandRunner{}
	}
	targets, err := loadCookieCheckTargets(cfg.CheckTargetsFile)
	if err != nil {
		targets = map[string]string{}
	}
	m := &CookieManager{
		checkTargetsFile:      cfg.CheckTargetsFile,
		checkTargetsErr:       err,
		checkTargets:          targets,
		targets:               map[string]cookieTarget{},
		ytdlp:                 strings.TrimSpace(cfg.YTDLPPath),
		youtubeJSRuntime:      strings.TrimSpace(cfg.YouTubeJSRuntime),
		runner:                runner,
		instagramPoolActive:   cfg.InstagramPoolActive,
		instagramPoolManifest: poolManifest,
		instagramPoolScript:   strings.TrimSpace(cfg.InstagramPoolScript),
		instagramPoolPython:   strings.TrimSpace(cfg.InstagramPoolPython),
		instagramPoolStore:    cfg.InstagramPoolStore,
		loginHTTP: &http.Client{
			Timeout: 15 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
	general := strings.TrimSpace(cfg.GeneralCookies)
	if general != "" {
		m.targets["general"] = cookieTarget{
			id: "general", platform: "legacy-shared", label: "旧通用 Cookie（回退文件）", sharedBy: []string{"X", "Bilibili", "MissAV"},
			path: general, domains: append([]string{"x.com", "twitter.com", "instagram.com", "bilibili.com", "youtube.com", "google.com", "tiktok.com"}, cookiepool.MissAVDomains...),
			checkTarget: "https://x.com/", tool: "gallery-dl",
		}
		m.targets["x"] = newIndependentCookieTarget("x", "X Cookie", deriveSiteCookiePath(general, "x-cookies.txt"), general, []string{"x.com", "twitter.com"}, "https://x.com/", "gallery-dl")
		m.targets["bilibili"] = newIndependentCookieTarget("bilibili", "Bilibili Cookie", deriveSiteCookiePath(general, "bilibili-cookies.txt"), general, []string{"bilibili.com", "b23.tv"}, "https://www.bilibili.com/", "yt-dlp")
		m.targets["missav"] = newIndependentCookieTarget("missav", "MissAV Cookie", deriveSiteCookiePath(general, "missav-cookies.txt"), general, cookiepool.MissAVDomains, "https://missav.com/", "yt-dlp")
		m.targets["acfun"] = newIndependentCookieTarget("acfun", "AcFun Cookie（采集 / 下载）", deriveSiteCookiePath(general, "acfun-cookies.txt"), "", []string{"acfun.cn"}, "https://www.acfun.cn/", "yt-dlp")
	}
	youtubePath := strings.TrimSpace(cfg.YouTubeCookies)
	if youtubePath == "" {
		youtubePath = deriveSiteCookiePath(general, "youtube-cookies.txt")
	}
	if youtubePath != "" {
		m.targets["youtube"] = cookieTarget{id: "youtube", platform: "youtube", label: "YouTube Cookie", path: youtubePath, namedDir: deriveNamedCookieDir(youtubePath), domains: []string{"youtube.com", "google.com"}, checkTarget: "https://www.youtube.com/", tool: "yt-dlp"}
	}
	tiktokPath := strings.TrimSpace(cfg.TikTokCookies)
	if tiktokPath == "" {
		tiktokPath = deriveSiteCookiePath(general, "tiktok-cookies.txt")
	}
	if tiktokPath != "" {
		m.targets["tiktok"] = cookieTarget{id: "tiktok", platform: "tiktok", label: "TikTok Cookie", path: tiktokPath, namedDir: deriveNamedCookieDir(tiktokPath), domains: []string{"tiktok.com"}, checkTarget: "https://www.tiktok.com/", tool: "yt-dlp"}
	}
	if path := instagramDir; path != "" {
		instagramTarget := cookieTarget{id: "instagram", platform: "instagram", label: "Instagram Cookie（GotoBot 下载）", path: path, directory: true, domains: []string{"instagram.com"}, checkTarget: "https://www.instagram.com/", tool: "gallery-dl"}
		if cfg.InstagramPoolActive {
			instagramTarget.label = "Instagram Cookie（共享池）"
			instagramTarget.tool = ""
			instagramTarget.poolManaged = true
		}
		m.targets["instagram"] = instagramTarget
	}
	legacy, err := readLegacyCookiePaths(cfg.LegacyConfigFile)
	if err != nil {
		return nil, err
	}
	if legacy.general != "" && !samePath(legacy.general, general) {
		m.targets["legacy-x"] = cookieTarget{id: "legacy-x", platform: "x", label: "X Cookie（监控）", sharedBy: []string{"X 监控"}, path: legacy.general, namedDir: deriveNamedCookieDir(legacy.general), domains: []string{"x.com", "twitter.com"}, checkTarget: "https://x.com/", tool: "gallery-dl"}
	}
	if !cfg.InstagramPoolActive && legacy.instagramDir != "" && !samePath(legacy.instagramDir, instagramDir) {
		m.targets["legacy-instagram"] = cookieTarget{id: "legacy-instagram", platform: "instagram", label: "Instagram Cookie（监控）", path: legacy.instagramDir, directory: true, domains: []string{"instagram.com"}, checkTarget: "https://www.instagram.com/", tool: "gallery-dl"}
	}
	healthPath := strings.TrimSpace(cfg.HealthStatePath)
	if healthPath == "" {
		for _, candidate := range []string{general, youtubePath, tiktokPath, instagramDir} {
			if candidate != "" {
				healthPath = filepath.Join(filepath.Dir(candidate), "cookie-health.json")
				break
			}
		}
	}
	m.health, err = openCookieHealthStore(healthPath)
	if err != nil {
		return nil, err
	}
	return m, nil
}

func (m *CookieManager) List() ([]CookieEntry, error) {
	if m == nil {
		return nil, fmt.Errorf("cookie manager is unavailable")
	}
	m.mu.Lock()
	ids := make([]string, 0, len(m.targets))
	for id := range m.targets {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	entries := make([]CookieEntry, 0, len(ids))
	for _, id := range ids {
		target := m.targets[id]
		var listed []CookieEntry
		var err error
		if target.poolManaged {
			listed, err = m.listInstagramPoolEntriesLocked(target)
		} else {
			listed, err = listCookieTarget(target)
		}
		if err != nil {
			m.mu.Unlock()
			return nil, err
		}
		entries = append(entries, listed...)
	}
	targets := make(map[string]cookieTarget, len(m.targets))
	for id, target := range m.targets {
		targets[id] = target
	}
	m.mu.Unlock()
	sort.Slice(entries, func(i, j int) bool { return entries[i].ID < entries[j].ID })
	for index := range entries {
		target := targets[entries[index].TargetID]
		path, pathErr := m.cookiePathForEntry(target, entries[index])
		if pathErr == nil {
			attachCookieLoginHealth(&entries[index], path, m.health)
		}
	}
	if m.pool != nil {
		for index := range entries {
			if entries[index].PoolManaged {
				continue
			}
			metadata := m.pool.Metadata(entries[index].ID)
			entries[index].UsageScopes = metadata.SelectedScopes
			entries[index].CompatibleScopes = metadata.CompatibleScopes
			entries[index].UsageStates = metadata.ScopeStates
		}
	}
	return entries, nil
}

// SetCookiePool connects the management view to the runtime binding registry.
func (m *CookieManager) SetCookiePool(pool *cookiepool.Pool) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.pool = pool
	m.mu.Unlock()
}

func (m *CookieManager) UsageScopes() []cookiepool.Scope {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	pool := m.pool
	m.mu.Unlock()
	if pool == nil {
		return nil
	}
	return pool.Scopes()
}

func (m *CookieManager) SetCookieUsage(targetID, slotID string, scopes []string) error {
	if m == nil {
		return fmt.Errorf("cookie manager is unavailable")
	}
	m.mu.Lock()
	if target, ok := m.targets[strings.TrimSpace(targetID)]; ok && target.poolManaged {
		m.mu.Unlock()
		return fmt.Errorf("Instagram shared-pool bindings are managed by the pool manifest")
	}
	pool := m.pool
	m.mu.Unlock()
	if pool == nil {
		return fmt.Errorf("cookie usage registry is unavailable")
	}
	return pool.SetScopes(cookieEntryID(targetID, slotID), scopes)
}

func (m *CookieManager) RecoverCookieUsage(targetID, slotID, scopeID string) error {
	if m == nil {
		return fmt.Errorf("cookie manager is unavailable")
	}
	m.mu.Lock()
	if target, ok := m.targets[strings.TrimSpace(targetID)]; ok && target.poolManaged {
		m.mu.Unlock()
		return fmt.Errorf("Instagram shared-pool recovery is managed by its generation gate")
	}
	pool := m.pool
	m.mu.Unlock()
	if pool == nil {
		return fmt.Errorf("cookie usage registry is unavailable")
	}
	return pool.Recover(scopeID, cookieEntryID(targetID, slotID))
}

func cookieEntryID(targetID, slotID string) string {
	id := strings.TrimSpace(targetID)
	if slot := strings.TrimSpace(slotID); slot != "" {
		id += ":" + slot
	}
	return id
}

// CookieFiles returns internal file descriptors for the runtime pool. Paths
// are never serialized by the pool or returned from the Dashboard API.
func (m *CookieManager) CookieFiles() ([]cookiepool.File, error) {
	if m == nil {
		return nil, fmt.Errorf("cookie manager is unavailable")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cookieFilesLocked()
}

func (m *CookieManager) cookieFilesLocked() ([]cookiepool.File, error) {
	ids := make([]string, 0, len(m.targets))
	for id := range m.targets {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	files := []cookiepool.File{}
	for _, id := range ids {
		target := m.targets[id]
		if target.poolManaged {
			continue
		}
		var entries []CookieEntry
		var err error
		entries, err = listCookieTarget(target)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if !entry.Present {
				continue
			}
			path, pathErr := m.cookiePathForEntry(target, entry)
			if pathErr != nil {
				return nil, pathErr
			}
			if path == "" {
				continue
			}
			files = append(files, cookiepool.File{ID: entry.ID, TargetID: entry.TargetID, SlotID: entry.SlotID, Path: path, Platform: entry.Platform, Label: entry.Label, Domains: append([]string(nil), target.domains...), Present: true, UsingFallback: entry.UsingFallback})
		}
	}
	return files, nil
}

func (m *CookieManager) Upload(targetID, slotID string, raw []byte) (CookieEntry, error) {
	if m == nil {
		return CookieEntry{}, fmt.Errorf("cookie manager is unavailable")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	target, ok := m.targets[strings.TrimSpace(targetID)]
	if !ok {
		return CookieEntry{}, fmt.Errorf("cookie target %q not found", targetID)
	}
	if strings.TrimSpace(targetID) == "general" {
		return CookieEntry{}, fmt.Errorf("legacy shared cookie is read-only; import a site-specific account")
	}
	if err := validateNetscapeCookieForDomains(raw, target.domains); err != nil {
		return CookieEntry{}, err
	}
	slotID = strings.TrimSpace(slotID)
	if target.poolManaged {
		if strings.TrimSpace(m.instagramPoolManifest) == "" {
			return CookieEntry{}, errors.New("Instagram 已启用共享会话池，请通过共享池更新 Cookie")
		}
		if !safeInstagramCookieSlotID(slotID) {
			return CookieEntry{}, fmt.Errorf("invalid cookie slot")
		}
		path, err := m.cookiePathForEntry(target, CookieEntry{TargetID: targetID, SlotID: slotID})
		if err != nil {
			return CookieEntry{}, err
		}
		backupName, err := m.replaceInstagramPoolCookie(slotID, raw)
		if err != nil {
			return CookieEntry{}, err
		}
		entry, err := cookieEntryFromInfo(target, targetID, slotID, path)
		if err != nil {
			return CookieEntry{}, err
		}
		entry.PoolManaged = true
		entry.CanDelete = false
		entry.CanReplace = true
		entry.BackupFileName = backupName
		m.health.invalidate(entry.ID)
		attachCookieLoginHealth(&entry, path, m.health)
		return entry, nil
	}
	path := target.path
	if target.directory {
		if !safeInstagramCookieSlotID(slotID) {
			return CookieEntry{}, fmt.Errorf("invalid cookie slot")
		}
		if err := os.MkdirAll(target.path, 0o700); err != nil {
			return CookieEntry{}, fmt.Errorf("create cookie directory: %w", err)
		}
		path = filepath.Join(target.path, slotID+".cookies")
	} else if slotID != "" {
		var err error
		path, err = namedCookiePath(target, slotID)
		if err != nil {
			return CookieEntry{}, err
		}
	}
	if !target.directory && slotID != "" {
		if err := os.MkdirAll(target.namedDir, 0o700); err != nil {
			return CookieEntry{}, fmt.Errorf("create named cookie directory: %w", err)
		}
	}
	backupPath := ""
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return CookieEntry{}, fmt.Errorf("cookie destination is not a regular file")
		}
		previous, readErr := media.ReadBoundedFile(path, media.MaxMetadataFileBytes)
		if readErr != nil {
			return CookieEntry{}, fmt.Errorf("existing cookie could not be read; import cancelled")
		}
		backupPath, err = backupCookieFile(path, previous)
		if err != nil {
			return CookieEntry{}, fmt.Errorf("could not create recoverable backup; existing cookie preserved")
		}
	} else if !os.IsNotExist(err) {
		return CookieEntry{}, fmt.Errorf("check cookie destination: %w", err)
	}
	if err := writeCookieAtomically(path, raw); err != nil {
		if backupPath != "" {
			if restoreErr := restoreCookieFile(backupPath, path); restoreErr != nil {
				return CookieEntry{}, fmt.Errorf("replace cookie failed; original could not be restored and backup was preserved")
			}
		}
		return CookieEntry{}, err
	}
	entry, err := cookieEntryFromInfo(target, targetID, slotID, path)
	if err != nil {
		return CookieEntry{}, err
	}
	if backupPath != "" {
		entry.BackupFileName = filepath.Base(backupPath)
	}
	entry.CanReplace = true
	m.health.invalidate(entry.ID)
	attachCookieLoginHealth(&entry, path, m.health)
	return entry, nil
}

// RollbackUpload restores the previous account file after a failed purpose
// assignment, or removes a newly-created account file. Backups remain intact.
func (m *CookieManager) RollbackUpload(targetID, slotID, backupFileName string) error {
	if m == nil {
		return fmt.Errorf("cookie manager is unavailable")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	target, ok := m.targets[strings.TrimSpace(targetID)]
	if !ok || strings.TrimSpace(targetID) == "general" {
		return fmt.Errorf("cookie target not found")
	}
	slotID = strings.TrimSpace(slotID)
	if target.poolManaged {
		if strings.TrimSpace(m.instagramPoolManifest) == "" {
			return errors.New("Instagram 已启用共享会话池，请通过共享池更新 Cookie")
		}
		if !safeInstagramCookieSlotID(slotID) {
			return fmt.Errorf("invalid cookie slot")
		}
		if err := m.rollbackInstagramPoolCookie(slotID, backupFileName); err != nil {
			return err
		}
		m.health.invalidate(cookieEntryID(targetID, slotID))
		return nil
	}
	path := target.path
	if target.directory {
		if !safeInstagramCookieSlotID(slotID) {
			return fmt.Errorf("invalid cookie slot")
		}
		path = filepath.Join(target.path, slotID+".cookies")
	} else if slotID != "" {
		var err error
		path, err = namedCookiePath(target, slotID)
		if err != nil {
			return err
		}
	}
	if backupFileName == "" {
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("new cookie destination is unsafe")
		}
		if err := os.Remove(path); err != nil {
			return err
		}
		m.health.invalidate(cookieEntryID(targetID, slotID))
		return nil
	}
	if filepath.Base(backupFileName) != backupFileName || !strings.HasPrefix(backupFileName, filepath.Base(path)+".bak.") || !strings.Contains(backupFileName, "_cookie_update") {
		return fmt.Errorf("invalid cookie backup name")
	}
	backupPath := filepath.Join(filepath.Dir(path), backupFileName)
	backupInfo, err := os.Lstat(backupPath)
	if err != nil || !backupInfo.Mode().IsRegular() || backupInfo.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("cookie backup is unavailable")
	}
	previous, err := media.ReadBoundedFile(backupPath, media.MaxMetadataFileBytes)
	if err != nil {
		return fmt.Errorf("cookie backup could not be read")
	}
	if err := writeCookieAtomically(path, previous); err != nil {
		return err
	}
	m.health.invalidate(cookieEntryID(targetID, slotID))
	return nil
}

func (m *CookieManager) Check(ctx context.Context, targetID, slotID, rawURL string) (CookieCheckResult, error) {
	if m == nil {
		return CookieCheckResult{}, fmt.Errorf("cookie manager is unavailable")
	}
	m.mu.Lock()
	target, ok := m.targets[strings.TrimSpace(targetID)]
	m.mu.Unlock()
	if !ok {
		return CookieCheckResult{}, fmt.Errorf("cookie target %q not found", targetID)
	}
	if target.poolManaged {
		return CookieCheckResult{}, fmt.Errorf("Instagram shared-pool checks use the login-state action")
	}
	path := target.path
	slotID = strings.TrimSpace(slotID)
	if target.directory {
		if !safeInstagramCookieSlotID(slotID) {
			return CookieCheckResult{}, fmt.Errorf("cookie slot is required")
		}
		path = filepath.Join(target.path, slotID+".cookies")
	} else if slotID != "" {
		var err error
		path, err = namedCookiePath(target, slotID)
		if err != nil {
			return CookieCheckResult{}, err
		}
	}
	if !target.directory && slotID == "" {
		path = effectiveCookiePath(target)
	}
	raw, err := media.ReadBoundedFile(path, media.MaxMetadataFileBytes)
	if err != nil {
		if os.IsNotExist(err) {
			return CookieCheckResult{}, fmt.Errorf("cookie file is not configured")
		}
		return CookieCheckResult{}, fmt.Errorf("read cookie file: %w", err)
	}
	if err := validateNetscapeCookieForDomains(raw, target.domains); err != nil {
		return CookieCheckResult{ID: targetID, TargetID: targetID, SlotID: slotID, Platform: target.platform, Status: "invalid_format", Message: "Cookie 文件格式或站点不匹配", CheckedAt: time.Now().UTC()}, nil
	}
	result := CookieCheckResult{ID: targetID, TargetID: targetID, SlotID: slotID, Platform: target.platform}
	finish := func(status, message string) (CookieCheckResult, error) {
		result.Status, result.Message, result.CheckedAt = status, message, time.Now().UTC()
		return result, nil
	}
	checkURL := strings.TrimSpace(rawURL)
	if m.instagramPoolActive {
		check, _ := url.Parse(checkURL)
		if target.platform == "instagram" || (check != nil && (check.Hostname() == "instagram.com" || strings.HasSuffix(check.Hostname(), ".instagram.com"))) {
			return finish("unavailable", "Instagram 会话由共享池管理，未执行联网验证")
		}
	}
	switch target.platform {
	case "bilibili", "youtube", "tiktok", "x":
	default:
		return finish("unavailable", "该用途暂不支持 yt-dlp 连通检查")
	}
	sampleKey := target.id + ":" + slotID
	if checkURL != "" {
		result.SampleSource = "manual"
	} else {
		checkURL = m.savedCheckURL(sampleKey)
		if checkURL != "" {
			result.SampleSource = "saved"
		} else if m.recentCheckURL != nil {
			checkURL = m.recentCheckURL(target.platform)
			if checkURL != "" {
				result.SampleSource = "history"
			}
		}
	}
	if checkURL == "" {
		return finish("target_required", "没有找到检查用视频，请指定一个视频链接")
	}
	media, err := site.ParseMCPMedia(checkURL)
	if err != nil || media.Platform != target.platform {
		return finish("inconclusive", "请填写该站点的单条视频链接，去掉分享或播放列表参数")
	}
	if m.ytdlp == "" {
		return finish("unavailable", "yt-dlp 未配置")
	}
	dir, err := os.MkdirTemp("", "gotorelay-cookie-check-")
	if err != nil {
		return CookieCheckResult{}, errors.New("无法创建临时检查目录")
	}
	defer os.RemoveAll(dir)
	copyPath := filepath.Join(dir, "check.cookies")
	if err := os.WriteFile(copyPath, raw, 0o600); err != nil {
		return CookieCheckResult{}, errors.New("无法写入临时 Cookie 文件")
	}
	args := []string{"--ignore-config", "--simulate", "--no-playlist", "--no-check-formats",
		"--no-cache-dir", "--retries", "0", "--extractor-retries", "0", "--socket-timeout", "12",
		"--cookies", copyPath, "--print", "gotorelay-format:%(format_id)s"}
	if target.platform == "youtube" && m.youtubeJSRuntime != "" {
		args = append(args, "--js-runtimes", m.youtubeJSRuntime)
	}
	args = append(args, "--", media.URL)
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	exitCode, stdout, stderr, runErr := m.runner.Run(ctx, m.ytdlp, args...)
	if runErr == nil && exitCode == 0 {
		for _, line := range strings.Split(stdout, "\n") {
			formatID, ok := strings.CutPrefix(strings.TrimSpace(line), "gotorelay-format:")
			if ok && formatID != "" && formatID != "NA" {
				if result.SampleSource == "manual" && m.rememberCheckURL(sampleKey, media.URL) != nil {
					return finish("reachable", "已连通，视频格式可读取，未能保存本次链接")
				}
				return finish("reachable", "已连通，视频格式可读取")
			}
		}
	}
	return finish(classifyCookieCheck(exitCode, stdout, stderr, runErr))

}

func (m *CookieManager) Delete(targetID, slotID string) error {
	if m == nil {
		return fmt.Errorf("cookie manager is unavailable")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	target, ok := m.targets[strings.TrimSpace(targetID)]
	if !ok {
		return fmt.Errorf("cookie target %q not found", targetID)
	}
	if target.poolManaged {
		return fmt.Errorf("Instagram shared-pool accounts cannot be deleted here")
	}
	slotID = strings.TrimSpace(slotID)
	path := target.path
	if target.directory {
		if !safeInstagramCookieSlotID(slotID) {
			return fmt.Errorf("cookie slot is required")
		}
		path = filepath.Join(target.path, slotID+".cookies")
	} else if slotID != "" {
		var err error
		path, err = namedCookiePath(target, slotID)
		if err != nil {
			return err
		}
	}
	var removeIDs []string
	if m.pool != nil {
		if files, fileErr := m.cookieFilesLocked(); fileErr == nil {
			for _, file := range files {
				if samePath(file.Path, path) {
					removeIDs = append(removeIDs, file.ID)
				}
			}
		}
	}
	if err := os.Remove(path); err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("cookie file is not configured")
		}
		return fmt.Errorf("delete cookie file: %w", err)
	}
	m.health.invalidate(cookieEntryID(targetID, slotID))
	if m.pool != nil && len(removeIDs) > 0 {
		if err := m.pool.RemoveIDs(removeIDs); err != nil {
			return err
		}
	}
	return nil
}

func classifyCookieCheck(exitCode int, stdout, stderr string, runErr error) (string, string) {
	combined := strings.ToLower(stdout + "\n" + stderr)
	switch {
	case errors.Is(runErr, context.DeadlineExceeded), errors.Is(runErr, context.Canceled):
		return "unavailable", "检查超时或已取消"
	case strings.Contains(combined, "http error 429"), strings.Contains(combined, "rate limit"), strings.Contains(combined, "too many requests"):
		return "rate_limited", "站点限流，请稍后检查"
	case strings.Contains(combined, "http error 401"), strings.Contains(combined, "unauthorized"),
		strings.Contains(combined, "login required"), strings.Contains(combined, "authrequired"),
		strings.Contains(combined, "sign in to confirm"), strings.Contains(combined, "cookies are no longer valid"),
		strings.Contains(combined, "requiring login for access"), strings.Contains(combined, "log in for access"):
		return "login_required", "站点要求登录，请检查会话"
	case strings.Contains(combined, "http error 403"), strings.Contains(combined, "checkpoint"):
		return "inconclusive", "站点拒绝探测，当前无法确认"
	case runErr == nil && exitCode == 0:
		return "inconclusive", "未读取到视频格式，无法确认连通"
	default:
		return "failed", "未能读取视频格式，请检查链接、网络或 yt-dlp"
	}
}

type systemCookieCommandRunner struct{}

func (systemCookieCommandRunner) Run(ctx context.Context, path string, args ...string) (int, string, string, error) {
	out, err := processrun.RunWithOptions(ctx, processrun.Options{}, path, args...)
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	return out.ExitCode, out.Stdout, out.Stderr, err
}

func (systemCookieCommandRunner) RunInput(ctx context.Context, path string, input []byte, args ...string) (int, string, string, error) {
	command := exec.CommandContext(ctx, path, args...)
	command.Stdin = bytes.NewReader(input)
	out, err := command.CombinedOutput()
	if err == nil {
		return 0, string(out), "", nil
	}
	if exitErr, ok := err.(*exec.ExitError); ok {
		return exitErr.ExitCode(), "", string(out), nil
	}
	return -1, "", string(out), err
}

func listCookieTarget(target cookieTarget) ([]CookieEntry, error) {
	if !target.directory {
		entries := make([]CookieEntry, 0, 1)
		info, err := os.Stat(target.path)
		if err == nil {
			if info.Mode().IsRegular() {
				entries = append(entries, cookieEntryFromFileInfo(target, target.id, "", "默认", target.path, info, false, true))
			}
		} else if !os.IsNotExist(err) {
			return nil, err
		}
		if target.namedDir != "" {
			namedEntries, err := listNamedCookieFiles(target)
			if err != nil {
				return nil, err
			}
			entries = append(entries, namedEntries...)
		}
		if len(entries) > 0 {
			sort.Slice(entries, func(i, j int) bool { return entries[i].ID < entries[j].ID })
			return entries, nil
		}
		entry := CookieEntry{ID: target.id, TargetID: target.id, Platform: target.platform, Label: target.label, Name: "默认", SharedBy: append([]string(nil), target.sharedBy...), Kind: "file", FileName: baseOrEmpty(target.path), FallbackFileName: baseOrEmpty(target.fallbackPath), CanCheck: target.tool != "", CheckTarget: target.checkTarget}
		if target.fallbackPath != "" {
			fallbackInfo, fallbackErr := os.Stat(target.fallbackPath)
			if fallbackErr == nil && fallbackInfo.Mode().IsRegular() {
				entry.Present = true
				entry.FormatValid = cookieFileFormatValid(target.fallbackPath, target.domains)
				entry.UsingFallback = true
				entry.SizeBytes = fallbackInfo.Size()
				entry.UpdatedAt = fallbackInfo.ModTime().UTC()
			}
		}
		if entry.Present {
			return []CookieEntry{entry}, nil
		}
		return nil, nil
	}
	entries, err := os.ReadDir(target.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	result := make([]CookieEntry, 0, len(entries))
	for _, item := range entries {
		if item.IsDir() || !strings.HasSuffix(item.Name(), ".cookies") {
			continue
		}
		info, err := item.Info()
		if err != nil {
			return nil, err
		}
		slot := strings.TrimSuffix(item.Name(), ".cookies")
		cookiePath := filepath.Join(target.path, item.Name())
		result = append(result, CookieEntry{ID: target.id + ":" + slot, TargetID: target.id, SlotID: slot, Name: slot, Platform: target.platform, Label: target.label, SharedBy: append([]string(nil), target.sharedBy...), Kind: "directory", FileName: item.Name(), SizeBytes: info.Size(), UpdatedAt: info.ModTime().UTC(), Present: true, FormatValid: cookieFileFormatValid(cookiePath, target.domains), CanCheck: target.tool != "", CanDelete: true, CanReplace: true, CheckTarget: target.checkTarget})
	}
	if len(result) == 0 {
		return nil, nil
	}
	return result, nil
}

func listNamedCookieFiles(target cookieTarget) ([]CookieEntry, error) {
	items, err := os.ReadDir(target.namedDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	entries := make([]CookieEntry, 0, len(items))
	for _, item := range items {
		if item.IsDir() || !strings.HasSuffix(item.Name(), ".cookies") {
			continue
		}
		name := strings.TrimSuffix(item.Name(), ".cookies")
		if !safeCookieName(name) {
			continue
		}
		info, err := item.Info()
		if err != nil {
			return nil, err
		}
		entries = append(entries, cookieEntryFromFileInfo(target, target.id, name, name, filepath.Join(target.namedDir, item.Name()), info, false, true))
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].ID < entries[j].ID })
	return entries, nil
}

func cookieEntryFromFileInfo(target cookieTarget, targetID, slotID, name, path string, info os.FileInfo, fallback, canDelete bool) CookieEntry {
	id := targetID
	if slotID != "" {
		id += ":" + slotID
	}
	return CookieEntry{ID: id, TargetID: targetID, SlotID: slotID, Name: name, Platform: target.platform, Label: target.label, SharedBy: append([]string(nil), target.sharedBy...), Kind: "file", FileName: filepath.Base(path), FallbackFileName: baseOrEmpty(target.fallbackPath), SizeBytes: info.Size(), UpdatedAt: info.ModTime().UTC(), Present: true, FormatValid: cookieFileFormatValid(path, target.domains), UsingFallback: fallback, CanCheck: target.tool != "", CanDelete: canDelete, CanReplace: canDelete && !fallback, CheckTarget: target.checkTarget}
}

func cookieEntryFromInfo(target cookieTarget, targetID, slotID, path string) (CookieEntry, error) {
	info, err := os.Stat(path)
	if err != nil {
		return CookieEntry{}, err
	}
	id := targetID
	if slotID != "" {
		id += ":" + slotID
	}
	name := slotID
	if name == "" {
		name = "默认"
	}
	return CookieEntry{ID: id, TargetID: targetID, SlotID: slotID, Name: name, Platform: target.platform, Label: target.label, SharedBy: append([]string(nil), target.sharedBy...), Kind: map[bool]string{true: "directory", false: "file"}[target.directory], FileName: filepath.Base(path), FallbackFileName: baseOrEmpty(target.fallbackPath), SizeBytes: info.Size(), UpdatedAt: info.ModTime().UTC(), Present: true, FormatValid: cookieFileFormatValid(path, target.domains), CanCheck: target.tool != "", CanDelete: true, CanReplace: true, CheckTarget: target.checkTarget}, nil
}

func cookieFileFormatValid(path string, domains []string) bool {
	raw, err := media.ReadBoundedFile(path, media.MaxMetadataFileBytes)
	return err == nil && validateNetscapeCookieForDomains(raw, domains) == nil
}

func validateNetscapeCookieForDomains(raw []byte, domains []string) error {
	return cookiepool.ValidateNetscapeCookieForDomains(raw, domains)
}

func cookiePathForEntry(target cookieTarget, entry CookieEntry) string {
	if entry.UsingFallback && target.fallbackPath != "" {
		return target.fallbackPath
	}
	if target.directory {
		if entry.SlotID == "" {
			return ""
		}
		return filepath.Join(target.path, entry.SlotID+".cookies")
	}
	if entry.SlotID != "" {
		return filepath.Join(target.namedDir, entry.FileName)
	}
	return target.path
}

func baseOrEmpty(path string) string {
	if strings.TrimSpace(path) == "" {
		return ""
	}
	return filepath.Base(path)
}

func writeCookieAtomically(path string, raw []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create cookie parent directory: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".cookie-upload-*.tmp")
	if err != nil {
		return fmt.Errorf("create temporary cookie: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("restrict temporary cookie: %w", err)
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write cookie: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync cookie: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close cookie: %w", err)
	}
	if err := replaceCookieFile(tmpPath, path); err != nil {
		return fmt.Errorf("replace cookie: %w", err)
	}
	return nil
}

func backupCookieFile(path string, original []byte) (string, error) {
	prefix := filepath.Base(path) + ".bak." + time.Now().UTC().Format("20060102_150405") + "_cookie_update"
	for suffix := 0; suffix < 100; suffix++ {
		name := prefix
		if suffix > 0 {
			name += fmt.Sprintf("_%02d", suffix)
		}
		backup := filepath.Join(filepath.Dir(path), name)
		file, err := os.OpenFile(backup, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if os.IsExist(err) {
			continue
		}
		if err != nil {
			return "", err
		}
		if _, err := file.Write(original); err == nil {
			err = file.Sync()
		}
		if closeErr := file.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			_ = os.Remove(backup)
			return "", err
		}
		return backup, nil
	}
	return "", fmt.Errorf("could not allocate a unique backup name")
}

func restoreCookieFile(backupPath, targetPath string) error {
	original, err := media.ReadBoundedFile(backupPath, media.MaxMetadataFileBytes)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(targetPath), ".cookie-restore-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(original); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return replaceCookieFile(tmpPath, targetPath)
}

func readLegacyCookiePaths(path string) (struct{ general, instagramDir string }, error) {
	var result struct{ general, instagramDir string }
	path = strings.TrimSpace(path)
	if path == "" {
		return result, nil
	}
	raw, err := media.ReadBoundedFile(path, media.MaxMetadataFileBytes)
	if err != nil {
		if os.IsNotExist(err) {
			return result, nil
		}
		return result, fmt.Errorf("read legacy cookie config: %w", err)
	}
	var root map[string]interface{}
	if err := yaml.Unmarshal(raw, &root); err != nil {
		return result, fmt.Errorf("parse legacy cookie config: %w", err)
	}
	// The legacy key is also used as a boolean enable flag. Only a string value
	// is a cookie path; never expose the literal "true" as a file.
	if configuredPath, ok := root["x_cookies"].(string); ok {
		result.general = strings.TrimSpace(configuredPath)
	}
	instagram := mapValue(root["instagram"])
	result.instagramDir = strings.TrimSpace(asString(instagram["cookies_dir"]))
	return result, nil
}

func samePath(left, right string) bool {
	if strings.TrimSpace(left) == "" || strings.TrimSpace(right) == "" {
		return false
	}
	return filepath.Clean(left) == filepath.Clean(right)
}
