package store

import (
	"context"
	"database/sql"
)

type CollectorStateRow struct {
	SourceKey  string
	RecordJSON string
}

func (s *Store) PutCollectorState(ctx context.Context, row CollectorStateRow) error {
	_, err := s.write.ExecContext(ctx, `INSERT INTO collector_state(source_key,record_json) VALUES(?,?) ON CONFLICT(source_key) DO UPDATE SET record_json=excluded.record_json`, row.SourceKey, row.RecordJSON)
	return err
}

func (s *Store) GetCollectorState(ctx context.Context, key string) (CollectorStateRow, bool, error) {
	var row CollectorStateRow
	err := s.read.QueryRowContext(ctx, `SELECT source_key,record_json FROM collector_state WHERE source_key=?`, key).Scan(&row.SourceKey, &row.RecordJSON)
	if err == sql.ErrNoRows {
		return CollectorStateRow{}, false, nil
	}
	return row, err == nil, err
}

func (s *Store) ListCollectorState(ctx context.Context) ([]CollectorStateRow, error) {
	rows, err := s.read.QueryContext(ctx, `SELECT source_key,record_json FROM collector_state ORDER BY source_key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]CollectorStateRow, 0)
	for rows.Next() {
		var row CollectorStateRow
		if err := rows.Scan(&row.SourceKey, &row.RecordJSON); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}
