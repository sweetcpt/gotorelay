package ops

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"gotobot/internal/scheduler/tasks"
)

const P3ConfigSchemaVersion = 1

type P3AccountStatus string

const (
	P3AccountUnconfigured P3AccountStatus = "unconfigured"
	P3AccountWaiting      P3AccountStatus = "waiting"
	P3AccountActive       P3AccountStatus = "active"
	P3AccountExpired      P3AccountStatus = "expired"
	P3AccountDisabled     P3AccountStatus = "disabled"
)

type P3Account struct {
	ID          string          `json:"id"`
	DisplayName string          `json:"display_name"`
	Enabled     bool            `json:"enabled"`
	Status      P3AccountStatus `json:"status"`
	QRSessionID string          `json:"qr_session_id,omitempty"`
	QRExpiresAt time.Time       `json:"qr_expires_at,omitempty"`
	UpdatedAt   time.Time       `json:"updated_at"`
	Cookie      string          `json:"-"`
}

type P3RouteConfig struct {
	Mode             string   `json:"mode,omitempty"`
	TitleTemplate    string   `json:"title_template,omitempty"`
	Tags             []string `json:"tags,omitempty"`
	Partition        int      `json:"partition,omitempty"`
	Description      string   `json:"description,omitempty"`
	SourceURL        string   `json:"source_url,omitempty"`
	Copyright        int      `json:"copyright,omitempty"`
	BilibiliAccounts []string `json:"bilibili_accounts,omitempty"`
	TelegramRequired bool     `json:"telegram_required,omitempty"`
	BilibiliEnabled  bool     `json:"bilibili_enabled,omitempty"`
}

type P3ConfigSnapshot struct {
	SchemaVersion int                      `json:"schema_version"`
	Accounts      map[string]P3Account     `json:"accounts"`
	Global        P3RouteConfig            `json:"global"`
	Groups        map[string]P3RouteConfig `json:"groups"`
	Rooms         map[string]P3RouteConfig `json:"rooms"`
}

type P3ConfigStore struct {
	path string
	mu   sync.RWMutex
	data P3ConfigSnapshot
}

func NewP3ConfigStore(path string) (*P3ConfigStore, error) {
	store := &P3ConfigStore{path: strings.TrimSpace(path), data: P3ConfigSnapshot{SchemaVersion: P3ConfigSchemaVersion, Accounts: map[string]P3Account{}, Groups: map[string]P3RouteConfig{}, Rooms: map[string]P3RouteConfig{}}}
	if err := loadJSON(store.path, &store.data); err != nil {
		return nil, err
	}
	store.normalize()
	return store, nil
}

func (s *P3ConfigStore) Accounts() []P3Account {
	s.mu.RLock()
	defer s.mu.RUnlock()
	result := make([]P3Account, 0, len(s.data.Accounts))
	for _, account := range s.data.Accounts {
		account.Cookie = ""
		result = append(result, account)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result
}

func (s *P3ConfigStore) UpsertAccount(account P3Account) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	account.ID = strings.TrimSpace(account.ID)
	account.DisplayName = strings.TrimSpace(account.DisplayName)
	if account.ID == "" || account.DisplayName == "" {
		return fmt.Errorf("account id and display name are required")
	}
	if account.Status == "" {
		account.Status = P3AccountUnconfigured
	}
	account.UpdatedAt = time.Now().UTC()
	account.Cookie = ""
	s.data.Accounts[account.ID] = account
	return s.saveLocked()
}

func (s *P3ConfigStore) SetAccountStatus(id string, enabled bool, status P3AccountStatus) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	account, found := s.data.Accounts[strings.TrimSpace(id)]
	if !found {
		return fmt.Errorf("account %q not found", id)
	}
	account.Enabled = enabled
	if status != "" {
		account.Status = status
	}
	account.UpdatedAt = time.Now().UTC()
	s.data.Accounts[account.ID] = account
	return s.saveLocked()
}

