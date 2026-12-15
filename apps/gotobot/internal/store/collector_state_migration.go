package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ProjectLegacyCollectorState imports per-source cursors and baseline markers.
// A baseline marker is operational state: dropping it can reclassify old posts
// as new work after a restart, so every record is retained and count-verified.
func (s *Store) ProjectLegacyCollectorState(ctx context.Context) (int, error) {
	tx, err := s.write.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var digest string
	var expected int
	if err := tx.QueryRowContext(ctx, `SELECT sha256,record_count FROM legacy_sources WHERE source_kind=?`, LegacyCollectorState).Scan(&digest, &expected); err != nil {
		return 0, fmt.Errorf("collector state source is not staged: %w", err)
	}
	var priorDigest string
	var priorCount int
	err = tx.QueryRowContext(ctx, `SELECT sha256,record_count FROM legacy_projections WHERE source_kind=?`, LegacyCollectorState).Scan(&priorDigest, &priorCount)
	if err == nil {
		if priorDigest != digest || priorCount != expected {
			return 0, errors.New("staged collector state changed after projection")
		}
		return priorCount, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT record_key,payload_json FROM legacy_records WHERE source_kind=? ORDER BY record_key`, LegacyCollectorState)
	if err != nil {
		return 0, err
	}
	count := 0
	for rows.Next() {
		var key, raw string
		if err = rows.Scan(&key, &raw); err != nil {
			_ = rows.Close()
			return 0, err
		}
		var record struct {
			SourceKey       string    `json:"source_key"`
			Cursor          string    `json:"cursor,omitempty"`
			BaselineReady   bool      `json:"baseline_ready"`
			LastSuccessAt   time.Time `json:"last_success_at,omitempty"`
			LastError       string    `json:"last_error,omitempty"`
			NextAllowedAt   time.Time `json:"next_allowed_at,omitempty"`
			ConsecutiveFail int       `json:"consecutive_failures,omitempty"`
			UpdatedAt       time.Time `json:"updated_at"`
		}
		if err = json.Unmarshal([]byte(raw), &record); err != nil {
			_ = rows.Close()
			return 0, errors.New("invalid collector state record")
		}
		if strings.TrimSpace(key) == "" || record.SourceKey != key || strings.TrimSpace(record.SourceKey) != record.SourceKey || record.ConsecutiveFail < 0 {
			_ = rows.Close()
			return 0, errors.New("collector state record identity or counters are invalid")
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO collector_state(source_key,record_json) VALUES(?,?)`, key, raw); err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("insert collector state: %w", err)
		}
		count++
	}
	if err = rows.Err(); err != nil {
		_ = rows.Close()
		return 0, err
	}
	if err = rows.Close(); err != nil {
		return 0, err
	}
	if count != expected {
		return 0, errors.New("collector state projection count mismatch")
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO legacy_projections(source_kind,sha256,record_count) VALUES(?,?,?)`, LegacyCollectorState, digest, count); err != nil {
		return 0, err
	}
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	return count, nil
}
