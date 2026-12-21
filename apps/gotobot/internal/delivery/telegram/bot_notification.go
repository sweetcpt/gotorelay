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
	if err := ctx.Err(); err != nil {
		return textNotSent{cause: err}
	}
	body, err := json.Marshal(struct {
		ChatID int64  `json:"chat_id"`
		Text   string `json:"text"`
	}{chatID, text})
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.telegram.org/bot"+token+"/sendMessage", bytes.NewReader(body))
	if err != nil {
		return errors.New("cannot construct Telegram Bot API notification")
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		// Transport errors may include the secret in the request URL.
		return errors.New("Telegram Bot API notification outcome is uncertain")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("Telegram Bot API notification returned HTTP %d", response.StatusCode)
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
		return errors.New("Telegram Bot API notification has no matching message receipt")
	}
	return nil
}
