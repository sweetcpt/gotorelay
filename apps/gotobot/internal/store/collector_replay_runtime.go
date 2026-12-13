package store

import (
	"context"
	"database/sql"
)

type CollectorReplayRow struct {
	CacheKey    string
	SourceKey   string
	ContentID   string
	RecordJSON  string
	PublishedAt int64
}

func (s *Store) PutCollectorReplay(ctx context.Context, row CollectorReplayRow) error {
	tx, err := s.write.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `INSERT INTO collector_replay_cache(cache_key,source_key,content_id,record_json)
VALUES(?,?,?,?) ON CONFLICT(cache_key) DO UPDATE SET source_key=excluded.source_key,content_id=excluded.content_id,record_json=excluded.record_json`, row.CacheKey, row.SourceKey, row.ContentID, row.RecordJSON)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO collector_replay_meta(cache_key,published_at) VALUES(?,?) ON CONFLICT(cache_key) DO UPDATE SET published_at=CASE WHEN excluded.published_at=0 THEN collector_replay_meta.published_at ELSE excluded.published_at END`, row.CacheKey, row.PublishedAt); err != nil {
		return err
	}
	return tx.Commit()
}

// PutCollectorReplayBatch commits a complete prepared batch atomically.
func (s *Store) PutCollectorReplayBatch(ctx context.Context, batch []CollectorReplayRow) error {
	return s.PutCollectorReplayStream(ctx, func(write func(CollectorReplayRow) error) error {
		for _, row := range batch {
			if err := write(row); err != nil {
				return err
			}
		}
		return nil
	})
}

// PutCollectorReplayStream writes local records atomically as they are produced.
func (s *Store) PutCollectorReplayStream(ctx context.Context, produce func(func(CollectorReplayRow) error) error) error {
	tx, err := s.write.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := produce(func(row CollectorReplayRow) error {
		_, err = tx.ExecContext(ctx, `INSERT INTO collector_replay_cache(cache_key,source_key,content_id,record_json) VALUES(?,?,?,?)
		ON CONFLICT(cache_key) DO UPDATE SET source_key=excluded.source_key,content_id=excluded.content_id,record_json=excluded.record_json`, row.CacheKey, row.SourceKey, row.ContentID, row.RecordJSON)
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO collector_replay_meta(cache_key,published_at) VALUES(?,?) ON CONFLICT(cache_key) DO UPDATE SET published_at=CASE WHEN excluded.published_at=0 THEN collector_replay_meta.published_at ELSE excluded.published_at END`, row.CacheKey, row.PublishedAt); err != nil {
			return err
		}
		return nil
	}); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) GetCollectorReplay(ctx context.Context, cacheKey string) (CollectorReplayRow, bool, error) {
	var row CollectorReplayRow
	err := s.read.QueryRowContext(ctx, `SELECT c.cache_key,c.source_key,c.content_id,c.record_json,COALESCE(m.published_at,0) FROM collector_replay_cache c LEFT JOIN collector_replay_meta m ON m.cache_key=c.cache_key WHERE c.cache_key=?`, cacheKey).Scan(&row.CacheKey, &row.SourceKey, &row.ContentID, &row.RecordJSON, &row.PublishedAt)
	if err == sql.ErrNoRows {
		return CollectorReplayRow{}, false, nil
	}
	return row, err == nil, err
}

func (s *Store) ListCollectorReplayBySource(ctx context.Context, sourceKey string) ([]CollectorReplayRow, error) {
	rows, err := s.read.QueryContext(ctx, `SELECT c.cache_key,c.source_key,c.content_id,c.record_json,COALESCE(m.published_at,0) FROM collector_replay_cache c LEFT JOIN collector_replay_meta m ON m.cache_key=c.cache_key WHERE c.source_key=? ORDER BY c.content_id`, sourceKey)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]CollectorReplayRow, 0)
	for rows.Next() {
		var row CollectorReplayRow
		if err := rows.Scan(&row.CacheKey, &row.SourceKey, &row.ContentID, &row.RecordJSON, &row.PublishedAt); err != nil {
			return nil, err
		}
		result = append(result, row)
	}
	return result, rows.Err()
}

func (s *Store) CountCollectorReplayBySource(ctx context.Context, sourceKey string) (int, error) {
	var n int
	err := s.read.QueryRowContext(ctx, `SELECT count(*) FROM collector_replay_cache WHERE source_key=?`, sourceKey).Scan(&n)
	return n, err
}

func (s *Store) ListCollectorReplayRooms(ctx context.Context) (map[string]int, error) {
	rows, err := s.read.QueryContext(ctx, `SELECT source_key,count(*) FROM collector_replay_cache GROUP BY source_key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[string]int{}
	for rows.Next() {
		var key string
		var n int
		if err := rows.Scan(&key, &n); err != nil {
			return nil, err
		}
		result[key] = n
	}
	return result, rows.Err()
}

// ListCollectorReplayRoomStats counts undated entries without decoding all
// replay media or message payloads in Go.
func (s *Store) ListCollectorReplayRoomStats(ctx context.Context) (map[string][2]int, error) {
	rows, err := s.read.QueryContext(ctx, `SELECT c.source_key,COUNT(*),SUM(CASE WHEN COALESCE(m.published_at,0)=0 AND (json_extract(c.record_json,'$.published_at') IS NULL OR json_extract(c.record_json,'$.published_at')='' OR substr(json_extract(c.record_json,'$.published_at'),1,5)='0001-') THEN 1 ELSE 0 END) FROM collector_replay_cache c LEFT JOIN collector_replay_meta m ON m.cache_key=c.cache_key GROUP BY c.source_key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[string][2]int)
	for rows.Next() {
		var key string
		var n, missing int
		if err := rows.Scan(&key, &n, &missing); err != nil {
			return nil, err
		}
		result[key] = [2]int{n, missing}
	}
	return result, rows.Err()
}

func (s *Store) UpdateCollectorReplayPublished(ctx context.Context, key string, published int64, raw string) (bool, error) {
	tx, err := s.write.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `INSERT INTO collector_replay_meta(cache_key,published_at) SELECT cache_key,? FROM collector_replay_cache WHERE cache_key=? ON CONFLICT(cache_key) DO UPDATE SET published_at=excluded.published_at WHERE collector_replay_meta.published_at=0`, published, key)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if n == 0 {
		return false, tx.Commit()
	}
	if _, err = tx.ExecContext(ctx, `UPDATE collector_replay_cache SET record_json=? WHERE cache_key=?`, raw, key); err != nil {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}
