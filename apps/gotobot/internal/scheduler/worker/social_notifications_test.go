package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	deliveryruntime "gotobot/internal/delivery"
	"gotobot/internal/media/download"
	"gotobot/internal/scheduler/tasks"
)

type progressCapture struct {
	recordingNotifier
	progress []string
}

func (n *progressCapture) SendProgress(_ context.Context, _ tasks.Target, message string) error {
	n.progress = append(n.progress, message)
	return nil
}

type imageSend struct {
	mode    string
	path    string
	caption string
}

type imageCaptureNotifier struct {
	recordingNotifier
	sends    []imageSend
	progress []string
	docErr   error
}

func (n *imageCaptureNotifier) SendProgress(_ context.Context, _ tasks.Target, message string) error {
	n.progress = append(n.progress, message)
	return nil
}

func (n *imageCaptureNotifier) SendReplayMedia(_ context.Context, _ tasks.Target, path, caption string, _ bool) error {
	n.sends = append(n.sends, imageSend{mode: "preview", path: filepath.Base(path), caption: caption})
	return nil
}

func (n *imageCaptureNotifier) SendReplayDocument(_ context.Context, _ tasks.Target, path, caption string, _ bool) error {
	n.sends = append(n.sends, imageSend{mode: "document", path: filepath.Base(path), caption: caption})
	return n.docErr
}

func TestInstagramImageDeliveryEmbedsCaptionThenSendsOriginal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "story.jpg")
	if err := os.WriteFile(path, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	notifier := &imageCaptureNotifier{}
	ledger, err := tasks.NewLedger(filepath.Join(t.TempDir(), "ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	events := &eventCapture{}
	w := &Worker{notifier: notifier, ledger: ledger, events: events}
	target := tasks.Target{Kind: tasks.PeerChannel, ID: 1}
	task := tasks.Task{
		ID:     "social-1",
		Kind:   tasks.KindGet,
		UserID: 0,
		Text:   "#示例成员13\n2026-11-22 20:52:57 JST\n\n内容\n\n#ins快拍",
		Source: tasks.RouteSource{Site: "instagram", Account: "demo_singer__", ContentID: "story-1"},
		Target: target,
		Deliveries: []tasks.Delivery{{
			TargetID: "tg-insx", Platform: tasks.PlatformTelegram, Target: target,
			Required: true, Status: tasks.DeliveryPending,
		}},
	}
	caption := task.Text
	if _, _, err := ledger.CreateOrGet(tasks.RecordForTask(task, "test", true)); err != nil {
		t.Fatal(err)
	}
	result := download.Result{Files: []download.FileResult{{Path: path}}}
	_, err = w.deliverResult(context.Background(), &task, result, []string{path}, caption, "下载完成，开始上传", "任务完成", "上传失败")
	if err != nil {
		t.Fatal(err)
	}
	files, attachCaption, err := instagramImageFiles(task, download.Result{Files: []download.FileResult{{Path: path}}}, caption)
	if err != nil || !attachCaption || len(files) != 1 || files[0] != path {
		t.Fatalf("instagram image selection = (%v, %t, %v)", files, attachCaption, err)
	}
	if len(notifier.sends) != 2 {
		t.Fatalf("media sends = %#v, want preview then original document", notifier.sends)
	}
	if notifier.sends[0].mode != "preview" || notifier.sends[0].caption != caption {
		t.Fatalf("preview send = %#v", notifier.sends[0])
	}
	if notifier.sends[1].mode != "document" || notifier.sends[1].caption != "2026-11-22 20:52:57 JST · 原图文件" {
		t.Fatalf("document send = %#v", notifier.sends[1])
	}
	if len(notifier.texts) != 0 || len(notifier.progress) != 0 {
		t.Fatalf("Instagram success emitted standalone status text: texts=%v progress=%v", notifier.texts, notifier.progress)
	}
	if len(events.events) != 0 {
		t.Fatalf("Instagram success emitted operational events: %v", events.events)
	}
}

func TestInstagramImageCaptionDoesNotCaptureVideoTasks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "story.mp4")
	if err := os.WriteFile(path, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	task := tasks.Task{UserID: 0, Source: tasks.RouteSource{Site: "instagram", Account: "creator", ContentID: "story-1"}}
	_, attachCaption, err := instagramImageFiles(task, download.Result{Files: []download.FileResult{{Path: path}}}, "#creator\n20:00:00 JST\n#ins快拍")
	if err != nil {
		t.Fatal(err)
	}
	if attachCaption {
		t.Fatal("video task must keep its existing delivery path")
	}
}

func TestInstagramOriginalFailureAfterPreviewIsUncertain(t *testing.T) {
	path := filepath.Join(t.TempDir(), "story.jpg")
	if err := os.WriteFile(path, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	notifier := &imageCaptureNotifier{docErr: errors.New("Telegram unavailable")}
	w := &Worker{notifier: notifier}
	task := tasks.Task{Target: tasks.Target{Kind: tasks.PeerChannel, ID: 1}}
	err := w.uploadInstagramImages(context.Background(), task, []string{path}, "#person\n20:00:00 JST\n#ins快拍")
	if !deliveryruntime.IsUncertain(err) {
		t.Fatalf("partial image pair error = %v, want uncertain", err)
	}
}

func TestSocialScheduledNotifications(t *testing.T) {
	for _, site := range []string{"instagram", "x"} {
		t.Run(site, func(t *testing.T) {
			n := &progressCapture{}
			w := &Worker{notifier: n}
			task := tasks.Task{Target: tasks.Target{Kind: tasks.PeerChannel, ID: 1}, Source: tasks.RouteSource{Site: site, Account: "test", ContentID: "123"}}
			w.sendProgressToActiveDeliveries(context.Background(), task, "任务开始执行")
			w.maybeWarnLowDisk(context.Background(), task, 13<<30)
			w.sendTextToActiveDeliveries(context.Background(), task, "任务失败: test")
			if len(n.progress) != 0 || len(n.texts) != 1 || n.texts[0] != "任务失败: test" {
				t.Fatalf("scheduled notifications: progress=%v texts=%v", n.progress, n.texts)
			}
		})
	}
	n := &progressCapture{}
	w := &Worker{notifier: n}
	manual := tasks.Task{UserID: 123, Target: tasks.Target{Kind: tasks.PeerUser, ID: 123}}
	w.sendProgressToActiveDeliveries(context.Background(), manual, "任务开始执行")
	w.maybeWarnLowDisk(context.Background(), manual, 13<<30)
	if len(n.progress) != 1 || len(n.texts) != 1 {
		t.Fatalf("manual notifications: progress=%v texts=%v", n.progress, n.texts)
	}
}
