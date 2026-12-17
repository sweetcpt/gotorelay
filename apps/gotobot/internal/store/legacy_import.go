package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"gotobot/internal/media"
)

type LegacySource struct {
	Kind LegacyKind
	Path string
}

// StageLegacy imports raw records in one transaction. It is intentionally not
// a complete migration: callers must separately back up source files and map
// every record to the live ledger, archive and replay representations.
func (s *Store) StageLegacy(ctx context.Context, sources []LegacySource) (map[LegacyKind]int, error) {
	if len(sources) == 0 {
		return nil, errors.New("no legacy sources")
	}
	tx, err := s.write.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	counts := make(map[LegacyKind]int, len(sources))
	for _, source := range sources {
		if _, exists := counts[source.Kind]; exists {
			return nil, fmt.Errorf("duplicate legacy source kind %q", source.Kind)
		}
		counts[source.Kind] = 0
		digest, err := hashLegacySource(ctx, source.Path)
		if err != nil {
			return nil, err
		}
		var storedDigest string
		var storedCount int
		err = tx.QueryRowContext(ctx, `SELECT sha256,record_count FROM legacy_sources WHERE source_kind=?`, source.Kind).Scan(&storedDigest, &storedCount)
		if err == nil {
			if digest != storedDigest {
				return nil, fmt.Errorf("legacy source kind %q changed since staging", source.Kind)
			}
			var actual int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM legacy_records WHERE source_kind=?`, source.Kind).Scan(&actual); err != nil {
				return nil, err
			}
			if actual != storedCount {
				return nil, fmt.Errorf("legacy source kind %q count mismatch", source.Kind)
			}
			counts[source.Kind] = actual
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		var existing int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM legacy_records WHERE source_kind=?`, source.Kind).Scan(&existing); err != nil {
			return nil, err
		}
		if existing != 0 {
			return nil, fmt.Errorf("legacy source kind %q has untracked records", source.Kind)
		}
		err = ReadLegacyRecords(source.Path, source.Kind, func(key string, raw json.RawMessage) error {
			if _, err := tx.ExecContext(ctx, `INSERT INTO legacy_records(source_kind,record_key,payload_json) VALUES(?,?,?)`, source.Kind, key, string(raw)); err != nil {
				return fmt.Errorf("insert legacy record: %w", err)
			}
			counts[source.Kind]++
			return nil
		})
		if err != nil {
			return nil, err
		}
		var inserted int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM legacy_records WHERE source_kind=?`, source.Kind).Scan(&inserted); err != nil {
			return nil, err
		}
		if inserted != counts[source.Kind] {
			return nil, fmt.Errorf("legacy source kind %q count mismatch", source.Kind)
		}
		digestAfter, err := hashLegacySource(ctx, source.Path)
		if err != nil {
			return nil, err
		}
		if digestAfter != digest {
			return nil, fmt.Errorf("legacy source kind %q changed during staging", source.Kind)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO legacy_sources(source_kind,sha256,record_count) VALUES(?,?,?)`, source.Kind, digest, inserted); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return counts, nil
}

func hashLegacySource(ctx context.Context, path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := media.CopyStream(ctx, h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// VerifyLegacySource only reads migration evidence. Startup must never stage
// a changed file over an already active runtime.
func (s *Store) VerifyLegacySource(ctx context.Context, source LegacySource) error {
	digest, err := hashLegacySource(ctx, source.Path)
	if err != nil {
		return err
	}
	var valid bool
	err = s.read.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM legacy_sources s JOIN legacy_projections p USING(source_kind)
 WHERE s.source_kind=? AND s.sha256=? AND p.sha256=s.sha256
 AND p.record_count=s.record_count AND s.record_count=(
 SELECT count(*) FROM legacy_records WHERE source_kind=s.source_kind))`, source.Kind, digest).Scan(&valid)
	if err != nil {
		return err
	}
	if !valid {
		return fmt.Errorf("missing or stale migration for %s", source.Kind)
	}
	return nil
}
