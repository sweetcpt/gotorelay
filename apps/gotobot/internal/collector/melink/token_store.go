package melink

import (
	"gotobot/internal/media"

	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"gotobot/internal/store/state"
)

// FileTokenStore is an optional private cache for refreshed tokens. The main
// account reference remains opaque; this file is never returned by the
// dashboard or attached to a task.
type FileTokenStore struct {
	path string
	mu   sync.Mutex
}

type tokenFile struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token,omitempty"`
}

func NewFileTokenStore(path string) (*FileTokenStore, error) {
	path = strings.TrimSpace(path)
	if path == "" || !filepath.IsAbs(path) {
		return nil, errors.New("ME LINK token cache path must be absolute")
	}
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("ME LINK token cache must not be a symlink")
	}
	return &FileTokenStore{path: filepath.Clean(path)}, nil
}

func (s *FileTokenStore) Load() (TokenPair, bool, error) {
	if s == nil {
		return TokenPair{}, false, errors.New("ME LINK token store is not configured")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	data, err := media.ReadBoundedFile(s.path, media.MaxMetadataFileBytes)
	if errors.Is(err, os.ErrNotExist) {
		return TokenPair{}, false, nil
	}
	if err != nil {
		return TokenPair{}, false, errors.New("read ME LINK token cache")
	}
	var value tokenFile
	if err := json.Unmarshal(data, &value); err != nil {
		quarantine := fmt.Sprintf("%s.corrupt-%d", s.path, time.Now().UnixNano())
		_ = os.Rename(s.path, quarantine)
		return TokenPair{}, false, errors.New("decode ME LINK token cache")
	}
	if strings.TrimSpace(value.AccessToken) == "" {
		return TokenPair{}, false, errors.New("ME LINK token cache has no access token")
	}
	return TokenPair{AccessToken: value.AccessToken, RefreshToken: value.RefreshToken}, true, nil
}

func (s *FileTokenStore) Save(_ context.Context, pair TokenPair) error {
	if s == nil {
		return errors.New("ME LINK token store is not configured")
	}
	if strings.TrimSpace(pair.AccessToken) == "" {
		return errors.New("ME LINK access token is empty")
	}
	data, err := json.Marshal(tokenFile{AccessToken: pair.AccessToken, RefreshToken: pair.RefreshToken})
	if err != nil {
		return errors.New("encode ME LINK token cache")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := state.AtomicWriteFile(s.path, data, 0o600); err != nil {
		return errors.New("write ME LINK token cache")
	}
	return nil
}
