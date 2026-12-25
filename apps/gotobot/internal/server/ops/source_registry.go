package ops

import (
	"gotobot/internal/media"

	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type SourceState string

const (
	SourceStatePendingApply      SourceState = "pending_apply"
	SourceStatePendingCredential SourceState = "pending_credential"
	SourceStateApplied           SourceState = "applied"
	SourceStateDisabled          SourceState = "disabled"
	SourceStateArchived          SourceState = "archived"
)

type Source struct {
	ID          string      `json:"id"`
	Platform    string      `json:"platform"`
	AccountID   string      `json:"account_id"`
	DisplayName string      `json:"display_name,omitempty"`
	TargetURL   string      `json:"target_url,omitempty"`
	RoomID      string      `json:"room_id,omitempty"`
	StatusURL   string      `json:"status_url,omitempty"`
	StatusPath  string      `json:"status_path,omitempty"`
	StartDate   string      `json:"start_date,omitempty"`
	Enabled     bool        `json:"enabled"`
	Revision    uint64      `json:"revision"`
	CreatedAt   time.Time   `json:"created_at"`
	UpdatedAt   time.Time   `json:"updated_at"`
	State       SourceState `json:"state"`
	ArchivedAt  *time.Time  `json:"archived_at,omitempty"`
}

var (
	ErrSourceNotFound  = errors.New("source not found")
	ErrSourceDuplicate = errors.New("source already exists")
	ErrSourceInvalid   = errors.New("invalid source")
	ErrSourceBound     = errors.New("source is bound")
	ErrSourceRevision  = errors.New("source revision changed")
)

var validSourcePlatforms = map[string]bool{"x": true, "instagram": true, "instagramlive": true, "youtube": true, "youtubelive": true, "showroom": true, "streamlink": true, "melink": true, "joylink": true, "tiktok": true, "tiktoklive": true}

// Kept as variables so persistence failure paths can be exercised without
// depending on platform-specific rename semantics.
var sourceRegistryRename = os.Rename
var sourceRegistryRemove = os.Remove

type RegistryOptions struct {
	Path        string
	IDGenerator func() string
	IsBound     func(string) bool
}
type SourceRegistry struct {
	mu      sync.RWMutex
	sources map[string]Source
	path    string
	idgen   func() string
	isBound func(string) bool
}

// SourceImportReport summarizes a best-effort legacy metadata import. Errors
// contain only aggregate-safe text and never include URLs or credential data.
type SourceImportReport struct {
	Imported int      `json:"imported"`
	Existing int      `json:"existing"`
	Skipped  int      `json:"skipped"`
	Errors   []string `json:"errors,omitempty"`
}

// ImportLegacySources adds public source identities without changing active
// records. Invalid entries are skipped so a malformed legacy item cannot stop
// dashboard startup; calling this repeatedly is idempotent by platform/account.
func (r *SourceRegistry) ImportLegacySources(sources []Source) SourceImportReport {
	var report SourceImportReport
	for _, candidate := range sources {
		candidate = publicSource(candidate)
		var normalizeErr error
		candidate, normalizeErr = normalizeSourceIdentity(candidate)
		if normalizeErr != nil {
			report.Skipped++
			report.Errors = append(report.Errors, "invalid source identity")
			continue
		}
		if err := validateSource(candidate); err != nil {
			report.Skipped++
			report.Errors = append(report.Errors, "invalid source metadata")
			continue
		}
		existing := false
		for _, item := range r.ListAll(false) {
			if sameKey(item, candidate) {
				existing = true
				break
			}
		}
		if existing {
			report.Existing++
			continue
		}
		if _, err := r.Create(candidate); err != nil {
			if errors.Is(err, ErrSourceDuplicate) {
				report.Existing++
			} else {
				report.Skipped++
				report.Errors = append(report.Errors, "source import failed")
			}
			continue
		}
		report.Imported++
	}
	return report
}

func publicSource(in Source) Source {
	return Source{
		Platform:    strings.TrimSpace(in.Platform),
		AccountID:   strings.TrimSpace(in.AccountID),
		DisplayName: strings.TrimSpace(in.DisplayName),
		TargetURL:   strings.TrimSpace(in.TargetURL),
		RoomID:      strings.TrimSpace(in.RoomID),
		StatusURL:   strings.TrimSpace(in.StatusURL),
		StatusPath:  strings.TrimSpace(in.StatusPath),
		StartDate:   strings.TrimSpace(in.StartDate),
		Enabled:     in.Enabled,
	}
}

func NewSourceRegistry(opts RegistryOptions) *SourceRegistry {
	r := &SourceRegistry{sources: make(map[string]Source), path: opts.Path, idgen: opts.IDGenerator, isBound: opts.IsBound}
	if r.idgen == nil {
		r.idgen = randomSourceID
	}
	return r
}
func OpenSourceRegistry(path string, opts RegistryOptions) (*SourceRegistry, error) {
	opts.Path = path
	r := NewSourceRegistry(opts)
	b, err := media.ReadBoundedFile(path, media.MaxMetadataFileBytes)
	if os.IsNotExist(err) {
		if backup, recoverErr := recoverSourceRegistryBackup(path); recoverErr != nil {
			return nil, recoverErr
		} else if backup != "" {
			b, err = media.ReadBoundedFile(path, media.MaxMetadataFileBytes)
		}
		if os.IsNotExist(err) {
			return r, nil
		}
	}
	if err != nil {
		return nil, err
	}
	var data []Source
	if err = json.Unmarshal(b, &data); err != nil {
		return nil, err
	}
	for _, s := range data {
		s.ID = strings.TrimSpace(s.ID)
		s.Platform = strings.ToLower(strings.TrimSpace(s.Platform))
		s.AccountID = strings.ToLower(strings.TrimSpace(s.AccountID))
		s.DisplayName = strings.TrimSpace(s.DisplayName)
		s.TargetURL = strings.TrimSpace(s.TargetURL)
		s.RoomID = strings.TrimSpace(s.RoomID)
		s.StatusURL = strings.TrimSpace(s.StatusURL)
		s.StatusPath = strings.TrimSpace(s.StatusPath)
		s.StartDate = strings.TrimSpace(s.StartDate)
		if s.State == "" {
			s.State = normalizeCreateState(s)
		}
		if s.State == SourceStateArchived && s.ArchivedAt == nil {
			ts := s.UpdatedAt
			if ts.IsZero() {
				ts = s.CreatedAt
			}
			if ts.IsZero() {
				ts = time.Now().UTC()
			}
			s.ArchivedAt = &ts
		}
		if s.ID == "" || validateSource(s) != nil || !validSourceState(s.State) || !validSourceStateConsistency(s) {
			return nil, ErrSourceInvalid
		}
		if _, exists := r.sources[s.ID]; exists {
			return nil, ErrSourceDuplicate
		}
		for _, existing := range r.sources {
			if existing.State != SourceStateArchived && sameKey(existing, s) {
				return nil, ErrSourceDuplicate
			}
		}
		r.sources[s.ID] = s
	}
	return r, nil
}

func recoverSourceRegistryBackup(path string) (string, error) {
	dir := filepath.Dir(path)
	prefix := filepath.Base(path) + ".source-registry-backup-"
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	var matches []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), prefix) {
			continue
		}
		matches = append(matches, filepath.Join(dir, entry.Name()))
	}
	if len(matches) == 0 {
		return "", nil
	}
	if len(matches) != 1 {
		return "", fmt.Errorf("ambiguous source registry backups")
	}
	if err := sourceRegistryRename(matches[0], path); err != nil {
		return "", fmt.Errorf("restore source registry backup: %w", err)
	}
	return matches[0], nil
}
func (r *SourceRegistry) List() []Source {
	return r.ListAll(false)
}
func (r *SourceRegistry) ListAll(includeArchived bool) []Source {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Source, 0, len(r.sources))
	for _, s := range r.sources {
		if !includeArchived && s.State == SourceStateArchived {
			continue
		}
		out = append(out, s)
	}
	return out
}
func (r *SourceRegistry) Get(id string) (Source, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	s, ok := r.sources[id]
	if !ok {
		return Source{}, ErrSourceNotFound
	}
	return s, nil
}
func (r *SourceRegistry) Create(in Source) (Source, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.createLocked(in)
}

