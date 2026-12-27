package showroom

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"gotobot/internal/media"
)

type fakeMediaRecorder struct {
	calls    atomic.Int32
	started  chan media.StreamlinkRequest
	release  chan struct{}
	canceled chan struct{}
	err      error
}

func (r *fakeMediaRecorder) Record(ctx context.Context, req media.StreamlinkRequest) (media.CompletedRecording, error) {
	r.calls.Add(1)
	if r.started != nil {
		select {
		case r.started <- req:
		default:
		}
	}
	if r.release != nil {
		select {
		case <-ctx.Done():
			if r.canceled != nil {
				close(r.canceled)
			}
			return media.CompletedRecording{}, ctx.Err()
		case <-r.release:
		}
	}
	if r.err != nil {
		return media.CompletedRecording{}, r.err
	}
	return media.CompletedRecording{Site: req.Site, Account: req.Account, ContentID: req.ContentID, Path: "/tmp/fake.ts", Size: 4, SHA256: "abcd"}, nil
}

func TestRecordingCoordinatorDeduplicatesSessionAndAllowsRetryAfterFailure(t *testing.T) {
	recorder := &fakeMediaRecorder{started: make(chan media.StreamlinkRequest, 2), err: errors.New("transient")}
	coordinator, err := NewRecordingCoordinator(context.Background(), recorder)
	if err != nil {
		t.Fatal(err)
	}
	defer coordinator.Close()
	req := media.StreamlinkRequest{Site: "showroom", Account: "room-1", ContentID: "live-1", URL: "https://www.showroom-live.com/r/room-1"}
	if err := coordinator.StartRecording(req); err != nil {
		t.Fatal(err)
	}
	select {
	case <-recorder.started:
	case <-time.After(time.Second):
		t.Fatal("recording did not start")
	}
	deadline := time.Now().Add(time.Second)
	for recorder.calls.Load() < 2 && time.Now().Before(deadline) {
		if err := coordinator.StartRecording(req); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
	}
	select {
	case <-recorder.started:
	case <-time.After(time.Second):
		t.Fatal("failed recording session was not retryable")
	}
	if recorder.calls.Load() != 2 {
		t.Fatalf("recorder calls = %d, want 2 after retry", recorder.calls.Load())
	}
}

func TestRecordingCoordinatorCloseCancelsActiveRecorderAndDuplicateStartDoesNotFork(t *testing.T) {
	recorder := &fakeMediaRecorder{started: make(chan media.StreamlinkRequest, 1), release: make(chan struct{}), canceled: make(chan struct{})}
	coordinator, err := NewRecordingCoordinator(context.Background(), recorder)
	if err != nil {
		t.Fatal(err)
	}
	req := media.StreamlinkRequest{Site: "showroom", Account: "room-1", ContentID: "live-1", URL: "https://www.showroom-live.com/r/room-1"}
	if err := coordinator.StartRecording(req); err != nil {
		t.Fatal(err)
	}
	select {
	case <-recorder.started:
	case <-time.After(time.Second):
		t.Fatal("recording did not start")
	}
	if err := coordinator.StartRecording(req); err != nil {
		t.Fatal(err)
	}
	if recorder.calls.Load() != 1 {
		t.Fatalf("duplicate session forked recorder: %d", recorder.calls.Load())
	}
	coordinator.Close()
	select {
	case <-recorder.canceled:
	case <-time.After(time.Second):
		t.Fatal("coordinator close did not cancel active recorder")
	}
}

func TestObserveInterruptedCaptureOnce(t *testing.T) {
	for id, want := range map[string]string{"": "offline", "live": "still_live", "next": "new_session"} {
		c, err := NewRecordingCoordinator(t.Context(), &fakeMediaRecorder{err: media.ErrCaptureInterrupted})
		if err != nil {
			t.Fatal(err)
		}
		c.wg.Add(1)
		c.run("showroom\x00demo", media.StreamlinkRequest{Account: "demo", ContentID: "live"})
		if got := c.observeAfterExit("demo", id); got != want {
			t.Fatalf("got %q want %q", got, want)
		}
		if c.observeAfterExit("demo", id) != "" {
			t.Fatal("duplicate follow-up")
		}
		c.Close()
	}
}
