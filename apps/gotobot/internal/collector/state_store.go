package collectors

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"gotobot/internal/media"
	storepkg "gotobot/internal/store"
	"gotobot/internal/store/state"
)

// CollectorState is independent from task delivery state. A cursor advances
// only after the source item has been durably archived and submitted safely.
type CollectorState struct {
	SourceKey       string    `json:"source_key"`
	Cursor          string    `json:"cursor,omitempty"`
	BaselineReady   bool      `json:"baseline_ready"`
	LastSuccessAt   time.Time `json:"last_success_at,omitempty"`
	LastError       string    `json:"last_error,omitempty"`
	NextAllowedAt   time.Time `json:"next_allowed_at,omitempty"`
	ConsecutiveFail int       `json:"consecutive_failures,omitempty"`
	// LastErrorDetail is a bounded, sanitized summary of the most recent
	// discovery/poll failure: stage, HTTP status and a classification. It never
	// carries Cookie/Token/Secret values or raw process stderr.
	LastErrorDetail string    `json:"last_error_detail,omitempty"`
	UpdatedAt       time.Time `json:"updated_at"`
}

type StateStore struct {
	path   string
	mu     sync.Mutex
	sqlite *storepkg.Store
}

func NewSQLiteStateStore(db *storepkg.Store) (*StateStore, error) {
	if db == nil {
		return nil, errors.New("collector state sqlite store is required")
	}
	return &StateStore{sqlite: db}, nil
}

func NewStateStore(path string) (*StateStore, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("collector state path is required")
	}
	return &StateStore{path: filepath.Clean(path)}, nil
}

func (s *StateStore) Load(sourceKey string) (CollectorState, bool, error) {
	if s != nil && s.sqlite != nil {
		row, found, err := s.sqlite.GetCollectorState(context.Background(), strings.TrimSpace(sourceKey))
		if err != nil || !found {
			return CollectorState{}, found, err
		}
		var item CollectorState
		if err := json.Unmarshal([]byte(row.RecordJSON), &item); err != nil {
			return CollectorState{}, false, err
		}
		return item, true, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.loadLocked()
	if err != nil {
		return CollectorState{}, false, err
	}
	item, ok := all[strings.TrimSpace(sourceKey)]
	return item, ok, nil
}

func (s *StateStore) Save(item CollectorState) error {
	item.SourceKey = strings.TrimSpace(item.SourceKey)
	if item.SourceKey == "" {
		return errors.New("collector state source key is required")
	}
	item.UpdatedAt = time.Now().UTC()
	if s.sqlite != nil {
		raw, err := json.Marshal(item)
		if err != nil {
			return err
		}
		return s.sqlite.PutCollectorState(context.Background(), storepkg.CollectorStateRow{SourceKey: item.SourceKey, RecordJSON: string(raw)})
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.loadLocked()
	if err != nil {
		return err
	}
	all[item.SourceKey] = item
	data, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal collector state: %w", err)
	}
	if err := state.AtomicWriteFile(s.path, data, 0o600); err != nil {
		return fmt.Errorf("write collector state: %w", err)
	}
	return nil
}

func (s *StateStore) List() ([]CollectorState, error) {
	if s == nil {
		return nil, errors.New("collector state store is not configured")
	}
	if s.sqlite != nil {
		rows, err := s.sqlite.ListCollectorState(context.Background())
		if err != nil {
			return nil, err
		}
		out := make([]CollectorState, 0, len(rows))
		for _, row := range rows {
			var item CollectorState
			if err := json.Unmarshal([]byte(row.RecordJSON), &item); err != nil {
				return nil, err
			}
			item.LastError = safeCollectorStateError(item.LastError)
			out = append(out, item)
		}
		return out, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.loadLocked()
	if err != nil {
		return nil, err
	}
	result := make([]CollectorState, 0, len(all))
	for _, item := range all {
		item.LastError = safeCollectorStateError(item.LastError)
		result = append(result, item)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].SourceKey < result[j].SourceKey })
	return result, nil
}

func (s *StateStore) loadLocked() (map[string]CollectorState, error) {
	file, err := os.Open(s.path)
	if errors.Is(err, os.ErrNotExist) {
		// Older versions renamed corrupt state away. A missing primary beside
		// that evidence is recovery, not a new installation. Inspect names only.
		entries, readErr := os.ReadDir(filepath.Dir(s.path))
		if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
			return nil, fmt.Errorf("inspect collector state recovery markers: %w", readErr)
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), filepath.Base(s.path)+".corrupt-") {
				return nil, errors.New("collector state requires recovery: primary state is missing and quarantined state exists")
			}
		}
		return make(map[string]CollectorState), nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	all, err := media.ReadJSONObject[CollectorState](file)
	if err != nil {
		// Keep the primary in place so every later read/write, including after
		// restart, remains blocked until a verified backup is restored atomically.
		return nil, fmt.Errorf("decode collector state (recovery required): %w", err)
	}
	if all == nil {
		return nil, errors.New("decode collector state: expected a JSON object (recovery required)")
	}
	for sourceKey, item := range all {
		if sourceKey == "" || sourceKey != strings.TrimSpace(sourceKey) || item.SourceKey != sourceKey {
			return nil, errors.New("decode collector state: invalid source identity (recovery required)")
		}
	}
	return all, nil
}

func safeCollectorStateError(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		return ""
	}
	switch value {
	case ErrCodeStoryUnconfirmed, "transport_failure", "replay_blocked", "replay_delivery_failed", "cancelled", "http_401", "http_403", "http_429", "http_5xx":
		return value
	}
	if strings.Contains(value, "401") {
		return "http_401"
	}
	if strings.Contains(value, "403") {
		return "http_403"
	}
	if strings.Contains(value, "429") {
		return "http_429"
	}
	if strings.Contains(value, "http 5") || strings.Contains(value, "http 500") {
		return "http_5xx"
	}
	return "source_failure"
}
