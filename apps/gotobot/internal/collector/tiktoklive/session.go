// Package tiktoklive separates live-session durability from source polling and
// task delivery. A session is unique by account + platform live ID.
package tiktoklive

import (
	"gotobot/internal/media"

	"context"
	"crypto/sha256"
	"encoding/hex"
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

type SessionStatus string

const (
	SessionRecording            SessionStatus = "recording"
	SessionCompletedWaitingTask SessionStatus = "completed_waiting_task"
	SessionTaskCreated          SessionStatus = "task_created"
	SessionFailed               SessionStatus = "failed"
)

type RecordingSession struct {
	ID        string        `json:"id"`
	AccountID string        `json:"account_id"`
	RoomID    string        `json:"room_id"`
	LiveID    string        `json:"live_id"`
	Title     string        `json:"title,omitempty"`
	Status    SessionStatus `json:"status"`
	Directory string        `json:"directory"`
	Segments  []string      `json:"segments,omitempty"`
	MP4Path   string        `json:"mp4_path,omitempty"`
	TaskID    string        `json:"task_id,omitempty"`
	ErrorCode string        `json:"error_code,omitempty"`
	StartedAt time.Time     `json:"started_at"`
	EndedAt   time.Time     `json:"ended_at,omitempty"`
	UpdatedAt time.Time     `json:"updated_at"`
}

type SessionStoreConfig struct {
	Path      string
	MediaRoot string
}

type SessionStore struct {
	path      string
	mediaRoot string
	mu        sync.RWMutex
	sessions  map[string]RecordingSession
}

func NewSessionStore(cfg SessionStoreConfig) (*SessionStore, error) {
	if strings.TrimSpace(cfg.Path) == "" || !filepath.IsAbs(cfg.Path) {
		return nil, errors.New("TikTok Live session path must be absolute")
	}
	if strings.TrimSpace(cfg.MediaRoot) == "" || !filepath.IsAbs(cfg.MediaRoot) {
		return nil, errors.New("TikTok Live media root must be absolute")
	}
	store := &SessionStore{path: filepath.Clean(cfg.Path), mediaRoot: filepath.Clean(cfg.MediaRoot), sessions: map[string]RecordingSession{}}
	if err := store.load(); err != nil {
		return nil, err
	}
	return store, nil
}

func (s *SessionStore) Open(accountID, liveID, roomID, title string, startedAt time.Time) (RecordingSession, bool, error) {
	if s == nil {
		return RecordingSession{}, false, errors.New("TikTok Live session store is not configured")
	}
	accountID = strings.ToLower(strings.TrimSpace(accountID))
	liveID = strings.TrimSpace(liveID)
	roomID = strings.TrimSpace(roomID)
	if accountID == "" || liveID == "" {
		return RecordingSession{}, false, errors.New("TikTok Live account and live ID are required")
	}
	id := sessionID(accountID, liveID)
	s.mu.Lock()
	defer s.mu.Unlock()
	if previous, exists := s.sessions[id]; exists {
		if previous.Status == SessionCompletedWaitingTask || previous.Status == SessionTaskCreated {
			return cloneSession(previous), false, nil
		}
		previous.Status = SessionRecording
		previous.ErrorCode = ""
		previous.UpdatedAt = time.Now().UTC()
		s.sessions[id] = previous
		if err := s.saveLocked(); err != nil {
			return RecordingSession{}, false, err
		}
		return cloneSession(previous), false, nil
	}
	if startedAt.IsZero() {
		startedAt = time.Now().UTC()
	}
	directory, err := safeSessionPath(s.mediaRoot, filepath.Join("tiktoklive", id))
	if err != nil {
		return RecordingSession{}, false, err
	}
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return RecordingSession{}, false, errors.New("create TikTok Live session directory")
	}
	if _, err := safeSessionPath(s.mediaRoot, filepath.Join("tiktoklive", id)); err != nil {
		return RecordingSession{}, false, err
	}
	session := RecordingSession{ID: id, AccountID: accountID, RoomID: roomID, LiveID: liveID, Title: strings.TrimSpace(title), Status: SessionRecording, Directory: directory, StartedAt: startedAt.UTC(), UpdatedAt: time.Now().UTC()}
	s.sessions[id] = session
	if err := s.saveLocked(); err != nil {
		return RecordingSession{}, false, err
	}
	return cloneSession(session), true, nil
}

