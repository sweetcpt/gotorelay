package collectors

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"gotobot/internal/delivery"
	"gotobot/internal/media"
	"gotobot/internal/scheduler/tasks"
	"gotobot/internal/store/state"
)

// ReplayDeliverer is deliberately small so replay uses the same Telegram
// sender without being coupled to the normal collector task de-duplication.
type ReplayDeliverer interface {
	DeliverReplay(context.Context, tasks.Target, string, string, []string) error
}

// ReplayHistory is intentionally independent from Runtime and source clients.
// A replay can only enumerate already downloaded cache entries.
type ReplayHistory interface {
	Count(sourceKey, roomID string) (int, error)
	List(sourceKey, roomID string) ([]ReplayCachedPost, error)
}

type ReplayTimestampRefresher interface {
	RefreshPublishedAt([]CollectedPost) (updated, missing int, err error)
}

// ReplayPersistence stores the per-target replay ledger in the authoritative
// runtime database. The JSON payload is one replay record only; the store
// projects its run and message fields into separate SQLite rows.
type ReplayPersistence interface {
	LoadReplayRecords() ([][]byte, error)
	SaveReplayRecord(id string, recordJSON []byte) error
}

var ErrReplayCacheEmpty = errors.New("no cached source messages are available for replay")
var ErrReplayMissingPublishedTimestamp = errors.New("replay post is missing the original published timestamp")
var ErrReplayBlocked = errors.New("historical replay is blocked and requires explicit resume")
var ErrReplayDeliveryFailed = errors.New("cached replay delivery failed")

func isReplayDeliveryError(err error) bool {
	return errors.Is(err, ErrReplayBlocked) || errors.Is(err, ErrReplayDeliveryFailed)
}

func wrapReplayDeliveryError(err error) error {
	if err == nil || isReplayDeliveryError(err) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrReplayDeliveryFailed, err)
}

type ReplayStatus string

const (
	ReplayQueued         ReplayStatus = "queued"
	ReplayReadingHistory ReplayStatus = "reading_history"
	ReplayRunning        ReplayStatus = "running"
	ReplayFailed         ReplayStatus = "failed"
	ReplayCompleted      ReplayStatus = "completed"
	ReplayAttention      ReplayStatus = "attention"
)

type ReplayMessageStatus string

const (
	ReplayMessagePending   ReplayMessageStatus = "pending"
	ReplayMessageSending   ReplayMessageStatus = "sending"
	ReplayMessageCompleted ReplayMessageStatus = "completed"
	ReplayMessageUncertain ReplayMessageStatus = "uncertain"
)

// ReplayMessage is keyed by the source stable external key within one target
// and room. A sending marker is durable before the Telegram request. If the
// process dies at that boundary or delivery returns an uncertain error, only
// that single message is quarantined as uncertain without blocking the queue
// or risking a silent duplicate resend.
type ReplayMessage struct {
	Status      ReplayMessageStatus `json:"status"`
	ErrorCode   string              `json:"error_code,omitempty"`
	AlertedAt   time.Time           `json:"alerted_at,omitempty"`
	CompletedAt time.Time           `json:"completed_at,omitempty"`
	UpdatedAt   time.Time           `json:"updated_at"`
}

// ReplayRecord is the persistent per-target delivery ledger. TargetID rather
// than the mutable display name is the scope, so a newly created channel is
// independently eligible for one full history replay.
type ReplayRecord struct {
	ID              string                   `json:"id"`
	SourceKey       string                   `json:"source_key"`
	RoomID          string                   `json:"room_id"`
	TargetID        string                   `json:"target_id"`
	Target          tasks.Target             `json:"target"`
	Status          ReplayStatus             `json:"status"`
	TotalSeen       int                      `json:"total_seen"`
	Completed       int                      `json:"completed"`
	LastExternalKey string                   `json:"last_external_key,omitempty"`
	LastError       string                   `json:"last_error,omitempty"`
	StartedAt       time.Time                `json:"started_at,omitempty"`
	CompletedAt     time.Time                `json:"completed_at,omitempty"`
	UpdatedAt       time.Time                `json:"updated_at"`
	QueuedRevision  uint64                   `json:"queued_revision,omitempty"`
	Messages        map[string]ReplayMessage `json:"messages"`
}

