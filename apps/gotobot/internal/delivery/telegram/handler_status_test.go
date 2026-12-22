package telegram

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"gotobot/internal/scheduler/queue"
	"gotobot/internal/scheduler/tasks"
)

func TestPrivateEnqueueReturnsCopyableTaskStatusCard(t *testing.T) {
	ledger, err := tasks.NewLedger(filepath.Join(t.TempDir(), "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	q := queue.New(2)
	h := &Handler{queue: q, recent: &memoryRecentStore{}, ledger: ledger}
	target := tasks.Target{Kind: tasks.PeerUser, ID: 42}
	message, err := h.enqueueGet(context.Background(), target, 42, "https://www.tiktok.com/@demo/video/123")
	if err != nil {
		t.Fatal(err)
	}
	queued := <-q.Pop()
	for _, want := range []string{"#tgbot #TikTok", "任务编号：<code>" + queued.ID + "</code>", "入队"} {
		if !strings.Contains(message, want) {
			t.Fatalf("enqueue card missing %q: %q", want, message)
		}
	}
	if streamProgressKey(message) != queued.ID {
		t.Fatalf("stream key = %q, want %q", streamProgressKey(message), queued.ID)
	}
}
