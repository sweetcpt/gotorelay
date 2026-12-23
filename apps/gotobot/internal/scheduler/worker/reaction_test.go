package worker

import (
	"context"
	"errors"
	"testing"

	"gotobot/internal/scheduler/tasks"
)

type reactionNotifier struct {
	recordingNotifier
	calls int
	emoji string
}

func (n *reactionNotifier) SendReaction(_ context.Context, _ tasks.Target, _ int, emoji string) error {
	n.calls++
	n.emoji = emoji
	return nil
}

func originTask() tasks.Task {
	return tasks.Task{
		ID:                   "origin-1",
		OriginReactionMsgID:  5,
		OriginReactionTarget: tasks.Target{Kind: tasks.PeerChannel, ID: 9},
	}
}

func TestReactOriginSendsEmoji(t *testing.T) {
	n := &reactionNotifier{}
	w := &Worker{notifier: n}
	w.reactOrigin(originTask(), "👍")
	if n.calls != 1 || n.emoji != "👍" {
		t.Fatalf("reaction = calls=%d emoji=%q, want 1/👍", n.calls, n.emoji)
	}
}

func TestCompleteManagedTaskReactsThumbsUp(t *testing.T) {
	n := &reactionNotifier{}
	w := &Worker{notifier: n, recent: &workerRecentStore{}}
	task := originTask()
	w.completeManagedTask(&task, nil)
	if n.emoji != "👍" {
		t.Fatalf("completeManagedTask reaction = %q, want 👍", n.emoji)
	}
}

func TestFailManagedTaskReactsCry(t *testing.T) {
	n := &reactionNotifier{}
	w := &Worker{notifier: n, recent: &workerRecentStore{}}
	task := originTask()
	w.failManagedTask(&task, nil, errors.New("boom"), "")
	if n.emoji != "😢" {
		t.Fatalf("failManagedTask reaction = %q, want 😢", n.emoji)
	}
}

func TestReactOriginSilentWithoutSupport(t *testing.T) {
	// recordingNotifier does not implement SendReaction; this must not panic or
	// otherwise disturb the task.
	w := &Worker{notifier: &recordingNotifier{}}
	w.reactOrigin(originTask(), "😢")
}
