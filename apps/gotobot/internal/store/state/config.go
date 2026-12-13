package state

import (
	"gotobot/internal/media"

	"encoding/json"
	"errors"
	"os"
	"sync"

	"gotobot/internal/config"
)

type RuntimeConfig struct {
	MaxTagCount     int  `json:"max_tag_count"`
	DefaultTagCount int  `json:"default_tag_count"`
	ProtectContent  bool `json:"protect_content"`
}

type RuntimeConfigStore struct {
	path string
	mu   sync.RWMutex
	cfg  RuntimeConfig
}

func NewRuntimeConfigStore(path string, base config.Config) (*RuntimeConfigStore, error) {
	store := &RuntimeConfigStore{
		path: path,
		cfg: RuntimeConfig{
			MaxTagCount:     base.MaxTagCount,
			DefaultTagCount: base.DefaultTagCount,
			ProtectContent:  base.ProtectContent,
		},
	}
	if err := store.load(); err != nil {
		return nil, err
	}
	return store, store.saveLocked()
}

func (s *RuntimeConfigStore) Get() RuntimeConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg
}

func (s *RuntimeConfigStore) load() error {
	data, err := media.ReadBoundedFile(s.path, media.MaxMetadataFileBytes)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(data, &s.cfg)
}

func (s *RuntimeConfigStore) saveLocked() error {
	data, err := json.MarshalIndent(s.cfg, "", "  ")
	if err != nil {
		return err
	}
	return AtomicWritePrivateFile(s.path, data)
}
