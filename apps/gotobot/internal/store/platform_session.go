package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
)

var (
	ErrPlatformSessionNotFound             = errors.New("platform session not found")
	ErrPlatformSessionPaused               = errors.New("platform session paused")
	ErrPlatformSessionNotPaused            = errors.New("platform session is not paused")
	ErrPlatformSessionStaleGeneration      = errors.New("platform session generation is stale")
	ErrPlatformSessionUnapprovedGeneration = errors.New("platform session generation has not been approved")
	ErrPlatformSessionIdentityChanged      = errors.New("platform session account identity changed")
)

// PlatformSession represents one global request pool. Account-level login
// expiry must not be stored here: it must not block unrelated accounts.
type PlatformSession struct {
	PoolName    string
	Status      string // active | paused
	Generation  int64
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
	Generation    int64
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
// challenge, access_denied, source_changed, interrupted, or auth_expired.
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

func platformGenerationError(expected, actual int64) error {
	if expected < actual {
		return fmt.Errorf("%w: got %d, persisted %d", ErrPlatformSessionStaleGeneration, expected, actual)
	}
	return fmt.Errorf("%w: got %d, persisted %d", ErrPlatformSessionUnapprovedGeneration, expected, actual)
}

// EnsurePlatformSession creates a pool once. A later call, including a process
// restart with a higher config token, never changes its persisted generation or
// clears a pause. Only ResumePlatformSession can recover a paused pool.
func (s *Store) EnsurePlatformSession(ctx context.Context, pool string, initialGeneration int64) (PlatformSession, error) {
	if !validPlatformSessionKey(pool) || initialGeneration < 0 {
		return PlatformSession{}, errors.New("invalid platform pool name or generation")
	}
	if _, err := s.write.ExecContext(ctx, `INSERT INTO platform_sessions
 (pool_name,status,generation) VALUES (?,'active',?)
 ON CONFLICT(pool_name) DO NOTHING`, pool, initialGeneration); err != nil {
		return PlatformSession{}, err
	}
	return s.GetPlatformSession(ctx, pool)
}

func (s *Store) GetPlatformSession(ctx context.Context, pool string) (PlatformSession, error) {
	if !validPlatformSessionKey(pool) {
		return PlatformSession{}, errors.New("invalid platform pool name")
	}
	var result PlatformSession
	err := s.read.QueryRowContext(ctx, `SELECT pool_name,status,generation,pause_reason,paused_at,resumed_at
 FROM platform_sessions WHERE pool_name=?`, pool).Scan(
		&result.PoolName, &result.Status, &result.Generation, &result.PauseReason, &result.PausedAt, &result.ResumedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return PlatformSession{}, ErrPlatformSessionNotFound
	}
	return result, err
}

// CheckPlatformSession is a fail-closed snapshot gate to call before each
// Instagram request. The collector must still coordinate its single-owner lock
// and stop its own loops when the gate rejects a request.
func (s *Store) CheckPlatformSession(ctx context.Context, pool string, generation int64) error {
	if generation < 0 {
		return errors.New("negative platform session generation")
	}
	state, err := s.GetPlatformSession(ctx, pool)
	if err != nil {
		return err
	}
	if generation != state.Generation {
		return platformGenerationError(generation, state.Generation)
	}
	if state.Status != "active" {
		return ErrPlatformSessionPaused
	}
	return nil
}

// PausePlatformSession is an atomic generation-guarded global risk stop. A
// repeat pause does not overwrite the first cause or its timestamp.
func (s *Store) PausePlatformSession(ctx context.Context, pool string, generation int64, reason string) error {
	if !validPlatformSessionKey(pool) || generation < 0 || !validPlatformPauseReason(reason) {
		return errors.New("invalid platform pause request")
	}
	now := time.Now().UTC().Unix()
	result, err := s.write.ExecContext(ctx, `UPDATE platform_sessions
 SET status='paused',pause_reason=?,paused_at=?
 WHERE pool_name=? AND status='active' AND generation=?`, reason, now, pool, generation)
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
	if generation != state.Generation {
		return platformGenerationError(generation, state.Generation)
	}
	if state.Status == "paused" {
		return nil
	}
	return errors.New("platform pool cannot be paused in its current state")
}

// ResumePlatformSession is the explicit operator recovery action. Restart,
// Ensure, Check and credential rotation cannot invoke this transition.
// Requiring a greater generation and matching persisted pause closes races
// between simultaneous operators or stale worker processes.
func (s *Store) ResumePlatformSession(ctx context.Context, pool string, previousGeneration, nextGeneration int64) error {
	if !validPlatformSessionKey(pool) || previousGeneration < 0 || nextGeneration <= previousGeneration {
		return errors.New("platform recovery requires an incremented generation")
	}
	var runtimeExists bool
	if err := s.read.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='platform_session_runtime')`).Scan(&runtimeExists); err != nil {
		return err
	}
	guard := ""
	if runtimeExists {
		guard = ` AND NOT EXISTS (SELECT 1 FROM platform_session_runtime r WHERE r.pool_name=platform_sessions.pool_name AND (r.token<>'' OR r.interrupted=1))`
	}
	now := time.Now().UTC().Unix()
	result, err := s.write.ExecContext(ctx, `UPDATE platform_sessions
 SET status='active',generation=?,pause_reason='',resumed_at=?
 WHERE pool_name=? AND status='paused' AND generation=?`+guard, nextGeneration, now, pool, previousGeneration)
	if err != nil {
		return err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 1 {
		return nil
	}
	if runtimeExists {
		var busy bool
		if err = s.read.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM platform_session_runtime WHERE pool_name=? AND (token<>'' OR interrupted=1))`, pool).Scan(&busy); err != nil {
			return err
		}
		if busy {
			return ErrPlatformSessionBusy
		}
	}
	state, err := s.GetPlatformSession(ctx, pool)
	if err != nil {
		return err
	}
	if previousGeneration != state.Generation {
		return platformGenerationError(previousGeneration, state.Generation)
	}
	return ErrPlatformSessionNotPaused
}

