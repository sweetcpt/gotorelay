package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

var (
	ErrPlatformSessionBusy             = errors.New("platform session is busy")
	ErrPlatformSessionDiscoveryClaimed = errors.New("platform discovery already claimed")
)

// Old installations have extra columns. Only the cooldown is used at runtime.
func (s *Store) MigratePlatformSessionRuntime(ctx context.Context) error {
	tx, err := s.write.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS platform_session_runtime (
 pool_name TEXT PRIMARY KEY REFERENCES platform_sessions(pool_name) ON DELETE CASCADE,
 next_request_at INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS platform_session_discoveries (
 pool_name TEXT NOT NULL REFERENCES platform_sessions(pool_name) ON DELETE CASCADE,
 operation_key TEXT NOT NULL,
 claimed_at INTEGER NOT NULL,
 PRIMARY KEY (pool_name,operation_key)
);
UPDATE platform_sessions SET status='active',pause_reason='',paused_at=0
 WHERE pool_name='instagram_shared' AND pause_reason IN ('interrupted','generation_review');
UPDATE platform_session_accounts SET status='active',pause_reason='',paused_at=0
 WHERE pool_name='instagram_shared' AND pause_reason IN ('interrupted','generation_review');`)
	if err != nil {
		return err
	}
	var legacy bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pragma_table_info('platform_session_runtime') WHERE name='token')`).Scan(&legacy); err != nil {
		return err
	}
	if legacy {
		if _, err = tx.ExecContext(ctx, `UPDATE platform_session_runtime SET token='',account_id='',operation_key='',started_at=0,interrupted=0
 WHERE pool_name='instagram_shared' AND (token<>'' OR interrupted<>0 OR started_at<>0 OR account_id<>'' OR operation_key<>'');`); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) NextPlatformRequest(ctx context.Context, pool string) (int64, error) {
	var next int64
	err := s.read.QueryRowContext(ctx, `SELECT next_request_at FROM platform_session_runtime WHERE pool_name=?`, pool).Scan(&next)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return next, err
}

// The caller serializes requests. Persist only rate limits and discovery history.
func (s *Store) CheckPlatformPacing(ctx context.Context, pool, op string, interval time.Duration) error {
	if !validPlatformSessionKey(op) || interval < 0 {
		return errors.New("invalid platform operation")
	}
	next, err := s.NextPlatformRequest(ctx, pool)
	if err != nil {
		return err
	}
	now := time.Now().UnixNano()
	if next > now {
		return ErrPlatformSessionBusy
	}
	if interval == 0 {
		return nil
	}
	res, err := s.write.ExecContext(ctx, `INSERT INTO platform_session_discoveries(pool_name,operation_key,claimed_at) VALUES(?,?,?)
 ON CONFLICT(pool_name,operation_key) DO UPDATE SET claimed_at=excluded.claimed_at WHERE claimed_at<=?`, pool, op, now, now-int64(interval))
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return ErrPlatformSessionDiscoveryClaimed
	}
	return err
}
func (s *Store) SetPlatformCooldown(ctx context.Context, pool string, delay time.Duration) error {
	_, err := s.write.ExecContext(ctx, `INSERT INTO platform_session_runtime(pool_name,next_request_at) VALUES(?,?) ON CONFLICT(pool_name) DO UPDATE SET next_request_at=excluded.next_request_at`, pool, time.Now().Add(delay).UnixNano())
	return err
}
