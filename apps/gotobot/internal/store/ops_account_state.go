package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

type OpsAccountState struct {
	SchemaVersion     int
	Accounts          []OpsAccountRow
	TelegramTargets   []OpsTelegramTargetRow
	OpenListTargets   []OpsOpenListTargetRow
	RoomRules         []OpsRoomRuleRow
	NotificationRules []OpsNotificationRuleRow
	Integrations      []OpsIntegrationRow
	Failures          []OpsDeliveryFailureRow
}

type OpsAccountRow struct {
	ID            string    `json:"id"`
	Platform      string    `json:"platform"`
	DisplayName   string    `json:"display_name"`
	Purpose       string    `json:"purpose"`
	Enabled       bool      `json:"enabled"`
	Status        string    `json:"status"`
	LastFailure   string    `json:"last_failure,omitempty"`
	CooldownUntil time.Time `json:"cooldown_until,omitempty"`
	UpdatedAt     time.Time `json:"updated_at"`
	CredentialRef string    `json:"credential_ref,omitempty"`
	FailureStreak int       `json:"failure_streak,omitempty"`
}

type OpsTelegramTargetRow struct {
	ID           string    `json:"id"`
	Platform     string    `json:"platform,omitempty"`
	ChatID       int64     `json:"chat_id"`
	DisplayName  string    `json:"display_name"`
	Enabled      bool      `json:"enabled"`
	Verification string    `json:"verification"`
	VerifiedAt   time.Time `json:"verified_at,omitempty"`
	LastFailure  string    `json:"last_failure,omitempty"`
	AdminAlert   bool      `json:"admin_alert"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type OpsOpenListTargetRow struct {
	ID             string    `json:"id"`
	DisplayName    string    `json:"display_name"`
	BaseURL        string    `json:"base_url"`
	PublicBaseURL  string    `json:"public_base_url,omitempty"`
	MountPath      string    `json:"mount_path"`
	AccountID      string    `json:"account_id,omitempty"`
	VerifyMode     string    `json:"verify_mode,omitempty"`
	MaxConcurrency int       `json:"max_concurrency,omitempty"`
	Enabled        bool      `json:"enabled"`
	UpdatedAt      time.Time `json:"updated_at"`
}

type OpsRoomRuleRow struct {
	RoomKey           string    `json:"room_key"`
	SourcePlatform    string    `json:"source_platform,omitempty"`
	PersonID          string    `json:"person_id,omitempty"`
	SourceDisplayName string    `json:"source_display_name,omitempty"`
	TelegramEnabled   bool      `json:"telegram_enabled"`
	TelegramTargetIDs []string  `json:"telegram_target_ids"`
	BilibiliEnabled   bool      `json:"bilibili_enabled"`
	BilibiliAccountID string    `json:"bilibili_account_id,omitempty"`
	BilibiliSeasonID  string    `json:"bilibili_season_id,omitempty"`
	BilibiliPartition int       `json:"bilibili_partition,omitempty"`
	BilibiliCopyright int       `json:"bilibili_copyright,omitempty"`
	BilibiliDTime     int       `json:"bilibili_dtime,omitempty"`
	BilibiliLine      string    `json:"bilibili_line,omitempty"`
	BilibiliSubmit    string    `json:"bilibili_submit,omitempty"`
	BilibiliDynamic   string    `json:"bilibili_dynamic,omitempty"`
	BilibiliNoReprint bool      `json:"bilibili_no_reprint,omitempty"`
	AcfunEnabled      bool      `json:"acfun_enabled"`
	AcfunAccountID    string    `json:"acfun_account_id,omitempty"`
	OpenListEnabled   bool      `json:"openlist_enabled,omitempty"`
	OpenListTargetIDs []string  `json:"openlist_target_ids,omitempty"`
	OpenListRemoteDir string    `json:"openlist_remote_dir,omitempty"`
	TitleTemplate     string    `json:"title_template,omitempty"`
	Description       string    `json:"description,omitempty"`
	Tags              []string  `json:"tags,omitempty"`
	Version           int       `json:"version"`
	UpdatedAt         time.Time `json:"updated_at"`
}

type OpsNotificationRuleRow struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Enabled    bool      `json:"enabled"`
	EventTypes []string  `json:"event_types"`
	TargetIDs  []string  `json:"target_ids"`
	UpdatedAt  time.Time `json:"updated_at"`
}

type OpsIntegrationRow struct {
	Platform  string    `json:"platform"`
	Enabled   bool      `json:"enabled"`
	UpdatedAt time.Time `json:"updated_at"`
}

type OpsDeliveryFailureRow struct {
	ID                 string    `json:"id"`
	RoomKey            string    `json:"room_key"`
	Platform           string    `json:"platform"`
	AccountID          string    `json:"account_id"`
	AccountDisplayName string    `json:"account_display_name"`
	Stage              string    `json:"stage"`
	ErrorCode          string    `json:"error_code"`
	NotificationStatus string    `json:"notification_status"`
	OccurredAt         time.Time `json:"occurred_at"`
	Current            bool      `json:"current,omitempty"`
	ResolvedAt         time.Time `json:"resolved_at,omitempty"`
}

func (s *Store) LoadOpsAccountState() (OpsAccountState, error) {
	ctx := context.Background()
	state := OpsAccountState{}
	if err := s.read.QueryRowContext(ctx, `SELECT value FROM ops_meta WHERE key='schema_version'`).Scan(&state.SchemaVersion); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return state, err
	}
	rows, err := s.read.QueryContext(ctx, `SELECT account_id,platform,display_name,purpose,enabled,status,last_failure,cooldown_until,updated_at,credential_ref,failure_streak FROM ops_accounts ORDER BY account_id`)
	if err != nil {
		return state, err
	}
	for rows.Next() {
		var v OpsAccountRow
		var enabled int
		var cooldown, updated int64
		if err := rows.Scan(&v.ID, &v.Platform, &v.DisplayName, &v.Purpose, &enabled, &v.Status, &v.LastFailure, &cooldown, &updated, &v.CredentialRef, &v.FailureStreak); err != nil {
			_ = rows.Close()
			return state, err
		}
		v.Enabled, v.CooldownUntil, v.UpdatedAt = enabled != 0, timeFromUnixNano(cooldown), timeFromUnixNano(updated)
		state.Accounts = append(state.Accounts, v)
	}
	if err := closeRows(rows); err != nil {
		return state, err
	}
	rows, err = s.read.QueryContext(ctx, `SELECT target_id,platform,chat_id,display_name,enabled,verification,verified_at,last_failure,admin_alert,updated_at FROM ops_telegram_targets ORDER BY target_id`)
	if err != nil {
		return state, err
	}
	for rows.Next() {
		var v OpsTelegramTargetRow
		var enabled, alert int
		var verified, updated int64
		if err := rows.Scan(&v.ID, &v.Platform, &v.ChatID, &v.DisplayName, &enabled, &v.Verification, &verified, &v.LastFailure, &alert, &updated); err != nil {
			_ = rows.Close()
			return state, err
		}
		v.Enabled, v.AdminAlert, v.VerifiedAt, v.UpdatedAt = enabled != 0, alert != 0, timeFromUnixNano(verified), timeFromUnixNano(updated)
		state.TelegramTargets = append(state.TelegramTargets, v)
	}
	if err := closeRows(rows); err != nil {
		return state, err
	}
	rows, err = s.read.QueryContext(ctx, `SELECT target_id,display_name,base_url,public_base_url,mount_path,account_id,verify_mode,max_concurrency,enabled,updated_at FROM ops_openlist_targets ORDER BY target_id`)
	if err != nil {
		return state, err
	}
	for rows.Next() {
		var v OpsOpenListTargetRow
		var enabled int
		var updated int64
		if err := rows.Scan(&v.ID, &v.DisplayName, &v.BaseURL, &v.PublicBaseURL, &v.MountPath, &v.AccountID, &v.VerifyMode, &v.MaxConcurrency, &enabled, &updated); err != nil {
			_ = rows.Close()
			return state, err
		}
		v.Enabled, v.UpdatedAt = enabled != 0, timeFromUnixNano(updated)
		state.OpenListTargets = append(state.OpenListTargets, v)
	}
	if err := closeRows(rows); err != nil {
		return state, err
	}
	rows, err = s.read.QueryContext(ctx, `SELECT room_key,source_platform,person_id,source_display_name,telegram_enabled,bilibili_enabled,bilibili_account_id,bilibili_season_id,bilibili_partition,bilibili_copyright,bilibili_dtime,bilibili_line,bilibili_submit,bilibili_dynamic,bilibili_no_reprint,acfun_enabled,acfun_account_id,openlist_enabled,openlist_remote_dir,title_template,description,version,updated_at FROM ops_room_rules ORDER BY room_key`)
	if err != nil {
		return state, err
	}
	roomIndex := make(map[string]int)
	for rows.Next() {
		var v OpsRoomRuleRow
		var telegram, bili, noReprint, acfun, openlist int
		var updated int64
		if err := rows.Scan(&v.RoomKey, &v.SourcePlatform, &v.PersonID, &v.SourceDisplayName, &telegram, &bili, &v.BilibiliAccountID, &v.BilibiliSeasonID, &v.BilibiliPartition, &v.BilibiliCopyright, &v.BilibiliDTime, &v.BilibiliLine, &v.BilibiliSubmit, &v.BilibiliDynamic, &noReprint, &acfun, &v.AcfunAccountID, &openlist, &v.OpenListRemoteDir, &v.TitleTemplate, &v.Description, &v.Version, &updated); err != nil {
			_ = rows.Close()
			return state, err
		}
		v.TelegramEnabled, v.BilibiliEnabled, v.BilibiliNoReprint = telegram != 0, bili != 0, noReprint != 0
		v.AcfunEnabled, v.OpenListEnabled, v.UpdatedAt = acfun != 0, openlist != 0, timeFromUnixNano(updated)
		storageKey := v.RoomKey
		v.RoomKey = opsRoomRuleLogicalKey(v.SourcePlatform, storageKey)
		roomIndex[storageKey] = len(state.RoomRules)
		state.RoomRules = append(state.RoomRules, v)
	}
	if err := closeRows(rows); err != nil {
		return state, err
	}
	if err := loadOpsRoomRuleValues(ctx, s.read, state.RoomRules, roomIndex, "ops_room_rule_telegram_targets", "target_id", func(v *OpsRoomRuleRow, item string) { v.TelegramTargetIDs = append(v.TelegramTargetIDs, item) }); err != nil {
		return state, err
	}
	if err := loadOpsRoomRuleValues(ctx, s.read, state.RoomRules, roomIndex, "ops_room_rule_openlist_targets", "target_id", func(v *OpsRoomRuleRow, item string) { v.OpenListTargetIDs = append(v.OpenListTargetIDs, item) }); err != nil {
		return state, err
	}
	if err := loadOpsRoomRuleValues(ctx, s.read, state.RoomRules, roomIndex, "ops_room_rule_tags", "tag", func(v *OpsRoomRuleRow, item string) { v.Tags = append(v.Tags, item) }); err != nil {
		return state, err
	}
	rows, err = s.read.QueryContext(ctx, `SELECT rule_id,name,enabled,updated_at FROM ops_notification_rules ORDER BY rule_id`)
	if err != nil {
		return state, err
	}
	notificationIndex := make(map[string]int)
	for rows.Next() {
		var v OpsNotificationRuleRow
		var enabled int
		var updated int64
		if err := rows.Scan(&v.ID, &v.Name, &enabled, &updated); err != nil {
			_ = rows.Close()
			return state, err
		}
		v.Enabled, v.UpdatedAt = enabled != 0, timeFromUnixNano(updated)
		notificationIndex[v.ID] = len(state.NotificationRules)
		state.NotificationRules = append(state.NotificationRules, v)
	}
	if err := closeRows(rows); err != nil {
		return state, err
	}
	if err := loadOpsNotificationValues(ctx, s.read, state.NotificationRules, notificationIndex, "ops_notification_rule_events", "event_type", func(v *OpsNotificationRuleRow, item string) { v.EventTypes = append(v.EventTypes, item) }); err != nil {
		return state, err
	}
	if err := loadOpsNotificationValues(ctx, s.read, state.NotificationRules, notificationIndex, "ops_notification_rule_targets", "target_id", func(v *OpsNotificationRuleRow, item string) { v.TargetIDs = append(v.TargetIDs, item) }); err != nil {
		return state, err
	}
	rows, err = s.read.QueryContext(ctx, `SELECT platform,enabled,updated_at FROM ops_integrations ORDER BY platform`)
	if err != nil {
		return state, err
	}
	for rows.Next() {
		var v OpsIntegrationRow
		var enabled int
		var updated int64
		if err := rows.Scan(&v.Platform, &enabled, &updated); err != nil {
			_ = rows.Close()
			return state, err
		}
		v.Enabled, v.UpdatedAt = enabled != 0, timeFromUnixNano(updated)
		state.Integrations = append(state.Integrations, v)
	}
	if err := closeRows(rows); err != nil {
		return state, err
	}
	rows, err = s.read.QueryContext(ctx, `SELECT failure_id,room_key,platform,account_id,account_display_name,stage,error_code,notification_status,occurred_at,current,resolved_at FROM ops_delivery_failures ORDER BY occurred_at,failure_id`)
	if err != nil {
		return state, err
	}
	for rows.Next() {
		var v OpsDeliveryFailureRow
		var occurred, resolved int64
		var current int
		if err := rows.Scan(&v.ID, &v.RoomKey, &v.Platform, &v.AccountID, &v.AccountDisplayName, &v.Stage, &v.ErrorCode, &v.NotificationStatus, &occurred, &current, &resolved); err != nil {
			_ = rows.Close()
			return state, err
		}
		v.OccurredAt, v.Current, v.ResolvedAt = timeFromUnixNano(occurred), current != 0, timeFromUnixNano(resolved)
		state.Failures = append(state.Failures, v)
	}
	if err := closeRows(rows); err != nil {
		return state, err
	}
	return state, nil
}

func (s *Store) ReplaceOpsAccountState(state OpsAccountState) error {
	tx, err := s.write.BeginTx(context.Background(), nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := replaceOpsAccountStateTx(context.Background(), tx, state); err != nil {
		return err
	}
	return tx.Commit()
}

func replaceOpsAccountStateTx(ctx context.Context, tx *sql.Tx, state OpsAccountState) error {
	for _, table := range []string{"ops_delivery_failures", "ops_integrations", "ops_notification_rules", "ops_room_rules", "ops_openlist_targets", "ops_telegram_targets", "ops_accounts"} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO ops_meta(key,value) VALUES('schema_version',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, fmt.Sprint(state.SchemaVersion)); err != nil {
		return err
	}
	for _, v := range state.Accounts {
		if _, err := tx.ExecContext(ctx, `INSERT INTO ops_accounts(account_id,platform,display_name,purpose,enabled,status,last_failure,cooldown_until,updated_at,credential_ref,failure_streak) VALUES(?,?,?,?,?,?,?,?,?,?,?)`, v.ID, v.Platform, v.DisplayName, v.Purpose, boolInt(v.Enabled), v.Status, v.LastFailure, unixNanoOrZero(v.CooldownUntil), unixNanoOrZero(v.UpdatedAt), v.CredentialRef, v.FailureStreak); err != nil {
			return err
		}
	}
	for _, v := range state.TelegramTargets {
		if _, err := tx.ExecContext(ctx, `INSERT INTO ops_telegram_targets(target_id,platform,chat_id,display_name,enabled,verification,verified_at,last_failure,admin_alert,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?)`, v.ID, v.Platform, v.ChatID, v.DisplayName, boolInt(v.Enabled), v.Verification, unixNanoOrZero(v.VerifiedAt), v.LastFailure, boolInt(v.AdminAlert), unixNanoOrZero(v.UpdatedAt)); err != nil {
			return err
		}
	}
	for _, v := range state.OpenListTargets {
		if _, err := tx.ExecContext(ctx, `INSERT INTO ops_openlist_targets(target_id,display_name,base_url,public_base_url,mount_path,account_id,verify_mode,max_concurrency,enabled,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?)`, v.ID, v.DisplayName, v.BaseURL, v.PublicBaseURL, v.MountPath, v.AccountID, v.VerifyMode, v.MaxConcurrency, boolInt(v.Enabled), unixNanoOrZero(v.UpdatedAt)); err != nil {
			return err
		}
	}
	for _, v := range state.RoomRules {
		storageKey := opsRoomRuleStorageKey(v.SourcePlatform, v.RoomKey)
		if _, err := tx.ExecContext(ctx, `INSERT INTO ops_room_rules(room_key,source_platform,person_id,source_display_name,telegram_enabled,bilibili_enabled,bilibili_account_id,bilibili_season_id,bilibili_partition,bilibili_copyright,bilibili_dtime,bilibili_line,bilibili_submit,bilibili_dynamic,bilibili_no_reprint,acfun_enabled,acfun_account_id,openlist_enabled,openlist_remote_dir,title_template,description,version,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, storageKey, v.SourcePlatform, v.PersonID, v.SourceDisplayName, boolInt(v.TelegramEnabled), boolInt(v.BilibiliEnabled), v.BilibiliAccountID, v.BilibiliSeasonID, v.BilibiliPartition, v.BilibiliCopyright, v.BilibiliDTime, v.BilibiliLine, v.BilibiliSubmit, v.BilibiliDynamic, boolInt(v.BilibiliNoReprint), boolInt(v.AcfunEnabled), v.AcfunAccountID, boolInt(v.OpenListEnabled), v.OpenListRemoteDir, v.TitleTemplate, v.Description, v.Version, unixNanoOrZero(v.UpdatedAt)); err != nil {
			return err
		}
		if err := insertOpsValues(ctx, tx, "ops_room_rule_telegram_targets", "room_key", "target_id", storageKey, v.TelegramTargetIDs); err != nil {
			return err
		}
		if err := insertOpsValues(ctx, tx, "ops_room_rule_openlist_targets", "room_key", "target_id", storageKey, v.OpenListTargetIDs); err != nil {
			return err
		}
		if err := insertOpsValues(ctx, tx, "ops_room_rule_tags", "room_key", "tag", storageKey, v.Tags); err != nil {
			return err
		}
	}
	for _, v := range state.NotificationRules {
		if _, err := tx.ExecContext(ctx, `INSERT INTO ops_notification_rules(rule_id,name,enabled,updated_at) VALUES(?,?,?,?)`, v.ID, v.Name, boolInt(v.Enabled), unixNanoOrZero(v.UpdatedAt)); err != nil {
			return err
		}
		if err := insertOpsValues(ctx, tx, "ops_notification_rule_events", "rule_id", "event_type", v.ID, v.EventTypes); err != nil {
			return err
		}
		if err := insertOpsValues(ctx, tx, "ops_notification_rule_targets", "rule_id", "target_id", v.ID, v.TargetIDs); err != nil {
			return err
		}
	}
	for _, v := range state.Integrations {
		if _, err := tx.ExecContext(ctx, `INSERT INTO ops_integrations(platform,enabled,updated_at) VALUES(?,?,?)`, v.Platform, boolInt(v.Enabled), unixNanoOrZero(v.UpdatedAt)); err != nil {
			return err
		}
	}
	for _, v := range state.Failures {
		if _, err := tx.ExecContext(ctx, `INSERT INTO ops_delivery_failures(failure_id,room_key,platform,account_id,account_display_name,stage,error_code,notification_status,occurred_at,current,resolved_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)`, v.ID, v.RoomKey, v.Platform, v.AccountID, v.AccountDisplayName, v.Stage, v.ErrorCode, v.NotificationStatus, unixNanoOrZero(v.OccurredAt), boolInt(v.Current), unixNanoOrZero(v.ResolvedAt)); err != nil {
			return err
		}
	}
	return nil
}

