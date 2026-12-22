package worker

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gotobot/internal/media/download"
	"gotobot/internal/scheduler/tasks"
)

type xImageCapture struct {
	recordingNotifier
	order        []string
	albumPaths   []string
	albumCaption string
}

func (n *xImageCapture) SendMediaGroupWithCaption(_ context.Context, _ tasks.Target, paths []string, caption string, _ bool) error {
	n.order = append(n.order, "album")
	n.albumPaths = append([]string(nil), paths...)
	n.albumCaption = caption
	return nil
}

func (n *xImageCapture) SendReplayDocument(_ context.Context, _ tasks.Target, path, caption string, _ bool) error {
	n.order = append(n.order, "file:"+filepath.Base(path))
	n.replayDocs = append(n.replayDocs, replayDocumentCall{path: filepath.Base(path), caption: caption})
	return nil
}

func (n *xImageCapture) SendReplayMedia(_ context.Context, _ tasks.Target, path, caption string, _ bool) error {
	n.order = append(n.order, "photo:"+filepath.Base(path))
	n.replayMedia = append(n.replayMedia, replayMediaCall{path: filepath.Base(path), caption: caption})
	return nil
}

func TestXPostCaptionIsOnPhotoAlbumAndOriginalsFollowAsDocuments(t *testing.T) {
	first := filepath.Join(t.TempDir(), "tweet_1.jpg")
	second := filepath.Join(t.TempDir(), "tweet_2.png")
	for _, path := range []string{first, second} {
		if err := os.WriteFile(path, []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	caption := "#示例成员13\n2026-11-23 19:32:37 JST\n\nリリースイベント大阪ありがとうございました!!\nhttps://t.co/one https://t.co/two\n\n#X"
	notifier := &xImageCapture{}
	w := &Worker{notifier: notifier}
	task := tasks.Task{
		ID: "x-task-123", Source: tasks.RouteSource{Site: "x", Account: "stable-account", ContentID: "post-456"},
		Target:     tasks.Target{Kind: tasks.PeerChannel, ID: 10},
		Deliveries: []tasks.Delivery{{Target: tasks.Target{Kind: tasks.PeerChannel, ID: 10}, Platform: tasks.PlatformTelegram, Status: tasks.DeliveryPending}},
	}
	_, err := w.deliverResult(context.Background(), &task, download.Result{
		Files: []download.FileResult{{Path: first}, {Path: second}},
	}, []string{first, second}, caption, "开始转发", "转发完成", "转发失败")
	if err != nil {
		t.Fatal(err)
	}
	if notifier.albumCaption != caption || !reflect.DeepEqual(notifier.albumPaths, []string{first, second}) {
		t.Fatalf("album caption/paths = (%q, %v)", notifier.albumCaption, notifier.albumPaths)
	}
	if len(notifier.texts) != 0 {
		t.Fatalf("post text was sent separately: %v", notifier.texts)
	}
	if len(notifier.replayMedia) != 0 {
		t.Fatalf("preview photos were split into separate messages: %v", notifier.replayMedia)
	}
	if !reflect.DeepEqual(notifier.order, []string{"album", "file:stable-account-x-20261123_193237-01.jpg", "file:stable-account-x-20261123_193237-02.png"}) {
		t.Fatalf("send order = %v", notifier.order)
	}
	if len(notifier.replayDocs) != 2 || !strings.Contains(notifier.replayDocs[0].caption, "原图文件") || !strings.Contains(notifier.replayDocs[1].caption, "原图文件") {
		t.Fatalf("original files were not sent in document mode: %#v", notifier.replayDocs)
	}
}

func TestBuildSocialUploadFilenameRewritesNoneAndNumericNames(t *testing.T) {
	xTask := tasks.Task{
		Source: tasks.RouteSource{Site: "x", Account: "suzuki_hitomi_"},
		Deliveries: []tasks.Delivery{
			{SourceDisplayName: "鈴木瞳美"},
		},
	}
	xName := buildSocialUploadFilename(xTask, "#鈴木瞳美\n2026-12-23 03:40:00 JST\n\n#X", "/tmp/None_None_1.jpg", 0)
	if xName != "鈴木瞳美-x-20261223_034000-01.jpg" {
		t.Fatalf("xName = %q, want 鈴木瞳美-x-20261223_034000-01.jpg", xName)
	}

	igTask := tasks.Task{
		Source: tasks.RouteSource{Site: "instagram", Account: "suzuki_hitomi__"},
		Deliveries: []tasks.Delivery{
			{SourceDisplayName: "鈴木瞳美"},
		},
	}
	igName := buildSocialUploadFilename(igTask, "#鈴木瞳美\n2026-12-23 03:41:00 JST\n\n#ins快拍", "/tmp/4056344601656223279.jpg", 0)
	if igName != "鈴木瞳美-ig-story-20261223_034100-01.jpg" {
		t.Fatalf("igName = %q, want 鈴木瞳美-ig-story-20261223_034100-01.jpg", igName)
	}

	fallbackTask := tasks.Task{
		Source: tasks.RouteSource{Site: "x", Account: "None"},
	}
	fbName := buildSocialUploadFilename(fallbackTask, "", "/tmp/None_None_2.jpg", 1)
	if strings.Contains(strings.ToLower(fbName), "none") || !strings.HasPrefix(fbName, "media-x-") || !strings.HasSuffix(fbName, "-02.jpg") {
		t.Fatalf("fallbackName = %q", fbName)
	}
}

func TestXImageSelectionDoesNotCaptureOtherSources(t *testing.T) {
	path := filepath.Join(t.TempDir(), "image.jpg")
	if err := os.WriteFile(path, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	result := download.Result{Files: []download.FileResult{{Path: path}}}
	for _, site := range []string{"instagram", "melink"} {
		task := tasks.Task{UserID: 0, Source: tasks.RouteSource{Site: site, Account: "account", ContentID: "item"}}
		_, attached, err := xImageFiles(task, result, "caption")
		if err != nil || attached {
			t.Fatalf("site %s unexpectedly selected X image path: attached=%t err=%v", site, attached, err)
		}
	}
}
