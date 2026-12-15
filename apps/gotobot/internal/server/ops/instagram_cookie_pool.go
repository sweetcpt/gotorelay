package ops

import (
	"gotobot/internal/media"

	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	storepkg "gotobot/internal/store"
)

type instagramPoolManifest struct {
	CookieDir        string                         `json:"cookie_dir"`
	StateFile        string                         `json:"state_file"`
	ResumeGeneration int                            `json:"resume_generation"`
	Accounts         []instagramPoolManifestAccount `json:"accounts"`
	Bindings         map[string]string              `json:"bindings"`
}

type instagramPoolManifestAccount struct {
	ID               string `json:"id"`
	Cookie           string `json:"cookie"`
	ResumeGeneration int    `json:"resume_generation"`
}

type instagramPoolRuntimeState struct {
	Version     int                                  `json:"version"`
	Generation  int                                  `json:"generation"`
	Pause       string                               `json:"pause"`
	InFlight    json.RawMessage                      `json:"in_flight"`
	NextRequest float64                              `json:"next_request"`
	Accounts    map[string]instagramPoolAccountState `json:"accounts"`
}

type instagramPoolAccountState struct {
	Generation int  `json:"generation"`
	Blocked    bool `json:"blocked"`
}

func loadInstagramPoolManifest(manifestPath string) (instagramPoolManifest, error) {
	manifestPath = filepath.Clean(manifestPath)
	if !filepath.IsAbs(manifestPath) {
		return instagramPoolManifest{}, fmt.Errorf("Instagram shared-pool manifest path is invalid")
	}
	raw, err := media.ReadBoundedFile(manifestPath, media.MaxMetadataFileBytes)
	if err != nil {
		return instagramPoolManifest{}, fmt.Errorf("Instagram shared-pool manifest is unavailable")
	}
	manifest := instagramPoolManifest{Bindings: make(map[string]string)}
	if err := json.Unmarshal(raw, &manifest); err != nil || !filepath.IsAbs(manifest.CookieDir) || filepath.Clean(manifest.CookieDir) != manifest.CookieDir || !filepath.IsAbs(manifest.StateFile) || filepath.Clean(manifest.StateFile) != manifest.StateFile || manifest.ResumeGeneration < 0 {
		return instagramPoolManifest{}, fmt.Errorf("Instagram shared-pool manifest is invalid")
	}
	if len(manifest.Accounts) == 0 || manifest.Bindings == nil {
		return instagramPoolManifest{}, fmt.Errorf("Instagram shared-pool manifest is invalid")
	}
	accountIDs := make(map[string]struct{}, len(manifest.Accounts))
	cookieNames := make(map[string]struct{}, len(manifest.Accounts))
	for _, account := range manifest.Accounts {
		if !safeInstagramCookieSlotID(account.ID) || !safeInstagramPoolCookieName(account.Cookie) || account.ResumeGeneration < 0 {
			return instagramPoolManifest{}, fmt.Errorf("Instagram shared-pool manifest is invalid")
		}
		if _, exists := accountIDs[account.ID]; exists {
			return instagramPoolManifest{}, fmt.Errorf("Instagram shared-pool manifest is invalid")
		}
		if _, exists := cookieNames[account.Cookie]; exists {
			return instagramPoolManifest{}, fmt.Errorf("Instagram shared-pool manifest is invalid")
		}
		accountIDs[account.ID] = struct{}{}
		cookieNames[account.Cookie] = struct{}{}
	}
	for source, account := range manifest.Bindings {
		if strings.TrimSpace(source) == "" {
			return instagramPoolManifest{}, fmt.Errorf("Instagram shared-pool manifest is invalid")
		}
		if _, exists := accountIDs[account]; !exists {
			return instagramPoolManifest{}, fmt.Errorf("Instagram shared-pool manifest is invalid")
		}
	}
	info, err := os.Lstat(manifest.CookieDir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return instagramPoolManifest{}, fmt.Errorf("Instagram shared-pool cookie directory is unsafe")
	}
	if samePath(manifest.StateFile, manifestPath) || pathWithin(manifest.CookieDir, manifest.StateFile) {
		return instagramPoolManifest{}, fmt.Errorf("Instagram shared-pool state path is unsafe")
	}
	return manifest, nil
}

