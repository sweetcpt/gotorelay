package telegram

import (
	"context"
	"errors"

	"gotobot/internal/scheduler/tasks"
)

var ErrSenderNotReady = errors.New("telegram sender is not ready")

type Notifier interface {
	SendText(ctx context.Context, target tasks.Target, text string) error
	SendProgress(ctx context.Context, target tasks.Target, text string) error
	SendStandardMedia(ctx context.Context, target tasks.Target, path string, protectContent bool) error
	SendDocument(ctx context.Context, target tasks.Target, path string, protectContent bool) error
	SendReplayMedia(ctx context.Context, target tasks.Target, path, caption string, protectContent bool) error
	SendMediaGroup(ctx context.Context, target tasks.Target, paths []string, protectContent bool) error
	SendExternalURL(ctx context.Context, target tasks.Target, url string, protectContent bool) error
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
