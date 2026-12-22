package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"gotobot/internal/scheduler/tasks"

	"gotobot/internal/media"
)

var (
	errPeerUnresolved   = errors.New("unable to resolve telegram peer; resolve its username or refresh its access hash")
	botTokenPattern     = regexp.MustCompile("^[1-9][0-9]*:[A-Za-z0-9_-]+$")
	botNotificationHTTP = &http.Client{
		Timeout:       15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
)

func botNotificationChatID(target tasks.Target, token, account string, bot bool) (int64, bool) {
	// Numeric channel notifications do not carry a username or an MTProto
	// hash. A session for a different account must never enable this path.
	tokenAccount, _, _ := strings.Cut(token, ":")
	if !bot || account == "" || tokenAccount != account || !botTokenPattern.MatchString(token) ||
		target.IsSelf || target.Kind != tasks.PeerChannel || target.Username != "" || target.AccessHash != 0 ||
		target.ID <= 0 || target.ID > 997852516352 {
		return 0, false
	}
	return -1000000000000 - target.ID, true
}

func sendBotNotification(ctx context.Context, client *http.Client, token string, chatID int64, text string) error {
	_, err := sendBotNotificationMessage(ctx, client, token, chatID, text)
	return err
}

func sendBotNotificationMessage(ctx context.Context, client *http.Client, token string, chatID int64, text string) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, textNotSent{cause: err}
	}
	payloadText, parseMode := botNotificationHTML(text)
	payload := struct {
		ChatID    int64  `json:"chat_id"`
		Text      string `json:"text"`
		ParseMode string `json:"parse_mode,omitempty"`
	}{ChatID: chatID, Text: payloadText, ParseMode: parseMode}
	body, err := json.Marshal(payload)
	if err != nil {
		return 0, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.telegram.org/bot"+token+"/sendMessage", bytes.NewReader(body))
	if err != nil {
		return 0, errors.New("cannot construct Telegram Bot API notification")
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		// Transport errors may include the secret in the request URL.
		return 0, errors.New("Telegram Bot API notification outcome is uncertain")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("Telegram Bot API notification returned HTTP %d", response.StatusCode)
	}
	var receipt struct {
		OK     bool `json:"ok"`
		Result struct {
			MessageID int64 `json:"message_id"`
			Chat      struct {
				ID int64 `json:"id"`
			} `json:"chat"`
		} `json:"result"`
	}
	if err := media.DecodeAPIResponse(response.Body, &receipt); err != nil ||
		!receipt.OK || receipt.Result.MessageID <= 0 || receipt.Result.Chat.ID != chatID {
		return 0, errors.New("Telegram Bot API notification has no matching message receipt")
	}
	return receipt.Result.MessageID, nil
}

func editBotNotification(ctx context.Context, client *http.Client, token string, chatID, messageID int64, text string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, textNotSent{cause: err}
	}
	payloadText, parseMode := botNotificationHTML(text)
	payload := struct {
		ChatID    int64  `json:"chat_id"`
		MessageID int64  `json:"message_id"`
		Text      string `json:"text"`
		ParseMode string `json:"parse_mode,omitempty"`
	}{ChatID: chatID, MessageID: messageID, Text: payloadText, ParseMode: parseMode}
	body, err := json.Marshal(payload)
	if err != nil {
		return false, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.telegram.org/bot"+token+"/editMessageText", bytes.NewReader(body))
	if err != nil {
		return false, errors.New("cannot construct Telegram Bot API edit request")
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return false, errors.New("Telegram Bot API edit outcome is uncertain")
	}
	defer response.Body.Close()
	var receipt struct {
		OK          bool   `json:"ok"`
		Description string `json:"description"`
		Result      struct {
			MessageID int64 `json:"message_id"`
			Chat      struct {
				ID int64 `json:"id"`
			} `json:"chat"`
		} `json:"result"`
	}
	decodeErr := media.DecodeAPIResponse(response.Body, &receipt)
	if response.StatusCode == http.StatusBadRequest && strings.Contains(strings.ToLower(receipt.Description), "not modified") {
		return true, nil
	}
	if response.StatusCode != http.StatusOK {
		return false, fmt.Errorf("Telegram Bot API edit returned HTTP %d", response.StatusCode)
	}
	if decodeErr != nil || !receipt.OK || (receipt.Result.MessageID > 0 && receipt.Result.MessageID != messageID) ||
		(receipt.Result.Chat.ID != 0 && receipt.Result.Chat.ID != chatID) {
		return false, errors.New("Telegram Bot API edit has no matching message receipt")
	}
	return false, nil
}

func botNotificationHTML(text string) (string, string) {
	if !strings.Contains(text, "<code>") {
		return text, ""
	}
	var out strings.Builder
	rest := text
	for {
		start := strings.Index(rest, "<code>")
		if start < 0 {
			out.WriteString(escapeBotHTML(rest))
			break
		}
		out.WriteString(escapeBotHTML(rest[:start]))
		rest = rest[start+len("<code>"):]
		end := strings.Index(rest, "</code>")
		if end < 0 {
			out.WriteString("<code>")
			out.WriteString(escapeBotHTML(rest))
			break
		}
		out.WriteString("<code>")
		out.WriteString(escapeBotHTML(rest[:end]))
		out.WriteString("</code>")
		rest = rest[end+len("</code>"):]
	}
	return out.String(), "HTML"
}

func escapeBotHTML(value string) string {
	value = strings.ReplaceAll(value, "&", "&amp;")
	value = strings.ReplaceAll(value, "<", "&lt;")
	value = strings.ReplaceAll(value, ">", "&gt;")
	return value
}