func (s *P3ConfigStore) BeginQR(id string, now time.Time) (P3Account, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	account, found := s.data.Accounts[strings.TrimSpace(id)]
	if !found {
		return P3Account{}, fmt.Errorf("account %q not found", id)
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	account.Status = P3AccountWaiting
	account.QRSessionID = "simulated-" + account.ID + "-" + fmt.Sprint(now.Unix())
	account.QRExpiresAt = now.Add(5 * time.Minute)
	account.UpdatedAt = now
	s.data.Accounts[account.ID] = account
	if err := s.saveLocked(); err != nil {
		return P3Account{}, err
	}
	return account, nil
}

func (s *P3ConfigStore) ExpireQR(now time.Time) []string {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var expired []string
	for id, account := range s.data.Accounts {
		if account.Status == P3AccountWaiting && !account.QRExpiresAt.After(now) {
			account.Status = P3AccountExpired
			account.UpdatedAt = now
			s.data.Accounts[id] = account
			expired = append(expired, id)
		}
	}
	if len(expired) > 0 {
		_ = s.saveLocked()
	}
	sort.Strings(expired)
	return expired
}

func (s *P3ConfigStore) SetGlobal(config P3RouteConfig) error {
	return s.setLevel("global", "", config)
}
func (s *P3ConfigStore) SetGroup(id string, config P3RouteConfig) error {
	return s.setLevel("group", id, config)
}
func (s *P3ConfigStore) SetRoom(id string, config P3RouteConfig) error {
	return s.setLevel("room", id, config)
}

func (s *P3ConfigStore) Effective(group, room string) (P3RouteConfig, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	result := cloneRouteConfig(s.data.Global)
	if groupConfig, ok := s.data.Groups[strings.TrimSpace(group)]; ok {
		result = mergeRouteConfig(result, groupConfig)
	}
	if roomConfig, ok := s.data.Rooms[strings.TrimSpace(room)]; ok {
		result = mergeRouteConfig(result, roomConfig)
	}
	return result, nil
}

func (s *P3ConfigStore) RouteSnapshot(group, room string) tasks.RouteSnapshot {
	config, _ := s.Effective(group, room)
	s.mu.RLock()
	defer s.mu.RUnlock()
	accounts := config.BilibiliAccounts
	if accounts == nil {
		accounts = []string{"default"}
	}
	mode := tasks.RouteSerial
	if config.Mode == string(tasks.RouteParallel) {
		mode = tasks.RouteParallel
	}
	specs := []tasks.DeliverySpec{{ID: "telegram:main", Platform: tasks.PlatformTelegram, AccountID: "main", Required: true, Configured: true}}
	for _, id := range accounts {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		account, ok := s.data.Accounts[id]
		configured := ok && account.Enabled && account.Status == P3AccountActive
		specs = append(specs, tasks.DeliverySpec{ID: "bilibili:" + id, Platform: tasks.PlatformBilibili, AccountID: id, DependsOn: []string{"telegram:main"}, Configured: configured})
	}
	specs = append(specs,
		tasks.DeliverySpec{ID: "acfun:disabled", Platform: tasks.PlatformAcfun, AccountID: "default", Configured: false},
		tasks.DeliverySpec{ID: "openlist:disabled", Platform: tasks.PlatformOpenList, AccountID: "default", Configured: false},
	)
	return tasks.RouteSnapshot{Version: tasks.P3SchemaVersion, Mode: mode, Deliveries: specs, TitleTemplate: config.TitleTemplate, Tags: append([]string(nil), config.Tags...), Partition: config.Partition, Description: config.Description, SourceURL: config.SourceURL, Copyright: config.Copyright}
}

func (s *P3ConfigStore) Snapshot() P3ConfigSnapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	copy := s.data
	copy.Accounts = map[string]P3Account{}
	for id, account := range s.data.Accounts {
		account.Cookie = ""
		copy.Accounts[id] = account
	}
	return copy
}

func (s *P3ConfigStore) setLevel(level, id string, config P3RouteConfig) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	config = cloneRouteConfig(config)
	switch level {
	case "global":
		s.data.Global = config
	case "group":
		if strings.TrimSpace(id) == "" {
			return fmt.Errorf("group id is required")
		}
		s.data.Groups[strings.TrimSpace(id)] = config
	case "room":
		if strings.TrimSpace(id) == "" {
			return fmt.Errorf("room id is required")
		}
		s.data.Rooms[strings.TrimSpace(id)] = config
	}
	return s.saveLocked()
}

func (s *P3ConfigStore) saveLocked() error {
	s.data.SchemaVersion = P3ConfigSchemaVersion
	return saveJSON(s.path, s.data)
}

func (s *P3ConfigStore) normalize() {
	if s.data.SchemaVersion == 0 {
		s.data.SchemaVersion = P3ConfigSchemaVersion
	}
	if s.data.Accounts == nil {
		s.data.Accounts = map[string]P3Account{}
	}
	if s.data.Groups == nil {
		s.data.Groups = map[string]P3RouteConfig{}
	}
	if s.data.Rooms == nil {
		s.data.Rooms = map[string]P3RouteConfig{}
	}
	for id, account := range s.data.Accounts {
		account.Cookie = ""
		s.data.Accounts[id] = account
	}
}

func cloneRouteConfig(config P3RouteConfig) P3RouteConfig {
	config.Tags = append([]string(nil), config.Tags...)
	config.BilibiliAccounts = append([]string(nil), config.BilibiliAccounts...)
	return config
}

func mergeRouteConfig(base, override P3RouteConfig) P3RouteConfig {
	if override.Mode != "" {
		base.Mode = override.Mode
	}
	if override.TitleTemplate != "" {
		base.TitleTemplate = override.TitleTemplate
	}
	if override.Tags != nil {
		base.Tags = append([]string(nil), override.Tags...)
	}
	if override.Partition != 0 {
		base.Partition = override.Partition
	}
	if override.Description != "" {
		base.Description = override.Description
	}
	if override.SourceURL != "" {
		base.SourceURL = override.SourceURL
	}
	if override.Copyright != 0 {
		base.Copyright = override.Copyright
	}
	if override.BilibiliAccounts != nil {
		base.BilibiliAccounts = append([]string(nil), override.BilibiliAccounts...)
	}
	if override.TelegramRequired {
		base.TelegramRequired = true
	}
	if override.BilibiliEnabled {
		base.BilibiliEnabled = true
	}
	return base
}
