package tiktoklive

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gotobot/internal/collector"
)

func TestSessionStoreUsesOneSessionPerLiveIDAndPreservesSegments(t *testing.T) {
	root := t.TempDir()
	store, err := NewSessionStore(SessionStoreConfig{Path: filepath.Join(root, "sessions.json"), MediaRoot: root})
	if err != nil {
		t.Fatalf("NewSessionStore: %v", err)
	}
	first, created, err := store.Open("creator", "live-1", "room", "Title", time.Unix(1, 0).UTC())
	if err != nil || !created {
		t.Fatalf("first Open = %#v, created=%v, err=%v", first, created, err)
	}
	second, created, err := store.Open("creator", "live-1", "room", "Title", time.Unix(2, 0).UTC())
	if err != nil || created || second.ID != first.ID {
		t.Fatalf("duplicate Open = %#v, created=%v, err=%v", second, created, err)
	}
	segment := filepath.Join(root, "segment-00001.ts")
	if err := os.WriteFile(segment, []byte("ts"), 0o600); err != nil {
		t.Fatalf("write segment: %v", err)
	}
	if err := store.SetSegments(first.ID, []string{segment}); err != nil {
		t.Fatalf("SetSegments: %v", err)
	}
	mp4 := filepath.Join(root, "recording.mp4")
	if err := os.WriteFile(mp4, []byte("mp4"), 0o600); err != nil {
		t.Fatalf("write mp4: %v", err)
	}
	if err := store.Complete(first.ID, mp4); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	reloaded, err := NewSessionStore(SessionStoreConfig{Path: filepath.Join(root, "sessions.json"), MediaRoot: root})
	if err != nil {
		t.Fatalf("reload store: %v", err)
	}
	got, ok, err := reloaded.Get(first.ID)
	if err != nil || !ok || got.Status != SessionCompletedWaitingTask || len(got.Segments) != 1 {
		t.Fatalf("reloaded session = %#v, found=%v, err=%v", got, ok, err)
	}
}

func TestSessionManagerDoesNotCreateDuplicateOnRetry(t *testing.T) {
	root := t.TempDir()
	store, err := NewSessionStore(SessionStoreConfig{Path: filepath.Join(root, "sessions.json"), MediaRoot: root})
	if err != nil {
		t.Fatalf("NewSessionStore: %v", err)
	}
	recorder := &fakeRecorder{}
	manager := NewSessionManager(store, recorder)
	first, err := manager.Record(context.Background(), StreamInfo{AccountID: "creator", RoomID: "room", LiveID: "live-2", Title: "Title", StreamURL: "https://stream.invalid/signed"})
	if err != nil || first.Status != SessionCompletedWaitingTask {
		t.Fatalf("first Record = %#v, err=%v", first, err)
	}
	second, err := manager.Record(context.Background(), StreamInfo{AccountID: "creator", RoomID: "room", LiveID: "live-2", Title: "Title", StreamURL: "https://stream.invalid/signed"})
	if err != nil || second.ID != first.ID || recorder.calls != 1 {
		t.Fatalf("second Record = %#v, calls=%d, err=%v", second, recorder.calls, err)
	}
}

type fakeRecorder struct{ calls int }

func (r *fakeRecorder) Record(_ context.Context, _ StreamInfo, _ RecordingSession) (RecordingResult, error) {
	r.calls++
	return RecordingResult{Segments: []string{"segment-00001.ts"}, MP4Path: "recording.mp4"}, nil
}

