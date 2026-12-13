package ops

import (
	"context"

	"gotobot/internal/scheduler/tasks"
	"gotobot/internal/delivery/telegram"
)

type xPipelineNotifier struct {
	mediaCalls int
	captions   []string
	err        error
}

func (*xPipelineNotifier) SendText(context.Context, tasks.Target, string) error     { return nil }
func (*xPipelineNotifier) SendProgress(context.Context, tasks.Target, string) error { return nil }
func (n *xPipelineNotifier) SendStandardMedia(context.Context, tasks.Target, string, bool) error {
	n.mediaCalls++
	return n.err
}
func (n *xPipelineNotifier) SendDocument(context.Context, tasks.Target, string, bool) error {
	n.mediaCalls++
	return n.err
}
func (n *xPipelineNotifier) SendReplayMedia(_ context.Context, _ tasks.Target, _, caption string, _ bool) error {
	n.mediaCalls++
	n.captions = append(n.captions, caption)
	return n.err
}
func (n *xPipelineNotifier) SendReplayDocument(context.Context, tasks.Target, string, string, bool) error {
	n.mediaCalls++
	return n.err
}
func (n *xPipelineNotifier) SendMediaGroup(_ context.Context, _ tasks.Target, _ []string, _ bool) error {
	n.mediaCalls++
	return n.err
}
func (n *xPipelineNotifier) SendMediaGroupWithCaption(_ context.Context, _ tasks.Target, _ []string, caption string, _ bool) error {
	n.mediaCalls++
	n.captions = append(n.captions, caption)
	return n.err
}
func (n *xPipelineNotifier) SendExternalURL(context.Context, tasks.Target, string, bool) error {
	n.mediaCalls++
	return n.err
}

type xPipelineRecent struct{}

func (xPipelineRecent) Upsert(tasks.Task) error { return nil }

var _ telegram.Notifier = (*xPipelineNotifier)(nil)
