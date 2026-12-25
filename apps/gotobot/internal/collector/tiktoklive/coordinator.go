package tiktoklive

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"gotobot/internal/collector"
)

type CompletedRecordingHandler func(context.Context, collectors.CollectedPost) (string, error)

type SessionController interface {
	Ensure(StreamInfo) error
	Stop(accountID, liveID string)
}

// RecordingCoordinator turns repeated live-state polls into at most one active
// recorder per account/live ID. The signed stream URL stays in memory only.
// Completed media is handed back through the common archive/task boundary.
type RecordingCoordinator struct {
	ctx      context.Context
	cancel   context.CancelFunc
	store    *SessionStore
	manager  *SessionManager
	complete CompletedRecordingHandler
	platform string
	kind     string

	mu      sync.Mutex
	running map[string]context.CancelFunc
}

// SetIdentity overrides the emitted source platform and post kind when reusing
// the coordinator for YouTube Live or Instagram Live recordings.
func (c *RecordingCoordinator) SetIdentity(platform, kind string) {
	if c == nil {
		return
	}
	c.platform = strings.ToLower(strings.TrimSpace(platform))
	c.kind = strings.TrimSpace(kind)
}

func NewRecordingCoordinator(parent context.Context, store *SessionStore, recorder SegmentRecorder, complete CompletedRecordingHandler) (*RecordingCoordinator, error) {
	if parent == nil || store == nil || recorder == nil || complete == nil {
		return nil, errors.New("TikTok Live recording coordinator is not configured")
	}
	ctx, cancel := context.WithCancel(parent)
	return &RecordingCoordinator{ctx: ctx, cancel: cancel, store: store, manager: NewSessionManager(store, recorder), complete: complete, running: map[string]context.CancelFunc{}}, nil
}

func (c *RecordingCoordinator) Ensure(info StreamInfo) error {
	if c == nil || c.store == nil || c.manager == nil || c.complete == nil {
		return errors.New("TikTok Live recording coordinator is not configured")
	}
	if strings.TrimSpace(info.AccountID) == "" || strings.TrimSpace(info.LiveID) == "" || !isHTTPStreamURL(info.StreamURL) {
		return errors.New("TikTok Live stream identity or URL is invalid")
	}
	id := sessionID(info.AccountID, info.LiveID)
	if session, found, err := c.store.Get(id); err != nil {
		return err
	} else if found && session.Status == SessionTaskCreated {
		return nil
	}
	c.mu.Lock()
	if _, exists := c.running[id]; exists {
		c.mu.Unlock()
		return nil
	}
	recordCtx, cancel := context.WithCancel(c.ctx)
	c.running[id] = cancel
	c.mu.Unlock()
	go c.run(recordCtx, id, info)
	return nil
}

func (c *RecordingCoordinator) Stop(accountID, liveID string) {
	if c == nil || c.store == nil || c.manager == nil {
		return
	}
	id := sessionID(accountID, liveID)
	c.mu.Lock()
	if cancel := c.running[id]; cancel != nil {
		c.mu.Unlock()
		cancel()
		return
	}
	session, found, err := c.store.Get(id)
	if err != nil || !found || (session.Status != SessionRecording && session.Status != SessionFailed) {
		c.mu.Unlock()
		return
	}
	recoverCtx, cancel := context.WithCancel(c.ctx)
	c.running[id] = cancel
	c.mu.Unlock()
	// A persisted recording can outlive the process that created it. If the
	// first successful poll after restart says the stream is already offline,
	// there is no live goroutine left to cancel; finalize the managed segments
	// directly and continue through the normal Archive/Task boundary.
	go c.recoverStopped(recoverCtx, id, session)
}

func (c *RecordingCoordinator) Close() {
	if c == nil {
		return
	}
	c.cancel()
	c.mu.Lock()
	for _, cancel := range c.running {
		cancel()
	}
	c.mu.Unlock()
}

func (c *RecordingCoordinator) recoverStopped(ctx context.Context, id string, session RecordingSession) {
	defer c.clearRunning(id)
	updated, err := c.manager.FinalizeExisting(ctx, session)
	if err != nil {
		return
	}
	c.submitCompleted(updated)
}

func (c *RecordingCoordinator) clearRunning(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if cancel := c.running[id]; cancel != nil {
		cancel()
		delete(c.running, id)
	}
}
func (c *RecordingCoordinator) run(ctx context.Context, id string, info StreamInfo) {
	defer c.clearRunning(id)
	session, err := c.manager.Record(ctx, info)
	if err != nil {
		return
	}
	c.submitCompleted(session)
}

func (c *RecordingCoordinator) submitCompleted(session RecordingSession) {
	if session.Status != SessionCompletedWaitingTask || strings.TrimSpace(session.MP4Path) == "" {
		return
	}
	platform := c.platform
	if platform == "" {
		platform = "tiktoklive"
	}
	kind := c.kind
	if kind == "" {
		kind = "tiktok_live_recording"
	}
	post := collectors.CollectedPost{
		Source:       collectors.SourceIdentity{Platform: platform, Account: session.AccountID, ContentID: session.LiveID},
		Kind:         kind,
		Text:         session.Title,
		PublishedAt:  session.StartedAt,
		DiscoveredAt: time.Now().UTC(),
		Media:        []collectors.MediaCandidate{{ID: session.ID, Type: "mp4", LocalPath: session.MP4Path}},
		Metadata:     map[string]string{"room_id": session.RoomID, "live_id": session.LiveID},
	}
	taskID, err := c.complete(c.ctx, post)
	if err != nil || strings.TrimSpace(taskID) == "" {
		return
	}
	_ = c.store.AttachTask(session.ID, taskID)
}

// ResumeCompleted retries task creation for recordings that finished before a
// restart or while the task boundary was temporarily unavailable.
func (c *RecordingCoordinator) ResumeCompleted() {
	if c == nil || c.store == nil {
		return
	}
	for _, session := range c.store.PendingTask() {
		c.submitCompleted(session)
	}
}