func (m *CookieManager) readInstagramPoolManifest(target cookieTarget) (instagramPoolManifest, error) {
	if !m.instagramPoolActive || strings.TrimSpace(m.instagramPoolManifest) == "" {
		return instagramPoolManifest{}, fmt.Errorf("Instagram shared-pool manifest is unavailable")
	}
	manifest, err := loadInstagramPoolManifest(m.instagramPoolManifest)
	if err != nil {
		return instagramPoolManifest{}, err
	}
	if !samePath(manifest.CookieDir, target.path) {
		return instagramPoolManifest{}, fmt.Errorf("Instagram shared-pool paths do not match the configured account directory")
	}
	return manifest, nil
}

func (m *CookieManager) listInstagramPoolEntriesLocked(target cookieTarget) ([]CookieEntry, error) {
	if strings.TrimSpace(m.instagramPoolManifest) == "" {
		return nil, nil
	}
	manifest, err := m.readInstagramPoolManifest(target)
	if err != nil {
		return nil, err
	}
	poolState, stateErr := m.readInstagramPoolRuntimeState(manifest)
	entries := make([]CookieEntry, 0, len(manifest.Accounts))
	for _, account := range manifest.Accounts {
		path := filepath.Join(manifest.CookieDir, account.Cookie)
		info, statErr := os.Lstat(path)
		present := statErr == nil && info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0
		entry := CookieEntry{
			ID:             cookieEntryID("instagram", account.ID),
			TargetID:       "instagram",
			SlotID:         account.ID,
			Name:           account.ID,
			Platform:       "instagram",
			Label:          "Instagram · " + account.ID,
			Kind:           "pool",
			FileName:       account.Cookie,
			Present:        present,
			CanCheck:       false,
			CanDelete:      false,
			CanReplace:     present,
			PoolManaged:    true,
			PoolGeneration: account.ResumeGeneration,
			PoolStatus:     instagramPoolStatus(poolState, stateErr, manifest.ResumeGeneration, account),
			CheckTarget:    "https://www.instagram.com/",
		}
		for sourceID, boundAccount := range manifest.Bindings {
			if boundAccount == account.ID {
				entry.PoolBindings = append(entry.PoolBindings, sourceID)
			}
		}
		sort.Strings(entry.PoolBindings)
		if present {
			entry.SizeBytes = info.Size()
			entry.UpdatedAt = info.ModTime().UTC()
			entry.FormatValid = cookieFileFormatValid(path, target.domains)
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

func (m *CookieManager) cookiePathForEntry(target cookieTarget, entry CookieEntry) (string, error) {
	if !target.poolManaged {
		if target.directory && !safeInstagramCookieSlotID(entry.SlotID) {
			return "", fmt.Errorf("cookie slot is required")
		}
		if entry.SlotID == "" && !target.directory {
			return effectiveCookiePath(target), nil
		}
		if entry.FileName == "" && entry.SlotID != "" && !target.directory {
			entry.FileName = entry.SlotID + ".cookies"
		}
		return cookiePathForEntry(target, entry), nil
	}
	if !safeInstagramCookieSlotID(entry.SlotID) {
		return "", fmt.Errorf("cookie slot is required")
	}
	manifest, err := m.readInstagramPoolManifest(target)
	if err != nil {
		return "", err
	}
	account, ok := findInstagramPoolAccount(manifest, entry.SlotID)
	if !ok {
		return "", fmt.Errorf("Instagram shared-pool account is not configured")
	}
	if entry.FileName != "" && entry.FileName != account.Cookie {
		return "", fmt.Errorf("Instagram shared-pool account changed; refresh the list")
	}
	return filepath.Join(manifest.CookieDir, account.Cookie), nil
}

func (m *CookieManager) replaceInstagramPoolCookie(accountID string, raw []byte) (string, error) {
	target := m.targets["instagram"]
	path, err := m.cookiePathForEntry(target, CookieEntry{SlotID: accountID})
	if err != nil {
		return "", err
	}
	if !target.poolManaged || m.instagramPoolPython == "" || m.instagramPoolScript == "" {
		return "", fmt.Errorf("Instagram shared-pool replacement is unavailable")
	}
	inputRunner, ok := m.runner.(CookieInputCommandRunner)
	if !ok {
		return "", fmt.Errorf("Instagram shared-pool replacement is unavailable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	exitCode, stdout, _, runErr := inputRunner.RunInput(ctx, m.instagramPoolPython, raw, m.instagramPoolScript, "--cookie-admin", "replace", m.instagramPoolManifest, accountID, filepath.Base(path))
	if runErr != nil || exitCode != 0 {
		return "", fmt.Errorf("Instagram Cookie replacement was rejected or could not be completed")
	}
	var response struct {
		BackupFileName string `json:"backup_file_name"`
	}
	if json.Unmarshal([]byte(stdout), &response) != nil || !safeInstagramPoolBackupName(filepath.Base(path), response.BackupFileName) {
		return "", fmt.Errorf("Instagram Cookie replacement result is invalid")
	}
	return response.BackupFileName, nil
}

func (m *CookieManager) rollbackInstagramPoolCookie(accountID, backupName string) error {
	target := m.targets["instagram"]
	path, err := m.cookiePathForEntry(target, CookieEntry{SlotID: accountID})
	if err != nil {
		return err
	}
	if !target.poolManaged || m.instagramPoolPython == "" || m.instagramPoolScript == "" || !safeInstagramPoolBackupName(filepath.Base(path), backupName) {
		return fmt.Errorf("Instagram shared-pool rollback is unavailable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	exitCode, _, _, runErr := m.runner.Run(ctx, m.instagramPoolPython, m.instagramPoolScript, "--cookie-admin", "rollback", m.instagramPoolManifest, accountID, filepath.Base(path), backupName)
	if runErr != nil || exitCode != 0 {
		return fmt.Errorf("Instagram Cookie rollback could not be completed")
	}
	return nil
}

func (m *CookieManager) checkInstagramPoolLogin(ctx context.Context, accountID string) (string, string) {
	target := m.targets["instagram"]
	path, err := m.cookiePathForEntry(target, CookieEntry{SlotID: accountID})
	if err != nil || !target.poolManaged || m.instagramPoolPython == "" || m.instagramPoolScript == "" {
		return "unknown", cookieLoginMessage("unknown")
	}
	manifest, err := m.readInstagramPoolManifest(target)
	if err != nil {
		return "unknown", cookieLoginMessage("unknown")
	}
	state, stateErr := m.readInstagramPoolRuntimeState(manifest)
	if stateErr != nil {
		return "unknown", cookieLoginMessage("unknown")
	}
	status := instagramPoolStatus(state, nil, manifest.ResumeGeneration, instagramPoolManifestAccount{ID: accountID, ResumeGeneration: findInstagramPoolAccountGeneration(manifest, accountID)})
	switch status {
	case "paused", "in_flight", "generation_review", "blocked", "resume_pending":
		return "pool_paused", cookieLoginMessage("pool_paused")
	case "cooling":
		return "pool_busy", cookieLoginMessage("pool_busy")
	case "ready":
	default:
		return "unknown", cookieLoginMessage("unknown")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	exitCode, stdout, _, runErr := m.runner.Run(ctx, m.instagramPoolPython, m.instagramPoolScript, "--cookie-admin", "check-cookie", m.instagramPoolManifest, accountID, filepath.Base(path))
	if runErr != nil || exitCode != 0 {
		return "unknown", cookieLoginMessage("unknown")
	}
	var response struct {
		Status string `json:"status"`
	}
	if json.Unmarshal([]byte(stdout), &response) != nil {
		return "unknown", cookieLoginMessage("unknown")
	}
	switch response.Status {
	case "valid", "invalid", "missing_fields", "challenge_required", "rate_limited", "unknown", "pool_paused", "pool_busy":
		return response.Status, cookieLoginMessage(response.Status)
	default:
		return "unknown", cookieLoginMessage("unknown")
	}
}

func findInstagramPoolAccount(manifest instagramPoolManifest, accountID string) (instagramPoolManifestAccount, bool) {
	for _, account := range manifest.Accounts {
		if account.ID == accountID {
			return account, true
		}
	}
	return instagramPoolManifestAccount{}, false
}

func readInstagramPoolRuntimeState(path string) (instagramPoolRuntimeState, error) {
	state := instagramPoolRuntimeState{Version: 1, Accounts: map[string]instagramPoolAccountState{}}
	raw, err := media.ReadBoundedFile(path, media.MaxMetadataFileBytes)
	if err != nil {
		if os.IsNotExist(err) {
			return state, nil
		}
		return state, err
	}
	if json.Unmarshal(raw, &state) != nil || state.Version != 1 || state.Generation < 0 {
		return instagramPoolRuntimeState{}, fmt.Errorf("invalid Instagram pool state")
	}
	if state.Accounts == nil {
		state.Accounts = map[string]instagramPoolAccountState{}
	}
	return state, nil
}

func (m *CookieManager) readInstagramPoolRuntimeState(manifest instagramPoolManifest) (instagramPoolRuntimeState, error) {
	if m.instagramPoolStore == nil {
		return readInstagramPoolRuntimeState(manifest.StateFile)
	}
	state := instagramPoolRuntimeState{Version: 1, Accounts: map[string]instagramPoolAccountState{}, Generation: manifest.ResumeGeneration}
	ctx := context.Background()
	session, err := m.instagramPoolStore.GetPlatformSession(ctx, "instagram_shared")
	if err != nil {
		if !errors.Is(err, storepkg.ErrPlatformSessionNotFound) {
			return instagramPoolRuntimeState{}, err
		}
	} else {
		state.Generation = int(session.Generation)
		if session.Status == "paused" {
			state.Pause = session.PauseReason
			if state.Pause == "" {
				state.Pause = "interrupted"
			}
		}
	}
	runtimeState, err := m.instagramPoolStore.GetPlatformSessionRuntime(ctx, "instagram_shared")
	if err != nil {
		return instagramPoolRuntimeState{}, err
	}
	if runtimeState.Interrupted || runtimeState.Token != "" {
		state.InFlight = json.RawMessage(`{}`)
	}
	state.NextRequest = float64(runtimeState.NextRequestAt) / float64(time.Second)
	for _, account := range manifest.Accounts {
		saved, err := m.instagramPoolStore.GetPlatformAccount(ctx, "instagram_shared", account.ID)
		if err != nil {
			if errors.Is(err, storepkg.ErrPlatformSessionNotFound) {
				state.Accounts[account.ID] = instagramPoolAccountState{Generation: account.ResumeGeneration}
				continue
			}
			return instagramPoolRuntimeState{}, err
		}
		state.Accounts[account.ID] = instagramPoolAccountState{Generation: int(saved.Generation), Blocked: saved.Status != "active"}
	}
	return state, nil
}

func findInstagramPoolAccountGeneration(manifest instagramPoolManifest, accountID string) int {
	for _, account := range manifest.Accounts {
		if account.ID == accountID {
			return account.ResumeGeneration
		}
	}
	return -1
}

func instagramPoolStatus(state instagramPoolRuntimeState, stateErr error, manifestGeneration int, account instagramPoolManifestAccount) string {
	if stateErr != nil {
		return "unknown"
	}
	if state.Generation != manifestGeneration {
		return "generation_review"
	}
	if state.Pause != "" {
		return "paused"
	}
	if len(state.InFlight) > 0 && string(state.InFlight) != "null" {
		return "in_flight"
	}
	if state.NextRequest > float64(time.Now().Unix()) {
		return "cooling"
	}
	if saved, ok := state.Accounts[account.ID]; ok {
		if saved.Generation > account.ResumeGeneration {
			return "generation_review"
		}
		if saved.Blocked && account.ResumeGeneration <= saved.Generation {
			return "blocked"
		}
		if account.ResumeGeneration > saved.Generation {
			return "resume_pending"
		}
	}
	return "ready"
}

func safeInstagramPoolCookieName(name string) bool {
	return filepath.Base(name) == name && strings.HasSuffix(name, ".cookies") && len(name) > len(".cookies") && !strings.ContainsAny(name, "\\/")
}

func safeInstagramPoolBackupName(cookieName, backupName string) bool {
	return backupName != "" && filepath.Base(backupName) == backupName && strings.HasPrefix(backupName, cookieName+".bak.") && strings.Contains(backupName, "_cookie_update")
}

func pathWithin(directory, path string) bool {
	directory = filepath.Clean(directory)
	path = filepath.Clean(path)
	relative, err := filepath.Rel(directory, path)
	if err != nil || relative == "." || relative == ".." || strings.HasPrefix(relative, ".."+string(os.PathSeparator)) {
		return relative == "."
	}
	return true
}