func (r *SourceRegistry) CreateIfRevision(in Source, expected string, revision func([]Source) string) (Source, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if revision == nil || revision(r.sourcesListLocked()) != expected {
		return Source{}, ErrSourceRevision
	}
	return r.createLocked(in)
}

func (r *SourceRegistry) createLocked(in Source) (Source, error) {
	var err error
	in, err = normalizeSourceIdentity(in)
	if err != nil {
		return Source{}, ErrSourceInvalid
	}
	if err := validateSource(in); err != nil {
		return Source{}, err
	}
	if in.State != "" && !validSourceState(in.State) {
		return Source{}, ErrSourceInvalid
	}
	for _, s := range r.sources {
		if s.State != SourceStateArchived && sameKey(s, in) {
			return Source{}, ErrSourceDuplicate
		}
	}
	now := time.Now().UTC()
	var id string
	for attempt := 0; attempt < 10; attempt++ {
		id = strings.TrimSpace(r.idgen())
		if id != "" {
			if _, exists := r.sources[id]; !exists {
				break
			}
		}
		id = ""
	}
	if id == "" {
		return Source{}, fmt.Errorf("%w: unavailable id", ErrSourceInvalid)
	}
	in.ID = id
	in.Revision = 1
	in.CreatedAt, in.UpdatedAt = now, now
	in.State = normalizeCreateState(in)
	in.ArchivedAt = nil
	r.sources[in.ID] = in
	if err := r.persistLocked(); err != nil {
		delete(r.sources, in.ID)
		return Source{}, err
	}
	return in, nil
}
func (r *SourceRegistry) Update(id string, in Source) (Source, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.updateLocked(id, in)
}

