package store

import (
	"context"
	"database/sql"
	"time"
)

type CollectorArchiveRow struct {
	ArchiveKey string
	SourceKey  string
	ContentID  string
	Status     string
	TaskID     string
	RecordJSON string
}

func (s *Store) ClaimCollectorArchiveLiveNotice(ctx context.Context, key string, at time.Time) (bool, error) {
	res, err := s.write.ExecContext(ctx, `UPDATE collector_archive SET record_json=json_set(record_json,'$.live_notified',json('true'),'$.updated_at',?) WHERE archive_key=? AND COALESCE(json_extract(record_json,'$.live_notified'),0)<>1`, at.UTC().Format(time.RFC3339Nano), key)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (s *Store) PutCollectorArchive(ctx context.Context, row CollectorArchiveRow) error {
	_, err := s.write.ExecContext(ctx, `INSERT INTO collector_archive(archive_key,source_key,content_id,status,task_id,record_json)
VALUES(?,?,?,?,?,?) ON CONFLICT(archive_key) DO UPDATE SET source_key=excluded.source_key,content_id=excluded.content_id,status=excluded.status,task_id=excluded.task_id,record_json=excluded.record_json`,
		row.ArchiveKey, row.SourceKey, row.ContentID, row.Status, row.TaskID, row.RecordJSON)
	return err
}

func (s *Store) GetCollectorArchive(ctx context.Context, archiveKey string) (CollectorArchiveRow, bool, error) {
	var row CollectorArchiveRow
	err := s.read.QueryRowContext(ctx, `SELECT archive_key,source_key,content_id,status,task_id,record_json FROM collector_archive WHERE archive_key=?`, archiveKey).
		Scan(&row.ArchiveKey, &row.SourceKey, &row.ContentID, &row.Status, &row.TaskID, &row.RecordJSON)
	if err == sql.ErrNoRows {
		return CollectorArchiveRow{}, false, nil
	}
	return row, err == nil, err
}

func (s *Store) ListCollectorArchive(ctx context.Context) ([]CollectorArchiveRow, error) {
	rows, err := s.read.QueryContext(ctx, `SELECT archive_key,source_key,content_id,status,task_id,record_json FROM collector_archive ORDER BY archive_key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]CollectorArchiveRow, 0)
	for rows.Next() {
		var row CollectorArchiveRow
		if err := rows.Scan(&row.ArchiveKey, &row.SourceKey, &row.ContentID, &row.Status, &row.TaskID, &row.RecordJSON); err != nil {
			return nil, err
		}
		result = append(result, row)
	}
	return result, rows.Err()
}

func (s *Store) PutCollectorArchiveBatchIfAbsent(ctx context.Context, rows []CollectorArchiveRow) (int, error) {
	tx, err := s.write.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	inserted := 0
	for _, row := range rows {
		res, err := tx.ExecContext(ctx, `INSERT INTO collector_archive(archive_key,source_key,content_id,status,task_id,record_json) VALUES(?,?,?,?,?,?) ON CONFLICT(archive_key) DO NOTHING`, row.ArchiveKey, row.SourceKey, row.ContentID, row.Status, row.TaskID, row.RecordJSON)
		if err != nil {
			return 0, err
		}
		n, _ := res.RowsAffected()
		inserted += int(n)
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return inserted, nil
}
