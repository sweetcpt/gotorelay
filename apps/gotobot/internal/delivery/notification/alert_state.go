package notification

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gotobot/internal/delivery"
	"gotobot/internal/delivery/telegram"
)

type alertKey struct {
	ChatID    int64  `json:"chat_id"`
	Source    string `json:"source"`
	FaultType string `json:"fault_type"`
}

func (k alertKey) String() string {
	return fmt.Sprintf("%d|%s|%s", k.ChatID, k.Source, k.FaultType)
}

type alertRecord struct {
	Key             alertKey  `json:"key"`
	Active          bool      `json:"active"`
	FirstSent       bool      `json:"first_sent"`
	Uncertain       bool      `json:"uncertain"`
	InFlight        bool      `json:"-"`
	Sending         bool      `json:"sending,omitempty"`
	Recovering      bool      `json:"recovering,omitempty"`
	SentCount       int       `json:"sent_count"`
	SuppressedCount int       `json:"suppressed_count"`
	FirstSeenAt     time.Time `json:"first_seen_at"`
	LastSentAt      time.Time `json:"last_sent_at"`
	LastFailureAt   time.Time `json:"last_failure_at"`
	CooldownUntil   time.Time `json:"cooldown_until"`
}

type persistedAlertState struct {
	Version int           `json:"version"`
	Records []alertRecord `json:"records"`
}

type deliveryOutcome uint8

const (
	outcomeSent deliveryOutcome = iota
	outcomeDefiniteNotSent
	outcomeUncertain
)

type messagePriority uint8

const (
	priorityNormal messagePriority = iota
	prioritySummary
	priorityFirstAlert
	priorityRecovery
)

func (p messagePriority) isCritical() bool {
	return p == priorityFirstAlert || p == priorityRecovery
}

func isRoutineFetchEvent(eventType string) bool {
	switch eventType {
	case string(EventFetchStart), "fetch.complete", string(EventFetchResult):
		return true
	default:
		return false
	}
}

func isDeduplicatedFaultEvent(eventType string) bool {
	return eventType == "collector.link.failed" ||
		eventType == "fetch.failed" ||
		eventType == "replay.blocked" ||
		strings.HasPrefix(eventType, "cookie.") ||
		strings.HasSuffix(eventType, ".rate_limited")
}

func isRecoveryEvent(eventType string) bool {
	return eventType == "fetch.recovered" || eventType == "collector.link.recovered"
}

func inferSourceFromMessage(eventType, message string) string {
	for _, field := range strings.Fields(message) {
		trimmed := strings.Trim(field, "：:,;()（）[]【】。")
		lower := strings.ToLower(trimmed)
		if strings.HasPrefix(lower, "joylink:") || strings.HasPrefix(lower, "melink:") ||
			strings.HasPrefix(lower, "x:") || strings.HasPrefix(lower, "instagram:") ||
			strings.HasPrefix(lower, "youtube:") || strings.HasPrefix(lower, "showroom:") ||
			strings.HasPrefix(lower, "tiktok:") {
			return trimmed
		}
	}
	return eventType
}

func formatSummaryAlert(source, faultType string, suppressed int, detail string) string {
	if suppressed <= 0 {
		return detail
	}
	return fmt.Sprintf("故障持续（冷却期内已合并 %d 次同类告警）[%s / %s]：%s", suppressed, source, faultType, detail)
}

func loadAlertState(path string) (map[alertKey]*alertRecord, error) {
	records := map[alertKey]*alertRecord{}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return records, nil
		}
		return nil, err
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return records, nil
	}
	var state persistedAlertState
	if err := json.Unmarshal(data, &state); err != nil {
		return nil, err
	}
	for i := range state.Records {
		rec := state.Records[i]
		if !rec.Active {
			continue
		}
		// A crash after transmission began is not proof of non-delivery.
		if rec.Sending && rec.Recovering {
			continue
		}
		if rec.Sending {
			rec.Uncertain = true
		}
		rec.InFlight = false
		rec.Sending = false
		rec.Recovering = false
		copyRec := rec
		records[rec.Key] = &copyRec
	}
	return records, nil
}

func saveAlertState(path string, alerts map[alertKey]*alertRecord) error {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	state := persistedAlertState{Version: 1}
	for _, rec := range alerts {
		if rec == nil || !rec.Active {
			continue
		}
		// Do not persist un-sent, non-uncertain initial failures as active cooldowns.
		if !rec.FirstSent && !rec.Uncertain && !rec.Sending {
			continue
		}
		state.Records = append(state.Records, *rec)
	}
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".alert-state-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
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
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func classifyDeliveryOutcome(err error) deliveryOutcome {
	if err == nil {
		return outcomeSent
	}
	if telegram.IsTextNotSent(err) {
		return outcomeDefiniteNotSent
	}
	msg := strings.ToLower(err.Error())
	if delivery.IsUncertain(err) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) ||
		strings.Contains(msg, "outcome is uncertain") ||
		strings.Contains(msg, "no matching message receipt") ||
		strings.Contains(msg, "bot api notification returned http 5") ||
		strings.Contains(msg, "uncertain") ||
		strings.Contains(msg, "timeout") ||
		strings.Contains(msg, "timed out") ||
		strings.Contains(msg, "connection reset") ||
		strings.Contains(msg, "eof") {
		return outcomeUncertain
	}
	return outcomeDefiniteNotSent
}