func (s *SessionStore) SetSegments(id string, paths []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	session, ok := s.sessions[strings.TrimSpace(id)]
	if !ok {
		return errors.New("TikTok Live session not found")
	}
	relative := make([]string, 0, len(paths))
	for _, path := range paths {
		value, err := s.relativeManagedPath(path)
		if err != nil {
			return err
		}
		relative = append(relative, value)
	}
	session.Segments = relative
	session.UpdatedAt = time.Now().UTC()
	s.sessions[session.ID] = session
	return s.saveLocked()
}

func (s *SessionStore) Complete(id, mp4Path string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	session, ok := s.sessions[strings.TrimSpace(id)]
	if !ok {
		return errors.New("TikTok Live session not found")
	}
	if strings.TrimSpace(mp4Path) != "" {
		relative, err := s.relativeManagedPath(mp4Path)
		if err != nil {
			return err
		}
		session.MP4Path = relative
	}
	session.Status = SessionCompletedWaitingTask
	session.EndedAt = time.Now().UTC()
	session.UpdatedAt = session.EndedAt
	session.ErrorCode = ""
	s.sessions[session.ID] = session
	return s.saveLocked()
}

func (s *SessionStore) Fail(id, code string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	session, ok := s.sessions[strings.TrimSpace(id)]
	if !ok {
		return errors.New("TikTok Live session not found")
	}
	session.Status = SessionFailed
	session.ErrorCode = safeCode(code)
	session.UpdatedAt = time.Now().UTC()
	s.sessions[session.ID] = session
	return s.saveLocked()
}

func (s *SessionStore) AttachTask(id, taskID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	session, ok := s.sessions[strings.TrimSpace(id)]
	if !ok {
		return errors.New("TikTok Live session not found")
	}
	session.TaskID = strings.TrimSpace(taskID)
	session.Status = SessionTaskCreated
	session.UpdatedAt = time.Now().UTC()
	s.sessions[session.ID] = session
	return s.saveLocked()
}

func (s *SessionStore) Get(id string) (RecordingSession, bool, error) {
	if s == nil {
		return RecordingSession{}, false, errors.New("TikTok Live session store is not configured")
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	session, ok := s.sessions[strings.TrimSpace(id)]
	return cloneSession(session), ok, nil
}

func (s *SessionStore) Active() []RecordingSession {
	s.mu.RLock()
	defer s.mu.RUnlock()
	result := make([]RecordingSession, 0)
	for _, session := range s.sessions {
		if session.Status == SessionRecording {
			result = append(result, cloneSession(session))
		}
	}
	return result
}

func (s *SessionStore) PendingTask() []RecordingSession {
	s.mu.RLock()
	defer s.mu.RUnlock()
	result := make([]RecordingSession, 0)
	for _, session := range s.sessions {
		if session.Status == SessionCompletedWaitingTask {
			result = append(result, cloneSession(session))
		}
	}
	return result
}

type StreamInfo struct {
	AccountID string
	RoomID    string
	LiveID    string
	Title     string
	StreamURL string
	StartedAt time.Time
}

type RecordingResult struct {
	Segments []string
	MP4Path  string
}

type SegmentRecorder interface {
	Record(context.Context, StreamInfo, RecordingSession) (RecordingResult, error)
}

// SegmentFinalizer can recover a persisted recording session whose live
// process disappeared before the session was marked complete. It must only
// operate on already-managed segment files and must not require the signed
// stream URL to be persisted.
type SegmentFinalizer interface {
	Finalize(context.Context, RecordingSession) (RecordingResult, error)
}

type SessionManager struct {
	store    *SessionStore
	recorder SegmentRecorder
}

func NewSessionManager(store *SessionStore, recorder SegmentRecorder) *SessionManager {
	return &SessionManager{store: store, recorder: recorder}
}

func (m *SessionManager) Record(ctx context.Context, info StreamInfo) (RecordingSession, error) {
	if m == nil || m.store == nil || m.recorder == nil {
		return RecordingSession{}, errors.New("TikTok Live session manager is not configured")
	}
	session, _, err := m.store.Open(info.AccountID, info.LiveID, info.RoomID, info.Title, info.StartedAt)
	if err != nil {
		return RecordingSession{}, err
	}
	if session.Status == SessionCompletedWaitingTask || session.Status == SessionTaskCreated {
		return session, nil
	}
	result, err := m.recorder.Record(ctx, info, session)
	if err != nil {
		_ = m.store.Fail(session.ID, "recording_failed")
		return RecordingSession{}, err
	}
	if err := m.store.SetSegments(session.ID, result.Segments); err != nil {
		_ = m.store.Fail(session.ID, "segment_state_failed")
		return RecordingSession{}, err
	}
	if err := m.store.Complete(session.ID, result.MP4Path); err != nil {
		_ = m.store.Fail(session.ID, "finalize_failed")
		return RecordingSession{}, err
	}
	updated, _, err := m.store.Get(session.ID)
	return updated, err
}

func (m *SessionManager) FinalizeExisting(ctx context.Context, session RecordingSession) (RecordingSession, error) {
	if m == nil || m.store == nil || m.recorder == nil {
		return RecordingSession{}, errors.New("TikTok Live session manager is not configured")
	}
	finalizer, ok := m.recorder.(SegmentFinalizer)
	if !ok {
		return RecordingSession{}, errors.New("TikTok Live recorder does not support interrupted-session recovery")
	}
	if session.Status != SessionRecording && session.Status != SessionFailed {
		return session, nil
	}
	result, err := finalizer.Finalize(ctx, session)
	if err != nil {
		_ = m.store.Fail(session.ID, "recovery_finalize_failed")
		return RecordingSession{}, err
	}
	if err := m.store.SetSegments(session.ID, result.Segments); err != nil {
		_ = m.store.Fail(session.ID, "segment_state_failed")
		return RecordingSession{}, err
	}
	if err := m.store.Complete(session.ID, result.MP4Path); err != nil {
		_ = m.store.Fail(session.ID, "finalize_failed")
		return RecordingSession{}, err
	}
	updated, _, err := m.store.Get(session.ID)
	return updated, err
}

func (s *SessionStore) relativeManagedPath(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", errors.New("TikTok Live artifact path is empty")
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(s.mediaRoot, path)
	}
	path = filepath.Clean(path)
	relative, err := filepath.Rel(s.mediaRoot, path)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.IsAbs(relative) {
		return "", errors.New("TikTok Live artifact escapes media root")
	}
	if _, err := safeSessionPath(s.mediaRoot, relative); err != nil {
		return "", err
	}
	info, err := os.Lstat(path)
	if err == nil && (info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular()) {
		return "", errors.New("TikTok Live artifact must be a regular non-symlink file")
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", errors.New("inspect TikTok Live artifact")
	}
	return filepath.ToSlash(relative), nil
}

