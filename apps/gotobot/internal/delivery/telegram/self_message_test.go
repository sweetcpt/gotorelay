package telegram

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gotd/td/tg"

	"gotobot/internal/scheduler/tasks"
	"gotobot/internal/security"
	"gotobot/internal/store/state"
)

func TestShouldIgnoreIncomingMessage(t *testing.T) {
	const botID, userID int64 = 123456789, 987654321
	cases := []struct {
		name   string
		msg    *tg.Message
		from   tasks.Target
		selfID int64
		want   bool
	}{
		{"nil", nil, tasks.Target{ID: userID}, botID, true},
		{"outbound", &tg.Message{ID: 1, Out: true}, tasks.Target{ID: userID}, botID, true},
		{"self echo out=false", &tg.Message{ID: 2}, tasks.Target{ID: botID}, botID, true},
		{"normal user", &tg.Message{ID: 3}, tasks.Target{ID: userID}, botID, false},
		{"unknown selfID drops outbound", &tg.Message{ID: 4, Out: true}, tasks.Target{ID: botID}, 0, true},
		{"unknown selfID allows inbound", &tg.Message{ID: 5}, tasks.Target{ID: userID}, 0, false},
	}
	for _, tc := range cases {
		if got := shouldIgnoreIncomingMessage(tc.msg, tc.from, tc.selfID); got != tc.want {
			t.Fatalf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestHandleNewMessageIgnoresSelfAndKeepsAuth(t *testing.T) {
	const botID, unauthID int64 = 777000111, 888000222
	whitelist, err := state.NewWhitelistStore(filepath.Join(t.TempDir(), "whitelist.json"), []int64{3})
	if err != nil {
		t.Fatal(err)
	}
	c := &Client{handler: &Handler{auth: security.New(whitelist)}}
	c.selfID.Store(botID)
	entities := tg.Entities{Users: map[int64]*tg.User{
		botID:    {ID: botID, Bot: true},
		unauthID: {ID: unauthID},
	}}
	for _, msg := range []*tg.Message{
		{ID: 10, Out: true, PeerID: &tg.PeerUser{UserID: unauthID}, FromID: &tg.PeerUser{UserID: botID}, Message: "done"},
		{ID: 11, Out: false, PeerID: &tg.PeerUser{UserID: unauthID}, FromID: &tg.PeerUser{UserID: botID}, Message: "card"},
	} {
		if err := c.handleNewMessage(context.Background(), entities, &tg.UpdateNewMessage{Message: msg}); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	}
	reply, err := c.handler.HandleMessage(context.Background(), IncomingMessage{
		ID: 12, Chat: tasks.Target{ID: unauthID}, From: tasks.Target{ID: unauthID}, Text: "https://example.com/v",
	})
	if err != nil || !strings.Contains(reply, "没有权限") {
		t.Fatalf("expected unauthorized rejection, got reply=%q err=%v", reply, err)
	}
}
