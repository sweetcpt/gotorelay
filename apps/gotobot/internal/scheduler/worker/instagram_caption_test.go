package worker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gotobot/internal/media/download"
	"gotobot/internal/scheduler/tasks"
)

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
	want := "#天野香乃愛 #tgbot #ins快拍\n2026-12-22 19:22:55 JST\n\nhttps://www.instagram.com/stories/429ch_/4057695133066684939/"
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
	if !strings.HasPrefix(got, "#429ch_ #tgbot #ins快拍\n") || !strings.Contains(got, "2026-12-22 19:22:55 JST") {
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
	want := "#bob #tgbot #INS\n2024-06-12 18:00:34 JST\n\n正文第一行\n第二行\n\nhttps://www.instagram.com/p/C8HB6wJS5YB/"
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
	if !replayCaptionFits(got) {
		t.Fatalf("caption exceeds Telegram limit: utf16=%d", len([]rune(got)))
	}
	if !strings.Contains(got, "#人物名 #tgbot #INS") || !strings.Contains(got, "https://www.instagram.com/p/C8HB6wJS5YB/") {
		t.Fatalf("truncated caption lost key fields: %q", got)
	}
}

func TestBuildDirectMediaCaptionSkipsNumericPlaceholder(t *testing.T) {
	task := tasks.Task{ID: "plain", Kind: tasks.KindGet, UserID: 42, URL: "https://example.test/item", Source: tasks.RouteSource{Site: "tiktok"}}
	got := buildDirectMediaCaption(task, filepath.Join(t.TempDir(), "01.jpg"))
	if strings.Contains(got, "\n01\n") || strings.Contains(got, "\n01") {
		t.Fatalf("numeric placeholder leaked: %q", got)
	}
	if !strings.Contains(got, "https://example.test/item") {
		t.Fatalf("source url missing: %q", got)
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
	for _, want := range []string{"#館原るい #tgbot #ins快拍", "2026-12-22 19:22:55 JST", "原图打包 共 6 张", "https://www.instagram.com/stories/rui_tachihara/"} {
		if !strings.Contains(archiveCaption, want) {
			t.Fatalf("archive caption missing %q: %q", want, archiveCaption)
		}
	}
	if strings.Contains(archiveCaption, "\n01") {
		t.Fatalf("archive caption leaked placeholder: %q", archiveCaption)
	}
	if !replayCaptionFits(archiveCaption) {
		t.Fatalf("archive caption too long")
	}
}
