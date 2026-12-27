package showroom

import (
	"context"
	"errors"
	"log"
	"strings"
	"sync"

	"gotobot/internal/media"
)

// RecordingStarter starts one asynchronous recording for an observed live
// session. It deliberately exposes no delivery state to the collector.
type RecordingStarter interface {
	StartRecording(media.StreamlinkRequest) error
}

// RecordingCoordinator owns Showroom recording goroutines for one configured
// source. A failed attempt may be retried by a later poll; a completed or
// currently active session is never forked again within this process.
type RecordingCoordinator struct {
	ctx      context.Context
	cancel   context.CancelFunc
	recorder media.Recorder

	mu          sync.Mutex
	active      map[string]bool
	completed   map[string]string
	interrupted map[string]string
	closed      bool
	wg          sync.WaitGroup
}

func NewRecordingCoordinator(ctx context.Context, recorder media.Recorder) (*RecordingCoordinator, error) {
	if ctx == nil || recorder == nil {
		return nil, errors.New("Showroom recording coordinator requires context and recorder")
	}
	owned, cancel := context.WithCancel(ctx)
	return &RecordingCoordinator{ctx: owned, cancel: cancel, recorder: recorder, active: make(map[string]bool), completed: make(map[string]string), interrupted: make(map[string]string)}, nil
}

func (c *RecordingCoordinator) StartRecording(req media.StreamlinkRequest) error {
	if c == nil || c.recorder == nil {
		return errors.New("Showroom recording coordinator is not configured")
	}
	if err := media.ValidateStreamlinkRequest(req); err != nil {
		return err
	}
	account := strings.ToLower(req.Site) + "\x00" + strings.ToLower(req.Account)
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return errors.New("Showroom recording coordinator is closed")
	}
	if c.active[account] || c.completed[account] == req.ContentID {
		c.mu.Unlock()
		return nil
	}
	c.active[account] = true
	c.wg.Add(1)
	c.mu.Unlock()

	go c.run(account, req)
	return nil
}

func (c *RecordingCoordinator) run(account string, req media.StreamlinkRequest) {
	defer c.wg.Done()
	_, err := c.recorder.Record(c.ctx, req)
	c.mu.Lock()
	delete(c.active, account)
	if err == nil {
		c.completed[account] = req.ContentID
	} else if errors.Is(err, media.ErrCaptureInterrupted) {
		c.interrupted[account] = req.ContentID
	}
	c.mu.Unlock()
	if err != nil && c.ctx.Err() == nil {
		log.Printf("Showroom recording failed: %v", err)
	}
}

// Reuse the next successful poll. Offline does not prove the recording is complete.
func (c *RecordingCoordinator) observeAfterExit(room, liveID string) string {
	key := "showroom\x00" + strings.ToLower(room)
	c.mu.Lock()
	defer c.mu.Unlock()
	previous := c.interrupted[key]
	if previous == "" {
		return ""
	}
	delete(c.interrupted, key)
	switch liveID {
	case "":
		return "offline"
	case previous:
		return "still_live"
	default:
		return "new_session"
	}
}

func (c *RecordingCoordinator) Close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	c.mu.Unlock()
	c.cancel()
	c.wg.Wait()
}
