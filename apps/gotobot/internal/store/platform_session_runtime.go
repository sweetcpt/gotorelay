package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"
)

var (
	ErrPlatformSessionBusy             = errors.New("platform session is busy")
	ErrPlatformSessionInterrupted      = errors.New("platform session has interrupted work")
	ErrPlatformSessionDiscoveryClaimed = errors.New("platform discovery already claimed")
	ErrPlatformSessionLeaseLost        = errors.New("platform session lease lost")
)

// PlatformSessionClaim identifies one durable execution. It contains no credentials.
type PlatformSessionClaim struct {
	PoolName, AccountID, Token        string
	PoolGeneration, AccountGeneration int64
}

type PlatformSessionRuntimeState struct {
	PoolName, Token, AccountID, OperationKey string
	PoolGeneration, AccountGeneration        int64
	NextRequestAt, StartedAt                 int64
	Interrupted                              bool
}

// MigratePlatformSessionRuntime adds independent durable execution and discovery
// tables without changing the shared base schema. Repeat calls are safe.
func (s *Store) MigratePlatformSessionRuntime(ctx context.Context) error {
	_, err := s.write.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS platform_session_runtime (
 pool_name TEXT PRIMARY KEY REFERENCES platform_sessions(pool_name) ON DELETE CASCADE,
 token TEXT NOT NULL DEFAULT '',
 account_id TEXT NOT NULL DEFAULT '',
 operation_key TEXT NOT NULL DEFAULT '',
 pool_generation INTEGER NOT NULL DEFAULT 0,
 account_generation INTEGER NOT NULL DEFAULT 0,
 next_request_at INTEGER NOT NULL DEFAULT 0,
 interrupted INTEGER NOT NULL DEFAULT 0 CHECK(interrupted IN (0,1)),
 started_at INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS platform_session_discoveries (
 pool_name TEXT NOT NULL REFERENCES platform_sessions(pool_name) ON DELETE CASCADE,
 operation_key TEXT NOT NULL,
 claimed_at INTEGER NOT NULL,
 PRIMARY KEY (pool_name,operation_key)
); `)
	return err
}

func (s *Store) GetPlatformSessionRuntime(ctx context.Context, pool string) (PlatformSessionRuntimeState, error) {
	if !validPlatformSessionKey(pool) {
		return PlatformSessionRuntimeState{}, errors.New("invalid platform pool name")
	}
	if err := s.MigratePlatformSessionRuntime(ctx); err != nil {
		return PlatformSessionRuntimeState{}, err
	}
	var state PlatformSessionRuntimeState
	var interrupted int
	err := s.read.QueryRowContext(ctx, `SELECT pool_name,token,account_id,operation_key,pool_generation,account_generation,next_request_at,interrupted,started_at FROM platform_session_runtime WHERE pool_name=?`, pool).Scan(
		&state.PoolName, &state.Token, &state.AccountID, &state.OperationKey, &state.PoolGeneration, &state.AccountGeneration, &state.NextRequestAt, &interrupted, &state.StartedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return PlatformSessionRuntimeState{PoolName: pool}, nil
	}
	state.Interrupted = interrupted != 0
	return state, err
}

// ClaimPlatformSession atomically compares both generation tokens, checks
// account identity/pause and claims the pool before starting an external child.
// A persisted in-flight marker deliberately survives crashes; a new process
// never guesses that the external side effect finished.
func (s *Store) ClaimPlatformSession(ctx context.Context, pool, account, fingerprint string, poolGeneration, accountGeneration int64, operation string, discoveryInterval time.Duration) (PlatformSessionClaim, error) {
	if !validPlatformSessionKey(pool) || !validPlatformSessionKey(account) || !validPlatformSessionFingerprint(fingerprint) ||
		poolGeneration < 0 || accountGeneration < 0 || !validPlatformSessionKey(operation) || discoveryInterval < 0 {
		return PlatformSessionClaim{}, errors.New("invalid platform session claim")
	}
	if err := s.MigratePlatformSessionRuntime(ctx); err != nil {
		return PlatformSessionClaim{}, err
	}
	tx, err := s.write.BeginTx(ctx, nil)
	if err != nil {
		return PlatformSessionClaim{}, err
	}
	defer tx.Rollback()
	var ps, as, savedFingerprint string
	var pg, ag int64
	err = tx.QueryRowContext(ctx, `SELECT p.status,p.generation,a.status,a.generation,a.fingerprint FROM platform_sessions p
 JOIN platform_session_accounts a ON a.pool_name=p.pool_name WHERE p.pool_name=? AND a.account_id=?`, pool, account).
		Scan(&ps, &pg, &as, &ag, &savedFingerprint)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return PlatformSessionClaim{}, ErrPlatformSessionNotFound
		}
		return PlatformSessionClaim{}, err
	}
	if pg != poolGeneration {
		return PlatformSessionClaim{}, platformGenerationError(poolGeneration, pg)
	}
	if ag != accountGeneration {
		return PlatformSessionClaim{}, platformGenerationError(accountGeneration, ag)
	}
	if savedFingerprint != fingerprint {
		return PlatformSessionClaim{}, ErrPlatformSessionIdentityChanged
	}
	if ps != "active" || as != "active" {
		return PlatformSessionClaim{}, ErrPlatformSessionPaused
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO platform_session_runtime(pool_name) VALUES (?) ON CONFLICT(pool_name) DO NOTHING`, pool); err != nil {
		return PlatformSessionClaim{}, err
	}
	var active string
	var interrupted int
	var next int64
	if err = tx.QueryRowContext(ctx, `SELECT token,interrupted,next_request_at FROM platform_session_runtime WHERE pool_name=?`, pool).Scan(&active, &interrupted, &next); err != nil {
		return PlatformSessionClaim{}, err
	}
	if interrupted != 0 {
		return PlatformSessionClaim{}, ErrPlatformSessionInterrupted
	}
	if active != "" {
		return PlatformSessionClaim{}, ErrPlatformSessionBusy
	}
	now := time.Now().UTC().UnixNano()
	if next > now {
		return PlatformSessionClaim{}, ErrPlatformSessionBusy
	}
	if discoveryInterval > 0 {
		var last int64
		err = tx.QueryRowContext(ctx, `SELECT claimed_at FROM platform_session_discoveries WHERE pool_name=? AND operation_key=?`, pool, operation).Scan(&last)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return PlatformSessionClaim{}, err
		}
		if err == nil && last > 0 && now-last < int64(discoveryInterval) {
			return PlatformSessionClaim{}, ErrPlatformSessionDiscoveryClaimed
		}
	}
	var random [16]byte
	if _, err = rand.Read(random[:]); err != nil {
		return PlatformSessionClaim{}, err
	}
	token := hex.EncodeToString(random[:])
	res, err := tx.ExecContext(ctx, `UPDATE platform_session_runtime SET token=?,account_id=?,operation_key=?,pool_generation=?,account_generation=?,started_at=?
 WHERE pool_name=? AND token='' AND interrupted=0`, token, account, operation, poolGeneration, accountGeneration, now, pool)
	if err != nil {
		return PlatformSessionClaim{}, err
	}
	if count, _ := res.RowsAffected(); count != 1 {
		return PlatformSessionClaim{}, ErrPlatformSessionBusy
	}
	if discoveryInterval > 0 {
		if _, err = tx.ExecContext(ctx, `INSERT INTO platform_session_discoveries(pool_name,operation_key,claimed_at) VALUES(?,?,?)
   ON CONFLICT(pool_name,operation_key) DO UPDATE SET claimed_at=excluded.claimed_at`, pool, operation, now); err != nil {
			return PlatformSessionClaim{}, err
		}
	}
	if err = tx.Commit(); err != nil {
		return PlatformSessionClaim{}, err
	}
	return PlatformSessionClaim{PoolName: pool, AccountID: account, Token: token, PoolGeneration: poolGeneration, AccountGeneration: accountGeneration}, nil
}

