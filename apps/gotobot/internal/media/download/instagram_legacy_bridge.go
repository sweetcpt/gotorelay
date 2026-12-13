package download

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"gotobot/internal/media"
)

// The Python Monitor owns the same state file under its kernel file lock.
// Go writes an in-flight marker before its SQLite claim, so a crash anywhere
// between admission and child termination also stops the older Python owner.
// Unknown historical fields and discovery cursors are preserved.
func loadInstagramLegacyBridge(path string, generation int64) (map[string]any, error) {
	raw, err := media.ReadBoundedFile(path, 1024*1024)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]any{"version": float64(1), "generation": float64(generation),
			"accounts": map[string]any{}, "discoveries": map[string]any{}}, nil
	}
	if err != nil {
		return nil, errors.New("Instagram legacy state unavailable")
	}
	var state map[string]any
	if err = json.Unmarshal(raw, &state); err != nil || state == nil {
		return nil, errors.New("Instagram legacy state invalid")
	}
	return state, nil
}

func persistInstagramLegacyBridge(path string, state map[string]any) error {
	directory := filepath.Dir(path)
	f, err := os.CreateTemp(directory, ".instagram-state-*")
	if err != nil {
		return errors.New("Instagram legacy state update failed")
	}
	defer os.Remove(f.Name())
	if err = f.Chmod(0600); err != nil {
		_ = f.Close()
		return err
	}
	encoder := json.NewEncoder(f)
	if err = encoder.Encode(state); err != nil {
		_ = f.Close()
		return errors.New("Instagram legacy state update failed")
	}
	if err = f.Sync(); err != nil {
		_ = f.Close()
		return errors.New("Instagram legacy state update failed")
	}
	if err = f.Close(); err != nil {
		return errors.New("Instagram legacy state update failed")
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return errors.New("Instagram legacy state update failed")
	}
	// fsync the directory on Linux so an unexpected power loss cannot silently
	// erase the durable in-flight record.
	if dir, err := os.Open(directory); err == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	return nil
}

func beginInstagramLegacyBridge(path string, generation int64, account, operation string) (map[string]any, error) {
	state, err := loadInstagramLegacyBridge(path, generation)
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256([]byte(operation))
	state["in_flight"] = map[string]any{"account": account, "operation": hex.EncodeToString(digest[:]), "started": float64(time.Now().UnixNano()) / float64(time.Second)}
	if err = persistInstagramLegacyBridge(path, state); err != nil {
		return nil, err
	}
	return state, nil
}

func finishInstagramLegacyBridge(path string, state map[string]any, account string, generation int64, outcome string, uncertain bool, next time.Time) error {
	if uncertain {
		// Preserve the in-flight record: Python's _read will quarantine it.
		return nil
	}
	state["in_flight"] = nil
	state["next_request"] = float64(next.UnixNano()) / float64(time.Second)
	if outcome == "auth_expired" {
		accounts, ok := state["accounts"].(map[string]any)
		if !ok {
			return errors.New("Instagram legacy account state invalid")
		}
		saved, _ := accounts[account].(map[string]any)
		if saved == nil {
			saved = map[string]any{}
		}
		saved["blocked"] = true
		saved["generation"] = float64(generation)
		saved["last_outcome"] = "auth_expired"
		accounts[account] = saved
	} else if outcome != "" {
		state["pause"] = outcome
	}
	return persistInstagramLegacyBridge(path, state)
}
