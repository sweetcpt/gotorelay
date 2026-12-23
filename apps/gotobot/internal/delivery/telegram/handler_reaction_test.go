package telegram

import (
	"context"
	"errors"
	"testing"

	"gotobot/internal/scheduler/tasks"
)

type reactorCapture struct {
	calls int
	emoji string
	msgID int
	chat  tasks.Target
}

func (r *reactorCapture) SendReaction(_ context.Context, chat tasks.Target, msgID int, emoji string) error {
	r.calls++
	r.emoji = emoji
	r.msgID = msgID
	r.chat = chat
	return nil
}

type errReactor struct{}

func (errReactor) SendReaction(context.Context, tasks.Target, int, string) error {
	return errors.New("reactions unsupported")
}

func TestEnqueueGetAcknowledgesWithEyesAndRecordsOrigin(t *testing.T) {
	reactor := &reactorCapture{}
	submitter := &memorySubmitter{}
	h := &Handler{recent: &memoryRecentStore{}}
	h.SetReactor(reactor)
	h.SetSubmitter(submitter)

	chat := tasks.Target{Kind: tasks.PeerUser, ID: 7}
	if _, err := h.enqueueGet(context.Background(), chat, 7, "https://example.com/video", 99); err != nil {
		t.Fatal(err)
	}
	if reactor.calls != 1 || reactor.emoji != "👀" || reactor.msgID != 99 {
		t.Fatalf("reaction = calls=%d emoji=%q msg=%d, want 1/👀/99", reactor.calls, reactor.emoji, reactor.msgID)
	}
	if submitter.record.Task.OriginReactionMsgID != 99 || submitter.record.Task.OriginReactionTarget.ID != 7 {
		t.Fatalf("origin reaction not persisted on task: %+v", submitter.record.Task)
	}
}

func TestEnqueueGetSurvivesReactionFailure(t *testing.T) {
	submitter := &memorySubmitter{}
	h := &Handler{recent: &memoryRecentStore{}}
	h.SetReactor(errReactor{})
	h.SetSubmitter(submitter)

	chat := tasks.Target{Kind: tasks.PeerUser, ID: 7}
	if _, err := h.enqueueGet(context.Background(), chat, 7, "https://example.com/video", 5); err != nil {
		t.Fatalf("reaction failure must not block enqueue: %v", err)
	}
	if submitter.record.Task.URL == "" {
		t.Fatal("task was not submitted after reaction failure")
	}
}