func (r *SourceRegistry) updateLocked(id string, in Source) (Source, error) {
	old, ok := r.sources[id]
	if !ok {
		return Source{}, ErrSourceNotFound
	}
	if old.State == SourceStateArchived {
		return Source{}, ErrSourceInvalid
	}
	var normalizeErr error
	in, normalizeErr = normalizeSourceIdentity(in)
	if normalizeErr != nil {
		return Source{}, ErrSourceInvalid
	}
	if err := validateSource(in); err != nil {
		return Source{}, err
	}
	for k, s := range r.sources {
		if k != id && s.State != SourceStateArchived && sameKey(s, in) {
			return Source{}, ErrSourceDuplicate
		}
	}
	in.ID, in.CreatedAt, in.Revision = id, old.CreatedAt, old.Revision+1
	in.UpdatedAt = time.Now().UTC()
	in.State = old.State
	if old.Enabled && !in.Enabled {
		in.State = SourceStateDisabled
	}
	if !old.Enabled && in.Enabled {
		in.State = SourceStatePendingApply
	}
	in.ArchivedAt = nil
	if !validSourceStateConsistency(in) {
		return Source{}, ErrSourceInvalid
	}
	r.sources[id] = in
	if err := r.persistLocked(); err != nil {
		r.sources[id] = old
		return Source{}, err
	}
	return in, nil
}

func (r *SourceRegistry) SetState(id string, state SourceState) (Source, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sources[id]
	if !ok {
		return Source{}, ErrSourceNotFound
	}
	if state != SourceStatePendingApply && state != SourceStatePendingCredential && state != SourceStateApplied && state != SourceStateDisabled {
		return Source{}, ErrSourceInvalid
	}
	if s.Enabled && state == SourceStateDisabled {
		return Source{}, ErrSourceInvalid
	}
	if !s.Enabled && state != SourceStateDisabled {
		return Source{}, ErrSourceInvalid
	}
	if s.State == SourceStateArchived {
		return Source{}, ErrSourceInvalid
	}
	old := s
	s.State = state
	s.Revision++
	s.UpdatedAt = time.Now().UTC()
	r.sources[id] = s
	if err := r.persistLocked(); err != nil {
		r.sources[id] = old
		return Source{}, err
	}
	return s, nil
}
func (r *SourceRegistry) SetEnabled(id string, enabled bool) (Source, error) {
	s, err := r.Get(id)
	if err != nil {
		return Source{}, err
	}
	s.Enabled = enabled
	return r.Update(id, s)
}