func cloneReplayRecord(value ReplayRecord) ReplayRecord {
	messages := value.Messages
	value.Messages = make(map[string]ReplayMessage, len(messages))
	for key, message := range messages {
		value.Messages[key] = message
	}
	return value
}

type ReplayConfig struct {
	Path        string
	Persistence ReplayPersistence
	History     ReplayHistory
	Deliverer   ReplayDeliverer
	Now         func() time.Time
	OnUncertain func(ctx context.Context, record ReplayRecord, externalKey, reason string)
}

// ReplayFormatView is the sanitized presentation contract exposed to the
// operations panel. It contains no source credentials or local paths.
type ReplayFormatView struct {
	HeaderTemplate string `json:"header_template"`
	TextTemplate   string `json:"text_template"`
	MediaMode      string `json:"media_mode"`
	Preview        string `json:"preview"`
}

func CurrentReplayFormat() ReplayFormatView {
	return ReplayFormatView{
		HeaderTemplate: "#{{room_name_without_spaces}}\n{{published_at_jst}}",
		TextTemplate:   "#{{room_name_without_spaces}}\n{{published_at_jst}}\n{{original_text}}",
		MediaMode:      "preview_media",
		Preview:        "#示例成员10\n2026-06-19 23:21:37 JST",
	}
}

type ReplayCoordinator struct {
	path        string
	persistence ReplayPersistence
	history     ReplayHistory
	deliverer   ReplayDeliverer
	now         func() time.Time
	onUncertain func(ctx context.Context, record ReplayRecord, externalKey, reason string)

	mu      sync.RWMutex
	records map[string]ReplayRecord
	running map[string]struct{}
}

