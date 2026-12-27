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
	if !strings.Contains(text, "<code>") && !strings.Contains(text, "<a href=\"") &&
		!strings.Contains(text, "<blockquote") {
		return text, ""
	}
	var out strings.Builder
	i := 0
	for i < len(text) {
		rest := text[i:]
		switch {
		case strings.HasPrefix(rest, "<code>"):
			out.WriteString("<code>")
			i += len("<code>")
		case strings.HasPrefix(rest, "</code>"):
			out.WriteString("</code>")
			i += len("</code>")
		case strings.HasPrefix(rest, "<blockquote expandable>"):
			out.WriteString("<blockquote expandable>")
			i += len("<blockquote expandable>")
		case strings.HasPrefix(rest, "<blockquote>"):
			out.WriteString("<blockquote>")
			i += len("<blockquote>")
		case strings.HasPrefix(rest, "</blockquote>"):
			out.WriteString("</blockquote>")
			i += len("</blockquote>")
		case strings.HasPrefix(rest, `<a href="`):
			const prefix = `<a href="`
			afterPrefix := rest[len(prefix):]
			endQuote := strings.IndexByte(afterPrefix, '"')
			if endQuote >= 0 && strings.HasPrefix(afterPrefix[endQuote:], `">`) {
				rawHref := afterPrefix[:endQuote]
				lowerHref := strings.ToLower(strings.TrimSpace(rawHref))
				if !strings.ContainsAny(rawHref, "<>") &&
					(strings.HasPrefix(lowerHref, "https://") || strings.HasPrefix(lowerHref, "http://")) {
					out.WriteString(`<a href="`)
					out.WriteString(normalizeBotHTMLHrefAmp(rawHref))
					out.WriteString(`">`)
					i += len(prefix) + endQuote + len(`">`)
					continue
				}
			}
			out.WriteString("&lt;")
			i++
		case strings.HasPrefix(rest, "</a>"):
			out.WriteString("</a>")
			i += len("</a>")
		default:
			ch := text[i]
			switch ch {
			case '&':
				out.WriteString("&amp;")
			case '<':
				out.WriteString("&lt;")
			case '>':
				out.WriteString("&gt;")
			default:
				out.WriteByte(ch)
			}
			i++
		}
	}
	return out.String(), "HTML"
}

func escapeBotHTML(value string) string {
	value = strings.ReplaceAll(value, "&", "&amp;")
	value = strings.ReplaceAll(value, "<", "&lt;")
	value = strings.ReplaceAll(value, ">", "&gt;")
	return value
}

func escapeBotHTMLAttr(value string) string {
	return strings.ReplaceAll(escapeBotHTML(value), `"`, "&quot;")
}

// normalizeBotHTMLHrefAmp escapes bare '&' characters in an href attribute
// value without double-escaping existing HTML entities such as &amp; or &quot;.
func normalizeBotHTMLHrefAmp(rawHref string) string {
	if !strings.ContainsRune(rawHref, '&') {
		return rawHref
	}
	var b strings.Builder
	b.Grow(len(rawHref))
	for i := 0; i < len(rawHref); i++ {
		if rawHref[i] != '&' {
			b.WriteByte(rawHref[i])
			continue
		}
		if hasBotHTMLEntityPrefix(rawHref[i:]) {
			b.WriteByte('&')
			continue
		}
		b.WriteString("&amp;")
	}
	return b.String()
}

func hasBotHTMLEntityPrefix(s string) bool {
	for _, ent := range []string{"&amp;", "&lt;", "&gt;", "&quot;", "&apos;"} {
		if strings.HasPrefix(s, ent) {
			return true
		}
	}
	if strings.HasPrefix(s, "&#") {
		if semi := strings.IndexByte(s, ';'); semi > 2 && semi <= 10 {
			body := s[2:semi]
			if strings.HasPrefix(body, "x") || strings.HasPrefix(body, "X") {
				body = body[1:]
				if len(body) > 0 {
					for _, c := range body {
						if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
							return false
						}
					}
					return true
				}
			} else {
				for _, c := range body {
					if c < '0' || c > '9' {
						return false
					}
				}
				return true
			}
		}
	}
	return false
}

// archiveCardChatID resolves a Bot API chat_id for the requesting Telegram
// chat. Only private chats are supported: channel/megagroup sessions belong to
// a user account and cannot receive bot inline keyboards.
func archiveCardChatID(target tasks.Target) (int64, bool) {
	switch {
	case target.Kind == tasks.PeerUser && target.ID > 0 && !target.IsSelf:
		return target.ID, true
	case target.Kind == tasks.PeerChannel && target.ID > 0 && target.Username == "" && target.AccessHash == 0 && !target.IsSelf:
		return -1000000000000 - target.ID, true
	default:
		return 0, false
	}
}