func (r *SourceRegistry) SetEnabledIfRevision(id string, enabled bool, expected string, revision func(Source) string) (Source, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sources[id]
	if !ok {
		return Source{}, ErrSourceNotFound
	}
	if revision == nil || revision(s) != expected {
		return Source{}, ErrSourceRevision
	}
	s.Enabled = enabled
	return r.updateLocked(id, s)
}
func (r *SourceRegistry) Delete(id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.sources[id]; !ok {
		return ErrSourceNotFound
	}
	if r.isBound != nil && r.isBound(id) {
		return ErrSourceBound
	}
	old := r.sources[id]
	now := time.Now().UTC()
	archived := old
	archived.Enabled = false
	archived.State = SourceStateArchived
	archived.ArchivedAt = &now
	archived.Revision++
	archived.UpdatedAt = now
	r.sources[id] = archived
	if err := r.persistLocked(); err != nil {
		r.sources[id] = old
		return err
	}
	return nil
}

func sameKey(a, b Source) bool { return a.Platform == b.Platform && a.AccountID == b.AccountID }

func normalizeSourceIdentity(in Source) (Source, error) {
	in.Platform = strings.ToLower(strings.TrimSpace(in.Platform))
	in.AccountID = strings.TrimSpace(in.AccountID)
	in.DisplayName = strings.TrimSpace(in.DisplayName)
	in.TargetURL = strings.TrimSpace(in.TargetURL)
	in.RoomID = strings.TrimSpace(in.RoomID)
	in.StatusURL = strings.TrimSpace(in.StatusURL)
	in.StatusPath = strings.TrimSpace(in.StatusPath)
	in.StartDate = strings.TrimSpace(in.StartDate)
	if in.Platform != "x" && in.Platform != "instagram" {
		in.AccountID = strings.ToLower(in.AccountID)
		return in, nil
	}
	platform := AccountPlatform(in.Platform)
	if in.AccountID != "" && strings.Trim(in.AccountID, "0123456789") == "" {
		// Numeric social IDs are stable identities, not profile handles. Keep
		// the ID and its explicit public locator separate; never infer aliases.
		in.TargetURL = strings.TrimSpace(in.TargetURL)
		parsed, err := url.Parse(in.TargetURL)
		if err != nil || parsed.ForceQuery || !safeSourceURL(in.TargetURL) {
			return Source{}, ErrSourceInvalid
		}
		if _, _, err := normalizeSocialIdentity(platform, in.TargetURL); err != nil {
			return Source{}, ErrSourceInvalid
		}
		return in, nil
	}
	accountIsLocator := strings.Contains(in.AccountID, "://") || strings.HasPrefix(in.AccountID, "@")
	if accountIsLocator {
		username, canonicalURL, err := normalizeSocialIdentity(platform, in.AccountID)
		if err != nil {
			return Source{}, ErrSourceInvalid
		}
		if strings.TrimSpace(in.TargetURL) != "" {
			targetUsername, _, targetErr := normalizeSocialIdentity(platform, in.TargetURL)
			if targetErr != nil || !strings.EqualFold(username, targetUsername) {
				return Source{}, ErrSourceInvalid
			}
		} else {
			in.TargetURL = canonicalURL
		}
		in.AccountID = strings.ToLower(username)
	} else {
		in.AccountID = strings.ToLower(in.AccountID)
	}
	if strings.TrimSpace(in.TargetURL) != "" {
		parsed, err := url.Parse(strings.TrimSpace(in.TargetURL))
		if err != nil {
			return Source{}, ErrSourceInvalid
		}
		host := strings.ToLower(parsed.Hostname())
		recognizedHost := (in.Platform == "x" && (host == "x.com" || host == "www.x.com" || host == "twitter.com" || host == "www.twitter.com" || host == "mobile.twitter.com")) ||
			(in.Platform == "instagram" && (host == "instagram.com" || host == "www.instagram.com"))
		if recognizedHost {
			targetUsername, canonicalURL, targetErr := normalizeSocialIdentity(platform, in.TargetURL)
			if targetErr != nil || !strings.EqualFold(in.AccountID, targetUsername) {
				return Source{}, ErrSourceInvalid
			}
			in.TargetURL = canonicalURL
		}
	}
	return in, nil
}

