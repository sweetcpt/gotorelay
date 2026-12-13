package ops

import (
	"gotobot/internal/media"

	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

type ShowroomBilibiliConfig struct {
	Enabled   bool      `json:"enabled"`
	RoomCount int       `json:"room_count"`
	UpdatedAt time.Time `json:"updated_at"`
}

type ShowroomPlatformConfig struct {
	Platform  AccountPlatform `json:"platform"`
	Enabled   bool            `json:"enabled"`
	RoomCount int             `json:"room_count"`
	UpdatedAt time.Time       `json:"updated_at"`
}

type ShowroomRoomConfigUpdate struct {
	RoomKey         string `json:"room_key"`
	Added           bool   `json:"added"`
	AlreadyPresent  bool   `json:"already_present"`
	RestartRequired bool   `json:"restart_required"`
	BackupFile      string `json:"backup_file,omitempty"`
}

var showroomRoomKeyPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)

type ShowroomBilibiliStore struct {
	path string
	mu   sync.Mutex
}

func NewShowroomBilibiliStore(path string) (*ShowroomBilibiliStore, error) {
	if path = filepath.Clean(path); path == "." || path == "" {
		return nil, fmt.Errorf("showroom config path is required")
	}
	return &ShowroomBilibiliStore{path: path}, nil
}

func (s *ShowroomBilibiliStore) Read() (ShowroomBilibiliConfig, error) {
	value, err := s.ReadPlatform(PlatformBilibili)
	if err != nil {
		return ShowroomBilibiliConfig{}, err
	}
	return ShowroomBilibiliConfig{Enabled: value.Enabled, RoomCount: value.RoomCount, UpdatedAt: value.UpdatedAt}, nil
}

func (s *ShowroomBilibiliStore) SetEnabled(enabled bool) (ShowroomBilibiliConfig, error) {
	value, err := s.SetPlatformEnabled(PlatformBilibili, enabled)
	if err != nil {
		return ShowroomBilibiliConfig{}, err
	}
	return ShowroomBilibiliConfig{Enabled: value.Enabled, RoomCount: value.RoomCount, UpdatedAt: value.UpdatedAt}, nil
}

func (s *ShowroomBilibiliStore) ReadPlatform(platform AccountPlatform) (ShowroomPlatformConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, info, err := s.readRawLocked()
	if err != nil {
		return ShowroomPlatformConfig{}, err
	}
	return showroomPlatformFromRaw(raw, info.ModTime().UTC(), platform)
}

// ReadRecorderRooms reads the external recorder's top-level rooms list without
// exposing any of the other configuration fields.
func (s *ShowroomBilibiliStore) ReadRecorderRooms() ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.validateRecorderConfigPath(); err != nil {
		return nil, err
	}
	raw, _, err := s.readRawLocked()
	if err != nil {
		return nil, err
	}
	return decodeShowroomRecorderRooms(raw)
}

