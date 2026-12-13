package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// ProjectLegacyReplay retains complete replay records, including cached media
// references, without interpreting a cached post as a delivery receipt.
func (s *Store) ProjectLegacyReplay(ctx context.Context) (int, error) {
	tx, err := s.write.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var digest string
	var expected int
	if err := tx.QueryRowContext(ctx, `SELECT sha256,record_count FROM legacy_sources WHERE source_kind=?`, LegacyReplayCache).Scan(&digest, &expected); err != nil {
		return 0, fmt.Errorf("replay source is not staged: %w", err)
	}
	var priorDigest string
	var priorCount int
	err = tx.QueryRowContext(ctx, `SELECT sha256,record_count FROM legacy_projections WHERE source_kind=?`, LegacyReplayCache).Scan(&priorDigest, &priorCount)
	if err == nil {
		if priorDigest != digest || priorCount != expected {
			return 0, errors.New("staged replay changed after projection")
		}
		return priorCount, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT record_key,payload_json FROM legacy_records WHERE source_kind=? ORDER BY record_key`, LegacyReplayCache)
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
			Source struct {
				Platform  string `json:"platform"`
				Account   string `json:"account"`
				ContentID string `json:"content_id"`
			} `json:"source"`
		}
		if err = json.Unmarshal([]byte(raw), &record); err != nil {
			_ = rows.Close()
			return 0, errors.New("invalid replay record")
		}
		platform := strings.ToLower(strings.TrimSpace(record.Source.Platform))
		account := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(record.Source.Account, "@")))
		content := strings.ToLower(strings.TrimSpace(record.Source.ContentID))
		if platform == "" || account == "" || content == "" {
			_ = rows.Close()
			return 0, errors.New("replay record missing source identity")
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO collector_replay_cache(cache_key,source_key,content_id,record_json) VALUES(?,?,?,?)`, key, platform+":"+account, content, raw)
		if err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("insert replay record: %w", err)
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
		return 0, errors.New("replay projection count mismatch")
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO legacy_projections(source_kind,sha256,record_count) VALUES(?,?,?)`, LegacyReplayCache, digest, count); err != nil {
		return 0, err
	}
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	return count, nil
}
