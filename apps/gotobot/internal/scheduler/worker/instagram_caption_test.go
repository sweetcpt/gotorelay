package worker

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"gotobot/internal/media/download"
	"gotobot/internal/scheduler/tasks"
)

var captionTagPattern = regexp.MustCompile(`<[^>]+>`)

func plainCaptionLen(s string) int {
	return len(utf16.Encode([]rune(captionTagPattern.ReplaceAllString(s, ""))))
}

type insCaptionNotifier struct {
	recordingNotifier
	groupCaptions []string
}

func (n *insCaptionNotifier) SendMediaGroupWithCaption(_ context.Context, _ tasks.Target, _ []string, caption string, _ bool) error {
	n.mediaGroups++
	n.groupCaptions = append(n.groupCaptions, caption)
	return nil
}

func manualInstagramTask(rawURL string, display string) tasks.Task {
	var deliveries []tasks.Delivery
	if display != "" {
		deliveries = []tasks.Delivery{{SourceDisplayName: display}}
	}
	return tasks.Task{
		ID: "task-ins", Kind: tasks.KindGet, UserID: 42,
		URL: rawURL, TelegramPublicInstagram: true,
		Source:     tasks.RouteSource{Site: "instagram.com"},
		Deliveries: deliveries,
		CreatedAt:  time.Date(2026, 12, 23, 0, 6, 4, 0, time.UTC),
	}
}

func TestFormatInstagramDeliveryTextStoryWithBoundPerson(t *testing.T) {
	task := manualInstagramTask("https://www.instagram.com/stories/429ch_/4057695133066684939/", "天野香乃愛")
	meta := &download.InstagramMetadata{
		URL:  "https://www.instagram.com/stories/429ch_/4057695133066684939/",
		Kind: "story_item", Username: "429ch_", IsStory: true, TakenAt: 1797934975, TimeSource: "snowflake",
	}
	got := formatInstagramDeliveryText(task, meta)
	want := "#天野香乃愛 #INS · <a href=\"https://www.instagram.com/stories/429ch_/4057695133066684939/\">原链接</a>\n" +
		"2026-12-22 19:22:55 JST\n\n#tgbot #ins快拍"
	if got != want {
		t.Fatalf("caption = %q, want %q", got, want)
	}
	if strings.Contains(got, "\n01") {
		t.Fatalf("placeholder leaked: %q", got)
	}
}

func TestFormatInstagramDeliveryTextFallsBackToAccountName(t *testing.T) {
	task := manualInstagramTask("https://www.instagram.com/stories/429ch_/4057695133066684939/", "")
	meta := &download.InstagramMetadata{
		URL:      "https://www.instagram.com/stories/429ch_/4057695133066684939/",
		Username: "429ch_", IsStory: true, TakenAt: 1797934975,
	}
	got := formatInstagramDeliveryText(task, meta)
	if !strings.HasPrefix(got, "#429ch_ #INS · <a href=\"https://www.instagram.com/stories/429ch_/4057695133066684939/\">原链接</a>\n") || !strings.Contains(got, "2026-12-22 19:22:55 JST") {
		t.Fatalf("caption = %q", got)
	}
}

func TestFormatInstagramDeliveryTextPostIncludesBodyAndLink(t *testing.T) {
	task := manualInstagramTask("https://www.instagram.com/p/C8HB6wJS5YB/", "")
	meta := &download.InstagramMetadata{
		URL: "https://www.instagram.com/p/C8HB6wJS5YB/", Username: "bob",
		Caption: "正文第一行\n第二行", TakenAt: 1718182834,
	}
	got := formatInstagramDeliveryText(task, meta)
	want := "#bob #INS · <a href=\"https://www.instagram.com/p/C8HB6wJS5YB/\">原链接</a>\n" +
		"2024-06-12 18:00:34 JST\n\n<blockquote expandable>正文第一行\n第二行</blockquote>\n\n#tgbot #ins帖子"
	if got != want {
		t.Fatalf("caption = %q, want %q", got, want)
	}
}

func TestFormatInstagramDeliveryTextTruncatesLongCaption(t *testing.T) {
	task := manualInstagramTask("https://www.instagram.com/p/C8HB6wJS5YB/", "人物名")
	meta := &download.InstagramMetadata{
		URL: "https://www.instagram.com/p/C8HB6wJS5YB/", Username: "bob",
		Caption: strings.Repeat("长配文", 400), TakenAt: 1718182834,
	}
	got := formatInstagramDeliveryText(task, meta)
	if plainCaptionLen(got) > replayCaptionUTF16Limit {
		t.Fatalf("caption exceeds Telegram limit: plain=%d", plainCaptionLen(got))
	}
	if !strings.Contains(got, "#人物名 #INS") || !strings.Contains(got, "https://www.instagram.com/p/C8HB6wJS5YB/") {
		t.Fatalf("truncated caption lost key fields: %q", got)
	}
}