// AddRecorderRoom adds one room to the external recorder's top-level list.
// The config is backed up before replacement and remains pending until the
// recorder process is restarted during an idle recording/upload window.
func (s *ShowroomBilibiliStore) AddRecorderRoom(roomKey string) (ShowroomRoomConfigUpdate, error) {
	roomKey = strings.TrimSpace(roomKey)
	if !showroomRoomKeyPattern.MatchString(roomKey) {
		return ShowroomRoomConfigUpdate{}, fmt.Errorf("invalid Showroom room key")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addRecorderRoomLocked(roomKey)
}

func (s *ShowroomBilibiliStore) addRecorderRoomLocked(roomKey string) (ShowroomRoomConfigUpdate, error) {
	if err := s.validateRecorderConfigPath(); err != nil {
		return ShowroomRoomConfigUpdate{}, err
	}
	info, err := os.Lstat(s.path)
	if err != nil {
		return ShowroomRoomConfigUpdate{}, fmt.Errorf("read Showroom recorder config: %w", err)
	}
	original, err := media.ReadBoundedFile(s.path, media.MaxMetadataFileBytes)
	if err != nil {
		return ShowroomRoomConfigUpdate{}, fmt.Errorf("read Showroom recorder config: %w", err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(original, &raw); err != nil || raw == nil {
		return ShowroomRoomConfigUpdate{}, fmt.Errorf("Showroom recorder config is invalid")
	}
	rooms, err := decodeShowroomRecorderRooms(raw)
	if err != nil {
		return ShowroomRoomConfigUpdate{}, err
	}
	for _, existing := range rooms {
		if strings.EqualFold(strings.TrimSpace(existing), roomKey) {
			return ShowroomRoomConfigUpdate{RoomKey: existing, AlreadyPresent: true}, nil
		}
	}
	current, err := media.ReadBoundedFile(s.path, media.MaxMetadataFileBytes)
	if err != nil {
		return ShowroomRoomConfigUpdate{}, fmt.Errorf("recheck Showroom recorder config before saving: %w", err)
	}
	if !bytes.Equal(current, original) {
		return ShowroomRoomConfigUpdate{}, fmt.Errorf("Showroom recorder config changed during this update; reload and try again")
	}
	backupName, err := backupShowroomConfig(s.path, original, "room_add")
	if err != nil {
		return ShowroomRoomConfigUpdate{}, fmt.Errorf("backup Showroom recorder config: %w", err)
	}
	rooms = append(rooms, roomKey)
	encodedRooms, err := json.Marshal(rooms)
	if err != nil {
		return ShowroomRoomConfigUpdate{}, err
	}
	raw["rooms"] = encodedRooms
	updated, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return ShowroomRoomConfigUpdate{}, err
	}
	if err := atomicWriteShowroomRecorderConfig(s.path, updated, info.Mode().Perm()); err != nil {
		return ShowroomRoomConfigUpdate{}, fmt.Errorf("save Showroom recorder config (backup preserved as %s): %w", backupName, err)
	}
	return ShowroomRoomConfigUpdate{RoomKey: roomKey, Added: true, RestartRequired: true, BackupFile: filepath.Base(backupName)}, nil
}

func (s *ShowroomBilibiliStore) validateRecorderConfigPath() error {
	info, err := os.Lstat(s.path)
	if err != nil {
		return fmt.Errorf("Showroom recorder config is unavailable: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("Showroom recorder config path is not a regular file")
	}
	return nil
}

func decodeShowroomRecorderRooms(raw map[string]json.RawMessage) ([]string, error) {
	value, exists := raw["rooms"]
	if !exists {
		return nil, fmt.Errorf("Showroom recorder config has no top-level rooms list")
	}
	var rooms []string
	if err := json.Unmarshal(value, &rooms); err != nil || rooms == nil {
		return nil, fmt.Errorf("Showroom recorder top-level rooms list is invalid")
	}
	for _, room := range rooms {
		if !showroomRoomKeyPattern.MatchString(strings.TrimSpace(room)) {
			return nil, fmt.Errorf("Showroom recorder config contains an invalid room key")
		}
	}
	return rooms, nil
}

func backupShowroomConfig(path string, original []byte, reason string) (string, error) {
	dir := filepath.Dir(path)
	prefix := filepath.Base(path) + ".bak." + time.Now().UTC().Format("20060102_150405") + "_" + reason
	for suffix := 0; suffix < 100; suffix++ {
		name := prefix
		if suffix > 0 {
			name += fmt.Sprintf("_%02d", suffix)
		}
		backup := filepath.Join(dir, name)
		file, err := os.OpenFile(backup, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if os.IsExist(err) {
			continue
		}
		if err != nil {
			return "", err
		}
		if _, err := file.Write(original); err == nil {
			err = file.Sync()
		}
		if closeErr := file.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			_ = os.Remove(backup)
			return "", err
		}
		return backup, nil
	}
	return "", fmt.Errorf("could not allocate a unique backup name")
}

func atomicWriteShowroomRecorderConfig(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".showroom-rooms-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return replaceCookieFile(tmpPath, path)
}

// SetPlatformEnabled updates the exact flag consumed by the existing Showroom
// runner: bilibili_upload, acfun_upload, or tg_upload. It preserves every other
// field, including room lists and credentials.
func (s *ShowroomBilibiliStore) SetPlatformEnabled(platform AccountPlatform, enabled bool) (ShowroomPlatformConfig, error) {
	key, _, err := showroomPlatformKeys(platform)
	if err != nil {
		return ShowroomPlatformConfig{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.validateRecorderConfigPath(); err != nil {
		return ShowroomPlatformConfig{}, err
	}
	info, err := os.Lstat(s.path)
	if err != nil {
		return ShowroomPlatformConfig{}, err
	}
	original, err := media.ReadBoundedFile(s.path, media.MaxMetadataFileBytes)
	if err != nil {
		return ShowroomPlatformConfig{}, err
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(original, &raw); err != nil || raw == nil {
		return ShowroomPlatformConfig{}, fmt.Errorf("Showroom recorder config is invalid")
	}
	value, err := updateShowroomEnabledValue(raw[key], enabled)
	if err != nil {
		return ShowroomPlatformConfig{}, err
	}
	raw[key] = value
	data, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return ShowroomPlatformConfig{}, err
	}
	current, err := media.ReadBoundedFile(s.path, media.MaxMetadataFileBytes)
	if err != nil || !bytes.Equal(current, original) {
		return ShowroomPlatformConfig{}, fmt.Errorf("Showroom recorder config changed during this update; reload and try again")
	}
	backupName, err := backupShowroomConfig(s.path, original, "platform_toggle")
	if err != nil {
		return ShowroomPlatformConfig{}, fmt.Errorf("backup Showroom recorder config: %w", err)
	}
	if err := atomicWriteShowroomRecorderConfig(s.path, data, info.Mode().Perm()); err != nil {
		if restoreErr := atomicWriteShowroomRecorderConfig(s.path, original, info.Mode().Perm()); restoreErr != nil {
			return ShowroomPlatformConfig{}, fmt.Errorf("save Showroom config failed and rollback failed; backup preserved as %s: %w", filepath.Base(backupName), restoreErr)
		}
		return ShowroomPlatformConfig{}, fmt.Errorf("save Showroom config failed; original restored from backup %s: %w", filepath.Base(backupName), err)
	}
	return showroomPlatformFromRaw(raw, time.Now().UTC(), platform)
}

func showroomPlatformFromRaw(raw map[string]json.RawMessage, updatedAt time.Time, platform AccountPlatform) (ShowroomPlatformConfig, error) {
	key, roomKey, err := showroomPlatformKeys(platform)
	if err != nil {
		return ShowroomPlatformConfig{}, err
	}
	enabled := false
	if value, ok := raw[key]; ok {
		enabled, err = showroomEnabledValue(value)
		if err != nil {
			return ShowroomPlatformConfig{}, fmt.Errorf("read %s enabled flag: %w", platform, err)
		}
	}
	roomCount := 0
	if roomKey != "" {
		var block struct {
			Rooms []string `json:"rooms"`
		}
		if value, ok := raw[roomKey]; ok && len(bytes.TrimSpace(value)) > 0 {
			if err := json.Unmarshal(value, &block); err != nil {
				return ShowroomPlatformConfig{}, fmt.Errorf("read %s room config: %w", platform, err)
			}
		}
		roomCount = len(block.Rooms)
	}
	return ShowroomPlatformConfig{Platform: platform, Enabled: enabled, RoomCount: roomCount, UpdatedAt: updatedAt}, nil
}

func showroomEnabledValue(value json.RawMessage) (bool, error) {
	if len(value) == 0 {
		return false, nil
	}
	var enabled bool
	if err := json.Unmarshal(value, &enabled); err == nil {
		return enabled, nil
	}
	var block struct {
		Enabled bool `json:"enabled"`
	}
	if err := json.Unmarshal(value, &block); err != nil {
		return false, err
	}
	return block.Enabled, nil
}

func updateShowroomEnabledValue(value json.RawMessage, enabled bool) (json.RawMessage, error) {
	if len(value) == 0 {
		return json.Marshal(enabled)
	}
	var oldBool bool
	if err := json.Unmarshal(value, &oldBool); err == nil {
		return json.Marshal(enabled)
	}
	var block map[string]json.RawMessage
	if err := json.Unmarshal(value, &block); err != nil {
		return nil, err
	}
	if block == nil {
		block = map[string]json.RawMessage{}
	}
	rawEnabled, err := json.Marshal(enabled)
	if err != nil {
		return nil, err
	}
	block["enabled"] = rawEnabled
	return json.Marshal(block)
}

func showroomPlatformKeys(platform AccountPlatform) (flagKey, roomKey string, err error) {
	switch platform {
	case PlatformBilibili:
		return "bilibili_upload", "biliup", nil
	case PlatformAcfun:
		return "acfun_upload", "acfun", nil
	case PlatformTelegram:
		return "tg_upload", "", nil
	default:
		return "", "", fmt.Errorf("showroom platform %q is not configurable", platform)
	}
}

func (s *ShowroomBilibiliStore) readRawLocked() (map[string]json.RawMessage, os.FileInfo, error) {
	data, err := media.ReadBoundedFile(s.path, media.MaxMetadataFileBytes)
	if err != nil {
		return nil, nil, err
	}
	info, err := os.Stat(s.path)
	if err != nil {
		return nil, nil, err
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, nil, err
	}
	if raw == nil {
		raw = map[string]json.RawMessage{}
	}
	return raw, info, nil
}
