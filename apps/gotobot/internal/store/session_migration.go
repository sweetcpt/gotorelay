package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

func (s *Store) ProjectLegacyPlatformSession(ctx context.Context) (int, error) {
	tx, err := s.write.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	digest, expected, prior, err := projectionState(ctx, tx, LegacyPlatformSession)
	if err != nil {
		return 0, err
	}
	if prior >= 0 {
		return prior, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT record_key,payload_json FROM legacy_records WHERE source_kind=?`, LegacyPlatformSession)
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
		var state struct {
			Version          int    `json:"version"`
			SessionID        string `json:"session_id"`
			Status           string `json:"status"`
			Reason           string `json:"reason"`
			PausedAt         string `json:"paused_at"`
			ResumeGeneration int    `json:"resume_generation"`
		}
		if err = json.Unmarshal([]byte(raw), &state); err != nil {
			_ = rows.Close()
			return 0, errors.New("invalid platform session record")
		}
		state.SessionID = strings.TrimSpace(state.SessionID)
		state.Status = strings.TrimSpace(state.Status)
		if state.Version != 1 || state.SessionID == "" || state.SessionID != key || (state.Status != "ready" && state.Status != "paused") || state.ResumeGeneration < 0 {
			_ = rows.Close()
			return 0, errors.New("invalid platform session state")
		}
		generation := state.ResumeGeneration
		if generation < 1 {
			generation = 1
		}
		status := "active"
		if state.Status == "paused" {
			status = "paused"
		}
		var pausedAt int64
		if strings.TrimSpace(state.PausedAt) != "" {
			parsed, parseErr := time.Parse(time.RFC3339Nano, state.PausedAt)
			if parseErr != nil {
				_ = rows.Close()
				return 0, errors.New("invalid platform session paused_at")
			}
			pausedAt = parsed.Unix()
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO platform_sessions(pool_name,status,generation,pause_reason,paused_at,resumed_at) VALUES(?,?,?,?,?,0)`, state.SessionID, status, generation, state.Reason, pausedAt)
		if err != nil {
			_ = rows.Close()
			return 0, err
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
		return 0, errors.New("platform session projection count mismatch")
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO legacy_projections(source_kind,sha256,record_count) VALUES(?,?,?)`, LegacyPlatformSession, digest, count); err != nil {
		return 0, err
	}
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	return count, nil
}
