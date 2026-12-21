package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode"
)

var (
	ErrPlatformSessionNotFound        = errors.New("platform session not found")
	ErrPlatformSessionPaused          = errors.New("platform session paused")
	ErrPlatformSessionIdentityChanged = errors.New("platform session account identity changed")
)

// PlatformSession represents one global request pool. Account-level login
// expiry must not be stored here: it must not block unrelated accounts.
type PlatformSession struct {
	PoolName    string
	Status      string // active | paused
	PauseReason string
	PausedAt    int64
	ResumedAt   int64
}

// PlatformAccount is an independently gated account belonging to a pool.
// Fingerprint is a stable SHA-256 login identity digest, never a Cookie/token.
type PlatformAccount struct {
	PoolName      string
	AccountID     string
	Fingerprint   string
	Status        string // active | paused
	PauseReason   string
	PausedAt      int64
	ResumedAt     int64
	LastOutcome   string
	LastSuccessAt int64
	LastFailureAt int64
	LastUsedAt    int64
}

func validPlatformSessionKey(key string) bool {
	if len(key) == 0 || len(key) > 128 || strings.TrimSpace(key) != key {
		return false
	}
	return strings.IndexFunc(key, unicode.IsControl) == -1
}

func validPlatformSessionFingerprint(digest string) bool {
	if len(digest) != 64 {
		return false
	}
	for _, r := range digest {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// Persist only bounded, non-secret reason codes such as rate_limited,
// challenge, access_denied, source_changed, or auth_expired.
func validPlatformPauseReason(reason string) bool {
	if len(reason) == 0 || len(reason) > 64 {
		return false
	}
	for _, r := range reason {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' {
			return false
		}
	}
	return true
}

func (s *Store) EnsurePlatformSession(ctx context.Context, pool string) (PlatformSession, error) {
	if !validPlatformSessionKey(pool) {
		return PlatformSession{}, errors.New("invalid platform pool name")
	}
	if _, err := s.write.ExecContext(ctx, `INSERT INTO platform_sessions
 (pool_name,status) VALUES (?,'active')
 ON CONFLICT(pool_name) DO NOTHING`, pool); err != nil {
		return PlatformSession{}, err
	}
	return s.GetPlatformSession(ctx, pool)
}

func (s *Store) GetPlatformSession(ctx context.Context, pool string) (PlatformSession, error) {
	if !validPlatformSessionKey(pool) {
		return PlatformSession{}, errors.New("invalid platform pool name")
	}
	var result PlatformSession
	err := s.read.QueryRowContext(ctx, `SELECT pool_name,status,pause_reason,paused_at,resumed_at
 FROM platform_sessions WHERE pool_name=?`, pool).Scan(
		&result.PoolName, &result.Status, &result.PauseReason, &result.PausedAt, &result.ResumedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return PlatformSession{}, ErrPlatformSessionNotFound
	}
	return result, err
}

func (s *Store) PausePlatformSession(ctx context.Context, pool string, reason string) error {
	if !validPlatformSessionKey(pool) || !validPlatformPauseReason(reason) {
		return errors.New("invalid platform pause request")
	}
	now := time.Now().UTC().Unix()
	result, err := s.write.ExecContext(ctx, `UPDATE platform_sessions
 SET status='paused',pause_reason=?,paused_at=?
 WHERE pool_name=? AND status='active'`, reason, now, pool)
	if err != nil {
		return err
	}
	if rows, err := result.RowsAffected(); err != nil || rows != 0 {
		return err
	}
	state, err := s.GetPlatformSession(ctx, pool)
	if err != nil {
		return err
	}
	if state.Status == "paused" {
		return nil
	}
	return errors.New("platform pool cannot be paused in its current state")
}

func (s *Store) EnsurePlatformAccount(ctx context.Context, pool, account, fingerprint string) (PlatformAccount, error) {
	if !validPlatformSessionKey(pool) || !validPlatformSessionKey(account) ||
		!validPlatformSessionFingerprint(fingerprint) {
		return PlatformAccount{}, errors.New("invalid platform account identity")
	}
	_, err := s.write.ExecContext(ctx, `INSERT INTO platform_session_accounts
 (pool_name,account_id,fingerprint,status)
 SELECT ?,?,?,'active' WHERE EXISTS (SELECT 1 FROM platform_sessions WHERE pool_name=?)
 ON CONFLICT(pool_name,account_id) DO NOTHING`, pool, account, fingerprint, pool)
	if err != nil {
		return PlatformAccount{}, err
	}
	state, err := s.GetPlatformAccount(ctx, pool, account)
	if err != nil {
		return PlatformAccount{}, err
	}
	if state.Fingerprint != fingerprint {
		return PlatformAccount{}, ErrPlatformSessionIdentityChanged
	}
	return state, nil
}

func (s *Store) GetPlatformAccount(ctx context.Context, pool, account string) (PlatformAccount, error) {
	if !validPlatformSessionKey(pool) || !validPlatformSessionKey(account) {
		return PlatformAccount{}, errors.New("invalid platform account identity")
	}
	var result PlatformAccount
	err := s.read.QueryRowContext(ctx, `SELECT pool_name,account_id,fingerprint,status,pause_reason,paused_at,resumed_at,last_outcome,last_success_at,last_failure_at,last_used_at
 FROM platform_session_accounts WHERE pool_name=? AND account_id=?`, pool, account).Scan(
		&result.PoolName, &result.AccountID, &result.Fingerprint, &result.Status,
		&result.PauseReason, &result.PausedAt, &result.ResumedAt, &result.LastOutcome, &result.LastSuccessAt, &result.LastFailureAt, &result.LastUsedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return PlatformAccount{}, ErrPlatformSessionNotFound
	}
	return result, err
}

func (s *Store) PausePlatformAccount(ctx context.Context, pool, account, reason string) error {
	if !validPlatformSessionKey(pool) || !validPlatformSessionKey(account) || !validPlatformPauseReason(reason) {
		return errors.New("invalid platform account pause request")
	}
	_, err := s.write.ExecContext(ctx, `UPDATE platform_session_accounts SET status='paused',pause_reason=?,paused_at=? WHERE pool_name=? AND account_id=? AND status='active'`, reason, time.Now().Unix(), pool, account)
	if err != nil {
		return err
	}
	a, err := s.GetPlatformAccount(ctx, pool, account)
	if err != nil {
		return err
	}
	if a.Status != "paused" {
		return errors.New("platform account cannot be paused")
	}
	return nil
}
