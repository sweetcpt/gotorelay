// Package ops persists account metadata, notification targets, platform gates
// and delivery rules. Credentials remain outside this JSON store and are
// referenced only by opaque internal names.
package ops

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"gotobot/internal/delivery"
	"gotobot/internal/scheduler/tasks"
	"gotobot/internal/security/credentials"
	storepkg "gotobot/internal/store"
)

const accountStoreSchemaVersion = 4

const (
	initialDownloadCooldown = 15 * time.Minute
	maximumDownloadCooldown = 6 * time.Hour
	maximumFailureRecords   = 200
	maximumCookieJSONBytes  = 1024 * 1024
)

// AccountPlatform is the stable machine identifier shared by UI, API and runtime routing.
type AccountPlatform string

const (
	PlatformTelegram   AccountPlatform = "telegram"
	PlatformX          AccountPlatform = "x"
	PlatformInstagram  AccountPlatform = "instagram"
	PlatformBilibili   AccountPlatform = "bilibili"
	PlatformAcfun      AccountPlatform = "acfun"
	PlatformOpenList   AccountPlatform = "openlist"
	PlatformYouTube    AccountPlatform = "youtube"
	PlatformShowroom   AccountPlatform = "showroom"
	PlatformStreamlink AccountPlatform = "streamlink"
	PlatformMELink     AccountPlatform = "melink"
	PlatformJOYLink    AccountPlatform = "joylink"
	PlatformTikTok     AccountPlatform = "tiktok"
	PlatformTikTokLive AccountPlatform = "tiktoklive"
)

// AccountPurpose declares whether a credential may be used for download, upload or both.
type AccountPurpose string

const (
	AccountPurposeDownload AccountPurpose = "download"
	AccountPurposeUpload   AccountPurpose = "upload"
	AccountPurposeBoth     AccountPurpose = "both"
)

// AccountStatus is the runtime eligibility state used during account selection.
type AccountStatus string

const (
	AccountReady       AccountStatus = "ready"
	AccountUnavailable AccountStatus = "unavailable"
	AccountCoolingDown AccountStatus = "cooling_down"
	AccountDisabled    AccountStatus = "disabled"
	AccountNeedsLogin  AccountStatus = "needs_login"
	AccountFailed      AccountStatus = "failed"
)

// Account is the API-safe representation of one platform account. CredentialRef
// is deliberately never serialized or returned by any store read method.
type Account struct {
	ID                string          `json:"id"`
	Platform          AccountPlatform `json:"platform"`
	DisplayName       string          `json:"display_name"`
	Purpose           AccountPurpose  `json:"purpose"`
	Enabled           bool            `json:"enabled"`
	Status            AccountStatus   `json:"status"`
	LastFailure       string          `json:"last_failure,omitempty"`
	CooldownUntil     time.Time       `json:"cooldown_until,omitempty"`
	UpdatedAt         time.Time       `json:"updated_at"`
	CredentialPresent bool            `json:"credential_present"`
	CredentialRef     string          `json:"-"`
}

// TargetVerification records whether a Telegram destination passed a real verification call.
type TargetVerification string

const (
	TargetPending  TargetVerification = "pending_verification"
	TargetVerified TargetVerification = "verified"
	TargetFailed   TargetVerification = "failed"
)

// TelegramTarget is a user-visible notification destination. Rules reference
// targets by stable ID rather than by mutable display name or chat label.
type TelegramTarget struct {
	ID           string             `json:"id"`
	Platform     AccountPlatform    `json:"platform,omitempty"`
	ChatID       int64              `json:"chat_id"`
	DisplayName  string             `json:"display_name"`
	Enabled      bool               `json:"enabled"`
	Verification TargetVerification `json:"verification"`
	VerifiedAt   time.Time          `json:"verified_at,omitempty"`
	LastFailure  string             `json:"last_failure,omitempty"`
	AdminAlert   bool               `json:"admin_alert"`
	UpdatedAt    time.Time          `json:"updated_at"`
}

// IntegrationSetting is the persisted runtime gate for one platform. Missing
// entries default to enabled so existing installations preserve behaviour.
type IntegrationSetting struct {
	Platform  AccountPlatform `json:"platform"`
	Enabled   bool            `json:"enabled"`
	UpdatedAt time.Time       `json:"updated_at"`
}

