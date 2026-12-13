package telegram

import (
	"gotobot/internal/media"

	"context"
	"os"

	"gotobot/internal/store/state"
)

type SessionStore struct {
	path string
}

func NewSessionStore(path string) *SessionStore {
	return &SessionStore{path: path}
}

func (s *SessionStore) LoadSession(ctx context.Context) ([]byte, error) {
	_ = ctx
	data, err := media.ReadBoundedFile(s.path, media.MaxMetadataFileBytes)
	if os.IsNotExist(err) {
		return nil, nil
	}
	return data, err
}

func (s *SessionStore) StoreSession(ctx context.Context, data []byte) error {
	_ = ctx
	return state.AtomicWriteFile(s.path, data, 0o600)
}