func NewReplayCoordinator(cfg ReplayConfig) (*ReplayCoordinator, error) {
	if cfg.Persistence == nil && (strings.TrimSpace(cfg.Path) == "" || !filepath.IsAbs(cfg.Path)) {
		return nil, errors.New("collector replay path must be absolute")
	}
	if cfg.History == nil || cfg.Deliverer == nil {
		return nil, errors.New("collector replay cache and deliverer are required")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	coordinator := &ReplayCoordinator{path: filepath.Clean(cfg.Path), persistence: cfg.Persistence, history: cfg.History, deliverer: cfg.Deliverer, now: cfg.Now, onUncertain: cfg.OnUncertain, records: map[string]ReplayRecord{}, running: map[string]struct{}{}}
	if err := coordinator.load(); err != nil {
		return nil, err
	}
	return coordinator, nil
}

func replayID(targetID, sourceKey, roomID string) string {
	return strings.Join([]string{strings.TrimSpace(targetID), strings.ToLower(strings.TrimSpace(sourceKey)), strings.TrimSpace(roomID)}, "\x00")
}

// Start explicitly starts (or resumes after a returned failure) one replay.
// A completed replay is immutable unless force and resetConfirmed are both
// true; ordinary rule edits and collector scans never call this method.
func (c *ReplayCoordinator) Start(ctx context.Context, targetID string, target tasks.Target, sourceKey, roomID string, force, resetConfirmed bool) (ReplayRecord, error) {
	if c == nil {
		return ReplayRecord{}, errors.New("collector replay is not configured")
	}
	targetID = strings.TrimSpace(targetID)
	sourceKey = strings.ToLower(strings.TrimSpace(sourceKey))
	roomID = strings.TrimSpace(roomID)
	if targetID == "" || sourceKey == "" || roomID == "" || target.Empty() {
		return ReplayRecord{}, errors.New("replay target, source key and room are required")
	}
	if force && !resetConfirmed {
		return ReplayRecord{}, errors.New("complete replay reset requires second confirmation")
	}
	count, err := c.history.Count(sourceKey, roomID)
	if err != nil {
		return ReplayRecord{}, err
	}
	if count == 0 {
		return ReplayRecord{}, ErrReplayCacheEmpty
	}
	id := replayID(targetID, sourceKey, roomID)
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, active := c.running[id]; active {
		return cloneReplayRecord(c.records[id]), errors.New("historical replay is already running")
	}
	record, exists := c.records[id]
	if exists && record.Status == ReplayCompleted && !force {
		if record.Target.Empty() {
			record.Target = target
			record.UpdatedAt = c.now().UTC()
			c.records[id] = record
			if err := c.saveRecordLocked(id); err != nil {
				return ReplayRecord{}, err
			}
		}
		return cloneReplayRecord(record), nil
	}
	if force {
		for _, message := range record.Messages {
			if message.Status == ReplayMessageSending || message.Status == ReplayMessageUncertain {
				return cloneReplayRecord(record), errors.New("a previous delivery is uncertain; resolve it before resetting")
			}
		}
		record = ReplayRecord{ID: id, TargetID: targetID, Target: target, SourceKey: sourceKey, RoomID: roomID, Messages: map[string]ReplayMessage{}}
	} else if !exists {
		record = ReplayRecord{ID: id, TargetID: targetID, Target: target, SourceKey: sourceKey, RoomID: roomID, Messages: map[string]ReplayMessage{}}
	} else {
		record.Target = target
	}
	if record.Messages == nil {
		record.Messages = map[string]ReplayMessage{}
	}
	var pendingAlerts []uncertainAlert
	now := c.now().UTC()
	for key, message := range record.Messages {
		if message.Status == ReplayMessageSending {
			alert, updated := quarantineMessage(record, key, message, "interrupted_sending", now, c.onUncertain != nil)
			record.Messages[key] = updated
			if alert {
				pendingAlerts = append(pendingAlerts, uncertainAlert{record: cloneReplayRecord(record), key: key, reason: "interrupted_sending"})
			}
		}
	}
	record.Status = ReplayQueued
	record.LastError = ""
	if record.StartedAt.IsZero() {
		record.StartedAt = now
	}
	record.UpdatedAt = now
	c.records[id] = record
	if err := c.saveRecordLocked(id); err != nil {
		return ReplayRecord{}, err
	}
	c.running[id] = struct{}{}
	c.dispatchUncertainAlerts(ctx, pendingAlerts)
	go func() { _ = c.run(context.WithoutCancel(ctx), id, target) }()
	return cloneReplayRecord(record), nil
}

func (c *ReplayCoordinator) run(ctx context.Context, id string, target tasks.Target) error {
	defer func() {
		c.mu.Lock()
		delete(c.running, id)
		c.mu.Unlock()
	}()
	c.setStatus(id, ReplayReadingHistory, "")
	for {
		c.mu.RLock()
		record, found := c.records[id]
		revision := record.QueuedRevision
		c.mu.RUnlock()
		if !found {
			return errors.New("replay record disappeared")
		}
		entries, err := c.history.List(record.SourceKey, record.RoomID)
		if err == nil {
			for _, entry := range entries {
				post := entry.Post
				key := post.ExternalKey()
				if key == "" {
					err = errors.New("replay post has no stable key")
					break
				}
				skip, stopErr := c.shouldSkipOrStop(id, key)
				if stopErr != nil {
					err = stopErr
					break
				}
				if skip {
					continue
				}
				if post.PublishedAt.IsZero() {
					err = ErrReplayMissingPublishedTimestamp
					break
				}
				if entry.MediaMissing {
					err = ErrReplayMediaMissing
					break
				}
				if err = c.markDelivering(id); err != nil {
					break
				}
				if err = c.markSending(id, key); err != nil {
					break
				}
				if err = c.deliverer.DeliverReplay(ctx, target, replayText(post), replayMediaCaption(post), entry.MediaPaths); err != nil {
					if delivery.IsUncertain(err) {
						if markErr := c.markUncertain(ctx, id, key, "uncertain_delivery"); markErr != nil {
							err = markErr
							break
						}
						err = nil
						continue
					}
					_ = c.markPending(id, key, err)
					break
				}
				if err = c.markCompleted(id, key); err != nil {
					break
				}
			}
		}
		if err != nil {
			if delivery.IsUncertain(err) {
				c.setStatus(id, ReplayAttention, "uncertain_delivery")
			} else {
				c.setStatus(id, ReplayFailed, replayFailureCode(err))
			}
			return err
		}
		completed, err := c.completeIfCacheStable(id, revision)
		if err != nil {
			c.setStatus(id, ReplayFailed, replayFailureCode(err))
			return err
		}
		if completed {
			return nil
		}
	}
}

// DeliverCachedReplay is invoked only after the normal collector has fully
// downloaded a new post into ReplayCacheStore. Existing target ledgers receive
// the cached backlog serially, while sources with no chosen replay target stay
// on their existing delivery route.
func (c *ReplayCoordinator) DeliverCachedReplay(ctx context.Context, post CollectedPost) (bool, error) {
	if c == nil {
		return false, nil
	}
	identity := post.Source.Normalized()
	if identity.Platform == "" || identity.Account == "" {
		return false, errors.New("cached replay post has no source identity")
	}
	c.mu.RLock()
	records := make([]ReplayRecord, 0)
	for _, record := range c.records {
		if replaySourcePlatform(record.SourceKey) == identity.Platform && normalizeIdentityPart(record.RoomID) == identity.Account && !record.Target.Empty() {
			records = append(records, cloneReplayRecord(record))
		}
	}
	c.mu.RUnlock()
	if len(records) == 0 {
		return false, nil
	}
	sort.Slice(records, func(i, j int) bool { return records[i].TargetID < records[j].TargetID })
	var errs []error
	for _, record := range records {
		switch record.Status {
		case ReplayCompleted:
			if err := c.runIncremental(ctx, record.ID, record.Target); err != nil {
				errs = append(errs, fmt.Errorf("target %s: %w", record.TargetID, wrapReplayDeliveryError(err)))
				continue
			}
		case ReplayQueued, ReplayReadingHistory, ReplayRunning:
			queued, err := c.noteQueuedCache(record.ID)
			if err != nil {
				errs = append(errs, fmt.Errorf("target %s: %w", record.TargetID, wrapReplayDeliveryError(err)))
				continue
			}
			if !queued {
				// The history worker reached a terminal state between the snapshot
				// and this handoff. The next collector event will handle it according
				// to its durable terminal state instead of restarting an incomplete run.
				continue
			}
		default:
			// A first history run is always explicit. A failed or attention-required
			// run retains the newly cached post but never restarts itself because a
			// source poll happened to discover another item. Surface the terminal
			// state for this target while continuing to deliver to sibling targets.
			code := strings.TrimSpace(record.LastError)
			if code == "" {
				code = string(record.Status)
			}
			errs = append(errs, fmt.Errorf("%w: target %s: %s", ErrReplayBlocked, record.TargetID, code))
		}
	}
	return true, errors.Join(errs...)
}

func (c *ReplayCoordinator) OwnsCachedReplay(post CollectedPost) bool {
	switch post.Source.Normalized().Platform {
	case "melink", "joylink":
		return true
	default:
		return false
	}
}

func (c *ReplayCoordinator) runIncremental(ctx context.Context, id string, target tasks.Target) error {
	if target.Empty() {
		return errors.New("cached replay target is unavailable")
	}
	c.mu.Lock()
	if _, active := c.running[id]; active {
		c.mu.Unlock()
		return errors.New("historical replay is already running")
	}
	record, found := c.records[id]
	if !found {
		c.mu.Unlock()
		return errors.New("replay record disappeared")
	}
	previous := cloneReplayRecord(record)
	now := c.now().UTC()
	var pendingAlerts []uncertainAlert
	for key, message := range record.Messages {
		if message.Status == ReplayMessageSending {
			alert, updated := quarantineMessage(record, key, message, "interrupted_sending", now, c.onUncertain != nil)
			record.Messages[key] = updated
			if alert {
				pendingAlerts = append(pendingAlerts, uncertainAlert{record: cloneReplayRecord(record), key: key, reason: "interrupted_sending"})
			}
		}
	}
	record.Status = ReplayQueued
	record.LastError = ""
	record.UpdatedAt = now
	c.records[id] = record
	if err := c.saveRecordLocked(id); err != nil {
		c.records[id] = previous
		c.mu.Unlock()
		return err
	}
	c.running[id] = struct{}{}
	c.mu.Unlock()
	c.dispatchUncertainAlerts(ctx, pendingAlerts)
	return c.run(ctx, id, target)
}

func (c *ReplayCoordinator) markDelivering(id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	record, found := c.records[id]
	if !found {
		return errors.New("replay record disappeared")
	}
	if record.Status == ReplayRunning {
		return nil
	}
	record.Status = ReplayRunning
	record.LastError = ""
	record.UpdatedAt = c.now().UTC()
	c.records[id] = record
	return c.saveRecordLocked(id)
}

func (c *ReplayCoordinator) shouldSkipOrStop(id, key string) (bool, error) {
	c.mu.Lock()
	record := c.records[id]
	message := record.Messages[key]
	if message.Status == ReplayMessageCompleted || message.Status == ReplayMessageUncertain {
		c.mu.Unlock()
		return true, nil
	}
	if message.Status == ReplayMessageSending {
		previous := cloneReplayRecord(record)
		record = cloneReplayRecord(previous)
		now := c.now().UTC()
		shouldAlert, updated := quarantineMessage(record, key, message, "interrupted_sending", now, c.onUncertain != nil)
		record.Messages[key] = updated
		record.LastExternalKey = key
		record.LastError = "interrupted_sending"
		record.UpdatedAt = now
		c.records[id] = record
		if err := c.saveRecordLocked(id); err != nil {
			c.records[id] = previous
			c.mu.Unlock()
			return false, err
		}
		var alerts []uncertainAlert
		if shouldAlert {
			alerts = append(alerts, uncertainAlert{record: cloneReplayRecord(record), key: key, reason: "interrupted_sending"})
		}
		c.mu.Unlock()
		c.dispatchUncertainAlerts(context.Background(), alerts)
		return true, nil
	}
	c.mu.Unlock()
	return false, nil
}

type uncertainAlert struct {
	record ReplayRecord
	key    string
	reason string
}

func quarantineMessage(record ReplayRecord, key string, message ReplayMessage, reason string, now time.Time, hasCallback bool) (bool, ReplayMessage) {
	shouldAlert := hasCallback && message.AlertedAt.IsZero()
	message.Status = ReplayMessageUncertain
	message.ErrorCode = strings.TrimSpace(reason)
	message.UpdatedAt = now
	if shouldAlert {
		message.AlertedAt = now
	}
	return shouldAlert, message
}

func (c *ReplayCoordinator) dispatchUncertainAlerts(ctx context.Context, alerts []uncertainAlert) {
	if c == nil || c.onUncertain == nil || len(alerts) == 0 {
		return
	}
	for _, alert := range alerts {
		c.onUncertain(ctx, alert.record, alert.key, alert.reason)
	}
}

func (c *ReplayCoordinator) markUncertain(ctx context.Context, id, key, reason string) error {
	c.mu.Lock()
	previous := cloneReplayRecord(c.records[id])
	record := cloneReplayRecord(previous)
	now := c.now().UTC()
	shouldAlert, updated := quarantineMessage(record, key, record.Messages[key], reason, now, c.onUncertain != nil)
	record.Messages[key] = updated
	record.LastExternalKey = key
	record.LastError = strings.TrimSpace(reason)
	record.UpdatedAt = now
	c.records[id] = record
	if err := c.saveRecordLocked(id); err != nil {
		c.records[id] = previous
		c.mu.Unlock()
		return err
	}
	var alerts []uncertainAlert
	if shouldAlert {
		alerts = append(alerts, uncertainAlert{record: cloneReplayRecord(record), key: key, reason: strings.TrimSpace(reason)})
	}
	c.mu.Unlock()
	c.dispatchUncertainAlerts(ctx, alerts)
	return nil
}

// ResolveUncertain explicitly resolves a single quarantined replay message.
// mark_completed transitions uncertain -> completed without sending any
// external message; retry_pending transitions uncertain -> pending for the
// next incremental or explicit replay pass.
func (c *ReplayCoordinator) ResolveUncertain(targetID, sourceKey, roomID, externalKey, decision string) (ReplayRecord, error) {
	if c == nil {
		return ReplayRecord{}, errors.New("collector replay is not configured")
	}
	targetID = strings.TrimSpace(targetID)
	sourceKey = strings.ToLower(strings.TrimSpace(sourceKey))
	roomID = strings.TrimSpace(roomID)
	externalKey = strings.TrimSpace(externalKey)
	decision = strings.ToLower(strings.TrimSpace(decision))
	if targetID == "" || sourceKey == "" || roomID == "" || externalKey == "" {
		return ReplayRecord{}, errors.New("target_id, source_key, room_id and external_key are required")
	}
	if decision != "mark_completed" && decision != "retry_pending" {
		return ReplayRecord{}, errors.New("decision must be mark_completed or retry_pending")
	}
	id := replayID(targetID, sourceKey, roomID)
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, active := c.running[id]; active {
		return ReplayRecord{}, errors.New("historical replay is currently running")
	}
	previous, found := c.records[id]
	if !found {
		return ReplayRecord{}, errors.New("replay record not found")
	}
	record := cloneReplayRecord(previous)
	message, msgFound := record.Messages[externalKey]
	if !msgFound {
		return ReplayRecord{}, errors.New("replay message not found")
	}
	if message.Status != ReplayMessageUncertain {
		return ReplayRecord{}, fmt.Errorf("replay message %s is in status %q, want %q", externalKey, message.Status, ReplayMessageUncertain)
	}
	now := c.now().UTC()
	switch decision {
	case "mark_completed":
		message.Status = ReplayMessageCompleted
		message.ErrorCode = ""
		message.CompletedAt = now
		message.UpdatedAt = now
		record.Completed++
	case "retry_pending":
		message.Status = ReplayMessagePending
		message.ErrorCode = ""
		message.AlertedAt = time.Time{}
		message.UpdatedAt = now
	}
	record.Messages[externalKey] = message
	record.LastError = ""
	record.UpdatedAt = now
	c.records[id] = record
	if err := c.saveRecordLocked(id); err != nil {
		c.records[id] = previous
		return ReplayRecord{}, err
	}
	return cloneReplayRecord(record), nil
}

func (c *ReplayCoordinator) markSending(id, key string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	previous := cloneReplayRecord(c.records[id])
	record := cloneReplayRecord(previous)
	now := c.now().UTC()
	if _, found := record.Messages[key]; !found {
		record.TotalSeen++
	}
	record.Messages[key] = ReplayMessage{Status: ReplayMessageSending, UpdatedAt: now}
	record.LastExternalKey = key
	record.UpdatedAt = now
	c.records[id] = record
	if err := c.saveRecordLocked(id); err != nil {
		c.records[id] = previous
		return err
	}
	return nil
}

func (c *ReplayCoordinator) markPending(id, key string, cause error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	record := c.records[id]
	now := c.now().UTC()
	record.Messages[key] = ReplayMessage{Status: ReplayMessagePending, UpdatedAt: now}
	record.LastExternalKey = key
	record.LastError = replayFailureCode(cause)
	record.UpdatedAt = now
	c.records[id] = record
	return c.saveRecordLocked(id)
}

func (c *ReplayCoordinator) markCompleted(id, key string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	previous := cloneReplayRecord(c.records[id])
	record := cloneReplayRecord(previous)
	now := c.now().UTC()
	record.Messages[key] = ReplayMessage{Status: ReplayMessageCompleted, CompletedAt: now, UpdatedAt: now}
	record.Completed++
	record.LastExternalKey = key
	record.UpdatedAt = now
	c.records[id] = record
	if err := c.saveRecordLocked(id); err != nil {
		c.records[id] = previous
		return err
	}
	return nil
}

// noteQueuedCache records that a source poll cached a new post while this
// target's explicit history run was active. The runner observes the revision
// before completing, then reads the cache again so live posts cannot overtake
// the older history.
func (c *ReplayCoordinator) noteQueuedCache(id string) (bool, error) {
	if c == nil || strings.TrimSpace(id) == "" {
		return false, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, active := c.running[id]; !active {
		return false, nil
	}
	record, found := c.records[id]
	if !found {
		return false, nil
	}
	record.QueuedRevision++
	record.UpdatedAt = c.now().UTC()
	c.records[id] = record
	if err := c.saveRecordLocked(id); err != nil {
		return false, err
	}
	return true, nil
}

// completeIfCacheStable atomically finishes a replay only when no source poll
// queued additional cached records during its last cache pass.
func (c *ReplayCoordinator) completeIfCacheStable(id string, revision uint64) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	record, found := c.records[id]
	if !found {
		return false, errors.New("replay record disappeared")
	}
	if record.QueuedRevision != revision {
		return false, nil
	}
	record.Status = ReplayCompleted
	record.LastError = ""
	record.CompletedAt = c.now().UTC()
	record.UpdatedAt = record.CompletedAt
	c.records[id] = record
	if err := c.saveRecordLocked(id); err != nil {
		return false, err
	}
	return true, nil
}

func (c *ReplayCoordinator) setStatus(id string, status ReplayStatus, code string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	record, found := c.records[id]
	if !found {
		return
	}
	record.Status = status
	record.LastError = strings.TrimSpace(code)
	record.UpdatedAt = c.now().UTC()
	if status == ReplayCompleted {
		record.CompletedAt = record.UpdatedAt
	}
	c.records[id] = record
	_ = c.saveRecordLocked(id)
}

func (c *ReplayCoordinator) Get(targetID, sourceKey, roomID string) (ReplayRecord, bool) {
	if c == nil {
		return ReplayRecord{}, false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	record, found := c.records[replayID(targetID, sourceKey, roomID)]
	return cloneReplayRecord(record), found
}

func (c *ReplayCoordinator) List() []ReplayRecord {
	if c == nil {
		return nil
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	result := make([]ReplayRecord, 0, len(c.records))
	for _, record := range c.records {
		result = append(result, cloneReplayRecord(record))
	}
	sort.Slice(result, func(i, j int) bool { return result[i].UpdatedAt.Before(result[j].UpdatedAt) })
	return result
}

func (c *ReplayCoordinator) CachedRooms() []ReplayCacheRoom {
	if c == nil {
		return nil
	}
	if history, ok := c.history.(interface{ Rooms() []ReplayCacheRoom }); ok {
		return history.Rooms()
	}
	return nil
}

// RefreshCachedTimestamps merges original source timestamps into the durable
// replay cache without downloading media or sending Telegram messages.
func (c *ReplayCoordinator) RefreshCachedTimestamps(posts []CollectedPost) (updated, missing int, err error) {
	if c == nil || c.history == nil {
		return 0, 0, errors.New("collector replay is not configured")
	}
	refresher, ok := c.history.(ReplayTimestampRefresher)
	if !ok {
		return 0, 0, errors.New("collector replay timestamp refresh is unavailable")
	}
	return refresher.RefreshPublishedAt(posts)
}

func (c *ReplayCoordinator) load() error {
	var records map[string]ReplayRecord
	if c.persistence != nil {
		rawRecords, err := c.persistence.LoadReplayRecords()
		if err != nil {
			return fmt.Errorf("read SQLite collector replay ledger: %w", err)
		}
		records = make(map[string]ReplayRecord, len(rawRecords))
		for _, raw := range rawRecords {
			var record ReplayRecord
			if err := json.Unmarshal(raw, &record); err != nil {
				return errors.New("decode SQLite collector replay record")
			}
			if strings.TrimSpace(record.ID) == "" || records[record.ID].ID != "" {
				return errors.New("SQLite collector replay ledger has a missing or duplicate identity")
			}
			records[record.ID] = record
		}
	} else {
		file, err := os.Open(c.path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return fmt.Errorf("read collector replay ledger: %w", err)
		}
		records, err = media.ReadJSONObject[ReplayRecord](file)
		_ = file.Close()
		if err != nil {
			return fmt.Errorf("decode collector replay ledger: %w", err)
		}
	}
	changed := false
	var changedIDs []string
	now := c.now().UTC()
	var pendingAlerts []uncertainAlert
	for id, record := range records {
		recordChanged := false
		if record.Messages == nil {
			record.Messages = map[string]ReplayMessage{}
		}
		convertedSending := false
		for key, message := range record.Messages {
			if message.Status == ReplayMessageSending {
				shouldAlert, updated := quarantineMessage(record, key, message, "interrupted_sending", now, c.onUncertain != nil)
				record.Messages[key] = updated
				convertedSending = true
				recordChanged = true
				if shouldAlert {
					pendingAlerts = append(pendingAlerts, uncertainAlert{record: cloneReplayRecord(record), key: key, reason: "interrupted_sending"})
				}
			}
		}
		if record.Status == ReplayReadingHistory || record.Status == ReplayRunning || record.Status == ReplayQueued {
			record.Status = ReplayFailed
			record.LastError = "interrupted"
			record.UpdatedAt = now
			recordChanged = true
		} else if record.Status == ReplayAttention && (convertedSending || record.LastError == "uncertain_delivery") {
			record.Status = ReplayCompleted
			record.LastError = ""
			record.UpdatedAt = now
			recordChanged = true
		}
		records[id] = record
		if recordChanged {
			changed = true
			changedIDs = append(changedIDs, id)
		}
	}
	c.records = records
	if changed {
		if c.persistence == nil {
			if err := c.saveLocked(); err != nil {
				return err
			}
		} else {
			for _, id := range changedIDs {
				if err := c.saveRecordLocked(id); err != nil {
					return err
				}
			}
		}
	}
	c.dispatchUncertainAlerts(context.Background(), pendingAlerts)
	return nil
}

func (c *ReplayCoordinator) saveRecordLocked(id string) error {
	if c.persistence == nil {
		return c.saveLocked()
	}
	record, ok := c.records[id]
	if !ok {
		return fmt.Errorf("collector replay record %q is missing", id)
	}
	raw, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return c.persistence.SaveReplayRecord(id, raw)
}

func (c *ReplayCoordinator) saveLocked() error {
	if c.persistence != nil {
		for id := range c.records {
			if err := c.saveRecordLocked(id); err != nil {
				return err
			}
		}
		return nil
	}
	data, err := json.MarshalIndent(c.records, "", "  ")
	if err != nil {
		return err
	}
	return state.AtomicWriteFile(c.path, data, 0o600)
}

func replayText(post CollectedPost) string {
	text := strings.TrimSpace(post.Text)
	if text == "" {
		text = "（无正文）"
	}
	return replayMediaCaption(post) + "\n" + text
}

func replayMediaCaption(post CollectedPost) string {
	return "#" + replayAuthor(post) + "\n" + replayTimestamp(post)
}

func replayAuthor(post CollectedPost) string {
	author := strings.TrimSpace(post.Metadata["room_name"])
	if author == "" {
		author = strings.TrimSpace(post.Author)
	}
	author = strings.TrimSpace(strings.TrimLeft(author, "#"))
	author = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, author)
	if author == "" {
		author = "ME LINK"
	}
	return author
}

func replayTimestamp(post CollectedPost) string {
	when := post.PublishedAt
	if when.IsZero() {
		return ""
	}
	location, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		location = time.FixedZone("JST", 9*60*60)
	}
	return when.In(location).Format("2006-01-02 15:04:05 JST")
}

func replayFailureCode(cause error) string {
	if errors.Is(cause, ErrReplayCacheEmpty) {
		return "cache_empty"
	}
	if errors.Is(cause, ErrReplayMissingPublishedTimestamp) {
		return "missing_published_timestamp"
	}
	if strings.Contains(strings.ToLower(fmt.Sprint(cause)), "cached original media") {
		return "cache_media_missing"
	}
	return "delivery_failed"
}
