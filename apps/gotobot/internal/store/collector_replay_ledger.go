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

type replayLedgerRecord struct {
	ID              string                     `json:"id"`
	SourceKey       string                     `json:"source_key"`
	RoomID          string                     `json:"room_id"`
	TargetID        string                     `json:"target_id"`
	Target          json.RawMessage            `json:"target"`
	Status          string                     `json:"status"`
	TotalSeen       int                        `json:"total_seen"`
	Completed       int                        `json:"completed"`
	LastExternalKey string                     `json:"last_external_key,omitempty"`
	LastError       string                     `json:"last_error,omitempty"`
	StartedAt       time.Time                  `json:"started_at,omitempty"`
	CompletedAt     time.Time                  `json:"completed_at,omitempty"`
	UpdatedAt       time.Time                  `json:"updated_at"`
	QueuedRevision  uint64                     `json:"queued_revision,omitempty"`
	Messages        map[string]json.RawMessage `json:"messages"`
}

type replayLedgerMessageMeta struct {
	Status      string    `json:"status"`
	CompletedAt time.Time `json:"completed_at,omitempty"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// LoadReplayRecords returns one bounded replay run at a time, with message
// delivery markers reconstructed from their normalized child table.
func (s *Store) LoadReplayRecords() ([][]byte, error) {
	ctx := context.Background()
	rows, err := s.read.QueryContext(ctx, `SELECT id,source_key,room_id,target_id,target_json,status,total_seen,completed,last_external_key,last_error,started_at,completed_at,updated_at,queued_revision FROM collector_replay_runs ORDER BY id`)
	if err != nil {
		return nil, err
	}
	type runRow struct {
		record                      replayLedgerRecord
		started, completed, updated int64
		queued                      uint64
	}
	var runs []runRow
	for rows.Next() {
		var item runRow
		var target string
		if err := rows.Scan(&item.record.ID, &item.record.SourceKey, &item.record.RoomID, &item.record.TargetID, &target, &item.record.Status, &item.record.TotalSeen, &item.record.Completed, &item.record.LastExternalKey, &item.record.LastError, &item.started, &item.completed, &item.updated, &item.queued); err != nil {
			_ = rows.Close()
			return nil, err
		}
		item.record.Target = json.RawMessage(target)
		item.record.Messages = map[string]json.RawMessage{}
		runs = append(runs, item)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	messageRows, err := s.read.QueryContext(ctx, `SELECT replay_id,external_key,status,completed_at,updated_at,record_json FROM collector_replay_messages ORDER BY replay_id,external_key`)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]*replayLedgerRecord, len(runs))
	for i := range runs {
		item := &runs[i]
		item.record.StartedAt = timeFromUnixNano(item.started)
		item.record.CompletedAt = timeFromUnixNano(item.completed)
		item.record.UpdatedAt = timeFromUnixNano(item.updated)
		item.record.QueuedRevision = item.queued
		byID[item.record.ID] = &item.record
	}
	for messageRows.Next() {
		var id, key string
		var message replayLedgerMessageMeta
		var completed, updated int64
		var raw string
		if err := messageRows.Scan(&id, &key, &message.Status, &completed, &updated, &raw); err != nil {
			_ = messageRows.Close()
			return nil, err
		}
		run := byID[id]
		if run == nil {
			_ = messageRows.Close()
			return nil, fmt.Errorf("orphan collector replay message for run %q", id)
		}
		message.CompletedAt = timeFromUnixNano(completed)
		message.UpdatedAt = timeFromUnixNano(updated)
		run.Messages[key] = json.RawMessage(raw)
	}
	if err := messageRows.Err(); err != nil {
		_ = messageRows.Close()
		return nil, err
	}
	if err := messageRows.Close(); err != nil {
		return nil, err
	}
	out := make([][]byte, 0, len(runs))
	for i := range runs {
		raw, err := json.Marshal(runs[i].record)
		if err != nil {
			return nil, err
		}
		out = append(out, raw)
	}
	return out, nil
}

// SaveReplayRecord atomically updates one run and all of its per-message
// delivery markers. A sending marker is committed before an external send.
func (s *Store) SaveReplayRecord(id string, raw []byte) error {
	var record replayLedgerRecord
	if err := json.Unmarshal(raw, &record); err != nil {
		return errors.New("invalid collector replay record")
	}
	id = strings.TrimSpace(id)
	if id == "" || record.ID != id || strings.TrimSpace(record.SourceKey) == "" || strings.TrimSpace(record.RoomID) == "" || strings.TrimSpace(record.TargetID) == "" || strings.TrimSpace(record.Status) == "" {
		return errors.New("collector replay record identity or status invalid")
	}
	target := strings.TrimSpace(string(record.Target))
	if target == "" || !json.Valid(record.Target) {
		return errors.New("collector replay target invalid")
	}
	tx, err := s.write.BeginTx(context.Background(), nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := putReplayLedgerRecord(context.Background(), tx, record); err != nil {
		return err
	}
	return tx.Commit()
}

func putReplayLedgerRecord(ctx context.Context, tx *sql.Tx, record replayLedgerRecord) error {
	id := record.ID
	target := strings.TrimSpace(string(record.Target))
	if target == "" || !json.Valid(record.Target) {
		return errors.New("collector replay target invalid")
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO collector_replay_runs(id,source_key,room_id,target_id,target_json,status,total_seen,completed,last_external_key,last_error,started_at,completed_at,updated_at,queued_revision)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET source_key=excluded.source_key,room_id=excluded.room_id,target_id=excluded.target_id,target_json=excluded.target_json,status=excluded.status,total_seen=excluded.total_seen,completed=excluded.completed,last_external_key=excluded.last_external_key,last_error=excluded.last_error,started_at=excluded.started_at,completed_at=excluded.completed_at,updated_at=excluded.updated_at,queued_revision=excluded.queued_revision`,
		record.ID, record.SourceKey, record.RoomID, record.TargetID, target, record.Status, record.TotalSeen, record.Completed, record.LastExternalKey, record.LastError, unixNanoOrZero(record.StartedAt), unixNanoOrZero(record.CompletedAt), unixNanoOrZero(record.UpdatedAt), record.QueuedRevision)
	if err != nil {
		return err
	}
	// Preserve legacy receipt extensions when the coordinator updates known fields.
	prior := make(map[string]map[string]json.RawMessage)
	rows, err := tx.QueryContext(ctx, `SELECT external_key,record_json FROM collector_replay_messages WHERE replay_id=?`, id)
	if err != nil {
		return err
	}
	for rows.Next() {
		var key, raw string
		if err := rows.Scan(&key, &raw); err != nil {
			rows.Close()
			return err
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &fields); err != nil {
			rows.Close()
			return err
		}
		prior[key] = fields
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM collector_replay_messages WHERE replay_id=?`, id); err != nil {
		return err
	}
	for key, raw := range record.Messages {
		var message replayLedgerMessageMeta
		if err := json.Unmarshal(raw, &message); err != nil {
			return err
		}
		if strings.TrimSpace(key) == "" || strings.TrimSpace(message.Status) == "" {
			return errors.New("collector replay message identity or status invalid")
		}
		if fields := prior[key]; fields != nil {
			var current map[string]json.RawMessage
			if err := json.Unmarshal(raw, &current); err != nil {
				return err
			}
			for name, value := range fields {
				if name == "status" || name == "completed_at" || name == "updated_at" {
					continue
				}
				if _, exists := current[name]; !exists {
					current[name] = value
				}
			}
			merged, err := json.Marshal(current)
			if err != nil {
				return err
			}
			raw = merged
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO collector_replay_messages(replay_id,external_key,status,completed_at,updated_at,record_json) VALUES(?,?,?,?,?,?)`, id, key, message.Status, unixNanoOrZero(message.CompletedAt), unixNanoOrZero(message.UpdatedAt), string(raw)); err != nil {
			return err
		}
	}
	return nil
}

func unixNanoOrZero(value time.Time) int64 {
	if value.IsZero() {
		return 0
	}
	return value.UTC().UnixNano()
}

func timeFromUnixNano(value int64) time.Time {
	if value == 0 {
		return time.Time{}
	}
	return time.Unix(0, value).UTC()
}
