package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"gotobot/internal/scheduler/tasks"
)

type notificationTransport func(*http.Request) (*http.Response, error)

func (f notificationTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestBotNotificationRequiresMatchingAccountAndChannel(t *testing.T) {
	target := tasks.Target{Kind: tasks.PeerChannel, ID: 1234}
	if got, ok := botNotificationChatID(target, "99:test", "99", true); !ok || got != -1000000001234 {
		t.Fatalf("channel ID: %d, accepted: %t", got, ok)
	}
	if _, ok := botNotificationChatID(target, "99:test", "98", true); ok {
		t.Fatal("accepted a token for a different account")
	}
	if _, ok := botNotificationChatID(target, "99:test", "99", false); ok {
		t.Fatal("accepted a user session")
	}
	target.Username = "public"
	if _, ok := botNotificationChatID(target, "99:test", "99", true); ok {
		t.Fatal("bypassed username resolution")
	}
}

func TestBotNotificationRequiresReceiptAndDoesNotRetry(t *testing.T) {
	const chatID int64 = -1000000001234
	for _, tc := range []struct {
		name, body string
		networkErr bool
		wantError  bool
	}{
		{name: "success", body: `{"ok":true,"result":{"message_id":1,"chat":{"id":-1000000001234}}}`},
		{name: "second JSON", body: `{"ok":true,"result":{"message_id":1,"chat":{"id":-1000000001234}}} {}`, wantError: true},
		{name: "oversized", body: `{"ok":true,"result":{"message_id":1,"chat":{"id":-1000000001234}}}` + strings.Repeat(" ", 1<<20), wantError: true},
		{name: "wrong chat", body: `{"ok":true,"result":{"message_id":1,"chat":{"id":-1000000002345}}}`, wantError: true},
		{name: "no message ID", body: `{"ok":true,"result":{"chat":{"id":-1000000001234}}}`, wantError: true},
		{name: "connection lost", networkErr: true, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			client := &http.Client{Transport: notificationTransport(func(request *http.Request) (*http.Response, error) {
				calls++
				if request.Method != http.MethodPost || request.URL.Host != "api.telegram.org" {
					t.Fatal("invalid Telegram API request")
				}
				var payload struct {
					ChatID int64  `json:"chat_id"`
					Text   string `json:"text"`
				}
				if err := json.NewDecoder(request.Body).Decode(&payload); err != nil || payload.ChatID != chatID || payload.Text != "test" {
					t.Fatal("invalid Telegram notification payload")
				}
				if tc.networkErr {
					return nil, errors.New("transport error includes simulated token")
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})}
			err := sendBotNotification(context.Background(), client, "99:simulated", chatID, "test")
			if (err != nil) != tc.wantError || calls != 1 || (err != nil && strings.Contains(err.Error(), "simulated")) {
				t.Fatalf("error: %v, calls: %d", err, calls)
			}
		})
	}
}