func TestRecordingCoordinatorFinalizesThroughCommonTaskBoundary(t *testing.T) {
	root := t.TempDir()
	store, err := NewSessionStore(SessionStoreConfig{Path: filepath.Join(root, "sessions.json"), MediaRoot: root})
	if err != nil {
		t.Fatalf("NewSessionStore: %v", err)
	}
	done := make(chan collectors.CollectedPost, 1)
	coordinator, err := NewRecordingCoordinator(context.Background(), store, writingFakeRecorder{}, func(_ context.Context, post collectors.CollectedPost) (string, error) {
		done <- post
		return "task-1", nil
	})
	if err != nil {
		t.Fatalf("NewRecordingCoordinator: %v", err)
	}
	defer coordinator.Close()
	info := StreamInfo{AccountID: "creator", RoomID: "room", LiveID: "live-final", Title: "Title", StreamURL: "https://stream.invalid/live.m3u8"}
	if err := coordinator.Ensure(info); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	select {
	case post := <-done:
		if post.ExternalKey() != "tiktoklive:creator:live-final" || len(post.Media) != 1 || post.Media[0].LocalPath == "" {
			t.Fatalf("completed post = %#v", post)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for completed recording callback")
	}
	id := sessionID("creator", "live-final")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		session, found, _ := store.Get(id)
		if found && session.Status == SessionTaskCreated && session.TaskID == "task-1" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	session, _, _ := store.Get(id)
	t.Fatalf("session was not attached to task: %#v", session)
}

type writingFakeRecorder struct{}

func (writingFakeRecorder) Record(_ context.Context, _ StreamInfo, session RecordingSession) (RecordingResult, error) {
	segment := filepath.Join(session.Directory, "segment-00000.ts")
	mp4 := filepath.Join(session.Directory, "recording.mp4")
	if err := os.WriteFile(segment, []byte("segment"), 0o600); err != nil {
		return RecordingResult{}, err
	}
	if err := os.WriteFile(mp4, []byte("mp4"), 0o600); err != nil {
		return RecordingResult{}, err
	}
	return RecordingResult{Segments: []string{segment}, MP4Path: mp4}, nil
}

func TestRecordingCoordinatorFinalizesPersistedRecordingWhenOfflineAfterRestart(t *testing.T) {
	root := t.TempDir()
	store, err := NewSessionStore(SessionStoreConfig{Path: filepath.Join(root, "sessions.json"), MediaRoot: root})
	if err != nil {
		t.Fatalf("NewSessionStore: %v", err)
	}
	session, _, err := store.Open("creator", "live-orphan", "room", "Recovered", time.Now().UTC())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	segment := filepath.Join(session.Directory, "segment-00000.ts")
	if err := os.WriteFile(segment, []byte("segment"), 0o600); err != nil {
		t.Fatalf("write segment: %v", err)
	}
	done := make(chan collectors.CollectedPost, 1)
	coordinator, err := NewRecordingCoordinator(context.Background(), store, recoveringFakeRecorder{}, func(_ context.Context, post collectors.CollectedPost) (string, error) {
		done <- post
		return "task-recovered", nil
	})
	if err != nil {
		t.Fatalf("NewRecordingCoordinator: %v", err)
	}
	defer coordinator.Close()
	coordinator.Stop("creator", "live-orphan")
	select {
	case post := <-done:
		if post.ExternalKey() != "tiktoklive:creator:live-orphan" {
			t.Fatalf("recovered post = %#v", post)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for orphan-session recovery")
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		got, found, _ := store.Get(session.ID)
		if found && got.Status == SessionTaskCreated && got.TaskID == "task-recovered" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	got, _, _ := store.Get(session.ID)
	t.Fatalf("orphan session was not finalized and attached: %#v", got)
}

type recoveringFakeRecorder struct{}

func (recoveringFakeRecorder) Record(context.Context, StreamInfo, RecordingSession) (RecordingResult, error) {
	return RecordingResult{}, errors.New("Record must not be called during offline recovery")
}

func (recoveringFakeRecorder) Finalize(_ context.Context, session RecordingSession) (RecordingResult, error) {
	segment := filepath.Join(session.Directory, "segment-00000.ts")
	mp4 := filepath.Join(session.Directory, "recording.mp4")
	if err := os.WriteFile(mp4, []byte("mp4"), 0o600); err != nil {
		return RecordingResult{}, err
	}
	return RecordingResult{Segments: []string{segment}, MP4Path: mp4}, nil
}

func TestRecordingCoordinatorFinalizesFailedPartialSessionWhenStreamGoesOffline(t *testing.T) {
	root := t.TempDir()
	store, err := NewSessionStore(SessionStoreConfig{Path: filepath.Join(root, "sessions.json"), MediaRoot: root})
	if err != nil {
		t.Fatalf("NewSessionStore: %v", err)
	}
	session, _, err := store.Open("creator", "live-failed", "room", "title", time.Now().UTC())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	segment := filepath.Join(session.Directory, "segment-00000.ts")
	if err := os.WriteFile(segment, []byte("partial"), 0o600); err != nil {
		t.Fatalf("write segment: %v", err)
	}
	if err := store.Fail(session.ID, "recording_failed"); err != nil {
		t.Fatalf("Fail: %v", err)
	}
	completed := make(chan collectors.CollectedPost, 1)
	coordinator, err := NewRecordingCoordinator(context.Background(), store, recoveringFakeRecorder{}, func(_ context.Context, post collectors.CollectedPost) (string, error) {
		completed <- post
		return "task-failed-recovery", nil
	})
	if err != nil {
		t.Fatalf("NewRecordingCoordinator: %v", err)
	}
	defer coordinator.Close()
	coordinator.Stop("creator", "live-failed")
	select {
	case post := <-completed:
		if post.Source.ContentID != "live-failed" {
			t.Fatalf("completed post = %#v", post)
		}
	case <-time.After(time.Second):
		t.Fatal("failed partial session was not recovered after offline status")
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		updated, found, err := store.Get(session.ID)
		if err == nil && found && updated.Status == SessionTaskCreated && updated.TaskID == "task-failed-recovery" {
			return
		}
		time.Sleep(time.Millisecond)
	}
	updated, found, err := store.Get(session.ID)
	t.Fatalf("failed partial session was not attached to its task: updated=%#v found=%v err=%v", updated, found, err)
}