// sendBotArchiveCard sends an HTML completion card with an inline keyboard.
// The URL button opens the OpenList browser entry and the copy_text button
// copies the signed /d/ deep link to the clipboard in one tap.
func sendBotArchiveCard(ctx context.Context, client *http.Client, token string, chatID int64, card ArchiveCard) error {
	if err := ctx.Err(); err != nil {
		return textNotSent{cause: err}
	}
	keyboard := [][]map[string]any{}
	if strings.TrimSpace(card.WebURL) != "" {
		keyboard = append(keyboard, []map[string]any{{"text": "OpenList 网页", "url": card.WebURL}})
	}
	if strings.TrimSpace(card.DirectURL) != "" {
		keyboard = append(keyboard, []map[string]any{{"text": "复制 VLC 直链", "copy_text": map[string]string{"text": card.DirectURL}}})
	}
	payload := struct {
		ChatID      int64          `json:"chat_id"`
		Text        string         `json:"text"`
		ParseMode   string         `json:"parse_mode"`
		ReplyMarkup map[string]any `json:"reply_markup,omitempty"`
	}{ChatID: chatID, Text: card.Text, ParseMode: "HTML"}
	if len(keyboard) > 0 {
		payload.ReplyMarkup = map[string]any{"inline_keyboard": keyboard}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.telegram.org/bot"+token+"/sendMessage", bytes.NewReader(body))
	if err != nil {
		return errors.New("cannot construct Telegram Bot API archive card")
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return errors.New("Telegram Bot API archive card outcome is uncertain")
	}
	defer response.Body.Close()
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
		return errors.New("Telegram Bot API archive card has no matching message receipt")
	}
	return nil
}

// ArchiveCardFromDelivery renders the persisted OpenList receipt into a
// compact HTML card. Multi-file archives show a directory entry and an
// expandable block of per-file signed deep links.
func ArchiveCardFromDelivery(task tasks.Task, delivery tasks.Delivery) ArchiveCard {
	webURL := strings.TrimSpace(delivery.OpenListWebURL)
	if webURL == "" {
		webURL = strings.TrimSpace(delivery.ExternalURL)
	}
	directURL := ""
	if len(delivery.OpenListFiles) == 1 {
		directURL = strings.TrimSpace(delivery.OpenListFiles[0].DirectURL)
	}
	var b, plain strings.Builder
	b.WriteString("归档完成")
	if task.URL != "" {
		// Compact entity link: the long URL lives only in href, the anchor
		// text stays short like the rest of the repository's HTML captions.
		b.WriteString("：<a href=\"" + escapeBotHTMLAttr(task.URL) + "\">原链接</a>")
		plain.WriteString("：")
		plain.WriteString(task.URL)
	}
	b.WriteString("\n")
	plain.WriteString("\n")
	if len(delivery.OpenListFiles) <= 1 {
		if webURL != "" {
			b.WriteString("网页入口：<a href=\"" + escapeBotHTMLAttr(webURL) + "\">OpenList 网页</a>\n")
			plain.WriteString("网页入口：")
			plain.WriteString(webURL)
			plain.WriteString("\n")
		}
		if directURL != "" {
			b.WriteString("VLC 直链：<a href=\"" + escapeBotHTMLAttr(directURL) + "\">VLC 直链</a>")
			plain.WriteString("VLC 直链：")
			plain.WriteString(directURL)
		}
	} else {
		if webURL != "" {
			b.WriteString(fmt.Sprintf("目录入口：<a href=\"%s\">OpenList 网页</a>（共 %d 个文件）\n", escapeBotHTMLAttr(webURL), len(delivery.OpenListFiles)))
			plain.WriteString(fmt.Sprintf("目录入口：%s（共 %d 个文件）\n", webURL, len(delivery.OpenListFiles)))
		}
		b.WriteString("<blockquote expandable>")
		for _, file := range delivery.OpenListFiles {
			if strings.TrimSpace(file.DirectURL) == "" {
				continue
			}
			name := strings.TrimSpace(file.RemotePath)
			if idx := strings.LastIndex(name, "/"); idx >= 0 {
				name = name[idx+1:]
			}
			b.WriteString("<a href=\"" + escapeBotHTMLAttr(file.DirectURL) + "\">" + escapeBotHTML(name) + "</a>\n")
			plain.WriteString(name)
			plain.WriteString("：")
			plain.WriteString(file.DirectURL)
			plain.WriteString("\n")
		}
		b.WriteString("</blockquote>")
	}
	tags := archiveCardTags(plain.String())
	b.WriteString("\n\n")
	b.WriteString(escapeBotHTML(tags))
	plain.WriteString("\n\n")
	plain.WriteString(tags)
	return ArchiveCard{Text: b.String(), PlainText: plain.String(), WebURL: webURL, DirectURL: directURL}
}

// archiveCardTags appends the retrieval tags after a blank line and de-duplicates
// every hashtag already present in the card body, matching the repository-wide
// "#tgbot #..." hashtag style.
func archiveCardTags(body string) string {
	seen := make(map[string]bool)
	var tags []string
	for _, field := range strings.Fields(body) {
		tag := strings.Trim(field, "，。！？、:：;；,.!?()[]{}<>\"'")
		if !strings.HasPrefix(tag, "#") || tag == "#" {
			continue
		}
		key := strings.ToLower(tag)
		if seen[key] {
			continue
		}
		seen[key] = true
		tags = append(tags, tag)
	}
	for _, must := range []string{"#tgbot", "#归档"} {
		key := strings.ToLower(must)
		if !seen[key] {
			seen[key] = true
			tags = append(tags, must)
		}
	}
	return strings.Join(tags, " ")
}