func insertOpsValues(ctx context.Context, tx *sql.Tx, table, ownerColumn, valueColumn, owner string, values []string) error {
	for i, value := range values {
		query := fmt.Sprintf("INSERT INTO %s(%s,ordinal,%s) VALUES(?,?,?)", table, ownerColumn, valueColumn)
		if _, err := tx.ExecContext(ctx, query, owner, i, value); err != nil {
			return err
		}
	}
	return nil
}

func loadOpsRoomRuleValues(ctx context.Context, db *sql.DB, rules []OpsRoomRuleRow, index map[string]int, table, valueColumn string, appendValue func(*OpsRoomRuleRow, string)) error {
	query := fmt.Sprintf("SELECT room_key,%s FROM %s ORDER BY room_key,ordinal", valueColumn, table)
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return err
	}
	for rows.Next() {
		var owner, value string
		if err := rows.Scan(&owner, &value); err != nil {
			_ = rows.Close()
			return err
		}
		i, ok := index[owner]
		if !ok {
			_ = rows.Close()
			return fmt.Errorf("orphan ops room rule value for %q", owner)
		}
		appendValue(&rules[i], value)
	}
	return closeRows(rows)
}

func loadOpsNotificationValues(ctx context.Context, db *sql.DB, rules []OpsNotificationRuleRow, index map[string]int, table, valueColumn string, appendValue func(*OpsNotificationRuleRow, string)) error {
	query := fmt.Sprintf("SELECT rule_id,%s FROM %s ORDER BY rule_id,ordinal", valueColumn, table)
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return err
	}
	for rows.Next() {
		var owner, value string
		if err := rows.Scan(&owner, &value); err != nil {
			_ = rows.Close()
			return err
		}
		i, ok := index[owner]
		if !ok {
			_ = rows.Close()
			return fmt.Errorf("orphan ops notification rule value for %q", owner)
		}
		appendValue(&rules[i], value)
	}
	return closeRows(rows)
}

func closeRows(rows *sql.Rows) error {
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	return rows.Close()
}

func opsRoomRuleStorageKey(platform, roomKey string) string {
	p := strings.ToLower(strings.TrimSpace(platform))
	key := strings.TrimSpace(roomKey)
	if p == "" || p == "showroom" {
		return key
	}
	prefix := p + ":"
	if strings.HasPrefix(strings.ToLower(key), prefix) {
		return prefix + strings.ToLower(strings.TrimSpace(key[len(prefix):]))
	}
	return prefix + strings.ToLower(key)
}

func opsRoomRuleLogicalKey(platform, storageKey string) string {
	p := strings.ToLower(strings.TrimSpace(platform))
	key := strings.TrimSpace(storageKey)
	if p == "" || p == "showroom" {
		return key
	}
	prefix := p + ":"
	if strings.HasPrefix(strings.ToLower(key), prefix) {
		return key[len(prefix):]
	}
	return key
}
