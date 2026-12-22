package notification

import (
	"context"
	"errors"
	"log"
	"strings"
	"sync"
	"time"

	"gotobot/internal/delivery/notifyfmt"
	"gotobot/internal/delivery/telegram"
	"gotobot/internal/scheduler/tasks"
	"gotobot/internal/server/ops"
)

const (
	defaultMinInterval   = 5 * time.Second
	defaultCapacity      = 256
	drainInterval        = 200 * time.Millisecond
	maxReadyRetries      = 12
	defaultAlertCooldown = time.Hour
)

type TargetSource interface {
	NotificationTargets(eventType string) []ops.TelegramTarget
}

type ManagementAlertSource interface {
	ManagementAlertTargets() []ops.TelegramTarget
}

type queuedMessage struct {
	event        string
	target       tasks.Target
	text         string
	retries      int
	alert        *alertKey
	priority     messagePriority
	summaryCount int
}

// Dispatcher is the single outbound text notification path. Sends are queued
// and drained in the background so a slow Telegram call can never block a
// download, upload or recording. Messages for one chat keep their arrival
// order and are spaced at least minInterval apart; different chats are not
// serialized behind each other.
type Dispatcher struct {
	source   TargetSource
	notifier telegram.Notifier

	mu            sync.Mutex
	minInterval   time.Duration
	capacity      int
	pending       map[int64][]queuedMessage
	order         []int64
	total         int
	lastSent      map[int64]time.Time
	sending       map[int64]bool
	now           func() time.Time
	alertCooldown time.Duration
	alertPath     string
	alerts        map[alertKey]*alertRecord

	wake     chan struct{}
	stop     chan struct{}
	stopOnce sync.Once
	wg       sync.WaitGroup
	closed   bool
}

func NewDispatcher(source TargetSource, notifier telegram.Notifier) *Dispatcher {
	d := &Dispatcher{
		source:        source,
		notifier:      notifier,
		minInterval:   defaultMinInterval,
		capacity:      defaultCapacity,
		pending:       map[int64][]queuedMessage{},
		lastSent:      map[int64]time.Time{},
		sending:       map[int64]bool{},
		now:           time.Now,
		alertCooldown: defaultAlertCooldown,
		alerts:        map[alertKey]*alertRecord{},
		wake:          make(chan struct{}, 1),
		stop:          make(chan struct{}),
	}
	go d.run()
	return d
}

// SetMinInterval sets the minimum spacing between two messages sent to the
// same resolved chat. A non-positive value keeps the 5 second default.
func (d *Dispatcher) SetMinInterval(interval time.Duration) {
	if d == nil {
		return
	}
	d.mu.Lock()
	if interval > 0 {
		d.minInterval = interval
	}
	d.mu.Unlock()
}

// SetCapacity bounds the number of queued messages. A non-positive value keeps
// the default. When the queue is full the newest message is dropped and
// logged; notification loss never changes task or delivery state.
func (d *Dispatcher) SetCapacity(capacity int) {
	if d == nil {
		return
	}
	d.mu.Lock()
	if capacity > 0 {
		d.capacity = capacity
	}
	d.mu.Unlock()
}

// Close stops the drain loop. It is safe to call more than once.
func (d *Dispatcher) Close() {
	if d == nil {
		return
	}
	d.stopOnce.Do(func() {
		d.mu.Lock()
		d.closed = true
		queued := d.total
		d.mu.Unlock()
		if queued > 0 {
			log.Printf("notification dispatcher closing with %d queued messages; messages dropped", queued)
		}
		close(d.stop)
		d.wg.Wait()
	})
}

func normalizeChatID(chatID int64) int64 {
	if chatID < -1000000000000 {
		return -chatID - 1000000000000
	}
	return chatID
}