// EnsurePlatformAccount provisions one immutable login identity. Reusing an
// account name with another login hash is rejected even after a generation bump.
// A pool must have been explicitly initialized before accounts are provisioned.
func (s *Store) EnsurePlatformAccount(ctx context.Context, pool, account, fingerprint string, initialGeneration int64) (PlatformAccount, error) {
	if !validPlatformSessionKey(pool) || !validPlatformSessionKey(account) ||
		!validPlatformSessionFingerprint(fingerprint) || initialGeneration < 0 {
		return PlatformAccount{}, errors.New("invalid platform account identity or generation")
	}
	_, err := s.write.ExecContext(ctx, `INSERT INTO platform_session_accounts
 (pool_name,account_id,fingerprint,status,generation)
 SELECT ?,?,?,'active',? WHERE EXISTS (SELECT 1 FROM platform_sessions WHERE pool_name=?)
 ON CONFLICT(pool_name,account_id) DO NOTHING`, pool, account, fingerprint, initialGeneration, pool)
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
	err := s.read.QueryRowContext(ctx, `SELECT pool_name,account_id,fingerprint,status,generation,pause_reason,paused_at,resumed_at,last_outcome,last_success_at,last_failure_at,last_used_at
 FROM platform_session_accounts WHERE pool_name=? AND account_id=?`, pool, account).Scan(
		&result.PoolName, &result.AccountID, &result.Fingerprint, &result.Status, &result.Generation,
		&result.PauseReason, &result.PausedAt, &result.ResumedAt, &result.LastOutcome, &result.LastSuccessAt, &result.LastFailureAt, &result.LastUsedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return PlatformAccount{}, ErrPlatformSessionNotFound
	}
	return result, err
}

