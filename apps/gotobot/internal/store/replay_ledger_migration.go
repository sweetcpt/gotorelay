package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// ProjectLegacyReplayLedger imports the per-target replay run ledger. Message
// send markers are kept individually so a crash at the Telegram boundary stays
// visible as an uncertain item after restart.
func (s *Store) ProjectLegacyReplayLedger(ctx context.Context) (int, error) {
	tx, err := s.write.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	digest, expected, prior, err := projectionState(ctx, tx, LegacyReplayLedger)
	if err != nil {
		return 0, err
	}
	if prior >= 0 {
		return prior, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT record_key,payload_json FROM legacy_records WHERE source_kind=? ORDER BY record_key`, LegacyReplayLedger)
	if err != nil {
		return 0, err
	}
	count := 0
	for rows.Next() {
		var key, raw string
		if err := rows.Scan(&key, &raw); err != nil {
			_ = rows.Close()
			return 0, err
		}
		var record replayLedgerRecord
		if err := json.Unmarshal([]byte(raw), &record); err != nil {
			_ = rows.Close()
			return 0, errors.New("invalid legacy replay ledger record")
		}
		if strings.TrimSpace(record.ID) == "" || record.ID != key || strings.TrimSpace(record.SourceKey) == "" || strings.TrimSpace(record.RoomID) == "" || strings.TrimSpace(record.TargetID) == "" || strings.TrimSpace(record.Status) == "" {
			_ = rows.Close()
			return 0, errors.New("legacy replay ledger record has invalid identity or status")
		}
		if len(record.Target) == 0 {
			record.Target = json.RawMessage(`{}`)
		}
		if record.Messages == nil {
			record.Messages = map[string]json.RawMessage{}
		}
		if err := putReplayLedgerRecord(ctx, tx, record); err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("project legacy replay record %s: %w", key, err)
		}
		count++
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, err
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	if count != expected {
		return 0, errors.New("replay ledger projection count mismatch")
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO legacy_projections(source_kind,sha256,record_count) VALUES(?,?,?)`, LegacyReplayLedger, digest, count); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return count, nil
}
