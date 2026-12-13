package ops

import (
	"gotobot/internal/media"

	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

// XAccountInput is the writable DTO shared by X, Instagram, and YouTube
// monitor credential accounts.
type XAccountInput struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
	Enabled     bool   `json:"enabled"`
	CookieRef   string `json:"cookie_ref"`
}

// SourcesXRequest updates one platform block. Enabled is a pointer so older
// clients that do not send the field preserve the current platform switch.
type SourcesXRequest struct {
	Enabled          *bool           `json:"enabled,omitempty"`
	FetchLimit       int             `json:"fetch_limit"`
	CooldownMinutes  int             `json:"cooldown_minutes"`
	Accounts         []XAccountInput `json:"accounts"`
	PreserveAccounts bool            `json:"preserve_accounts,omitempty"`
}

type XAccount struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
	Enabled     bool   `json:"enabled"`
	CookieRef   string `json:"cookie_ref"`
}

type SourcesXConfig struct {
	Enabled           bool       `json:"enabled"`
	Accounts          []XAccount `json:"accounts"`
	FetchLimit        int        `json:"fetch_limit"`
	CooldownMinutes   int        `json:"cooldown_minutes"`
	LegacyCookie      string     `json:"legacy_cookie,omitempty"`
	UsingLegacyCookie bool       `json:"using_legacy_cookie"`
	UpdatedAt         time.Time  `json:"updated_at"`
}

const (
	defaultFetchLimit      = 8
	defaultCooldownMinutes = 60
)

type SourcesXStore struct {
	path        string
	mu          *sync.Mutex
	platformKey string
}

func NewSourcesXStore(path string) (*SourcesXStore, error) {
	return NewSourcesStoreForPlatform(path, "x")
}

func NewSourcesStoreForPlatform(path, platformKey string) (*SourcesXStore, error) {
	clean := filepath.Clean(path)
	if clean == "." || clean == "" {
		return nil, fmt.Errorf("sources config path is required")
	}
	platformKey = strings.ToLower(strings.TrimSpace(platformKey))
	if platformKey == "" {
		platformKey = "x"
	}
	if platformKey != "x" && platformKey != "instagram" && platformKey != "youtube" {
		return nil, fmt.Errorf("unsupported source platform %q", platformKey)
	}
	return &SourcesXStore{path: clean, mu: monitorConfigLock(clean), platformKey: platformKey}, nil
}

func (s *SourcesXStore) Read() (SourcesXConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	root, info, err := s.readRawLocked()
	if err != nil {
		return SourcesXConfig{}, err
	}
	return s.configFromRoot(root, info.ModTime().UTC()), nil
}

// SetEnabled changes only the platform-level switch and preserves all account,
// cookie, target, and unrelated YAML fields.
func (s *SourcesXStore) SetEnabled(enabled bool) (SourcesXConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	root, info, err := s.readRawLocked()
	if err != nil {
		return SourcesXConfig{}, err
	}
	platform := mapValue(root[s.platformKey])
	platform["enabled"] = enabled
	root[s.platformKey] = platform
	if err := s.writeRawLocked(root, info); err != nil {
		return SourcesXConfig{}, err
	}
	return s.configFromRoot(root, time.Now().UTC()), nil
}

func (s *SourcesXStore) Update(req SourcesXRequest) (SourcesXConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	root, info, err := s.readRawLocked()
	if err != nil {
		return SourcesXConfig{}, err
	}

	if !req.PreserveAccounts {
		for _, account := range req.Accounts {
			id := strings.TrimSpace(account.ID)
			if id == "" {
				return SourcesXConfig{}, fmt.Errorf("%s account id is empty", s.platformKey)
			}
			if strings.TrimSpace(account.CookieRef) == "" {
				return SourcesXConfig{}, fmt.Errorf("%s account %q missing cookie_ref", s.platformKey, id)
			}
			if _, err := os.Stat(account.CookieRef); err != nil {
				return SourcesXConfig{}, fmt.Errorf("%s account %q cookie file not found: %v", s.platformKey, id, err)
			}
		}
	}
	if req.FetchLimit <= 0 {
		req.FetchLimit = defaultFetchLimit
	}
	if req.CooldownMinutes <= 0 {
		req.CooldownMinutes = defaultCooldownMinutes
	}

	platform := mapValue(root[s.platformKey])
	if req.Enabled != nil {
		platform["enabled"] = *req.Enabled
	} else if _, exists := platform["enabled"]; !exists {
		platform["enabled"] = true
	}
	platform["cooldown_minutes"] = req.CooldownMinutes
	if !req.PreserveAccounts {
		if len(req.Accounts) == 0 {
			delete(platform, "accounts")
		} else {
			accounts := make([]interface{}, 0, len(req.Accounts))
			for _, account := range req.Accounts {
				accounts = append(accounts, map[string]interface{}{
					"id":           strings.TrimSpace(account.ID),
					"display_name": strings.TrimSpace(account.DisplayName),
					"enabled":      account.Enabled,
					"cookie_ref":   strings.TrimSpace(account.CookieRef),
				})
			}
			platform["accounts"] = accounts
		}
	}
	root[s.platformKey] = platform
	root[s.platformKey+"_fetch_limit"] = req.FetchLimit
	if !req.PreserveAccounts && s.platformKey == "x" && len(req.Accounts) > 0 {
		delete(root, "x_cookies")
	}

	if err := s.writeRawLocked(root, info); err != nil {
		return SourcesXConfig{}, err
	}
	return s.configFromRoot(root, time.Now().UTC()), nil
}

