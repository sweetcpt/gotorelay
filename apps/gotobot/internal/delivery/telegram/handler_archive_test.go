package telegram

import (
	"context"
	"path/filepath"
	"testing"

	"gotobot/internal/scheduler/queue"
	"gotobot/internal/scheduler/tasks"
	"gotobot/internal/security"
	"gotobot/internal/store/state"
)

func TestGetArchiveModesBypassPlannerAndBuildExplicitDeliveries(t *testing.T) {
	whitelist, err := state.NewWhitelistStore(filepath.Join(t.TempDir(), "whitelist.json"), []int64{3})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name         string
		command      string
		wantCount    int
		wantTelegram bool
	}{
		{name: "gd", command: "/get gd https://example.com/video", wantCount: 2, wantTelegram: true},
		{name: "gd-only", command: "/get gd-only https://example.com/video", wantCount: 1, wantTelegram: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := queue.New(4)
			h := &Handler{
				queue: q, recent: &memoryRecentStore{}, auth: security.New(whitelist),
				planner: handlerPlanner{target: tasks.Target{Kind: tasks.PeerUser, ID: 99}},
			}
			chat := tasks.Target{Kind: tasks.PeerUser, ID: 3}
			msg, err := h.HandleMessage(context.Background(), IncomingMessage{
				Text: tc.command, Chat: chat, From: tasks.Target{Kind: tasks.PeerUser, ID: 3},
			})
			if err != nil || msg == "" {
				t.Fatalf("handle = %q, %v", msg, err)
			}
			task := <-q.Pop()
			if len(task.Deliveries) != tc.wantCount {
				t.Fatalf("deliveries = %d, want %d", len(task.Deliveries), tc.wantCount)
			}
			var telegramCount, openlistCount int
			for _, d := range task.Deliveries {
				if d.TargetID == "routed" {
					t.Fatal("explicit archive plan was overwritten by ops.Manager.Plan")
				}
				switch d.Platform {
				case tasks.PlatformTelegram:
					telegramCount++
					if !tc.wantTelegram || d.Target.ID != chat.ID {
						t.Fatalf("unexpected Telegram delivery: %#v", d)
					}
				case tasks.PlatformOpenList:
					openlistCount++
					if d.AccountID != archiveOpenListTargetID || d.RemoteDir != archiveOpenListRemoteDir || !d.ArchiveNotify || !d.Required {
						t.Fatalf("unexpected OpenList delivery: %#v", d)
					}
				default:
					t.Fatalf("unexpected platform %q", d.Platform)
				}
			}
			wantTelegram := 0
			if tc.wantTelegram {
				wantTelegram = 1
			}
			if telegramCount != wantTelegram || openlistCount != 1 {
				t.Fatalf("telegram=%d openlist=%d", telegramCount, openlistCount)
			}
			if task.Target.ID != chat.ID || task.UserID != 3 {
				t.Fatalf("requester chat lost: %#v", task)
			}
		})
	}
}