// SetAlertPolicy is configured at startup, before collector events can arrive.
func (d *Dispatcher) SetAlertPolicy(path string, cooldown time.Duration) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if cooldown > 0 {
		d.alertCooldown = cooldown
	}
	if strings.TrimSpace(path) == "" {
		return nil
	}
	alerts, err := loadAlertState(path)
	if err != nil {
		return err
	}
	d.alertPath, d.alerts = path, alerts
	return nil
}

func (d *Dispatcher) Dispatch(ctx context.Context, eventType, message string) error {
	if d == nil || d.source == nil || d.notifier == nil {
		return nil
	}
	eventType = strings.TrimSpace(eventType)
	message = strings.TrimSpace(message)
	if eventType == "" || message == "" {
		return nil
	}
	source, fault, tagged := notifyfmt.AlertIdentity(ctx)
	recovery := isRecoveryEvent(eventType) || tagged && eventType == "fetch.complete"
	if isRoutineFetchEvent(eventType) && !recovery {
		return nil
	}
	var targets []ops.TelegramTarget
	if isStageEvent(eventType) || eventType == "collector.link.failed" || eventType == "collector.link.recovered" {
		management, ok := d.source.(ManagementAlertSource)
		if !ok {
			return errors.New("stage notification has no management target source")
		}
		targets = management.ManagementAlertTargets()
		if len(targets) == 0 {
			return errors.New("stage notification has no verified management target")
		}
	} else {
		targets = d.source.NotificationTargets(eventType)
	}
	if strings.HasPrefix(eventType, "cookie.") {
		if management, ok := d.source.(ManagementAlertSource); ok {
			if adminTargets := management.ManagementAlertTargets(); len(adminTargets) > 0 {
				targets = adminTargets
			}
		}
	}
	if len(targets) == 0 {
		return nil
	}
	var errs []error
	for _, target := range targets {
		var err error
		if recovery {
			if tagged {
				err = d.recoverAlerts(opsTarget(target), source)
			}
		} else if isDeduplicatedFaultEvent(eventType) {
			if source == "" {
				source = inferSourceFromMessage(eventType, message)
			}
			if fault == "" {
				fault = eventType
			}
			err = d.enqueueAlert(eventType, opsTarget(target), source, fault, message)
		} else {
			err = d.enqueue(eventType, opsTarget(target), message)
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func isStageEvent(eventType string) bool {
	return strings.HasPrefix(eventType, "fetch.") || strings.HasPrefix(eventType, "download.") ||
		strings.HasPrefix(eventType, "delivery.") || strings.HasPrefix(eventType, "recording.")
}

// DispatchTo queues one message for an explicit chat, used by task stages that
// must reach the chat that requested the task.
func (d *Dispatcher) DispatchTo(target tasks.Target, message string) error {
	if d == nil || d.notifier == nil {
		return nil
	}
	message = strings.TrimSpace(message)
	if message == "" {
		return nil
	}
	return d.enqueue("task.stage", target, message)
}

// DispatchManagement queues one message for the administrator alert targets.
// Scheduled collector and social task progress uses this path so the content
// channels keep receiving only their real posts and media.
func (d *Dispatcher) DispatchManagement(_ context.Context, message string) error {
	if d == nil || d.source == nil || d.notifier == nil {
		return nil
	}
	message = strings.TrimSpace(message)
	if message == "" {
		return nil
	}
	management, ok := d.source.(ManagementAlertSource)
	if !ok {
		return errors.New("management alert target source is not configured")
	}
	targets := management.ManagementAlertTargets()
	if len(targets) == 0 {
		return errors.New("management alert has no verified target")
	}
	var errs []error
	for _, target := range targets {
		if err := d.enqueue("management.stage", opsTarget(target), message); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// DispatchDiskWarning sends storage alerts to management targets only.
func (d *Dispatcher) DispatchDiskWarning(ctx context.Context, message string) error {
	return d.DispatchManagement(ctx, message)
}

func opsTarget(target ops.TelegramTarget) tasks.Target {
	return tasks.Target{Kind: tasks.PeerChannel, ID: normalizeChatID(target.ChatID), Title: target.DisplayName}
}

func (d *Dispatcher) enqueue(eventType string, target tasks.Target, text string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.enqueueLocked(queuedMessage{event: eventType, target: target, text: text})
}

func (d *Dispatcher) enqueueLocked(message queuedMessage) error {
	target := message.target
	key := normalizeChatID(target.ID)
	message.target.ID = key
	if d.closed {
		return errors.New("notification dispatcher is closed")
	}
	if d.total >= d.capacity {
		if !message.priority.isCritical() || !d.evictRoutineStageLocked() {
			log.Printf("notification queue full (capacity=%d), deferred/dropped event=%s", d.capacity, message.event)
			return errors.New("notification queue is full")
		}
	}
	if len(d.pending[key]) == 0 {
		d.order = append(d.order, key)
	}
	d.pending[key] = append(d.pending[key], message)
	d.total++
	select {
	case d.wake <- struct{}{}:
	default:
	}
	return nil
}

// Only replace disposable starts, never direct replies, receipts, or other alerts.
func (d *Dispatcher) evictRoutineStageLocked() bool {
	for _, chat := range d.order {
		queue := d.pending[chat]
		for i, message := range queue {
			switch message.event {
			case "download.start", "delivery.start", "recording.start":
				d.pending[chat] = append(queue[:i], queue[i+1:]...)
				d.total--
				d.compactOrderLocked()
				return true
			}
		}
	}
	return false
}

func (d *Dispatcher) enqueueAlert(event string, target tasks.Target, source, fault, text string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	k := alertKey{ChatID: normalizeChatID(target.ID), Source: source, FaultType: fault}
	now := d.now()
	rec := d.alerts[k]
	if rec == nil {
		rec = &alertRecord{Key: k, Active: true, FirstSeenAt: now}
		d.alerts[k] = rec
	}
	rec.LastFailureAt = now
	if rec.InFlight || now.Before(rec.CooldownUntil) {
		rec.SuppressedCount++
		d.persistAlertsLocked()
		return nil
	}
	message := queuedMessage{event: event, target: target, text: text, alert: &k, priority: priorityFirstAlert}
	if rec.FirstSent || rec.Uncertain {
		message.priority = prioritySummary
		message.summaryCount = rec.SuppressedCount
		message.text = formatSummaryAlert(source, fault, rec.SuppressedCount, text)
	}
	if err := d.enqueueLocked(message); err != nil {
		rec.SuppressedCount++
		return err
	}
	rec.InFlight = true
	return nil
}

func (d *Dispatcher) recoverAlerts(target tasks.Target, source string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	var errs []error
	dirty := false
	for k, rec := range d.alerts {
		if k.ChatID != normalizeChatID(target.ID) || k.Source != source || rec.InFlight ||
			(k.FaultType == "replay.blocked" || strings.HasPrefix(k.FaultType, "cookie.")) {
			continue
		}
		if !rec.FirstSent && !rec.Uncertain {
			delete(d.alerts, k)
			dirty = true
			continue
		}
		key := k
		msg := queuedMessage{event: "fetch.recovered", target: target, alert: &key, priority: priorityRecovery, summaryCount: rec.SuppressedCount,
			text: "采集已恢复：" + k.Source + "（" + k.FaultType + "）"}
		if err := d.enqueueLocked(msg); err != nil {
			errs = append(errs, err)
			continue
		}
		rec.InFlight = true
	}
	if dirty {
		d.persistAlertsLocked()
	}
	return errors.Join(errs...)
}

func (d *Dispatcher) persistAlertsLocked() {
	if err := saveAlertState(d.alertPath, d.alerts); err != nil {
		log.Printf("notification alert state persistence failed: %v", err)
	}
}

func (d *Dispatcher) run() {
	ticker := time.NewTicker(drainInterval)
	defer ticker.Stop()
	for {
		select {
		case <-d.stop:
			return
		case <-d.wake:
		case <-ticker.C:
		}
		d.flushDue()
	}
}

func (d *Dispatcher) flushDue() {
	for {
		d.mu.Lock()
		if d.closed {
			d.mu.Unlock()
			return
		}
		now := d.now()
		var message queuedMessage
		var key int64
		found := false
		for _, chat := range d.order {
			queue := d.pending[chat]
			if len(queue) == 0 {
				continue
			}
			if d.sending[chat] || now.Sub(d.lastSent[chat]) < d.minInterval {
				continue
			}
			message = queue[0]
			key = chat
			if len(queue) == 1 {
				delete(d.pending, chat)
			} else {
				d.pending[chat] = queue[1:]
			}
			d.total--
			d.sending[chat] = true
			found = true
			break
		}
		if found {
			d.wg.Add(1)
		}
		d.compactOrderLocked()
		d.mu.Unlock()
		if !found {
			return
		}
		go d.send(key, message)
	}
}

func (d *Dispatcher) send(key int64, message queuedMessage) {
	defer d.wg.Done()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if message.alert != nil {
		d.mu.Lock()
		if rec := d.alerts[*message.alert]; rec != nil {
			rec.Sending = true
			rec.Recovering = message.priority == priorityRecovery
			probe := *rec
			probe.CooldownUntil = d.now().Add(d.alertCooldown)
			d.alerts[*message.alert] = &probe
			err := saveAlertState(d.alertPath, d.alerts)
			d.alerts[*message.alert] = rec
			if err != nil {
				rec.Sending, rec.Recovering, rec.InFlight = false, false, false
				d.sending[key] = false
				d.lastSent[key] = d.now()
				d.mu.Unlock()
				log.Printf("notification send deferred: cannot persist transmission state: %v", err)
				return
			}
		}
		d.mu.Unlock()
	}
	err := d.notifier.SendText(ctx, message.target, message.text)
	d.mu.Lock()
	d.lastSent[key] = d.now()
	d.sending[key] = false
	retry := errors.Is(err, telegram.ErrSenderNotReady) && message.retries < maxReadyRetries && !d.closed
	requeued := retry && d.total < d.capacity
	if requeued {
		message.retries++
		if len(d.pending[key]) == 0 {
			d.order = append(d.order, key)
		}
		d.pending[key] = append([]queuedMessage{message}, d.pending[key]...)
		d.total++
	} else if err != nil {
		if errors.Is(err, telegram.ErrSenderNotReady) {
			log.Printf("notification event=%s chat=%d dropped after sender stayed unready", message.event, key)
		} else {
			log.Printf("notification event=%s chat=%d failed: %v", message.event, key, err)
		}
	}
	if message.alert != nil {
		if rec := d.alerts[*message.alert]; rec != nil {
			rec.InFlight, rec.Sending, rec.Recovering = requeued, false, false
			switch classifyDeliveryOutcome(err) {
			case outcomeSent, outcomeUncertain:
				if message.priority == priorityRecovery {
					if rec.SuppressedCount > message.summaryCount {
						d.alerts[*message.alert] = &alertRecord{Key: rec.Key, Active: true, FirstSeenAt: rec.LastFailureAt}
					} else {
						delete(d.alerts, *message.alert)
					}
				} else {
					rec.FirstSent = rec.FirstSent || err == nil
					rec.Uncertain = err != nil
					rec.CooldownUntil = d.now().Add(d.alertCooldown)
					rec.SuppressedCount -= message.summaryCount
				}
			}
			d.persistAlertsLocked()
		}
	}
	d.mu.Unlock()
	if retry && message.retries == 1 {
		log.Printf("notification event=%s chat=%d waiting for Telegram sender", message.event, key)
	}
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

func (d *Dispatcher) compactOrderLocked() {
	if len(d.order) == 0 {
		return
	}
	kept := d.order[:0]
	for _, key := range d.order {
		if len(d.pending[key]) > 0 {
			kept = append(kept, key)
		}
	}
	d.order = kept
}
