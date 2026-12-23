package telegram

import (
	"context"
	"errors"

	"gotobot/internal/scheduler/tasks"
)

var ErrSenderNotReady = errors.New("telegram sender is not ready")

// ArchiveCard is the completion card for a manual /get gd or /get gd-only
// task. Text is HTML-formatted for the Bot API; WebURL is the OpenList browser
// entry; DirectURL is the signed /d/ deep link used by the copy_text button
// (empty when the archive contains multiple files).
type ArchiveCard struct {
	Text      string // HTML-formatted for the Bot API
	PlainText string // fallback when inline keyboards are unavailable
	WebURL    string
	DirectURL string
}

type Notifier interface {
	SendText(ctx context.Context, target tasks.Target, text string) error
	SendProgress(ctx context.Context, target tasks.Target, text string) error
	SendStandardMedia(ctx context.Context, target tasks.Target, path string, protectContent bool) error
	SendDocument(ctx context.Context, target tasks.Target, path string, protectContent bool) error
	SendReplayMedia(ctx context.Context, target tasks.Target, path, caption string, protectContent bool) error
	SendMediaGroup(ctx context.Context, target tasks.Target, paths []string, protectContent bool) error
	SendExternalURL(ctx context.Context, target tasks.Target, url string, protectContent bool) error
}

// ArchiveCardSender is an optional capability implemented by senders that can
// render an HTML completion card with an inline keyboard. It is separate from
// Notifier so existing notifier implementations keep their contract.
type ArchiveCardSender interface {
	SendArchiveCard(ctx context.Context, target tasks.Target, card ArchiveCard) error
}

type noopNotifier struct{}

func NewNoopNotifier() Notifier {
	return &noopNotifier{}
}

func (n *noopNotifier) SendText(context.Context, tasks.Target, string) error {
	return nil
}

func (n *noopNotifier) SendProgress(context.Context, tasks.Target, string) error {
	return nil
}

func (n *noopNotifier) SendStandardMedia(context.Context, tasks.Target, string, bool) error {
	return nil
}

func (n *noopNotifier) SendDocument(context.Context, tasks.Target, string, bool) error {
	return nil
}

func (n *noopNotifier) SendReplayMedia(context.Context, tasks.Target, string, string, bool) error {
	return nil
}

func (n *noopNotifier) SendMediaGroup(context.Context, tasks.Target, []string, bool) error {
	return nil
}

func (n *noopNotifier) SendExternalURL(context.Context, tasks.Target, string, bool) error {
	return nil
}

func (n *noopNotifier) SendArchiveCard(context.Context, tasks.Target, ArchiveCard) error {
	return nil
}