// CompletePlatformSession clears a lease only after an observed child exit.
// unconfirmed means that termination or output was not proved and quarantines
// the pool until an operator explicitly reviews the interruption.
func (s *Store) CompletePlatformSession(ctx context.Context, claim PlatformSessionClaim, unconfirmed bool, delay time.Duration) error {
	if claim.Token == "" || delay < 0 {
		return errors.New("invalid session completion")
	}
	now := time.Now().UTC().UnixNano()
	pause := 0
	if unconfirmed {
		pause = 1
	}
	next := now + int64(delay)
	result, err := s.write.ExecContext(ctx, `UPDATE platform_session_runtime
 SET token='',account_id='',operation_key='',started_at=0,interrupted=?,next_request_at=?
 WHERE pool_name=? AND token=? AND account_id=? AND pool_generation=? AND account_generation=?`,
		pause, next, claim.PoolName, claim.Token, claim.AccountID, claim.PoolGeneration, claim.AccountGeneration)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n != 1 {
		return ErrPlatformSessionLeaseLost
	}
	if unconfirmed {
		return s.PausePlatformSession(ctx, claim.PoolName, claim.PoolGeneration, "interrupted")
	}
	return nil
}

// ResetPlatformSessionInterruption is an explicit operator action. It never
// resumes a paused pool; caller must independently verify an in-flight child is
// gone, then invoke the regular generation-based recovery.
func (s *Store) ResetPlatformSessionInterruption(ctx context.Context, pool string, generation int64) error {
	if !validPlatformSessionKey(pool) || generation < 0 {
		return errors.New("invalid interruption recovery")
	}
	result, err := s.write.ExecContext(ctx, `UPDATE platform_session_runtime SET interrupted=0,token='',account_id='',operation_key='',started_at=0,next_request_at=0
 WHERE pool_name=? AND (interrupted=1 OR token<>'') AND EXISTS
 (SELECT 1 FROM platform_sessions WHERE pool_name=? AND status='paused' AND generation=?)`, pool, pool, generation)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n != 1 {
		return ErrPlatformSessionInterrupted
	}
	return nil
}
