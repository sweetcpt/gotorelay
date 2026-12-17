package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"gotobot/internal/media"
)

type LegacyKind string

const (
	LegacyTaskLedger            LegacyKind = "task-ledger"
	LegacyArchive               LegacyKind = "archive"
	LegacyReplayCache           LegacyKind = "replay-cache"
	LegacyReplayLedger          LegacyKind = "replay-ledger"
	LegacyOpsAccounts           LegacyKind = "ops-accounts"
	LegacyInstagramPoolManifest LegacyKind = "instagram-pool-manifest"
	LegacyInstagramPoolState    LegacyKind = "instagram-pool-state"
	LegacyCollectorState        LegacyKind = "collector-state"
	LegacyPlatformSession       LegacyKind = "platform-session"
)

// ReadLegacyRecords streams one raw JSON record at a time. Visitors must use
// a transaction and enforce unique keys: a malformed tail or duplicate may be
// discovered after earlier records have been visited. The raw record is never
// logged, since it can contain private business data.
func ReadLegacyRecords(path string, kind LegacyKind, visit func(string, json.RawMessage) error) error {
	if visit == nil {
		return errors.New("legacy visitor is required")
	}
	var expected json.Delim
	switch kind {
	case LegacyTaskLedger:
		expected = '['
	case LegacyArchive, LegacyReplayCache, LegacyReplayLedger, LegacyOpsAccounts, LegacyInstagramPoolManifest, LegacyInstagramPoolState, LegacyCollectorState, LegacyPlatformSession:
		expected = '{'
	default:
		return errors.New("unsupported legacy record type")
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	dec := media.NewRecordDecoder(f)
	if kind == LegacyPlatformSession {
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return fmt.Errorf("decode %s record: %w", kind, err)
		}
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			return fmt.Errorf("invalid %s record", kind)
		}
		var identity struct {
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(raw, &identity); err != nil {
			return fmt.Errorf("decode session identity: %w", err)
		}
		if strings.TrimSpace(identity.SessionID) == "" {
			return errors.New("platform session is missing session_id")
		}
		if err := visit(identity.SessionID, raw); err != nil {
			return fmt.Errorf("visit %s record: %w", kind, err)
		}
		if _, err := dec.Token(); !errors.Is(err, io.EOF) {
			if err == nil {
				return fmt.Errorf("trailing data after %s", kind)
			}
			return fmt.Errorf("read %s trailing data: %w", kind, err)
		}
		return nil
	}
	if kind == LegacyOpsAccounts || kind == LegacyInstagramPoolManifest || kind == LegacyInstagramPoolState {
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return fmt.Errorf("decode %s document: %w", kind, err)
		}
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			return fmt.Errorf("invalid %s document", kind)
		}
		if err := visit("root", raw); err != nil {
			return fmt.Errorf("visit %s document: %w", kind, err)
		}
		if _, err := dec.Token(); !errors.Is(err, io.EOF) {
			if err == nil {
				return fmt.Errorf("trailing data after %s", kind)
			}
			return fmt.Errorf("read %s trailing data: %w", kind, err)
		}
		return nil
	}
	tok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("read %s root: %w", kind, err)
	}
	if tok != expected {
		return fmt.Errorf("invalid %s root", kind)
	}
	for dec.More() {
		var key string
		if expected == '{' {
			tok, err = dec.Token()
			if err != nil {
				return fmt.Errorf("read %s key: %w", kind, err)
			}
			var ok bool
			key, ok = tok.(string)
			if !ok || strings.TrimSpace(key) == "" {
				return fmt.Errorf("invalid %s key", kind)
			}
		}
		var raw json.RawMessage
		if err = dec.Decode(&raw); err != nil {
			return fmt.Errorf("decode %s record: %w", kind, err)
		}
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			return fmt.Errorf("invalid %s record", kind)
		}
		if expected == '[' {
			var identity struct {
				ID   string `json:"id"`
				Task struct {
					ID string `json:"id"`
				} `json:"task"`
			}
			if err := json.Unmarshal(raw, &identity); err != nil {
				return fmt.Errorf("decode ledger identity: %w", err)
			}
			key = identity.ID
			if strings.TrimSpace(key) == "" || (identity.Task.ID != "" && identity.Task.ID != key) {
				return errors.New("invalid or conflicting ledger identity")
			}
		}
		if err := visit(key, raw); err != nil {
			return fmt.Errorf("visit %s record: %w", kind, err)
		}
	}
	if _, err = dec.Token(); err != nil {
		return fmt.Errorf("read %s end: %w", kind, err)
	}
	if _, err = dec.Token(); !errors.Is(err, io.EOF) {
		if err == nil {
			return fmt.Errorf("trailing data after %s", kind)
		}
		return fmt.Errorf("read %s trailing data: %w", kind, err)
	}
	return nil
}
