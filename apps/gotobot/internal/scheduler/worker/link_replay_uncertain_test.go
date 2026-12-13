package worker

import (
	"context"
	"errors"
	"testing"

	"gotobot/internal/delivery"
	"gotobot/internal/scheduler/tasks"
)

type lostReplayReceiptNotifier struct{ recordingNotifier }

func (*lostReplayReceiptNotifier) SendText(context.Context, tasks.Target, string) error {
	return errors.New("connection lost after submitting request")
}
func (*lostReplayReceiptNotifier) SendReplayMedia(context.Context, tasks.Target, string, string, bool) error {
	return errors.New("connection lost after submitting media")
}

func TestLinkReplayTransportErrorsRequireReceiptReconciliation(t *testing.T) {
	for _, paths := range [][]string{nil, {"already-cached.jpg"}} {
		w := &Worker{notifier: &lostReplayReceiptNotifier{}}
		err := w.DeliverReplay(context.Background(), tasks.Target{Kind: tasks.PeerChannel, ID: 42}, "original", "header", paths)
		if !delivery.IsUncertain(err) {
			t.Fatalf("send result must be uncertain, got %v", err)
		}
	}
}

type replayProtectionRecorder struct {
	recordingNotifier
	protected []bool
}

func (n *replayProtectionRecorder) SendReplayMedia(_ context.Context, _ tasks.Target, _, _ string, protected bool) error {
	n.protected = append(n.protected, protected)
	return nil
}

func TestLinkReplayIgnoresUnrelatedGlobalContentProtection(t *testing.T) {
	n := &replayProtectionRecorder{}
	w := &Worker{notifier: n, protectContent: true}
	if err := w.DeliverReplay(context.Background(), tasks.Target{Kind: tasks.PeerChannel, ID: 42}, "original", "header", []string{"cached.jpg"}); err != nil {
		t.Fatal(err)
	}
	if len(n.protected) != 1 || n.protected[0] {
		t.Fatalf("LINK replay must allow saving and forwarding: %v", n.protected)
	}
}
