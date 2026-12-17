package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

type legacyOpsAccountFile struct {
	SchemaVersion     int                               `json:"schema_version"`
	Accounts          map[string]OpsAccountRow          `json:"accounts"`
	TelegramTargets   map[string]OpsTelegramTargetRow   `json:"telegram_targets"`
	OpenListTargets   map[string]OpsOpenListTargetRow   `json:"openlist_targets,omitempty"`
	RoomRules         map[string]OpsRoomRuleRow         `json:"room_rules"`
	NotificationRules map[string]OpsNotificationRuleRow `json:"notification_rules,omitempty"`
	Integrations      map[string]OpsIntegrationRow      `json:"integrations,omitempty"`
	Failures          []OpsDeliveryFailureRow           `json:"failures"`
}

// ProjectLegacyOpsAccounts imports the single historical AccountStore file
// into normalized account, target, rule, integration and failure tables.
func (s *Store) ProjectLegacyOpsAccounts(ctx context.Context) (int, error) {
	tx, err := s.write.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	digest, expected, prior, err := projectionState(ctx, tx, LegacyOpsAccounts)
	if err != nil {
		return 0, err
	}
	if prior >= 0 {
		return prior, nil
	}
	var metadataRows, existingRows int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM ops_meta`).Scan(&metadataRows); err != nil {
		return 0, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT
	 (SELECT count(*) FROM ops_accounts) + (SELECT count(*) FROM ops_telegram_targets) +
	 (SELECT count(*) FROM ops_openlist_targets) + (SELECT count(*) FROM ops_room_rules) +
	 (SELECT count(*) FROM ops_notification_rules) + (SELECT count(*) FROM ops_integrations) +
	 (SELECT count(*) FROM ops_delivery_failures)`).Scan(&existingRows); err != nil {
		return 0, err
	}
	if metadataRows != 0 || existingRows != 0 {
		return 0, errors.New("SQLite ops account state already exists; refusing to overwrite it with legacy JSON")
	}
	if expected != 1 {
		return 0, errors.New("legacy ops account document must contain exactly one root record")
	}
	var raw string
	if err := tx.QueryRowContext(ctx, `SELECT payload_json FROM legacy_records WHERE source_kind=? AND record_key='root'`, LegacyOpsAccounts).Scan(&raw); err != nil {
		return 0, err
	}
	var legacy legacyOpsAccountFile
	if err := json.Unmarshal([]byte(raw), &legacy); err != nil {
		return 0, errors.New("invalid legacy ops account document")
	}
	state := OpsAccountState{SchemaVersion: legacy.SchemaVersion, Failures: legacy.Failures}
	if state.SchemaVersion == 0 {
		state.SchemaVersion = 4
	}
	for key, row := range legacy.Accounts {
		if row.ID == "" {
			row.ID = key
		}
		if row.ID != key {
			return 0, fmt.Errorf("legacy ops account identity mismatch for %q", key)
		}
		state.Accounts = append(state.Accounts, row)
	}
	for key, row := range legacy.TelegramTargets {
		if row.ID == "" {
			row.ID = key
		}
		if row.ID != key {
			return 0, fmt.Errorf("legacy Telegram target identity mismatch for %q", key)
		}
		state.TelegramTargets = append(state.TelegramTargets, row)
	}
	for key, row := range legacy.OpenListTargets {
		if row.ID == "" {
			row.ID = key
		}
		if row.ID != key {
			return 0, fmt.Errorf("legacy OpenList target identity mismatch for %q", key)
		}
		state.OpenListTargets = append(state.OpenListTargets, row)
	}
	for key, row := range legacy.RoomRules {
		platform := strings.ToLower(strings.TrimSpace(row.SourcePlatform))
		if platform == "" {
			platform = "showroom"
		}
		roomKey := strings.TrimSpace(row.RoomKey)
		if roomKey == "" {
			roomKey = key
			if platform != "showroom" {
				prefix := platform + ":"
				if strings.HasPrefix(strings.ToLower(roomKey), prefix) {
					roomKey = roomKey[len(prefix):]
				}
			}
		}
		storageKey := roomKey
		if platform != "showroom" {
			storageKey = platform + ":" + strings.ToLower(roomKey)
		}
		if storageKey != key {
			return 0, fmt.Errorf("legacy room rule identity mismatch for %q", key)
		}
		row.RoomKey = roomKey
		row.SourcePlatform = platform
		state.RoomRules = append(state.RoomRules, row)
	}
	for key, row := range legacy.NotificationRules {
		if row.ID == "" {
			row.ID = key
		}
		if row.ID != key {
			return 0, fmt.Errorf("legacy notification rule identity mismatch for %q", key)
		}
		state.NotificationRules = append(state.NotificationRules, row)
	}
	for key, row := range legacy.Integrations {
		if row.Platform == "" {
			row.Platform = key
		}
		if row.Platform != key {
			return 0, fmt.Errorf("legacy integration identity mismatch for %q", key)
		}
		state.Integrations = append(state.Integrations, row)
	}
	for i := range state.Failures {
		if state.Failures[i].ID == "" {
			return 0, errors.New("legacy delivery failure is missing its identity")
		}
	}
	sort.Slice(state.Accounts, func(i, j int) bool { return state.Accounts[i].ID < state.Accounts[j].ID })
	sort.Slice(state.TelegramTargets, func(i, j int) bool { return state.TelegramTargets[i].ID < state.TelegramTargets[j].ID })
	sort.Slice(state.OpenListTargets, func(i, j int) bool { return state.OpenListTargets[i].ID < state.OpenListTargets[j].ID })
	sort.Slice(state.RoomRules, func(i, j int) bool {
		if state.RoomRules[i].SourcePlatform == state.RoomRules[j].SourcePlatform {
			return state.RoomRules[i].RoomKey < state.RoomRules[j].RoomKey
		}
		return state.RoomRules[i].SourcePlatform < state.RoomRules[j].SourcePlatform
	})
	sort.Slice(state.NotificationRules, func(i, j int) bool { return state.NotificationRules[i].ID < state.NotificationRules[j].ID })
	sort.Slice(state.Integrations, func(i, j int) bool { return state.Integrations[i].Platform < state.Integrations[j].Platform })
	if err := replaceOpsAccountStateTx(ctx, tx, state); err != nil {
		return 0, fmt.Errorf("project normalized ops account state: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO legacy_projections(source_kind,sha256,record_count) VALUES(?,?,?)`, LegacyOpsAccounts, digest, expected); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return expected, nil
}
