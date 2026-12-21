package melink

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"gotobot/internal/media"
	"gotobot/internal/store/state"
)

// V2SessionState mirrors talk-vault-v2's auth/session.py lifecycle state machine.
type V2SessionState string

const (
	SessionStateLoggedOut      V2SessionState = "LOGGED_OUT"
	SessionStateAuthorizing    V2SessionState = "AUTHORIZING"
	SessionStateValid          V2SessionState = "VALID"
	SessionStateRefreshing     V2SessionState = "REFRESHING"
	SessionStateUnknown        V2SessionState = "UNKNOWN"
	SessionStateReauthRequired V2SessionState = "REAUTH_REQUIRED"
	SessionStateSafeStopped    V2SessionState = "SAFE_STOPPED"
)

const defaultRefreshSkew = 120 * time.Second

// Valid transition matrix matching talk-vault-v2.
var allowedSessionTransitions = map[V2SessionState]map[V2SessionState]bool{
	SessionStateLoggedOut: {
		SessionStateAuthorizing:    true,
		SessionStateValid:          true,
		SessionStateReauthRequired: true,
		SessionStateSafeStopped:    true,
	},
	SessionStateAuthorizing: {
		SessionStateValid:          true,
		SessionStateLoggedOut:      true,
		SessionStateReauthRequired: true,
		SessionStateSafeStopped:    true,
		SessionStateUnknown:        true,
	},
	SessionStateValid: {
		SessionStateRefreshing:     true,
		SessionStateUnknown:        true,
		SessionStateReauthRequired: true,
		SessionStateSafeStopped:    true,
		SessionStateLoggedOut:      true,
	},
	SessionStateRefreshing: {
		SessionStateValid:          true,
		SessionStateUnknown:        true,
		SessionStateReauthRequired: true,
		SessionStateSafeStopped:    true,
	},
	// UNKNOWN is a safe-stop state: only explicit user recovery/logout leaves it.
	SessionStateUnknown: {
		SessionStateLoggedOut:      true,
		SessionStateReauthRequired: true,
		SessionStateSafeStopped:    true,
		SessionStateAuthorizing:    true,
	},
	SessionStateReauthRequired: {
		SessionStateAuthorizing: true,
		SessionStateLoggedOut:   true,
		SessionStateSafeStopped: true,
		SessionStateValid:       true,
	},
	SessionStateSafeStopped: {
		SessionStateLoggedOut:      true,
		SessionStateAuthorizing:    true,
		SessionStateReauthRequired: true,
	},
}

// CanTransition reports whether a state change is permitted.
func (s V2SessionState) CanTransition(next V2SessionState) bool {
	if s == next {
		return true
	}
	return allowedSessionTransitions[s][next]
}

// V2Session stores one tenant's isolated LINK 2.x session.
// Access/refresh tokens are excluded from PublicSummary() and String().
type V2Session struct {
	TenantSlug            string         `json:"tenant_slug"`
	TenantUUID            string         `json:"tenant_uuid,omitempty"`
	FanAccountUUID        string         `json:"fan_account_uuid,omitempty"`
	Profile               string         `json:"profile,omitempty"`
	State                 V2SessionState `json:"state"`
	SessionVersion        int64          `json:"session_version"`
	AccessToken           string         `json:"access_token,omitempty"`
	AccessTokenExpiresAt  time.Time      `json:"access_token_expires_at,omitempty"`
	RefreshToken          string         `json:"refresh_token,omitempty"`
	RefreshTokenExpiresAt time.Time      `json:"refresh_token_expires_at,omitempty"`
	LastErrorStage        V2Stage        `json:"last_error_stage,omitempty"`
	LastErrorReason       string         `json:"last_error_reason,omitempty"`
	UpdatedAt             time.Time      `json:"updated_at"`
}

// V2SessionSummary is safe to log, display, or include in preview reports.
type V2SessionSummary struct {
	TenantSlug     string         `json:"tenant_slug"`
	TenantUUID     string         `json:"tenant_uuid,omitempty"`
	Profile        string         `json:"profile,omitempty"`
	State          V2SessionState `json:"state"`
	SessionVersion int64          `json:"session_version"`
	HasAccess      bool           `json:"has_access"`
	HasRefresh     bool           `json:"has_refresh"`
	AccessExpires  time.Time      `json:"access_expires_at,omitempty"`
	RefreshExpires time.Time      `json:"refresh_expires_at,omitempty"`
	LastErrorStage V2Stage        `json:"last_error_stage,omitempty"`
	LastError      string         `json:"last_error_reason,omitempty"`
	UpdatedAt      time.Time      `json:"updated_at"`
}

