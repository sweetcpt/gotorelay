package worker

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gotobot/internal/scheduler/tasks"
)

type privateStatusCapture struct {
	recordingNotifier
	progress []string
	targets  []tasks.Target
}

func (n *privateStatusCapture) SendProgress(_ context.Context, target tasks.Target, message string) error {
	n.progress = append(n.progress, message)
	n.targets = append(n.targets, target)
	return nil
}

func TestTaskEventMessageUsesTgbotTagAndCopyableTaskRef(t *testing.T) {
	task := tasks.Task{
		ID:     "1797978579076179336",
		UserID: 42,
		URL:    "https://www.tiktok.com/@demo/video/123",
	}
	message := taskEventMessage(task, "下载完成")
	for _, want := range []string{"#tgbot #TikTok", "任务编号：<code>1797978579076179336</code>", "下载完成"} {
		if !strings.Contains(message, want) {
			t.Fatalf("task event message missing %q: %q", want, message)
		}
	}
	if strings.Contains(message, "TG下载bot") {
		t.Fatalf("legacy tag leaked into message: %q", message)
	}
}

func TestPrivateTaskReceivesStreamingStageTimeline(t *testing.T) {
	capture := &privateStatusCapture{}
	events := &eventCapture{}
	w := &Worker{notifier: capture, events: events}
	task := tasks.Task{
		ID:     "1797978579076179336",
		UserID: 42,
		Target: tasks.Target{Kind: tasks.PeerUser, ID: 42},
		URL:    "https://www.tiktok.com/@demo/video/123",
	}
	w.dispatchTaskEvent(context.Background(), "download.start", task, "下载开始")
	w.dispatchTaskEvent(context.Background(), "download.complete", task, "下载完成")
	w.dispatchTaskEvent(context.Background(), "delivery.started", task, "开始交付到 telegram")
	w.dispatchTaskEvent(context.Background(), "delivery.telegram.failed", task, "Telegram 交付失败：oversized replay preview does not support .mp4")
	if len(capture.progress) != 4 || len(events.events) != 4 {
		t.Fatalf("private progress=%d events=%d", len(capture.progress), len(events.events))
	}
	for i, message := range capture.progress {
		if capture.targets[i] != task.Target {
			t.Fatalf("progress target[%d] = %#v, want %#v", i, capture.targets[i], task.Target)
		}
		if !strings.Contains(message, "任务编号：<code>1797978579076179336</code>") {
			t.Fatalf("progress[%d] missing task ref: %q", i, message)
		}
		if !strings.HasPrefix(message, "#tgbot #TikTok\n") {
			t.Fatalf("progress[%d] header = %q", i, message)
		}
	}
	failure := capture.progress[3]
	if !strings.Contains(failure, "转发失败") || !strings.Contains(failure, "oversized replay preview does not support .mp4") {
		t.Fatalf("private failure update lacks concise reason: %q", failure)
	}
}

func TestChannelTaskDoesNotReceivePrivateStatusCopy(t *testing.T) {
	capture := &privateStatusCapture{}
	w := &Worker{notifier: capture, events: &eventCapture{}}
	task := tasks.Task{
		ID:     "channel-task",
		Target: tasks.Target{Kind: tasks.PeerChannel, ID: 10},
		URL:    "https://www.tiktok.com/@demo/video/123",
	}
	w.dispatchTaskEvent(context.Background(), "download.start", task, "下载开始")
	if len(capture.progress) != 0 {
		t.Fatalf("channel task received private status copy: %v", capture.progress)
	}
}

func TestDirectMediaCaptionOrdersTgbotTagAndDropsPlaceholderNames(t *testing.T) {
	task := tasks.Task{
		ID:     "manual-1",
		UserID: 42,
		URL:    "https://www.tiktok.com/@demo/video/123",
	}
	caption := buildDirectMediaCaption(task, filepath.Join(t.TempDir(), "source.mp4"))
	want := "#TikTok · <a href=\"" + task.URL + "\">原链接</a>\n\n#tgbot #tiktok视频"
	if caption != want {
		t.Fatalf("caption = %q, want %q", caption, want)
	}
	if strings.Contains(strings.ToLower(caption), "source") {
		t.Fatalf("placeholder source leaked into caption: %q", caption)
	}
	if got := buildDirectMediaCaption(task, filepath.Join(t.TempDir(), "None_None_1.mp4")); got != want {
		t.Fatalf("none placeholder caption = %q, want %q", got, want)
	}
	withPerson := task
	withPerson.Deliveries = []tasks.Delivery{{SourceDisplayName: "作者"}}
	personCaption := buildDirectMediaCaption(withPerson, filepath.Join(t.TempDir(), "clip.mp4"))
	for _, part := range []string{
		`#作者 #TikTok · <a href="` + task.URL + `">原链接</a>`,
		"<blockquote expandable>clip</blockquote>",
		"\n\n#tgbot #tiktok视频",
	} {
		if !strings.Contains(personCaption, part) {
			t.Fatalf("person caption missing %q: %q", part, personCaption)
		}
	}
}

func TestUploadFilenameNormalizesPlatformAndAvoidsDuplicatePrefix(t *testing.T) {
	task := tasks.Task{
		ID:        "manual-1",
		UserID:    42,
		URL:       "https://www.tiktok.com/@demo/video/123",
		CreatedAt: time.Date(2026, 12, 23, 5, 0, 0, 0, time.UTC),
	}
	name := buildSocialUploadFilename(task, "", filepath.Join(t.TempDir(), "source.mp4"), 0)
	if strings.Contains(name, "tiktok.com-tiktok.com") || !strings.HasPrefix(name, "tgbot-tiktok-") || !strings.HasSuffix(name, "-01.mp4") {
		t.Fatalf("manual filename = %q, want tgbot-tiktok-...-01.mp4", name)
	}
	generic := tasks.Task{
		Source:    tasks.RouteSource{Site: "tiktok.com"},
		CreatedAt: time.Date(2026, 12, 23, 5, 0, 0, 0, time.UTC),
	}
	genericName := buildSocialUploadFilename(generic, "", filepath.Join(t.TempDir(), "clip.mp4"), 0)
	if strings.Contains(genericName, "tiktok-tiktok") || !strings.HasPrefix(genericName, "media-tiktok-") {
		t.Fatalf("generic filename = %q, want media-tiktok-...", genericName)
	}
}
