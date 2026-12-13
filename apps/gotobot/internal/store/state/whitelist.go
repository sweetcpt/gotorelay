package state

import (
	"gotobot/internal/media"

	"encoding/json"
	"errors"
	"os"
	"sort"
	"sync"
)

var ErrLastAdmin = errors.New("cannot remove the last admin")

type WhitelistEntry struct {
	UserID   int64  `json:"user_id"`
	Username string `json:"username,omitempty"`
	IsAdmin  bool   `json:"is_admin"`
}

type WhitelistStore struct {
	path    string
	mu      sync.RWMutex
	entries map[int64]WhitelistEntry
}

func NewWhitelistStore(path string, adminIDs []int64) (*WhitelistStore, error) {
	store := &WhitelistStore{
		path:    path,
		entries: map[int64]WhitelistEntry{},
	}
	if err := store.load(); err != nil {
		return nil, err
	}
	for _, adminID := range adminIDs {
		if _, ok := store.entries[adminID]; !ok {
			store.entries[adminID] = WhitelistEntry{UserID: adminID, IsAdmin: true}
		}
	}
	return store, store.saveLocked()
}

func (s *WhitelistStore) IsAllowed(userID int64) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, ok := s.entries[userID]
	return ok
}

func (s *WhitelistStore) IsAdmin(userID int64) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	entry, ok := s.entries[userID]
	return ok && entry.IsAdmin
}

func (s *WhitelistStore) Upsert(entry WhitelistEntry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Re-allowing an existing admin must not demote them; demotion only
	// happens through Remove (which guards the last admin).
	if existing, ok := s.entries[entry.UserID]; ok && existing.IsAdmin {
		entry.IsAdmin = true
	}
	s.entries[entry.UserID] = entry
	return s.saveLocked()
}

func (s *WhitelistStore) Remove(userID int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.entries[userID]
	if !ok {
		return nil
	}
	if entry.IsAdmin && s.adminCountLocked() <= 1 {
		return ErrLastAdmin
	}
	delete(s.entries, userID)
	return s.saveLocked()
}

func (s *WhitelistStore) List() []WhitelistEntry {
	s.mu.RLock()
	defer s.mu.RUnlock()
	items := make([]WhitelistEntry, 0, len(s.entries))
	for _, entry := range s.entries {
		items = append(items, entry)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].UserID < items[j].UserID })
	return items
}

func (s *WhitelistStore) load() error {
	data, err := media.ReadBoundedFile(s.path, media.MaxMetadataFileBytes)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var entries []WhitelistEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		return err
	}
	for _, entry := range entries {
		s.entries[entry.UserID] = entry
	}
	return nil
}

func (s *WhitelistStore) saveLocked() error {
	items := make([]WhitelistEntry, 0, len(s.entries))
	for _, entry := range s.entries {
		items = append(items, entry)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].UserID < items[j].UserID })
	data, err := json.MarshalIndent(items, "", "  ")
	if err != nil {
		return err
	}
	return AtomicWritePrivateFile(s.path, data)
}

func (s *WhitelistStore) adminCountLocked() int {
	count := 0
	for _, entry := range s.entries {
		if entry.IsAdmin {
			count++
		}
	}
	return count
}