func (s V2Session) PublicSummary() V2SessionSummary {
	return V2SessionSummary{
		TenantSlug:     s.TenantSlug,
		TenantUUID:     s.TenantUUID,
		Profile:        s.Profile,
		State:          s.State,
		SessionVersion: s.SessionVersion,
		HasAccess:      strings.TrimSpace(s.AccessToken) != "",
		HasRefresh:     strings.TrimSpace(s.RefreshToken) != "",
		AccessExpires:  s.AccessTokenExpiresAt,
		RefreshExpires: s.RefreshTokenExpiresAt,
		LastErrorStage: s.LastErrorStage,
		LastError:      s.LastErrorReason,
		UpdatedAt:      s.UpdatedAt,
	}
}

func (s V2Session) NeedsRefresh(now time.Time, skew time.Duration) bool {
	if skew <= 0 {
		skew = defaultRefreshSkew
	}
	if strings.TrimSpace(s.AccessToken) == "" {
		return true
	}
	if s.AccessTokenExpiresAt.IsZero() {
		return false
	}
	return !now.Add(skew).Before(s.AccessTokenExpiresAt)
}

func (s V2Session) RefreshExpired(now time.Time) bool {
	if strings.TrimSpace(s.RefreshToken) == "" {
		return true
	}
	if s.RefreshTokenExpiresAt.IsZero() {
		return false
	}
	return !now.Before(s.RefreshTokenExpiresAt)
}

// V2SessionStore is the persistence interface for one tenant's session.
type V2SessionStore interface {
	Load() (V2Session, bool, error)
	Save(session V2Session) error
}

// FileV2SessionStore persists one tenant session atomically with 0600 permissions,
// refusing symlinks and quarantining corrupt JSON files.
type FileV2SessionStore struct {
	path       string
	tenantSlug string
	mu         sync.Mutex
}

func NewFileV2SessionStore(path, tenantSlug string) (*FileV2SessionStore, error) {
	path = strings.TrimSpace(path)
	if path == "" || !filepath.IsAbs(path) {
		return nil, errors.New("LINK v2 session state path must be absolute")
	}
	tenant, err := NormalizeV2Tenant(tenantSlug)
	if err != nil {
		return nil, err
	}
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("LINK v2 session state path must not be a symlink")
	}
	return &FileV2SessionStore{
		path:       filepath.Clean(path),
		tenantSlug: tenant.Slug,
	}, nil
}

