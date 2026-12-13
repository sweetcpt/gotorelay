package tasks

import (
	"encoding/json"
	"errors"
	"os"
	"sync"
	"time"

	"gotobot/internal/store/state"

	"gotobot/internal/media"
)

type RecentStore struct {
	path  string
	limit int
	mu    sync.Mutex
	items []Task
}

func NewRecentStore(path string, limit int) (*RecentStore, error) {
	store := &RecentStore{path: path, limit: limit}
	if err := store.load(); err != nil {
		return nil, err
	}
	return store, store.saveLocked()
}

func (s *RecentStore) Upsert(task Task) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	task.UpdatedAt = time.Now().UTC()
	found := false
	for i := range s.items {
		if s.items[i].ID == task.ID {
			s.items[i] = task
			found = true
			break
		}
	}
	if !found {
		s.items = append([]Task{task}, s.items...)
	}
	if len(s.items) > s.limit {
		s.items = s.items[:s.limit]
	}
	return s.saveLocked()
}

func (s *RecentStore) List() []Task {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Task, len(s.items))
	copy(out, s.items)
	return out
}

func (s *RecentStore) load() error {
	data, err := media.ReadBoundedFile(s.path, media.MaxMetadataFileBytes)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(data, &s.items)
}

func (s *RecentStore) saveLocked() error {
	data, err := json.MarshalIndent(s.items, "", "  ")
	if err != nil {
		return err
	}
	return state.AtomicWritePrivateFile(s.path, data)
}
