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

func TestArchiveCardFromDeliveryUsesCompactEntityLinksAndDedupedTags(t *testing.T) {
	task := tasks.Task{URL: "https://example.com/video"}
	single := tasks.Delivery{
		OpenListWebURL: "https://play.example.com/Archive/clip.mp4",
		OpenListFiles: []tasks.OpenListFileLink{{
			RemotePath: "/Archive/clip.mp4",
			DirectURL:  "https://play.example.com/d/Archive/clip.mp4?sign=sig",
		}},
	}
	card := ArchiveCardFromDelivery(task, single)
	for _, want := range []string{
		`href="https://example.com/video">原链接</a>`,
		`网页入口：<a href="https://play.example.com/Archive/clip.mp4">OpenList 网页</a>`,
		`VLC 直链：<a href="https://play.example.com/d/Archive/clip.mp4?sign=sig">VLC 直链</a>`,
		"\n\n#tgbot #归档",
	} {
		if !strings.Contains(card.Text, want) {
			t.Fatalf("single card missing %q: %q", want, card.Text)
		}
	}
	if strings.Contains(card.Text, ">https://") || !strings.HasSuffix(card.Text, "\n\n#tgbot #归档") {
		t.Fatalf("single card used raw URL text or bad tag footer: %q", card.Text)
	}

	multi := tasks.Delivery{
		OpenListWebURL: "https://play.example.com/Archive",
		OpenListFiles: []tasks.OpenListFileLink{
			{RemotePath: "/Archive/01.mp4", DirectURL: "https://play.example.com/d/Archive/01.mp4?sign=s1"},
			{RemotePath: "/Archive/02.mp4", DirectURL: "https://play.example.com/d/Archive/02.mp4?sign=s2"},
		},
	}
	multiCard := ArchiveCardFromDelivery(tasks.Task{URL: "https://example.com/video"}, multi)
	for _, want := range []string{
		`目录入口：<a href="https://play.example.com/Archive">OpenList 网页</a>`,
		"<blockquote expandable>",
		`href="https://play.example.com/d/Archive/01.mp4?sign=s1">01.mp4</a>`,
		`href="https://play.example.com/d/Archive/02.mp4?sign=s2">02.mp4</a>`,
		"</blockquote>\n\n#tgbot #归档",
	} {
		if !strings.Contains(multiCard.Text, want) {
			t.Fatalf("multi card missing %q: %q", want, multiCard.Text)
		}
	}
	if strings.Contains(multiCard.Text, ">https://") || strings.Count(multiCard.Text, "#tgbot") != 1 || strings.Count(multiCard.Text, "#归档") != 1 {
		t.Fatalf("multi card used raw URL text or duplicated tags: %q", multiCard.Text)
	}
	if multiCard.DirectURL != "" {
		t.Fatalf("multi-file card must not offer a single copy_text link: %q", multiCard.DirectURL)
	}
	if got := archiveCardTags("#tgbot 内容 #归档 #tgbot #其他"); got != "#tgbot #归档 #其他" {
		t.Fatalf("hashtag dedupe = %q", got)
	}
}

func TestSendBotArchiveCardInlineKeyboard(t *testing.T) {
	card := ArchiveCard{
		Text:      "归档完成\n\n#tgbot #归档",
		WebURL:    "https://play.example.com/Archive/clip.mp4",
		DirectURL: "https://play.example.com/d/Archive/clip.mp4?sign=sig",
	}
	var payload struct {
		Text        string `json:"text"`
		ParseMode   string `json:"parse_mode"`
		ReplyMarkup struct {
			InlineKeyboard [][]struct {
				Text     string `json:"text"`
				URL      string `json:"url"`
				CopyText struct {
					Text string `json:"text"`
				} `json:"copy_text"`
			} `json:"inline_keyboard"`
		} `json:"reply_markup"`
	}
	client := &http.Client{Transport: notificationTransport(func(request *http.Request) (*http.Response, error) {
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"ok":true,"result":{"message_id":7,"chat":{"id":3}}}`))}, nil
	})}
	if err := sendBotArchiveCard(context.Background(), client, "99:simulated", 3, card); err != nil {
		t.Fatal(err)
	}
	if payload.ParseMode != "HTML" || payload.Text != card.Text {
		t.Fatalf("unexpected payload: %#v", payload)
	}
	rows := payload.ReplyMarkup.InlineKeyboard
	if len(rows) != 2 || rows[0][0].Text != "OpenList 网页" || rows[0][0].URL != card.WebURL ||
		rows[1][0].Text != "复制 VLC 直链" || rows[1][0].CopyText.Text != card.DirectURL {
		t.Fatalf("unexpected inline keyboard: %#v", rows)
	}
}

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