func (s *FileV2SessionStore) Load() (V2Session, bool, error) {
	if s == nil {
		return V2Session{}, false, errors.New("LINK v2 session store is not configured")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	data, err := media.ReadBoundedFile(s.path, media.MaxMetadataFileBytes)
	if errors.Is(err, os.ErrNotExist) {
		return V2Session{TenantSlug: s.tenantSlug, State: SessionStateLoggedOut}, false, nil
	}
	if err != nil {
		return V2Session{}, false, errors.New("read LINK v2 session state")
	}
	var session V2Session
	if err := json.Unmarshal(data, &session); err != nil {
		quarantine := fmt.Sprintf("%s.corrupt-%d", s.path, time.Now().UnixNano())
		_ = os.Rename(s.path, quarantine)
		return V2Session{}, false, errors.New("decode LINK v2 session state; quarantined")
	}
	if session.TenantSlug != "" && session.TenantSlug != s.tenantSlug {
		return V2Session{}, false, fmt.Errorf("LINK v2 session tenant mismatch: got %q, expected %q", session.TenantSlug, s.tenantSlug)
	}
	session.TenantSlug = s.tenantSlug
	if session.State == "" {
		session.State = SessionStateLoggedOut
	}
	// If a previous process crashed mid-refresh, treat state as UNKNOWN and
	// refuse to blindly resend a potentially rotated refresh token.
	if session.State == SessionStateRefreshing {
		session.State = SessionStateUnknown
		session.LastErrorStage = StageLoginRefresh
		session.LastErrorReason = "interrupted_refresh"
	}
	return session, true, nil
}

func (s *FileV2SessionStore) Save(session V2Session) error {
	if s == nil {
		return errors.New("LINK v2 session store is not configured")
	}
	if session.TenantSlug != "" && session.TenantSlug != s.tenantSlug {
		return fmt.Errorf("LINK v2 session tenant mismatch on save: got %q, expected %q", session.TenantSlug, s.tenantSlug)
	}
	session.TenantSlug = s.tenantSlug
	data, err := json.MarshalIndent(session, "", "  ")
	if err != nil {
		return errors.New("encode LINK v2 session state")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := state.AtomicWriteFile(s.path, data, 0o600); err != nil {
		return errors.New("write LINK v2 session state")
	}
	return nil
}

// MemoryV2SessionStore is used in offline tests and ephemeral previews.
type MemoryV2SessionStore struct {
	mu      sync.Mutex
	tenant  string
	session V2Session
	exists  bool
	saveErr error
}

func NewMemoryV2SessionStore(tenantSlug string) *MemoryV2SessionStore {
	return &MemoryV2SessionStore{tenant: tenantSlug}
}

func (m *MemoryV2SessionStore) Load() (V2Session, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.exists {
		return V2Session{TenantSlug: m.tenant, State: SessionStateLoggedOut}, false, nil
	}
	s := m.session
	if s.State == SessionStateRefreshing {
		s.State = SessionStateUnknown
		s.LastErrorStage = StageLoginRefresh
		s.LastErrorReason = "interrupted_refresh"
	}
	return s, true, nil
}

func (m *MemoryV2SessionStore) Save(session V2Session) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.saveErr != nil {
		return m.saveErr
	}
	if session.TenantSlug != "" && session.TenantSlug != m.tenant {
		return fmt.Errorf("LINK v2 memory session tenant mismatch: got %q, expected %q", session.TenantSlug, m.tenant)
	}
	session.TenantSlug = m.tenant
	m.session = session
	m.exists = true
	return nil
}

// v2RefreshCoordinator guarantees single-flight token refresh per tenant
// client. Any ambiguous outcome (timeout, incomplete response, save failure)
// persists UNKNOWN and stops safely without resending or falling back to password.
type v2RefreshCoordinator struct {
	mu     sync.Mutex
	flight *v2RefreshFlight
}

type v2RefreshFlight struct {
	done    chan struct{}
	session V2Session
	err     error
}

func (c *V2Client) EnsureValidSession(ctx context.Context, force bool) (V2Session, error) {
	now := c.now()
	c.mu.RLock()
	sess := c.session
	c.mu.RUnlock()

	switch sess.State {
	case SessionStateUnknown, SessionStateSafeStopped, SessionStateReauthRequired, SessionStateLoggedOut:
		return sess, &V2Error{
			Stage:   StageLoginRefresh,
			Reason:  string(sess.State),
			Message: fmt.Sprintf("session is %s; manual official recovery required", sess.State),
		}
	case SessionStateRefreshing:
		c.refresh.mu.Lock()
		activeFlight := c.refresh.flight != nil
		c.refresh.mu.Unlock()
		if activeFlight {
			return c.refreshSingleFlight(ctx, sess.SessionVersion)
		}
		return sess, &V2Error{
			Stage:   StageLoginRefresh,
			Reason:  string(SessionStateUnknown),
			Message: "interrupted refresh detected; stopping safely",
		}
	}
	if !force && !sess.NeedsRefresh(now, c.refreshSkew) {
		return sess, nil
	}
	return c.refreshSingleFlight(ctx, sess.SessionVersion)
}

func (c *V2Client) refreshSingleFlight(ctx context.Context, expectedVersion int64) (V2Session, error) {
	c.refresh.mu.Lock()
	if f := c.refresh.flight; f != nil {
		c.refresh.mu.Unlock()
		select {
		case <-ctx.Done():
			return V2Session{}, &V2Error{Stage: StageLoginRefresh, Code: ConnectCodeCanceled, Err: ctx.Err()}
		case <-f.done:
			return f.session, f.err
		}
	}
	flight := &v2RefreshFlight{done: make(chan struct{})}
	c.refresh.flight = flight
	c.refresh.mu.Unlock()

	defer func() {
		c.refresh.mu.Lock()
		c.refresh.flight = nil
		close(flight.done)
		c.refresh.mu.Unlock()
	}()

	sess, err := c.doRefresh(ctx, expectedVersion)
	flight.session = sess
	flight.err = err
	return sess, err
}

func (c *V2Client) doRefresh(ctx context.Context, expectedVersion int64) (V2Session, error) {
	now := c.now()
	// Re-read persisted state before attempting refresh to respect concurrent updates
	// or a previously persisted UNKNOWN state.
	if c.store != nil {
		loaded, found, err := c.store.Load()
		if err != nil {
			return V2Session{}, &V2Error{Stage: StageLoginRefresh, Message: "load session before refresh", Err: err}
		}
		if found {
			c.mu.Lock()
			c.session = loaded
			c.mu.Unlock()
			if loaded.State == SessionStateUnknown || loaded.State == SessionStateSafeStopped || loaded.State == SessionStateReauthRequired {
				return loaded, &V2Error{Stage: StageLoginRefresh, Reason: string(loaded.State), Message: fmt.Sprintf("session is %s", loaded.State)}
			}
			if loaded.SessionVersion > expectedVersion && !loaded.NeedsRefresh(now, c.refreshSkew) {
				return loaded, nil
			}
		}
	}

	c.mu.Lock()
	current := c.session
	if current.RefreshExpired(now) {
		current.State = SessionStateReauthRequired
		current.LastErrorStage = StageLoginRefresh
		current.LastErrorReason = "refresh_token_missing_or_expired"
		current.UpdatedAt = now
		c.session = current
		c.mu.Unlock()
		if c.store != nil {
			_ = c.store.Save(current)
		}
		return current, &V2Error{
			Stage:   StageLoginRefresh,
			Reason:  "refresh_token_missing_or_expired",
			Message: "refresh token missing or expired; user re-login required",
		}
	}
	refreshToken := current.RefreshToken
	// Mark REFRESHING durably before transmitting the rotated refresh token.
	current.State = SessionStateRefreshing
	current.UpdatedAt = now
	c.session = current
	c.mu.Unlock()

	if c.store != nil {
		if err := c.store.Save(current); err != nil {
			return c.persistTerminalState(SessionStateUnknown, "save_refreshing_failed"), &V2Error{
				Stage:   StageLoginRefresh,
				Reason:  "save_refreshing_failed",
				Message: "failed to persist REFRESHING state",
				Err:     err,
			}
		}
	}

	resp, err := c.callRefreshSession(ctx, refreshToken)
	if err != nil {
		var verr *V2Error
		if errors.As(err, &verr) {
			if verr.IsTerminalAuth() {
				return c.persistTerminalState(SessionStateSafeStopped, verr.Reason), verr
			}
			if verr.RequiresReauth() {
				return c.persistTerminalState(SessionStateReauthRequired, verr.Reason), verr
			}
			if verr.IsForbidden() {
				return c.persistTerminalState(SessionStateSafeStopped, "forbidden_during_refresh"), verr
			}
			if verr.IsUnauthenticated() && verr.Reason == "SESSION_INVALID" {
				return c.persistTerminalState(SessionStateSafeStopped, verr.Reason), verr
			}
		}
		// Any timeout, network failure, or ambiguous error enters UNKNOWN.
		return c.persistTerminalState(SessionStateUnknown, "ambiguous_refresh_failure"), err
	}

	// Guard against incomplete or already-expired responses.
	if strings.TrimSpace(resp.Tokens.AccessToken) == "" {
		return c.persistTerminalState(SessionStateUnknown, "incomplete_refresh_response"), &V2Error{
			Stage:   StageLoginRefresh,
			Reason:  "incomplete_refresh_response",
			Message: "refresh response omitted access token",
		}
	}
	if !resp.Tokens.AccessTokenExpiresAt.IsZero() && !resp.Tokens.AccessTokenExpiresAt.After(c.now()) {
		return c.persistTerminalState(SessionStateUnknown, "expired_refresh_result"), &V2Error{
			Stage:   StageLoginRefresh,
			Reason:  "expired_refresh_result",
			Message: "refresh response returned an already-expired access token",
		}
	}

	c.mu.Lock()
	updated := c.session
	updated.AccessToken = resp.Tokens.AccessToken
	updated.AccessTokenExpiresAt = resp.Tokens.AccessTokenExpiresAt
	if strings.TrimSpace(resp.Tokens.RefreshToken) != "" {
		updated.RefreshToken = resp.Tokens.RefreshToken
	}
	if !resp.Tokens.RefreshTokenExpiresAt.IsZero() {
		updated.RefreshTokenExpiresAt = resp.Tokens.RefreshTokenExpiresAt
	}
	updated.State = SessionStateValid
	updated.SessionVersion++
	updated.LastErrorStage = ""
	updated.LastErrorReason = ""
	updated.UpdatedAt = c.now()
	c.mu.Unlock()

	if c.store != nil {
		if err := c.store.Save(updated); err != nil {
			// Server may have rotated the refresh token already; persist UNKNOWN
			// in memory and stop safely without resending.
			c.mu.Lock()
			c.session.State = SessionStateUnknown
			c.session.LastErrorStage = StageLoginRefresh
			c.session.LastErrorReason = "storage_write_failed_after_refresh"
			c.session.UpdatedAt = c.now()
			out := c.session
			c.mu.Unlock()
			return out, &V2Error{
				Stage:   StageLoginRefresh,
				Reason:  "storage_write_failed_after_refresh",
				Message: "failed to save refreshed session; marked UNKNOWN",
				Err:     err,
			}
		}
	}

	c.mu.Lock()
	c.session = updated
	c.mu.Unlock()
	return updated, nil
}

func (c *V2Client) persistTerminalState(st V2SessionState, reason string) V2Session {
	c.mu.Lock()
	c.session.State = st
	c.session.LastErrorStage = StageLoginRefresh
	c.session.LastErrorReason = reason
	c.session.UpdatedAt = c.now()
	out := c.session
	c.mu.Unlock()
	if c.store != nil {
		_ = c.store.Save(out)
	}
	return out
}