func (s *SourcesXStore) configFromRoot(root map[string]interface{}, updatedAt time.Time) SourcesXConfig {
	platform := mapValue(root[s.platformKey])
	cfg := SourcesXConfig{
		Enabled:         boolDefault(platform["enabled"], true),
		FetchLimit:      defaultFetchLimit,
		CooldownMinutes: defaultCooldownMinutes,
		UpdatedAt:       updatedAt,
	}
	if value, ok := asPositiveInt(root[s.platformKey+"_fetch_limit"]); ok {
		cfg.FetchLimit = value
	}
	if value, ok := asPositiveInt(platform["cooldown_minutes"]); ok {
		cfg.CooldownMinutes = value
	}
	if rawAccounts, ok := platform["accounts"].([]interface{}); ok {
		for _, item := range rawAccounts {
			accountMap, ok := item.(map[string]interface{})
			if !ok {
				continue
			}
			account := XAccount{
				ID:          strings.TrimSpace(asString(accountMap["id"])),
				DisplayName: strings.TrimSpace(asString(accountMap["display_name"])),
				Enabled:     boolDefault(accountMap["enabled"], true),
				CookieRef:   strings.TrimSpace(asString(accountMap["cookie_ref"])),
			}
			if account.ID != "" {
				cfg.Accounts = append(cfg.Accounts, account)
			}
		}
	}
	if s.platformKey == "x" {
		cfg.LegacyCookie = strings.TrimSpace(asString(root["x_cookies"]))
		cfg.UsingLegacyCookie = cfg.LegacyCookie != "" && len(cfg.Accounts) == 0
	}
	return cfg
}

func (s *SourcesXStore) readRawLocked() (map[string]interface{}, os.FileInfo, error) {
	data, err := media.ReadBoundedFile(s.path, media.MaxMetadataFileBytes)
	if err != nil {
		return nil, nil, err
	}
	info, err := os.Stat(s.path)
	if err != nil {
		return nil, nil, err
	}
	var root map[string]interface{}
	if err := yaml.Unmarshal(data, &root); err != nil {
		return nil, nil, err
	}
	if root == nil {
		root = map[string]interface{}{}
	}
	return root, info, nil
}

func (s *SourcesXStore) writeRawLocked(root map[string]interface{}, info os.FileInfo) error {
	out, err := yaml.Marshal(root)
	if err != nil {
		return fmt.Errorf("marshal yaml: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".idol-config-*.tmp")
	if err != nil {
		return fmt.Errorf("temp file: %w", err)
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(info.Mode().Perm()); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(out); err != nil {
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
	return os.Rename(name, s.path)
}

func boolDefault(value interface{}, fallback bool) bool {
	if typed, ok := value.(bool); ok {
		return typed
	}
	return fallback
}

func mapValue(value interface{}) map[string]interface{} {
	if typed, ok := value.(map[string]interface{}); ok && typed != nil {
		return typed
	}
	return map[string]interface{}{}
}

func asPositiveInt(value interface{}) (int, bool) {
	switch typed := value.(type) {
	case int:
		return typed, typed > 0
	case int64:
		return int(typed), typed > 0
	case float64:
		integer := int(typed)
		return integer, integer > 0 && float64(integer) == typed
	default:
		return 0, false
	}
}

func asString(v interface{}) string {
	switch typed := v.(type) {
	case string:
		return typed
	case nil:
		return ""
	default:
		return fmt.Sprintf("%v", typed)
	}
}

// One lock per monitor YAML, shared with People and platform configuration.
var monitorConfigLocks sync.Map

func monitorConfigLock(path string) *sync.Mutex {
	absolute, err := filepath.Abs(path)
	if err == nil {
		path = absolute
	}
	v, _ := monitorConfigLocks.LoadOrStore(path, &sync.Mutex{})
	return v.(*sync.Mutex)
}