// CheckPlatformAccount observes pool and account in one SQLite read snapshot.
// Both generations and the stable login identity must match. A pool pause
// stops all its accounts; an account pause leaves other accounts available.
func (s *Store) CheckPlatformAccount(ctx context.Context, pool, account, fingerprint string, poolGeneration, accountGeneration int64) error {
	if !validPlatformSessionKey(pool) || !validPlatformSessionKey(account) ||
		!validPlatformSessionFingerprint(fingerprint) || poolGeneration < 0 || accountGeneration < 0 {
		return errors.New("invalid platform account gate request")
	}
	var poolStatus, accountStatus, savedFingerprint string
	var savedPoolGeneration, savedAccountGeneration int64
	err := s.read.QueryRowContext(ctx, `SELECT p.status,p.generation,a.status,a.generation,a.fingerprint
 FROM platform_sessions p JOIN platform_session_accounts a ON a.pool_name=p.pool_name
 WHERE p.pool_name=? AND a.account_id=?`, pool, account).Scan(
		&poolStatus, &savedPoolGeneration, &accountStatus, &savedAccountGeneration, &savedFingerprint)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrPlatformSessionNotFound
	}
	if err != nil {
		return err
	}
	if poolGeneration != savedPoolGeneration {
		return platformGenerationError(poolGeneration, savedPoolGeneration)
	}
	if savedFingerprint != fingerprint {
		return ErrPlatformSessionIdentityChanged
	}
	if accountGeneration != savedAccountGeneration {
		return platformGenerationError(accountGeneration, savedAccountGeneration)
	}
	if poolStatus != "active" || accountStatus != "active" {
		return ErrPlatformSessionPaused
	}
	return nil
}

// PausePlatformAccount atomically blocks one login after auth_expired. It also
// checks the parent pool's generation so a pre-recovery worker cannot mutate
// the account after the pool has been explicitly recovered.
func (s *Store) PausePlatformAccount(ctx context.Context, pool, account string, poolGeneration, accountGeneration int64, reason string) error {
	if !validPlatformSessionKey(pool) || !validPlatformSessionKey(account) ||
		poolGeneration < 0 || accountGeneration < 0 || !validPlatformPauseReason(reason) {
		return errors.New("invalid platform account pause request")
	}
	now := time.Now().UTC().Unix()
	result, err := s.write.ExecContext(ctx, `UPDATE platform_session_accounts
 SET status='paused',pause_reason=?,paused_at=?
 WHERE pool_name=? AND account_id=? AND status='active' AND generation=?
 AND EXISTS (SELECT 1 FROM platform_sessions WHERE pool_name=? AND generation=?)`,
		reason, now, pool, account, accountGeneration, pool, poolGeneration)
	if err != nil {
		return err
	}
	if rows, err := result.RowsAffected(); err != nil || rows != 0 {
		return err
	}
	if err := s.checkPlatformMutations(ctx, pool, account, poolGeneration, accountGeneration, "paused"); err != nil {
		return err
	}
	return nil
}

// ResumePlatformAccount explicitly clears a single login pause with a higher
// account generation; it never clears the enclosing pool's global risk stop.
func (s *Store) ResumePlatformAccount(ctx context.Context, pool, account string, poolGeneration, previousGeneration, nextGeneration int64) error {
	if !validPlatformSessionKey(pool) || !validPlatformSessionKey(account) ||
		poolGeneration < 0 || previousGeneration < 0 || nextGeneration <= previousGeneration {
		return errors.New("platform account recovery requires an incremented generation")
	}
	now := time.Now().UTC().Unix()
	result, err := s.write.ExecContext(ctx, `UPDATE platform_session_accounts
 SET status='active',generation=?,pause_reason='',resumed_at=?
 WHERE pool_name=? AND account_id=? AND status='paused' AND generation=?
 AND EXISTS (SELECT 1 FROM platform_sessions WHERE pool_name=? AND generation=?)`,
		nextGeneration, now, pool, account, previousGeneration, pool, poolGeneration)
	if err != nil {
		return err
	}
	if rows, err := result.RowsAffected(); err != nil || rows != 0 {
		return err
	}
	return s.checkPlatformMutations(ctx, pool, account, poolGeneration, previousGeneration, "active")
}

func (s *Store) checkPlatformMutations(ctx context.Context, pool, account string, poolGeneration, accountGeneration int64, desiredStatus string) error {
	parent, err := s.GetPlatformSession(ctx, pool)
	if err != nil {
		return err
	}
	if parent.Generation != poolGeneration {
		return platformGenerationError(poolGeneration, parent.Generation)
	}
	state, err := s.GetPlatformAccount(ctx, pool, account)
	if err != nil {
		return err
	}
	if state.Generation != accountGeneration {
		return platformGenerationError(accountGeneration, state.Generation)
	}
	if state.Status == desiredStatus {
		if desiredStatus == "paused" {
			return nil
		}
		return ErrPlatformSessionNotPaused
	}
	return errors.New("platform account cannot transition in its current state")
}