func TestBuildDirectMediaCaptionSkipsNumericPlaceholder(t *testing.T) {
	task := tasks.Task{ID: "plain", Kind: tasks.KindGet, UserID: 42, URL: "https://example.test/item", Source: tasks.RouteSource{Site: "tiktok"}}
	got := buildDirectMediaCaption(task, filepath.Join(t.TempDir(), "01.jpg"))
	if strings.Contains(got, "<blockquote") {
		t.Fatalf("numeric placeholder leaked: %q", got)
	}
	if !strings.Contains(got, `<a href="https://example.test/item">原链接</a>`) {
		t.Fatalf("source compact link missing: %q", got)
	}
	if !strings.HasSuffix(got, "\n\n#tgbot #tiktok视频") {
		t.Fatalf("bottom #tgbot tag missing: %q", got)
	}
}

func TestManualInstagramMultiImageAndArchiveCaptions(t *testing.T) {
	dir := t.TempDir()
	var paths []string
	for i := 0; i < 6; i++ {
		p := filepath.Join(dir, "0"+string(rune('1'+i))+".jpg")
		if err := os.WriteFile(p, []byte("img"), 0o600); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
	}
	task := manualInstagramTask("https://www.instagram.com/stories/rui_tachihara/", "館原るい")
	meta := &download.InstagramMetadata{
		URL: "https://www.instagram.com/stories/rui_tachihara/", Username: "rui_tachihara",
		IsStory: true, TakenAt: 1797934975,
	}
	task.Text = formatInstagramDeliveryText(task, meta)
	notifier := &insCaptionNotifier{}
	worker := &Worker{notifier: notifier}
	if err := worker.processAndUpload(context.Background(), task, dir, false); err != nil {
		t.Fatalf("processAndUpload failed: %v", err)
	}
	if len(notifier.groupCaptions) != 1 || notifier.groupCaptions[0] != task.Text {
		t.Fatalf("media group captions = %+v", notifier.groupCaptions)
	}
	if len(notifier.replayDocs) != 1 {
		t.Fatalf("archive docs = %+v", notifier.replayDocs)
	}
	archiveCaption := notifier.replayDocs[0].caption
	for _, want := range []string{"#館原るい #INS", "ins快拍", "2026-12-22 19:22:55 JST", "原图打包 共 6 张", "https://www.instagram.com/stories/rui_tachihara/"} {
		if !strings.Contains(archiveCaption, want) {
			t.Fatalf("archive caption missing %q: %q", want, archiveCaption)
		}
	}
	if strings.Contains(archiveCaption, "\n01") {
		t.Fatalf("archive caption leaked placeholder: %q", archiveCaption)
	}
	if plainCaptionLen(archiveCaption) > replayCaptionUTF16Limit {
		t.Fatalf("archive caption too long")
	}
}

func TestManualInstagramMixedMediaAlbumHasNoSeparateText(t *testing.T) {
	dir := t.TempDir()
	mediaDir := filepath.Join(dir, "media")
	if err := os.Mkdir(mediaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	img := filepath.Join(mediaDir, "01.jpg")
	vid := filepath.Join(mediaDir, "02.mp4")
	for _, p := range []string{img, vid} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	task := manualInstagramTask("https://www.instagram.com/stories/rui_tachihara/", "館原るい")
	meta := &download.InstagramMetadata{
		URL: "https://www.instagram.com/stories/rui_tachihara/", Username: "rui_tachihara",
		IsStory: true, TakenAt: 1797934975,
	}
	task.Text = formatInstagramDeliveryText(task, meta)
	target := tasks.Target{Kind: tasks.PeerChannel, ID: 1}
	task.Target = target
	task.Deliveries = []tasks.Delivery{{
		TargetID: "tg-ins", Platform: tasks.PlatformTelegram, Target: target,
		Required: true, Status: tasks.DeliveryPending,
	}}
	ledger, err := tasks.NewLedger(filepath.Join(dir, "ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := ledger.CreateOrGet(tasks.RecordForTask(task, "test", true)); err != nil {
		t.Fatal(err)
	}
	notifier := &insCaptionNotifier{}
	w := &Worker{notifier: notifier, ledger: ledger}
	res := download.Result{Files: []download.FileResult{{Path: mediaDir}}}
	if _, err := w.deliverResult(context.Background(), &task, res, []string{mediaDir}, task.Text, "", "", ""); err != nil {
		t.Fatalf("deliverResult: %v", err)
	}
	if len(notifier.texts) != 0 {
		t.Fatalf("standalone text sent alongside album: %v", notifier.texts)
	}
	if len(notifier.groupCaptions) != 1 || notifier.groupCaptions[0] != task.Text {
		t.Fatalf("album captions = %v, want one copy of caption", notifier.groupCaptions)
	}
}