// NotificationRule binds event types to verified Telegram targets by stable ID.
type NotificationRule struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Enabled    bool      `json:"enabled"`
	EventTypes []string  `json:"event_types"`
	TargetIDs  []string  `json:"target_ids"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// RoomDeliveryRule is the unified source-to-destination policy. Despite the
// compatibility name, RoomKey may identify a Showroom room, Streamlink target,
// X account, Instagram account or YouTube channel.
type RoomDeliveryRule struct {
	// RoomKey remains the compatibility name used by existing Showroom callers.
	// For every source platform it stores the stable source account / room ID.
	RoomKey           string          `json:"room_key"`
	SourcePlatform    AccountPlatform `json:"source_platform,omitempty"`
	PersonID          string          `json:"person_id,omitempty"`
	SourceDisplayName string          `json:"source_display_name,omitempty"`
	TelegramEnabled   bool            `json:"telegram_enabled"`
	TelegramTargetIDs []string        `json:"telegram_target_ids"`
	BilibiliEnabled   bool            `json:"bilibili_enabled"`
	BilibiliAccountID string          `json:"bilibili_account_id,omitempty"`
	BilibiliSeasonID  string          `json:"bilibili_season_id,omitempty"`
	BilibiliPartition int             `json:"bilibili_partition,omitempty"`
	BilibiliCopyright int             `json:"bilibili_copyright,omitempty"`
	BilibiliDTime     int             `json:"bilibili_dtime,omitempty"`
	BilibiliLine      string          `json:"bilibili_line,omitempty"`
	BilibiliSubmit    string          `json:"bilibili_submit,omitempty"`
	BilibiliDynamic   string          `json:"bilibili_dynamic,omitempty"`
	BilibiliNoReprint bool            `json:"bilibili_no_reprint,omitempty"`
	AcfunEnabled      bool            `json:"acfun_enabled"`
	AcfunAccountID    string          `json:"acfun_account_id,omitempty"`
	OpenListEnabled   bool            `json:"openlist_enabled,omitempty"`
	OpenListTargetIDs []string        `json:"openlist_target_ids,omitempty"`
	OpenListRemoteDir string          `json:"openlist_remote_dir,omitempty"`
	TitleTemplate     string          `json:"title_template,omitempty"`
	Description       string          `json:"description,omitempty"`
	Tags              []string        `json:"tags,omitempty"`
	Version           int             `json:"version"`
	UpdatedAt         time.Time       `json:"updated_at"`
}

type storedAccount struct {
	ID            string          `json:"id"`
	Platform      AccountPlatform `json:"platform"`
	DisplayName   string          `json:"display_name"`
	Purpose       AccountPurpose  `json:"purpose"`
	Enabled       bool            `json:"enabled"`
	Status        AccountStatus   `json:"status"`
	LastFailure   string          `json:"last_failure,omitempty"`
	CooldownUntil time.Time       `json:"cooldown_until,omitempty"`
	UpdatedAt     time.Time       `json:"updated_at"`
	CredentialRef string          `json:"credential_ref,omitempty"`
	FailureStreak int             `json:"failure_streak,omitempty"`
}

// DeliveryFailure contains only identifiers and a bounded safe error code. It
// deliberately omits task artifacts, media names, paths, raw responses, and
// credential material.
type DeliveryFailure struct {
	ID                 string          `json:"id"`
	RoomKey            string          `json:"room_key"`
	Platform           AccountPlatform `json:"platform"`
	AccountID          string          `json:"account_id"`
	AccountDisplayName string          `json:"account_display_name"`
	Stage              string          `json:"stage"`
	ErrorCode          string          `json:"error_code"`
	NotificationStatus string          `json:"notification_status"`
	OccurredAt         time.Time       `json:"occurred_at"`
	Current            bool            `json:"current,omitempty"`
	ResolvedAt         time.Time       `json:"resolved_at,omitempty"`
}

// OpenListTarget configures an OpenList storage destination without exposing
// credentials in API responses.
type OpenListTarget struct {
	ID             string    `json:"id"`
	DisplayName    string    `json:"display_name"`
	BaseURL        string    `json:"base_url"`
	PublicBaseURL  string    `json:"public_base_url,omitempty"`
	MountPath      string    `json:"mount_path"`
	AccountID      string    `json:"account_id,omitempty"`
	VerifyMode     string    `json:"verify_mode,omitempty"`
	MaxConcurrency int       `json:"max_concurrency,omitempty"`
	Enabled        bool      `json:"enabled"`
	UpdatedAt      time.Time `json:"updated_at"`
}

type accountStoreFile struct {
	SchemaVersion     int                           `json:"schema_version"`
	Accounts          map[string]storedAccount      `json:"accounts"`
	TelegramTargets   map[string]TelegramTarget     `json:"telegram_targets"`
	OpenListTargets   map[string]OpenListTarget     `json:"openlist_targets,omitempty"`
	RoomRules         map[string]RoomDeliveryRule   `json:"room_rules"`
	NotificationRules map[string]NotificationRule   `json:"notification_rules,omitempty"`
	Integrations      map[string]IntegrationSetting `json:"integrations,omitempty"`
	Failures          []DeliveryFailure             `json:"failures"`
}

// AccountStore owns only account metadata and delivery rules. CredentialRef is
// an opaque internal reference; callers must use a future credential resolver
// rather than treating this store as a credential vault.
type AccountStore struct {
	path          string
	credentialDir string
	database      *storepkg.Store
	mu            sync.RWMutex
	data          accountStoreFile
}

// NewAccountStore opens the metadata store and places imported credentials in
// a sibling restricted directory.
func NewAccountStore(path string) (*AccountStore, error) {
	return NewAccountStoreWithCredentials(path, "")
}

// NewAccountStoreWithCredentials opens the store with an explicit credential
// directory. The directory contents are never returned by API read methods.
func NewAccountStoreWithCredentials(path, credentialDir string) (*AccountStore, error) {
	store := &AccountStore{path: strings.TrimSpace(path), credentialDir: strings.TrimSpace(credentialDir), data: accountStoreFile{SchemaVersion: accountStoreSchemaVersion, Accounts: map[string]storedAccount{}, TelegramTargets: map[string]TelegramTarget{}, OpenListTargets: map[string]OpenListTarget{}, RoomRules: map[string]RoomDeliveryRule{}, NotificationRules: map[string]NotificationRule{}, Integrations: map[string]IntegrationSetting{}, Failures: []DeliveryFailure{}}}
	if store.credentialDir != "" {
		if err := ensureCredentialDir(store.credentialDir); err != nil {
			return nil, err
		}
	}
	if err := loadJSON(store.path, &store.data); err != nil {
		return nil, err
	}
	store.normalize()
	return store, nil
}

// NewSQLiteAccountStore makes the normalized SQLite tables authoritative for
// account metadata, notification targets, routing rules and failure history.
// Credential material remains in the separately permissioned credential dir.
func NewSQLiteAccountStore(database *storepkg.Store, credentialDir string) (*AccountStore, error) {
	if database == nil {
		return nil, fmt.Errorf("SQLite account database is required")
	}
	result := &AccountStore{database: database, credentialDir: strings.TrimSpace(credentialDir), data: accountStoreFile{SchemaVersion: accountStoreSchemaVersion, Accounts: map[string]storedAccount{}, TelegramTargets: map[string]TelegramTarget{}, OpenListTargets: map[string]OpenListTarget{}, RoomRules: map[string]RoomDeliveryRule{}, NotificationRules: map[string]NotificationRule{}, Integrations: map[string]IntegrationSetting{}, Failures: []DeliveryFailure{}}}
	if result.credentialDir != "" {
		if err := ensureCredentialDir(result.credentialDir); err != nil {
			return nil, err
		}
	}
	state, err := database.LoadOpsAccountState()
	if err != nil {
		return nil, fmt.Errorf("load SQLite account state: %w", err)
	}
	result.data = accountFileFromSQLiteState(state)
	result.normalize()
	if state.SchemaVersion == 0 {
		if err := result.saveLocked(); err != nil {
			return nil, fmt.Errorf("initialize SQLite account state: %w", err)
		}
	}
	return result, nil
}

// CredentialReference returns an opaque internal reference for runtime use.
// Public Account values continue to expose only CredentialPresent.
func (s *AccountStore) CredentialReference(id string) (string, bool) {
	if s == nil {
		return "", false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	stored, found := s.data.Accounts[strings.TrimSpace(id)]
	if !found || strings.TrimSpace(stored.CredentialRef) == "" {
		return "", false
	}
	return stored.CredentialRef, true
}

// SetCredentialReference changes only the reference, never secret material.
// The referenced value is resolved lazily at upload/download time.
func (s *AccountStore) SetCredentialReference(id, raw string) (Account, error) {
	if _, err := credentials.Parse(raw); err != nil {
		return Account{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	id = strings.TrimSpace(id)
	stored, found := s.data.Accounts[id]
	if !found {
		return Account{}, fmt.Errorf("account %q not found", id)
	}
	previous := stored
	stored.CredentialRef = strings.TrimSpace(raw)
	stored.UpdatedAt = time.Now().UTC()
	s.data.Accounts[id] = stored
	if err := s.saveLocked(); err != nil {
		s.data.Accounts[id] = previous
		return Account{}, err
	}
	return safeAccount(stored), nil
}

func (s *AccountStore) Accounts() []Account {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Account, 0, len(s.data.Accounts))
	for _, stored := range s.data.Accounts {
		out = append(out, safeAccount(stored))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].DisplayName == out[j].DisplayName {
			return out[i].ID < out[j].ID
		}
		return out[i].DisplayName < out[j].DisplayName
	})
	return out
}

func (s *AccountStore) UpsertAccount(account Account) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.upsertAccountLocked(account)
}

func (s *AccountStore) upsertAccountLocked(account Account) error {
	account.ID = strings.TrimSpace(account.ID)
	account.DisplayName = strings.TrimSpace(account.DisplayName)
	account.CredentialRef = strings.TrimSpace(account.CredentialRef)
	if account.Purpose == "" {
		account.Purpose = AccountPurposeBoth
	}
	if account.Status == "" {
		account.Status = AccountUnavailable
	}
	if err := validateAccount(account); err != nil {
		return err
	}
	previous, exists := s.data.Accounts[account.ID]
	if account.CredentialRef == "" && exists {
		account.CredentialRef = previous.CredentialRef
	}
	account.LastFailure = safeFailure(account.LastFailure)
	account.UpdatedAt = time.Now().UTC()
	updated := storedAccountFrom(account)
	if exists {
		updated.FailureStreak = previous.FailureStreak
	}
	s.data.Accounts[account.ID] = updated
	if err := s.saveLocked(); err != nil {
		if exists {
			s.data.Accounts[account.ID] = previous
		} else {
			delete(s.data.Accounts, account.ID)
		}
		return err
	}
	return nil
}

// ImportCookieJSON accepts only a JSON document, stores it in the restricted
// credential directory, and persists an opaque reference rather than content
// or a filesystem path in account metadata.
func (s *AccountStore) ImportCookieJSON(id string, raw []byte) (Account, error) {
	if len(raw) == 0 || len(raw) > maximumCookieJSONBytes || !json.Valid(raw) {
		return Account{}, fmt.Errorf("cookie JSON is invalid")
	}
	id = strings.TrimSpace(id)
	if !safeCredentialID(id) {
		return Account{}, fmt.Errorf("account id cannot be used for credential import")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.credentialDir == "" {
		return Account{}, fmt.Errorf("credential import is not configured")
	}
	stored, found := s.data.Accounts[id]
	if !found {
		return Account{}, fmt.Errorf("account %q not found", id)
	}
	if stored.Platform == PlatformTelegram {
		return Account{}, fmt.Errorf("Telegram accounts do not accept cookie JSON")
	}
	if stored.Platform == PlatformBilibili {
		if err := validateBiliupLoginJSON(raw); err != nil {
			return Account{}, err
		}
	}
	if err := ensureCredentialDir(s.credentialDir); err != nil {
		return Account{}, err
	}
	credentialPath := filepath.Join(s.credentialDir, id+".cookie.json")
	if err := writeRestrictedCredential(credentialPath, raw); err != nil {
		return Account{}, err
	}
	previous := stored
	stored.CredentialRef = "cookie:" + id
	stored.UpdatedAt = time.Now().UTC()
	s.data.Accounts[id] = stored
	if err := s.saveLocked(); err != nil {
		s.data.Accounts[id] = previous
		return Account{}, err
	}
	return safeAccount(stored), nil
}

// biliup-cli reads Bilibili credentials as its native LoginInfo structure.
// Browser Cookie JSON can be stored as a list but cannot authenticate upload
// or readback, so reject it before replacing an existing account credential.
func validateBiliupLoginJSON(raw []byte) error {
	var login struct {
		CookieInfo json.RawMessage `json:"cookie_info"`
		SSO        []string        `json:"sso"`
		TokenInfo  *struct {
			AccessToken  string  `json:"access_token"`
			ExpiresIn    *uint64 `json:"expires_in"`
			MID          *uint64 `json:"mid"`
			RefreshToken *string `json:"refresh_token"`
		} `json:"token_info"`
	}
	if err := json.Unmarshal(raw, &login); err != nil || login.TokenInfo == nil ||
		strings.TrimSpace(login.TokenInfo.AccessToken) == "" || login.TokenInfo.ExpiresIn == nil ||
		login.TokenInfo.MID == nil || login.TokenInfo.RefreshToken == nil ||
		len(login.CookieInfo) == 0 || string(login.CookieInfo) == "null" || login.SSO == nil {
		return fmt.Errorf("Bilibili account import requires native biliup LoginInfo JSON; browser Cookie JSON is not supported")
	}
	return nil
}

// TelegramTargets returns a sorted snapshot detached from the mutable store.
func (s *AccountStore) TelegramTargets() []TelegramTarget {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]TelegramTarget, 0, len(s.data.TelegramTargets))
	for _, target := range s.data.TelegramTargets {
		out = append(out, target)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].DisplayName == out[j].DisplayName {
			return out[i].ID < out[j].ID
		}
		return out[i].DisplayName < out[j].DisplayName
	})
	return out
}

// TelegramTarget returns one detached target snapshot for explicit operations
// such as a confirmed historical replay.
func (s *AccountStore) TelegramTarget(id string) (TelegramTarget, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	target, found := s.data.TelegramTargets[strings.TrimSpace(id)]
	return target, found
}

// UpsertTelegramTarget validates and saves a destination. Editing identity
// fields does not implicitly mark an unverified target as verified.
func (s *AccountStore) UpsertTelegramTarget(target TelegramTarget) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	target.ID = strings.TrimSpace(target.ID)
	target.DisplayName = strings.TrimSpace(target.DisplayName)
	if target.Platform == "" {
		target.Platform = PlatformTelegram
	}
	previous, exists := s.data.TelegramTargets[target.ID]
	if exists {
		if previous.ChatID == target.ChatID {
			if target.Verification == "" {
				target.Verification = previous.Verification
			}
			if target.VerifiedAt.IsZero() {
				target.VerifiedAt = previous.VerifiedAt
			}
			if target.LastFailure == "" {
				target.LastFailure = previous.LastFailure
			}
		} else {
			target.Enabled = false
			target.Verification = TargetPending
			target.VerifiedAt = time.Time{}
			target.LastFailure = ""
		}
	}
	if target.Verification == "" {
		target.Verification = TargetPending
	}
	if target.Enabled && target.Verification != TargetVerified {
		// Preserve compatibility with older callers that submitted enabled=true
		// before verification, but never persist an unverified target as active.
		target.Enabled = false
	}
	if err := validateTelegramTarget(target); err != nil {
		return err
	}
	target.LastFailure = safeFailure(target.LastFailure)
	target.UpdatedAt = time.Now().UTC()
	s.data.TelegramTargets[target.ID] = target
	if err := s.saveLocked(); err != nil {
		if exists {
			s.data.TelegramTargets[target.ID] = previous
		} else {
			delete(s.data.TelegramTargets, target.ID)
		}
		return err
	}
	return nil
}

// MarkTelegramTargetVerified is called only after a verification sender has
// confirmed that its no-media message was accepted for this chat target.
func (s *AccountStore) MarkTelegramTargetVerified(id string, now time.Time) (TelegramTarget, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	id = strings.TrimSpace(id)
	target, found := s.data.TelegramTargets[id]
	if !found {
		return TelegramTarget{}, fmt.Errorf("Telegram target %q not found", id)
	}
	previous := target
	target.Enabled = true
	target.Verification = TargetVerified
	target.VerifiedAt = now.UTC()
	target.LastFailure = ""
	target.UpdatedAt = now.UTC()
	s.data.TelegramTargets[id] = target
	if err := s.saveLocked(); err != nil {
		s.data.TelegramTargets[id] = previous
		return TelegramTarget{}, err
	}
	return target, nil
}

// MarkTelegramTargetFailed persists a failed no-media verification. A failed
// destination cannot remain enabled merely because an earlier check succeeded.
func (s *AccountStore) MarkTelegramTargetFailed(id string, now time.Time) (TelegramTarget, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	id = strings.TrimSpace(id)
	target, found := s.data.TelegramTargets[id]
	if !found {
		return TelegramTarget{}, fmt.Errorf("Telegram target %q not found", id)
	}
	previous := target
	target.Enabled = false
	target.Verification = TargetFailed
	target.VerifiedAt = time.Time{}
	target.LastFailure = "telegram_verification_failed"
	target.UpdatedAt = now.UTC()
	s.data.TelegramTargets[id] = target
	if err := s.saveLocked(); err != nil {
		s.data.TelegramTargets[id] = previous
		return TelegramTarget{}, err
	}
	return target, nil
}

func (s *AccountStore) SetTelegramTargetEnabled(id string, enabled bool) (TelegramTarget, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.setTelegramTargetEnabledLocked(id, enabled)
}

func (s *AccountStore) setTelegramTargetEnabledLocked(id string, enabled bool) (TelegramTarget, error) {
	id = strings.TrimSpace(id)
	target, found := s.data.TelegramTargets[id]
	if !found {
		return TelegramTarget{}, fmt.Errorf("Telegram target %q not found", id)
	}
	if enabled && target.Verification != TargetVerified {
		return TelegramTarget{}, fmt.Errorf("Telegram target %q is not verified", id)
	}
	previous := target
	target.Enabled = enabled
	target.UpdatedAt = time.Now().UTC()
	s.data.TelegramTargets[id] = target
	if err := s.saveLocked(); err != nil {
		s.data.TelegramTargets[id] = previous
		return TelegramTarget{}, err
	}
	return target, nil
}

func (s *AccountStore) DeleteTelegramTarget(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	id = strings.TrimSpace(id)
	target, found := s.data.TelegramTargets[id]
	if !found {
		return fmt.Errorf("Telegram target %q not found", id)
	}
	for _, rule := range s.data.RoomRules {
		for _, targetID := range rule.TelegramTargetIDs {
			if targetID == id {
				return fmt.Errorf("Telegram target %q is used by room rule %q", id, rule.RoomKey)
			}
		}
	}
	for _, rule := range s.data.NotificationRules {
		for _, targetID := range rule.TargetIDs {
			if targetID == id {
				return fmt.Errorf("Telegram target %q is used by notification rule %q", id, rule.ID)
			}
		}
	}
	delete(s.data.TelegramTargets, id)
	if err := s.saveLocked(); err != nil {
		s.data.TelegramTargets[id] = target
		return err
	}
	return nil
}

func (s *AccountStore) NotificationRules() []NotificationRule {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]NotificationRule, 0, len(s.data.NotificationRules))
	for _, rule := range s.data.NotificationRules {
		out = append(out, cloneNotificationRule(rule))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name == out[j].Name {
			return out[i].ID < out[j].ID
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func (s *AccountStore) UpsertNotificationRule(rule NotificationRule) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.upsertNotificationRuleLocked(rule)
}

func (s *AccountStore) upsertNotificationRuleLocked(rule NotificationRule) error {
	rule.ID = strings.TrimSpace(rule.ID)
	rule.Name = strings.TrimSpace(rule.Name)
	rule.EventTypes = uniqueIDs(rule.EventTypes)
	rule.TargetIDs = uniqueIDs(rule.TargetIDs)
	if !safeEntityID(rule.ID) || rule.Name == "" {
		return fmt.Errorf("notification rule id and name are required")
	}
	if len(rule.EventTypes) == 0 {
		return fmt.Errorf("notification rule requires at least one event type")
	}
	if len(rule.TargetIDs) == 0 {
		return fmt.Errorf("notification rule requires at least one target")
	}
	for _, eventType := range rule.EventTypes {
		if !safeNotificationEvent(eventType) {
			return fmt.Errorf("unsupported notification event type %q", eventType)
		}
	}
	for _, targetID := range rule.TargetIDs {
		if _, found := s.data.TelegramTargets[targetID]; !found {
			return fmt.Errorf("notification target %q not found", targetID)
		}
	}
	rule.UpdatedAt = time.Now().UTC()
	previous, exists := s.data.NotificationRules[rule.ID]
	s.data.NotificationRules[rule.ID] = cloneNotificationRule(rule)
	if err := s.saveLocked(); err != nil {
		if exists {
			s.data.NotificationRules[rule.ID] = previous
		} else {
			delete(s.data.NotificationRules, rule.ID)
		}
		return err
	}
	return nil
}

func (s *AccountStore) DeleteNotificationRule(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	id = strings.TrimSpace(id)
	rule, found := s.data.NotificationRules[id]
	if !found {
		return fmt.Errorf("notification rule %q not found", id)
	}
	delete(s.data.NotificationRules, id)
	if err := s.saveLocked(); err != nil {
		s.data.NotificationRules[id] = rule
		return err
	}
	return nil
}

// NotificationTargets is the runtime read path. It resolves only enabled rules,
// an enabled Telegram integration, and enabled verified targets.
// NotificationTargets resolves enabled rules into enabled, verified Telegram
// destinations for one runtime event type. This is the dispatcher-facing API.
func (s *AccountStore) NotificationTargets(eventType string) []TelegramTarget {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if !s.platformEnabledLocked(PlatformTelegram) {
		return nil
	}
	eventType = strings.TrimSpace(eventType)
	seen := map[string]struct{}{}
	out := []TelegramTarget{}
	for _, rule := range s.data.NotificationRules {
		if !rule.Enabled || !containsString(rule.EventTypes, eventType) {
			continue
		}
		for _, targetID := range rule.TargetIDs {
			target, found := s.data.TelegramTargets[targetID]
			if !found || !target.Enabled || target.Verification != TargetVerified {
				continue
			}
			if _, exists := seen[target.ID]; exists {
				continue
			}
			seen[target.ID] = struct{}{}
			out = append(out, target)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// ManagementAlertTargets returns the existing verified Telegram targets
// marked for administrator alerts. Cookie health events use this same group
// instead of creating a separate destination or requiring a new rule.
func (s *AccountStore) ManagementAlertTargets() []TelegramTarget {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if !s.platformEnabledLocked(PlatformTelegram) {
		return nil
	}
	out := []TelegramTarget{}
	for _, target := range s.data.TelegramTargets {
		if !target.AdminAlert || !target.Enabled || target.Verification != TargetVerified {
			continue
		}
		out = append(out, target)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (s *AccountStore) OpenListTargets() []OpenListTarget {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]OpenListTarget, 0, len(s.data.OpenListTargets))
	for _, target := range s.data.OpenListTargets {
		out = append(out, target)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (s *AccountStore) UpsertOpenListTarget(target OpenListTarget) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	target.ID = strings.TrimSpace(target.ID)
	target.DisplayName = strings.TrimSpace(target.DisplayName)
	target.BaseURL = strings.TrimRight(strings.TrimSpace(target.BaseURL), "/")
	target.PublicBaseURL = strings.TrimRight(strings.TrimSpace(target.PublicBaseURL), "/")
	target.MountPath = strings.TrimSpace(target.MountPath)
	target.AccountID = strings.TrimSpace(target.AccountID)
	target.VerifyMode = strings.TrimSpace(target.VerifyMode)
	if target.ID == "" || target.BaseURL == "" {
		return fmt.Errorf("openlist target id and base_url are required")
	}
	if target.DisplayName == "" {
		target.DisplayName = target.ID
	}
	if target.MountPath == "" {
		target.MountPath = "/"
	}
	if target.AccountID == "" {
		target.AccountID = target.ID
	}
	if target.VerifyMode == "" {
		target.VerifyMode = "auto"
	}
	target.UpdatedAt = time.Now().UTC()
	prev, had := s.data.OpenListTargets[target.ID]
	s.data.OpenListTargets[target.ID] = target
	if err := s.saveLocked(); err != nil {
		if had {
			s.data.OpenListTargets[target.ID] = prev
		} else {
			delete(s.data.OpenListTargets, target.ID)
		}
		return err
	}
	return nil
}

func (s *AccountStore) DeleteOpenListTarget(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	id = strings.TrimSpace(id)
	prev, exists := s.data.OpenListTargets[id]
	if !exists {
		return fmt.Errorf("openlist target %q not found", id)
	}
	delete(s.data.OpenListTargets, id)
	if err := s.saveLocked(); err != nil {
		s.data.OpenListTargets[id] = prev
		return err
	}
	return nil
}

func (s *AccountStore) SetOpenListTargetEnabled(id string, enabled bool) (OpenListTarget, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id = strings.TrimSpace(id)
	target, exists := s.data.OpenListTargets[id]
	if !exists {
		return OpenListTarget{}, fmt.Errorf("openlist target %q not found", id)
	}
	previous := target
	target.Enabled = enabled
	target.UpdatedAt = time.Now().UTC()
	s.data.OpenListTargets[id] = target
	if err := s.saveLocked(); err != nil {
		s.data.OpenListTargets[id] = previous
		return OpenListTarget{}, err
	}
	return target, nil
}

func (s *AccountStore) IntegrationSettings() []IntegrationSetting {
	s.mu.RLock()
	defer s.mu.RUnlock()
	platforms := []AccountPlatform{PlatformTelegram, PlatformX, PlatformInstagram, PlatformYouTube, PlatformShowroom, PlatformStreamlink, PlatformMELink, PlatformJOYLink, PlatformTikTok, PlatformTikTokLive, PlatformBilibili, PlatformAcfun, PlatformOpenList}
	out := make([]IntegrationSetting, 0, len(platforms))
	for _, platform := range platforms {
		setting, found := s.data.Integrations[string(platform)]
		if !found {
			setting = IntegrationSetting{Platform: platform, Enabled: true}
		}
		out = append(out, setting)
	}
	return out
}

// PlatformEnabled returns the persisted runtime gate. Missing entries are
// treated as enabled to preserve behavior during upgrades from older schemas.
func (s *AccountStore) PlatformEnabled(platform AccountPlatform) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.platformEnabledLocked(platform)
}

func (s *AccountStore) platformEnabledLocked(platform AccountPlatform) bool {
	setting, found := s.data.Integrations[string(platform)]
	if !found {
		return true
	}
	return setting.Enabled
}

// ApplyIntegrationGates filters a frozen delivery plan through the persisted
// platform switches. This is used for legacy P3 fallback routes as well as new
// routes so a disabled platform cannot remain scheduled by an older config.
// ApplyIntegrationGates removes destinations whose platform is disabled. It is
// applied to both new panel rules and legacy P3 route snapshots.
func (s *AccountStore) ApplyIntegrationGates(route tasks.RouteSnapshot) tasks.RouteSnapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	kept := make([]tasks.DeliverySpec, 0, len(route.Deliveries))
	keptIDs := make(map[string]struct{}, len(route.Deliveries))
	for _, delivery := range route.Deliveries {
		platform := AccountPlatform(delivery.Platform)
		if validPlatform(platform) && !s.platformEnabledLocked(platform) {
			continue
		}
		delivery.DependsOn = append([]string(nil), delivery.DependsOn...)
		kept = append(kept, delivery)
		keptIDs[delivery.ID] = struct{}{}
	}
	for index := range kept {
		dependencies := kept[index].DependsOn[:0]
		for _, dependency := range kept[index].DependsOn {
			if _, exists := keptIDs[dependency]; exists {
				dependencies = append(dependencies, dependency)
			}
		}
		kept[index].DependsOn = dependencies
	}
	route.Deliveries = kept
	return route
}

func (s *AccountStore) SetPlatformEnabled(platform AccountPlatform, enabled bool) (IntegrationSetting, error) {
	if !validPlatform(platform) {
		return IntegrationSetting{}, fmt.Errorf("unsupported integration platform %q", platform)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.setPlatformEnabledLocked(platform, enabled)
}

func (s *AccountStore) setPlatformEnabledLocked(platform AccountPlatform, enabled bool) (IntegrationSetting, error) {
	previous, exists := s.data.Integrations[string(platform)]
	setting := IntegrationSetting{Platform: platform, Enabled: enabled, UpdatedAt: time.Now().UTC()}
	s.data.Integrations[string(platform)] = setting
	if err := s.saveLocked(); err != nil {
		if exists {
			s.data.Integrations[string(platform)] = previous
		} else {
			delete(s.data.Integrations, string(platform))
		}
		return IntegrationSetting{}, err
	}
	return setting, nil
}

func (s *AccountStore) RoomRules() []RoomDeliveryRule {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]RoomDeliveryRule, 0, len(s.data.RoomRules))
	for _, rule := range s.data.RoomRules {
		out = append(out, cloneRoomRule(rule))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].SourcePlatform == out[j].SourcePlatform {
			return out[i].RoomKey < out[j].RoomKey
		}
		return out[i].SourcePlatform < out[j].SourcePlatform
	})
	return out
}

func normalizeDeliverySourcePlatform(platform AccountPlatform) AccountPlatform {
	if platform == "" {
		return PlatformShowroom
	}
	return AccountPlatform(strings.ToLower(strings.TrimSpace(string(platform))))
}

func deliveryRuleStorageKey(platform AccountPlatform, sourceAccountID string) string {
	platform = normalizeDeliverySourcePlatform(platform)
	sourceAccountID = strings.TrimSpace(sourceAccountID)
	if platform == PlatformShowroom {
		return sourceAccountID
	}
	return string(platform) + ":" + strings.ToLower(sourceAccountID)
}

// DeliveryRule returns one rule by source platform and stable source account ID.
func (s *AccountStore) DeliveryRule(platform AccountPlatform, sourceAccountID string) (RoomDeliveryRule, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	platform = normalizeDeliverySourcePlatform(platform)
	sourceAccountID = strings.TrimSpace(sourceAccountID)
	key := deliveryRuleStorageKey(platform, sourceAccountID)
	if rule, found := s.data.RoomRules[key]; found {
		return cloneRoomRule(rule), true
	}
	for _, rule := range s.data.RoomRules {
		if normalizeDeliverySourcePlatform(rule.SourcePlatform) == platform && strings.EqualFold(rule.RoomKey, sourceAccountID) {
			return cloneRoomRule(rule), true
		}
	}
	return RoomDeliveryRule{}, false
}

// RoomRule looks a rule up by room key. The match is case-insensitive on
// purpose: rules are stored with the key exactly as the operator picked it
// (ROOM_DEMO_18) while routing normalises the source account to lower case,
// so an exact-only lookup silently never matched.
func (s *AccountStore) RoomRule(roomKey string) (RoomDeliveryRule, bool) {
	return s.DeliveryRule(PlatformShowroom, roomKey)
}

// RoomRouteSnapshot freezes the enabled unified room rule into the existing
// P3 delivery schema. The caller stores this snapshot with a recording, so
// later edits cannot redirect an already accepted media task.
func (s *AccountStore) RoomRouteSnapshot(roomKey string) (tasks.RouteSnapshot, bool) {
	return s.DeliveryRouteSnapshot(PlatformShowroom, roomKey)
}

// DeliveryRouteSnapshot freezes a source-specific delivery rule into the P3
// route schema. The naming fields are consumed by the upload runtime, while
// platform gates still remove disabled destinations.
// DeliveryRouteSnapshot freezes one persisted delivery rule into the immutable
// route consumed by workers, after platform gates and account validation.
func (s *AccountStore) DeliveryRouteSnapshot(sourcePlatform AccountPlatform, sourceAccountID string) (tasks.RouteSnapshot, bool) {
	return s.deliveryRouteSnapshotWithPriority(sourcePlatform, sourceAccountID, nil)
}

func (s *AccountStore) deliveryRouteSnapshotWithPriority(sourcePlatform AccountPlatform, sourceAccountID string, priority []tasks.Platform) (tasks.RouteSnapshot, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	sourcePlatform = normalizeDeliverySourcePlatform(sourcePlatform)
	if validPlatform(sourcePlatform) && !s.platformEnabledLocked(sourcePlatform) {
		return tasks.RouteSnapshot{}, false
	}
	sourceAccountID = strings.TrimSpace(sourceAccountID)
	key := deliveryRuleStorageKey(sourcePlatform, sourceAccountID)
	rule, found := s.data.RoomRules[key]
	if !found {
		for _, candidate := range s.data.RoomRules {
			if normalizeDeliverySourcePlatform(candidate.SourcePlatform) == sourcePlatform && strings.EqualFold(candidate.RoomKey, sourceAccountID) {
				rule, found = candidate, true
				break
			}
		}
	}
	if !found {
		return tasks.RouteSnapshot{}, false
	}
	route := tasks.RouteSnapshot{
		Version:           tasks.P3SchemaVersion,
		Mode:              tasks.RouteSerial,
		Deliveries:        []tasks.DeliverySpec{},
		TitleTemplate:     rule.TitleTemplate,
		Partition:         rule.BilibiliPartition,
		Copyright:         rule.BilibiliCopyright,
		BilibiliDTime:     rule.BilibiliDTime,
		BilibiliLine:      rule.BilibiliLine,
		BilibiliSubmit:    rule.BilibiliSubmit,
		BilibiliDynamic:   rule.BilibiliDynamic,
		BilibiliNoReprint: rule.BilibiliNoReprint,
		Description:       rule.Description,
		Tags:              append([]string(nil), rule.Tags...),
		PersonID:          rule.PersonID,
		SourceDisplayName: rule.SourceDisplayName,
	}
	telegramIDs := make([]string, 0, len(rule.TelegramTargetIDs))
	if rule.TelegramEnabled && s.platformEnabledLocked(PlatformTelegram) {
		for _, targetID := range rule.TelegramTargetIDs {
			target, exists := s.data.TelegramTargets[targetID]
			if !exists || !target.Enabled || target.Verification != TargetVerified {
				continue
			}
			deliveryID := "telegram:" + target.ID
			route.Deliveries = append(route.Deliveries, tasks.DeliverySpec{ID: deliveryID, Platform: tasks.PlatformTelegram, AccountID: target.ID, Required: true, Configured: true})
			telegramIDs = append(telegramIDs, deliveryID)
		}
	}
	telegramRank := slices.Index(priority, tasks.PlatformTelegram)
	telegramDependency := func(platform tasks.Platform) []string {
		rank := slices.Index(priority, platform)
		// The original Telegram-first rule is a default for newly planned Go
		// tasks. An explicit posting priority can override that default.
		if rank >= 0 && (telegramRank < 0 || rank < telegramRank) {
			return nil
		}
		return append([]string(nil), telegramIDs...)
	}
	if rule.BilibiliEnabled && s.platformEnabledLocked(PlatformBilibili) {
		if account, exists := s.data.Accounts[rule.BilibiliAccountID]; exists && account.Platform == PlatformBilibili && account.Enabled && account.Status == AccountReady && accountAllowsUpload(account.Purpose) {
			route.Deliveries = append(route.Deliveries, tasks.DeliverySpec{ID: "bilibili:" + account.ID, Platform: tasks.PlatformBilibili, AccountID: account.ID, DependsOn: telegramDependency(tasks.PlatformBilibili), Configured: true, SeasonID: strings.TrimSpace(rule.BilibiliSeasonID)})
		}
	}
	if rule.AcfunEnabled && s.platformEnabledLocked(PlatformAcfun) {
		if account, exists := s.data.Accounts[rule.AcfunAccountID]; exists && account.Platform == PlatformAcfun && account.Enabled && account.Status == AccountReady && accountAllowsUpload(account.Purpose) {
			route.Deliveries = append(route.Deliveries, tasks.DeliverySpec{ID: "acfun:" + account.ID, Platform: tasks.PlatformAcfun, AccountID: account.ID, DependsOn: telegramDependency(tasks.PlatformAcfun), Configured: true})
		}
	}
	if rule.OpenListEnabled && s.platformEnabledLocked(PlatformOpenList) {
		for _, targetID := range rule.OpenListTargetIDs {
			target, exists := s.data.OpenListTargets[targetID]
			if !exists || !target.Enabled {
				continue
			}
			route.Deliveries = append(route.Deliveries, tasks.DeliverySpec{
				ID:         "openlist:" + target.ID,
				Platform:   tasks.PlatformOpenList,
				AccountID:  target.ID,
				DependsOn:  telegramDependency(tasks.PlatformOpenList),
				Configured: true,
				RemoteDir:  strings.TrimSpace(rule.OpenListRemoteDir),
			})
		}
	}
	return route, true
}

// UpsertRoomRule validates stable source IDs and destination accounts before
// persisting a multi-platform delivery rule.
func (s *AccountStore) UpsertRoomRule(rule RoomDeliveryRule) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.upsertRoomRuleLocked(rule)
}

func (s *AccountStore) upsertRoomRuleLocked(rule RoomDeliveryRule) error {
	rule.RoomKey = strings.TrimSpace(rule.RoomKey)
	rule.SourcePlatform = normalizeDeliverySourcePlatform(rule.SourcePlatform)
	rule.PersonID = strings.TrimSpace(rule.PersonID)
	rule.SourceDisplayName = strings.TrimSpace(rule.SourceDisplayName)
	rule.TelegramTargetIDs = uniqueIDs(rule.TelegramTargetIDs)
	rule.BilibiliAccountID = strings.TrimSpace(rule.BilibiliAccountID)
	rule.BilibiliSeasonID = strings.TrimSpace(rule.BilibiliSeasonID)
	rule.BilibiliLine = strings.ToLower(strings.TrimSpace(rule.BilibiliLine))
	rule.BilibiliSubmit = strings.ToLower(strings.TrimSpace(rule.BilibiliSubmit))
	rule.BilibiliDynamic = strings.TrimSpace(rule.BilibiliDynamic)
	rule.AcfunAccountID = strings.TrimSpace(rule.AcfunAccountID)
	rule.OpenListTargetIDs = uniqueIDs(rule.OpenListTargetIDs)
	rule.OpenListRemoteDir = strings.TrimSpace(rule.OpenListRemoteDir)
	rule.TitleTemplate = strings.TrimSpace(rule.TitleTemplate)
	rule.Description = strings.TrimSpace(rule.Description)
	rule.Tags = uniqueTrimmed(rule.Tags)
	if err := s.validateRoomRuleLocked(rule); err != nil {
		return err
	}
	key := deliveryRuleStorageKey(rule.SourcePlatform, rule.RoomKey)
	previous, exists := s.data.RoomRules[key]
	if exists {
		rule.Version = previous.Version + 1
	} else {
		rule.Version = 1
	}
	rule.UpdatedAt = time.Now().UTC()
	s.data.RoomRules[key] = cloneRoomRule(rule)
	if err := s.saveLocked(); err != nil {
		if exists {
			s.data.RoomRules[key] = previous
		} else {
			delete(s.data.RoomRules, key)
		}
		return err
	}
	return nil
}

func (s *AccountStore) DeleteRoomRule(platform AccountPlatform, sourceAccountID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := deliveryRuleStorageKey(platform, sourceAccountID)
	previous, exists := s.data.RoomRules[key]
	if !exists {
		return fmt.Errorf("delivery rule %q not found", key)
	}
	delete(s.data.RoomRules, key)
	if err := s.saveLocked(); err != nil {
		s.data.RoomRules[key] = previous
		return err
	}
	return nil
}

// SelectDownloadAccount returns an API-safe candidate. A cooling account
// becomes eligible only after its recorded cooldown has elapsed.
// SelectDownloadAccount returns only an enabled, ready credential for an
// enabled platform and excludes accounts still in cooldown.
func (s *AccountStore) SelectDownloadAccount(platform AccountPlatform, now time.Time) (Account, bool) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if !s.platformEnabledLocked(platform) {
		return Account{}, false
	}
	var candidates []Account
	for _, stored := range s.data.Accounts {
		account := safeAccount(stored)
		if account.Platform != platform || !account.Enabled || !accountAllowsDownload(account.Purpose) {
			continue
		}
		if account.Status != AccountReady && !(account.Status == AccountCoolingDown && !account.CooldownUntil.After(now)) {
			continue
		}
		candidates = append(candidates, account)
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].ID < candidates[j].ID })
	if len(candidates) == 0 {
		return Account{}, false
	}
	return candidates[0], true
}

// RecordDownloadFailure moves one download account into an exponentially
// increasing cooldown. The stored streak is intentionally not exposed to UI.
func (s *AccountStore) RecordDownloadFailure(id, errorCode string, now time.Time) (Account, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	id = strings.TrimSpace(id)
	stored, found := s.data.Accounts[id]
	if !found {
		return Account{}, fmt.Errorf("account %q not found", id)
	}
	if !accountAllowsDownload(stored.Purpose) {
		return Account{}, fmt.Errorf("account %q is not a download account", id)
	}
	previous := stored
	stored.FailureStreak++
	cooldown := initialDownloadCooldown
	for step := 1; step < stored.FailureStreak && cooldown < maximumDownloadCooldown; step++ {
		cooldown *= 2
	}
	if cooldown > maximumDownloadCooldown {
		cooldown = maximumDownloadCooldown
	}
	stored.Status = AccountCoolingDown
	stored.CooldownUntil = now.Add(cooldown)
	stored.LastFailure = safeFailure(errorCode)
	stored.UpdatedAt = now.UTC()
	s.data.Accounts[id] = stored
	if err := s.saveLocked(); err != nil {
		s.data.Accounts[id] = previous
		return Account{}, err
	}
	return safeAccount(stored), nil
}

// RecoverAccount is the explicit administrator recovery action for a cooling,
// failed, or login-restored account. It resets only runtime failure state and
// does not alter the account's platform, purpose, or credential reference.
func (s *AccountStore) RecoverAccount(id string, now time.Time) (Account, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	id = strings.TrimSpace(id)
	stored, found := s.data.Accounts[id]
	if !found {
		return Account{}, fmt.Errorf("account %q not found", id)
	}
	previous := stored
	previousFailures := append([]DeliveryFailure(nil), s.data.Failures...)
	stored.Status = AccountReady
	stored.CooldownUntil = time.Time{}
	stored.LastFailure = ""
	stored.FailureStreak = 0
	stored.UpdatedAt = now.UTC()
	s.data.Accounts[id] = stored
	for i := range s.data.Failures {
		if s.data.Failures[i].AccountID == id && s.data.Failures[i].Current {
			s.data.Failures[i].Current = false
			s.data.Failures[i].ResolvedAt = now.UTC()
		}
	}
	if err := s.saveLocked(); err != nil {
		s.data.Accounts[id] = previous
		s.data.Failures = previousFailures
		return Account{}, err
	}
	return safeAccount(stored), nil
}

func (s *AccountStore) Failures() []DeliveryFailure {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]DeliveryFailure, len(s.data.Failures))
	copy(out, s.data.Failures)
	sort.Slice(out, func(i, j int) bool { return out[i].OccurredAt.After(out[j].OccurredAt) })
	return out
}

// RecordObservedDelivery persists a redacted projection of a confirmed worker
// result. It never changes account readiness, routes or credentials. A later
// confirmed success resolves previous failures for the same frozen destination.
func (s *AccountStore) RecordObservedDelivery(roomKey string, platform AccountPlatform, accountID string, succeeded bool, now time.Time) error {
	if platform != PlatformBilibili && platform != PlatformAcfun {
		return nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	roomKey, accountID = strings.TrimSpace(roomKey), strings.TrimSpace(accountID)
	if roomKey == "" || accountID == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	previous := append([]DeliveryFailure(nil), s.data.Failures...)
	if succeeded {
		changed := false
		for i := range s.data.Failures {
			f := &s.data.Failures[i]
			if f.Current && f.RoomKey == roomKey && f.Platform == platform && f.AccountID == accountID {
				f.Current = false
				f.ResolvedAt = now.UTC()
				changed = true
			}
		}
		if !changed {
			return nil
		}
	} else {
		name := accountID
		if stored, found := s.data.Accounts[accountID]; found {
			name = stored.DisplayName
		}
		f := DeliveryFailure{ID: "observed-" + now.UTC().Format("20060102T150405.000000000") + "-" + accountID, RoomKey: roomKey, Platform: platform, AccountID: accountID, AccountDisplayName: name, Stage: "upload", ErrorCode: "upload_failed", NotificationStatus: "unknown", OccurredAt: now.UTC(), Current: true}
		s.data.Failures = append(s.data.Failures, f)
		if len(s.data.Failures) > maximumFailureRecords {
			s.data.Failures = append([]DeliveryFailure(nil), s.data.Failures[len(s.data.Failures)-maximumFailureRecords:]...)
		}
	}
	if err := s.saveLocked(); err != nil {
		s.data.Failures = previous
		return err
	}
	return nil
}

// RecordFixedUploadFailure marks the configured account failed and records a
// pending administrator notification. It never selects another upload account.
func (s *AccountStore) RecordFixedUploadFailure(roomKey string, platform AccountPlatform, accountID, stage, errorCode string, now time.Time) error {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if platform != PlatformBilibili && platform != PlatformAcfun {
		return fmt.Errorf("platform %q does not support fixed uploads", platform)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	roomKey, accountID = strings.TrimSpace(roomKey), strings.TrimSpace(accountID)
	stored, found := s.data.Accounts[accountID]
	if roomKey == "" || !found || stored.Platform != platform || !accountAllowsUpload(stored.Purpose) {
		return fmt.Errorf("fixed %s upload account is unavailable", platform)
	}
	previousAccount := stored
	previousFailures := append([]DeliveryFailure(nil), s.data.Failures...)
	stored.Status = AccountFailed
	stored.LastFailure = safeFailure(errorCode)
	stored.UpdatedAt = now.UTC()
	s.data.Accounts[accountID] = stored
	failure := DeliveryFailure{ID: "failure-" + now.UTC().Format("20060102T150405.000000000") + "-" + accountID, RoomKey: roomKey, Platform: platform, AccountID: accountID, AccountDisplayName: stored.DisplayName, Stage: safeFailure(stage), ErrorCode: safeFailure(errorCode), NotificationStatus: "pending", OccurredAt: now.UTC(), Current: true}
	s.data.Failures = append(s.data.Failures, failure)
	if len(s.data.Failures) > maximumFailureRecords {
		s.data.Failures = append([]DeliveryFailure(nil), s.data.Failures[len(s.data.Failures)-maximumFailureRecords:]...)
	}
	if err := s.saveLocked(); err != nil {
		s.data.Accounts[accountID] = previousAccount
		s.data.Failures = previousFailures
		return err
	}
	return nil
}

func (s *AccountStore) validateRoomRuleLocked(rule RoomDeliveryRule) error {
	if rule.RoomKey == "" {
		return fmt.Errorf("source account id is required")
	}
	platform := normalizeDeliverySourcePlatform(rule.SourcePlatform)
	if !validPlatform(platform) || platform == PlatformTelegram || platform == PlatformBilibili || platform == PlatformAcfun || platform == PlatformOpenList {
		return fmt.Errorf("unsupported delivery source platform %q", platform)
	}
	if rule.TelegramEnabled {
		if len(rule.TelegramTargetIDs) == 0 {
			return fmt.Errorf("enabled Telegram delivery requires a target")
		}
		for _, id := range rule.TelegramTargetIDs {
			target, found := s.data.TelegramTargets[id]
			if !found || !target.Enabled || target.Verification != TargetVerified {
				return fmt.Errorf("Telegram target %q is not enabled and verified", id)
			}
		}
	}
	if rule.BilibiliPartition < 0 {
		return fmt.Errorf("invalid Bilibili partition %d", rule.BilibiliPartition)
	}
	if rule.BilibiliCopyright != 0 && rule.BilibiliCopyright != 1 && rule.BilibiliCopyright != 2 {
		return fmt.Errorf("invalid Bilibili copyright %d", rule.BilibiliCopyright)
	}
	if rule.BilibiliDTime != 0 && (rule.BilibiliDTime < delivery.BilibiliMinDelaySeconds || rule.BilibiliDTime > delivery.BilibiliMaxDelaySeconds) {
		return fmt.Errorf("Bilibili dtime must be 0 or between %d and %d seconds", delivery.BilibiliMinDelaySeconds, delivery.BilibiliMaxDelaySeconds)
	}
	if !delivery.ValidBilibiliLine(rule.BilibiliLine) {
		return fmt.Errorf("unsupported Bilibili upload line %q", rule.BilibiliLine)
	}
	if !delivery.ValidBilibiliSubmit(rule.BilibiliSubmit) {
		return fmt.Errorf("unsupported Bilibili submit mode %q", rule.BilibiliSubmit)
	}
	if rule.BilibiliEnabled {
		if err := s.validateFixedUploadAccountLocked(rule.BilibiliAccountID, PlatformBilibili); err != nil {
			return err
		}
	}
	if rule.AcfunEnabled {
		if err := s.validateFixedUploadAccountLocked(rule.AcfunAccountID, PlatformAcfun); err != nil {
			return err
		}
	}
	if rule.OpenListEnabled {
		if len(rule.OpenListTargetIDs) == 0 {
			return fmt.Errorf("enabled OpenList delivery requires at least one target")
		}
		for _, id := range rule.OpenListTargetIDs {
			target, found := s.data.OpenListTargets[id]
			if !found || !target.Enabled {
				return fmt.Errorf("OpenList target %q is not enabled", id)
			}
		}
	}
	return nil
}

func (s *AccountStore) validateFixedUploadAccountLocked(id string, platform AccountPlatform) error {
	if id == "" {
		return fmt.Errorf("enabled %s delivery requires a fixed account", platform)
	}
	stored, found := s.data.Accounts[id]
	if !found {
		return fmt.Errorf("fixed %s account %q not found", platform, id)
	}
	account := safeAccount(stored)
	if account.Platform != platform || !account.Enabled || !accountAllowsUpload(account.Purpose) || account.Status != AccountReady {
		return fmt.Errorf("fixed %s account %q is not enabled and ready", platform, id)
	}
	return nil
}

func (s *AccountStore) saveLocked() error {
	s.data.SchemaVersion = accountStoreSchemaVersion
	if s.database != nil {
		return s.database.ReplaceOpsAccountState(sqliteStateFromAccountFile(s.data))
	}
	return saveJSON(s.path, s.data)
}

func (s *AccountStore) normalize() {
	if s.data.SchemaVersion == 0 {
		s.data.SchemaVersion = accountStoreSchemaVersion
	}
	if s.data.Accounts == nil {
		s.data.Accounts = map[string]storedAccount{}
	}
	if s.data.TelegramTargets == nil {
		s.data.TelegramTargets = map[string]TelegramTarget{}
	}
	if s.data.OpenListTargets == nil {
		s.data.OpenListTargets = map[string]OpenListTarget{}
	}
	if s.data.RoomRules == nil {
		s.data.RoomRules = map[string]RoomDeliveryRule{}
	}
	if s.data.NotificationRules == nil {
		s.data.NotificationRules = map[string]NotificationRule{}
	}
	// Schema v2 stored Showroom rules directly by room key and omitted the
	// source platform. Keep those keys and fill the canonical default.
	for key, rule := range s.data.RoomRules {
		if rule.SourcePlatform == "" {
			rule.SourcePlatform = PlatformShowroom
			s.data.RoomRules[key] = rule
		}
	}
	if s.data.Integrations == nil {
		s.data.Integrations = map[string]IntegrationSetting{}
	}
	for id, target := range s.data.TelegramTargets {
		if target.Platform == "" {
			target.Platform = PlatformTelegram
			s.data.TelegramTargets[id] = target
		}
	}
	if s.data.Failures == nil {
		s.data.Failures = []DeliveryFailure{}
	}
	// Older files had no resolution marker. RecoverAccount used to clear only
	// the account's current status, so the failure log may also contain old
	// incidents already recovered. Mark only failures whose matching account
	// still confirms the same platform is failed. Otherwise keep history unknown.
	for i := range s.data.Failures {
		failure := &s.data.Failures[i]
		account, present := s.data.Accounts[failure.AccountID]
		if failure.ResolvedAt.IsZero() && present && account.Status == AccountFailed && account.Platform == failure.Platform {
			failure.Current = true
		}
	}
}

func validateAccount(account Account) error {
	if account.ID == "" || account.DisplayName == "" {
		return fmt.Errorf("account id and display name are required")
	}
	if !validPlatform(account.Platform) {
		return fmt.Errorf("unsupported account platform %q", account.Platform)
	}
	if account.Purpose == "" {
		account.Purpose = AccountPurposeBoth
	}
	if account.Purpose != AccountPurposeDownload && account.Purpose != AccountPurposeUpload && account.Purpose != AccountPurposeBoth {
		return fmt.Errorf("unsupported account purpose %q", account.Purpose)
	}
	if account.Status == "" {
		account.Status = AccountUnavailable
	}
	if !validAccountStatus(account.Status) {
		return fmt.Errorf("unsupported account status %q", account.Status)
	}
	return nil
}

func validateTelegramTarget(target TelegramTarget) error {
	if target.Platform == "" {
		target.Platform = PlatformTelegram
	}
	if target.Platform != PlatformTelegram {
		return fmt.Errorf("unsupported target platform %q", target.Platform)
	}
	if target.ID == "" || target.DisplayName == "" || target.ChatID == 0 {
		return fmt.Errorf("target id, display name and chat id are required")
	}
	if target.Verification == "" {
		target.Verification = TargetPending
	}
	if target.Verification != TargetPending && target.Verification != TargetVerified && target.Verification != TargetFailed {
		return fmt.Errorf("unsupported target verification %q", target.Verification)
	}
	return nil
}

func validPlatform(platform AccountPlatform) bool {
	switch platform {
	case PlatformTelegram, PlatformX, PlatformInstagram, PlatformBilibili, PlatformAcfun, PlatformOpenList, PlatformYouTube, PlatformShowroom, PlatformStreamlink, PlatformMELink, PlatformJOYLink, PlatformTikTok, PlatformTikTokLive:
		return true
	default:
		return false
	}
}

func validAccountStatus(status AccountStatus) bool {
	switch status {
	case AccountReady, AccountUnavailable, AccountCoolingDown, AccountDisabled, AccountNeedsLogin, AccountFailed:
		return true
	default:
		return false
	}
}

func accountAllowsDownload(purpose AccountPurpose) bool {
	return purpose == AccountPurposeDownload || purpose == AccountPurposeBoth
}
func accountAllowsUpload(purpose AccountPurpose) bool {
	return purpose == AccountPurposeUpload || purpose == AccountPurposeBoth
}

func safeAccount(stored storedAccount) Account {
	return Account{ID: stored.ID, Platform: stored.Platform, DisplayName: stored.DisplayName, Purpose: stored.Purpose, Enabled: stored.Enabled, Status: stored.Status, LastFailure: stored.LastFailure, CooldownUntil: stored.CooldownUntil, UpdatedAt: stored.UpdatedAt, CredentialPresent: stored.CredentialRef != ""}
}

func storedAccountFrom(account Account) storedAccount {
	return storedAccount{ID: account.ID, Platform: account.Platform, DisplayName: account.DisplayName, Purpose: account.Purpose, Enabled: account.Enabled, Status: account.Status, LastFailure: account.LastFailure, CooldownUntil: account.CooldownUntil, UpdatedAt: account.UpdatedAt, CredentialRef: account.CredentialRef}
}

func cloneRoomRule(rule RoomDeliveryRule) RoomDeliveryRule {
	rule.TelegramTargetIDs = append([]string(nil), rule.TelegramTargetIDs...)
	rule.OpenListTargetIDs = append([]string(nil), rule.OpenListTargetIDs...)
	rule.Tags = append([]string(nil), rule.Tags...)
	return rule
}

func uniqueIDs(values []string) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, exists := seen[value]; exists {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	return out
}

func cloneNotificationRule(rule NotificationRule) NotificationRule {
	rule.EventTypes = append([]string(nil), rule.EventTypes...)
	rule.TargetIDs = append([]string(nil), rule.TargetIDs...)
	return rule
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func safeNotificationEvent(value string) bool {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > 80 {
		return false
	}
	for _, r := range value {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
			continue
		}
		return false
	}
	return true
}

func safeFailure(value string) string {
	value = strings.TrimSpace(value)
	if len([]rune(value)) > 160 {
		return string([]rune(value)[:160])
	}
	return value
}

func safeCredentialID(id string) bool {
	if id == "" || filepath.Base(id) != id {
		return false
	}
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			continue
		}
		return false
	}
	return true
}

func ensureCredentialDir(path string) error {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return err
	}
	return os.Chmod(path, 0o700)
}

func writeRestrictedCredential(path string, raw []byte) error {
	dir := filepath.Dir(path)
	temp, err := os.CreateTemp(dir, ".credential-*")
	if err != nil {
		return err
	}
	tempName := temp.Name()
	defer os.Remove(tempName)
	if _, err := temp.Write(raw); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Chmod(0o600); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	return os.Rename(tempName, path)
}