func validateSource(s Source) error {
	if !validSourcePlatforms[s.Platform] || s.AccountID == "" {
		return ErrSourceInvalid
	}
	if s.TargetURL != "" {
		if !safeSourceURL(s.TargetURL) {
			return ErrSourceInvalid
		}
	}
	if s.StatusURL != "" && !safeSourceURL(s.StatusURL) {
		return ErrSourceInvalid
	}
	switch s.Platform {
	case "x", "instagram", "youtube", "tiktok", "streamlink":
		if s.TargetURL == "" {
			return ErrSourceInvalid
		}
	case "showroom":
		if s.RoomID == "" {
			return ErrSourceInvalid
		}
	case "melink", "joylink":
		if s.AccountID == "" {
			return ErrSourceInvalid
		}
	case "tiktoklive":
		if s.RoomID == "" || s.StatusURL == "" || s.StatusPath == "" {
			return ErrSourceInvalid
		}
	}
	return nil
}

func validSourceState(state SourceState) bool {
	return state == SourceStatePendingApply || state == SourceStatePendingCredential || state == SourceStateApplied || state == SourceStateDisabled || state == SourceStateArchived
}

func validSourceStateConsistency(s Source) bool {
	if s.State == SourceStateArchived {
		return !s.Enabled && s.ArchivedAt != nil
	}
	return s.ArchivedAt == nil && !(s.Enabled && s.State == SourceStateDisabled) && (s.Enabled || s.State == SourceStateDisabled)
}

func normalizeCreateState(s Source) SourceState {
	if !s.Enabled {
		return SourceStateDisabled
	}
	if s.State == SourceStatePendingCredential || s.State == SourceStateApplied {
		return s.State
	}
	return SourceStatePendingApply
}

func safeSourceURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (strings.EqualFold(u.Scheme, "http") || strings.EqualFold(u.Scheme, "https")) && u.User == nil && u.RawQuery == "" && u.Fragment == "" && u.Host != ""
}
func (r *SourceRegistry) persistLocked() error {
	if r.path == "" {
		return nil
	}
	data, err := json.MarshalIndent(r.sourcesListLocked(), "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(r.path)
	tmp, err := os.CreateTemp(dir, ".source-registry-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer sourceRegistryRemove(name)
	if err = tmp.Chmod(0600); err == nil {
		_, err = tmp.Write(data)
	}
	if e := tmp.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	if err = sourceRegistryRename(name, r.path); err != nil {
		// Windows cannot atomically replace an existing file with os.Rename.
		// First move the old file to a unique backup; never delete it before
		// that safe backup exists.
		backupFile, backupErr := os.CreateTemp(dir, filepath.Base(r.path)+".source-registry-backup-*")
		if backupErr != nil {
			return err
		}
		backup := backupFile.Name()
		if closeErr := backupFile.Close(); closeErr != nil {
			_ = sourceRegistryRemove(backup)
			return closeErr
		}
		if removeErr := sourceRegistryRemove(backup); removeErr != nil {
			return fmt.Errorf("prepare registry backup: %w", removeErr)
		}
		if moveErr := sourceRegistryRename(r.path, backup); moveErr != nil {
			return err
		}
		if moveErr := sourceRegistryRename(name, r.path); moveErr != nil {
			if restoreErr := sourceRegistryRename(backup, r.path); restoreErr != nil {
				return fmt.Errorf("replace registry: %w; recovery backup preserved at %s (restore failed: %v)", moveErr, backup, restoreErr)
			}
			return moveErr
		}
		if removeErr := sourceRegistryRemove(backup); removeErr != nil {
			return fmt.Errorf("registry replaced but backup cleanup failed (backup preserved at %s): %w", backup, removeErr)
		}
	}
	return err
}
func (r *SourceRegistry) sourcesListLocked() []Source {
	out := make([]Source, 0, len(r.sources))
	for _, s := range r.sources {
		out = append(out, s)
	}
	return out
}
func randomSourceID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return ""
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	x := make([]byte, 36)
	hex.Encode(x[0:8], b[0:4])
	x[8] = '-'
	hex.Encode(x[9:13], b[4:6])
	x[13] = '-'
	hex.Encode(x[14:18], b[6:8])
	x[18] = '-'
	hex.Encode(x[19:23], b[8:10])
	x[23] = '-'
	hex.Encode(x[24:36], b[10:16])
	return string(x)
}
