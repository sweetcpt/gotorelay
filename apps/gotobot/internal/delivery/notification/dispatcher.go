package notification

import (
	"context"
	"errors"
	"log"
	"strings"
	"sync"
	"time"

	"gotobot/internal/delivery/telegram"
	"gotobot/internal/scheduler/tasks"
	"gotobot/internal/server/ops"
)

const (
	defaultMinInterval = 5 * time.Second
	defaultCapacity    = 256
	drainInterval      = 200 * time.Millisecond
	maxReadyRetries    = 12
)

type TargetSource interface {
	NotificationTargets(eventType string) []ops.TelegramTarget
}

type ManagementAlertSource interface {
	ManagementAlertTargets() []ops.TelegramTarget
}

type queuedMessage struct {
	event   string
	target  tasks.Target
	text    string
	retries int
}

// Dispatcher is the single outbound text notification path. Sends are queued
// and drained in the background so a slow Telegram call can never block a
// download, upload or recording. Messages for one chat keep their arrival
// order and are spaced at least minInterval apart; different chats are not
// serialized behind each other.
type Dispatcher struct {
	source   TargetSource
	notifier telegram.Notifier

	mu          sync.Mutex
	minInterval time.Duration
	capacity    int
	pending     map[int64][]queuedMessage
	order       []int64
	total       int
	lastSent    map[int64]time.Time
	sending     map[int64]bool
	now         func() time.Time

	wake     chan struct{}
	stop     chan struct{}
	stopOnce sync.Once
	wg       sync.WaitGroup
	closed   bool
}

func NewDispatcher(source TargetSource, notifier telegram.Notifier) *Dispatcher {
	d := &Dispatcher{
		source:      source,
		notifier:    notifier,
		minInterval: defaultMinInterval,
		capacity:    defaultCapacity,
		pending:     map[int64][]queuedMessage{},
		lastSent:    map[int64]time.Time{},
		sending:     map[int64]bool{},
		now:         time.Now,
		wake:        make(chan struct{}, 1),
		stop:        make(chan struct{}),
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

func (d *Dispatcher) Dispatch(ctx context.Context, eventType, message string) error {
	if d == nil || d.source == nil || d.notifier == nil {
		return nil
	}
	eventType = strings.TrimSpace(eventType)
	message = strings.TrimSpace(message)
	if eventType == "" || message == "" {
		return nil
	}
	var targets []ops.TelegramTarget
	if isStageEvent(eventType) || eventType == "collector.link.failed" {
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
		if err := d.enqueue(eventType, opsTarget(target), message); err != nil {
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
	key := normalizeChatID(target.ID)
	target.ID = key
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return errors.New("notification dispatcher is closed")
	}
	if d.total >= d.capacity {
		d.mu.Unlock()
		log.Printf("notification queue full (capacity=%d), dropped event=%s chat=%d", d.capacity, eventType, key)
		return errors.New("notification queue is full")
	}
	if len(d.pending[key]) == 0 {
		d.order = append(d.order, key)
	}
	d.pending[key] = append(d.pending[key], queuedMessage{event: eventType, target: target, text: text})
	d.total++
	d.mu.Unlock()
	select {
	case d.wake <- struct{}{}:
	default:
	}
	return nil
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
	err := d.notifier.SendText(ctx, message.target, message.text)
	d.mu.Lock()
	d.lastSent[key] = d.now()
	d.sending[key] = false
	retry := errors.Is(err, telegram.ErrSenderNotReady) && message.retries < maxReadyRetries && !d.closed
	if retry && d.total < d.capacity {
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
