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

// ProjectLegacyArchive creates the searchable archive and dedupe index from
// staged records. It preserves the exact original record and source status;
// presence in seen_archive alone is never proof of completed delivery.
func (s *Store) ProjectLegacyArchive(ctx context.Context) (int, error) {
	tx, err := s.write.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var digest string
	var expected int
	if err := tx.QueryRowContext(ctx, `SELECT sha256,record_count FROM legacy_sources WHERE source_kind=?`, LegacyArchive).Scan(&digest, &expected); err != nil {
		return 0, fmt.Errorf("archive source is not staged: %w", err)
	}
	var priorDigest string
	var priorCount int
	err = tx.QueryRowContext(ctx, `SELECT sha256,record_count FROM legacy_projections WHERE source_kind=?`, LegacyArchive).Scan(&priorDigest, &priorCount)
	if err == nil {
		if digest != priorDigest || expected != priorCount {
			return 0, errors.New("staged archive changed after projection")
		}
		return priorCount, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT record_key,payload_json FROM legacy_records WHERE source_kind=? ORDER BY record_key`, LegacyArchive)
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
			Status    string    `json:"status"`
			TaskID    string    `json:"task_id"`
			CreatedAt time.Time `json:"created_at"`
		}
		if err = json.Unmarshal([]byte(raw), &record); err != nil {
			_ = rows.Close()
			return 0, errors.New("invalid archived record")
		}
		platform := strings.ToLower(strings.TrimSpace(record.Source.Platform))
		account := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(record.Source.Account, "@")))
		content := strings.ToLower(strings.TrimSpace(record.Source.ContentID))
		if platform == "" || account == "" || content == "" || record.Status == "" {
			_ = rows.Close()
			return 0, errors.New("archive record missing identity or status")
		}
		sourceKey := platform + ":" + account
		_, err = tx.ExecContext(ctx, `INSERT INTO collector_archive(archive_key,source_key,content_id,status,task_id,record_json) VALUES(?,?,?,?,?,?)`, key, sourceKey, content, record.Status, record.TaskID, raw)
		if err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("insert archive record: %w", err)
		}
		var seenAt int64
		if !record.CreatedAt.IsZero() {
			seenAt = record.CreatedAt.Unix()
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO seen_archive(source_key,content_id,is_baseline,seen_at) VALUES(?,?,?,?)`, sourceKey, content, record.Status == "baseline", seenAt)
		if err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("insert archive index: %w", err)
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
		return 0, errors.New("archive projection count mismatch")
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO legacy_projections(source_kind,sha256,record_count) VALUES(?,?,?)`, LegacyArchive, digest, count); err != nil {
		return 0, err
	}
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	return count, nil
}
