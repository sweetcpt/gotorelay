package melink

import (
	"gotobot/internal/media"

	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gotobot/internal/store/state"
)

const maxDeviceStateBytes = 4096

type deviceState struct {
	DeviceUUID string `json:"device_uuid"`
}

// EnsureDeviceUUID creates one runtime device identity and keeps it stable for
// the account. A damaged state is quarantined and returned as an error rather
// than silently creating a new identity and replaying history.
func EnsureDeviceUUID(path string) (string, error) {
	path, err := validateDeviceStatePath(path)
	if err != nil {
		return "", err
	}
	data, err := media.ReadBoundedFile(path, media.MaxMetadataFileBytes)
	if errors.Is(err, os.ErrNotExist) {
		return ResetDeviceUUID(path)
	}
	if err != nil {
		return "", errors.New("read ME LINK device state")
	}
	if len(data) > maxDeviceStateBytes {
		return "", quarantineDeviceState(path, errors.New("device state exceeds limit"))
	}
	var stored deviceState
	if err := json.Unmarshal(data, &stored); err != nil {
		return "", quarantineDeviceState(path, errors.New("decode ME LINK device state"))
	}
	stored.DeviceUUID = strings.TrimSpace(stored.DeviceUUID)
	if !validDeviceUUID(stored.DeviceUUID) {
		return "", quarantineDeviceState(path, errors.New("ME LINK device state contains an invalid UUID"))
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return "", errors.New("protect ME LINK device state")
	}
	return stored.DeviceUUID, nil
}

// ResetDeviceUUID is intentionally separate from EnsureDeviceUUID so rotating
// the app identity is an explicit maintenance action, not corruption recovery.
func ResetDeviceUUID(path string) (string, error) {
	path, err := validateDeviceStatePath(path)
	if err != nil {
		return "", err
	}
	deviceUUID, err := newOpaqueID()
	if err != nil {
		return "", errors.New("generate ME LINK device UUID")
	}
	data, err := json.MarshalIndent(deviceState{DeviceUUID: deviceUUID}, "", "  ")
	if err != nil {
		return "", errors.New("encode ME LINK device state")
	}
	if err := state.AtomicWriteFile(path, data, 0o600); err != nil {
		return "", errors.New("write ME LINK device state")
	}
	return deviceUUID, nil
}

func validateDeviceStatePath(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" || !filepath.IsAbs(path) {
		return "", errors.New("ME LINK device state path must be absolute")
	}
	path = filepath.Clean(path)
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("ME LINK device state must not be a symlink")
	}
	return path, nil
}

func quarantineDeviceState(path string, cause error) error {
	quarantine := fmt.Sprintf("%s.corrupt-%d", path, time.Now().UnixNano())
	if err := os.Rename(path, quarantine); err != nil {
		return fmt.Errorf("%w; quarantine failed", cause)
	}
	return fmt.Errorf("%w; state quarantined", cause)
}

func validDeviceUUID(value string) bool {
	// The official iOS client persists its otherwise canonical UUID with an
	// "ios_" transport prefix. Preserve that stable identity when migrating a
	// verified local session instead of creating a second device.
	value = strings.TrimPrefix(value, "ios_")
	if len(value) != 36 {
		return false
	}
	for index, r := range value {
		if index == 8 || index == 13 || index == 18 || index == 23 {
			if r != '-' {
				return false
			}
			continue
		}
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
			return false
		}
	}
	return true
}
