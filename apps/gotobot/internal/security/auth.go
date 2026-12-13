package security

import "gotobot/internal/store/state"

type Service struct {
	store *state.WhitelistStore
}

func New(store *state.WhitelistStore) *Service {
	return &Service{store: store}
}

func (s *Service) IsAllowed(userID int64) bool {
	return s.store.IsAllowed(userID)
}

func (s *Service) IsAdmin(userID int64) bool {
	return s.store.IsAdmin(userID)
}
