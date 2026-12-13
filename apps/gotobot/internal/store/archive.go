package store

import (
	"context"
	"errors"
)

// MarkSeen never overwrites the original baseline classification or time.
func (s *Store) MarkSeen(ctx context.Context, source, contentID string, baseline bool, seenAt int64) error {
	if source == "" || contentID == "" {
		return errors.New("source and content id are required")
	}
	_, err := s.write.ExecContext(ctx, `INSERT INTO seen_archive(source_key,content_id,is_baseline,seen_at) VALUES(?,?,?,?) ON CONFLICT(source_key,content_id) DO NOTHING`, source, contentID, baseline, seenAt)
	return err
}

func (s *Store) IsSeen(ctx context.Context, source, contentID string) (bool, error) {
	var exists bool
	err := s.read.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM seen_archive WHERE source_key=? AND content_id=?)`, source, contentID).Scan(&exists)
	return exists, err
}