func safeSessionPath(root, child string) (string, error) {
	root = filepath.Clean(root)
	joined := filepath.Clean(filepath.Join(root, child))
	relative, err := filepath.Rel(root, joined)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.IsAbs(relative) {
		return "", errors.New("TikTok Live path escapes media root")
	}
	if info, err := os.Lstat(root); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("TikTok Live media root is a symlink")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", errors.New("inspect TikTok Live media root")
	}
	current := root
	for _, part := range strings.Split(relative, string(filepath.Separator)) {
		if part == "" || part == "." {
			continue
		}
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			break
		}
		if err != nil {
			return "", errors.New("inspect TikTok Live media path")
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("TikTok Live media path contains a symlink")
		}
	}
	return joined, nil
}

func (s *SessionStore) load() error {
	data, err := media.ReadBoundedFile(s.path, media.MaxMetadataFileBytes)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return errors.New("read TikTok Live sessions")
	}
	var sessions map[string]RecordingSession
	if err := json.Unmarshal(data, &sessions); err != nil {
		quarantine := fmt.Sprintf("%s.corrupt-%d", s.path, time.Now().UnixNano())
		_ = os.Rename(s.path, quarantine)
		return errors.New("decode TikTok Live sessions")
	}
	if sessions != nil {
		s.sessions = sessions
	}
	return nil
}

func (s *SessionStore) saveLocked() error {
	data, err := json.MarshalIndent(s.sessions, "", "  ")
	if err != nil {
		return errors.New("encode TikTok Live sessions")
	}
	return state.AtomicWriteFile(s.path, data, 0o600)
}

func sessionID(accountID, liveID string) string {
	hash := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(accountID)) + "\x00" + strings.TrimSpace(liveID)))
	return "tiktoklive-" + hex.EncodeToString(hash[:12])
}

func cloneSession(session RecordingSession) RecordingSession {
	session.Segments = append([]string(nil), session.Segments...)
	return session
}

func safeCode(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		return "unknown"
	}
	for _, r := range value {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			continue
		}
		return "unknown"
	}
	return value
}
