package telegram

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/gotd/td/tg"

	"gotobot/internal/delivery/notifyfmt"
)

type fakeProgressTransport struct {
	nextID      int
	sends       []string
	edits       []int
	editTexts   []string
	editErr     error
	notModified bool
}

func (f *fakeProgressTransport) editProgressMessage(_ context.Context, msgID int, text string) (bool, error) {
	f.edits = append(f.edits, msgID)
	f.editTexts = append(f.editTexts, text)
	if f.editErr != nil {
		return false, f.editErr
	}
	return f.notModified, nil
}

func (f *fakeProgressTransport) sendProgressMessage(_ context.Context, text string) (int, error) {
	f.nextID++
	f.sends = append(f.sends, text)
	return f.nextID, nil
}

func TestExtractSentMessageIDVariants(t *testing.T) {
	cases := []struct {
		name    string
		updates tg.UpdatesClass
		want    int
	}{
		{"private short sent", &tg.UpdateShortSentMessage{ID: 11}, 11},
		{"private short message", &tg.UpdateShortMessage{ID: 12}, 12},
		{"private short chat message", &tg.UpdateShortChatMessage{ID: 13}, 13},
		{"short wrapper", &tg.UpdateShort{Update: &tg.UpdateNewMessage{Message: &tg.Message{ID: 14}}}, 14},
		{"private updates", &tg.Updates{Updates: []tg.UpdateClass{&tg.UpdateNewMessage{Message: &tg.Message{ID: 21}}}}, 21},
		{"channel updates", &tg.Updates{Updates: []tg.UpdateClass{&tg.UpdateNewChannelMessage{Message: &tg.Message{ID: 22}}}}, 22},
		{"message id fallback", &tg.Updates{Updates: []tg.UpdateClass{&tg.UpdateMessageID{ID: 31}}}, 31},
		{"combined prefers message", &tg.UpdatesCombined{Updates: []tg.UpdateClass{
			&tg.UpdateMessageID{ID: 31}, &tg.UpdateNewChannelMessage{Message: &tg.Message{ID: 32}},
		}}, 32},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := extractSentMessageID(tc.updates); got != tc.want {
				t.Fatalf("extractSentMessageID = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestStreamProgressKeyParsesCodeMarkupAndLegacy(t *testing.T) {
	if got := streamProgressKey("任务编号：<code>1797978579076179336</code>"); got != "1797978579076179336" {
		t.Fatalf("code key = %q", got)
	}
	if got := streamProgressKey("任务编号：task-123"); got != "task-123" {
		t.Fatalf("legacy key = %q", got)
	}
}

func TestIsTerminalProgressTextOnlyOnFinalOutcome(t *testing.T) {
	at := time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC)
	cases := []struct {
		action string
		want   bool
	}{
		{"开始下载", false},
		{"下载完成", false},
		{"开始转发", false},
		{"下载重试（第 1/2 次，5 秒后）：timeout", false},
		{"转发完成", true},
		{"转发失败：oversized replay preview does not support .mp4", true},
		{"转发结果待确认：timeout", true},
		{"下载失败：timeout", true},
		{"任务已取消", true},
	}
	for _, tc := range cases {
		text := notifyfmt.TaskStage("tgbot", "tiktok", tc.action, "1797978579076179336", at)
		if got := isTerminalProgressText(text); got != tc.want {
			t.Fatalf("%q terminal = %t, want %t (text=%q)", tc.action, got, tc.want, text)
		}
	}
}

func TestMergeProgressTextBuildsCumulativeTimeline(t *testing.T) {
	at := time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC)
	stages := []string{
		notifyfmt.TaskStage("tgbot", "www.tiktok.com", "开始下载", "1797978579076179336", at),
		notifyfmt.TaskStage("tgbot", "www.tiktok.com", "下载进度 [##..] 12.3 MB", "1797978579076179336", at.Add(time.Second)),
		notifyfmt.TaskStage("tgbot", "www.tiktok.com", "下载进度 [####] 45.6 MB", "1797978579076179336", at.Add(2*time.Second)),
		notifyfmt.TaskStage("tgbot", "www.tiktok.com", "下载完成", "1797978579076179336", at.Add(3*time.Second)),
		notifyfmt.TaskStage("tgbot", "www.tiktok.com", "下载重试（第 1/2 次，5 秒后）：timeout", "1797978579076179336", at.Add(4*time.Second)),
		notifyfmt.TaskStage("tgbot", "www.tiktok.com", "下载重试（第 2/2 次，10 秒后）：timeout2", "1797978579076179336", at.Add(5*time.Second)),
		notifyfmt.TaskStage("tgbot", "www.tiktok.com", "开始转发", "1797978579076179336", at.Add(6*time.Second)),
		notifyfmt.TaskStage("tgbot", "www.tiktok.com", "转发完成", "1797978579076179336", at.Add(7*time.Second)),
	}
	merged := ""
	for _, stage := range stages {
		merged = mergeProgressText(merged, stage)
	}
	if strings.Count(merged, "任务编号：") != 1 || !strings.Contains(merged, "任务编号：<code>1797978579076179336</code>") {
		t.Fatalf("timeline task ref = %q", merged)
	}
	if !strings.HasPrefix(merged, "#tgbot #TikTok\n") {
		t.Fatalf("timeline header = %q", merged)
	}
	for _, want := range []string{"开始下载", "下载完成", "开始转发", "转发完成"} {
		if !strings.Contains(merged, want) {
			t.Fatalf("timeline missing %q: %q", want, merged)
		}
	}
	if strings.Contains(merged, "12.3 MB") || !strings.Contains(merged, "45.6 MB") {
		t.Fatalf("download progress was not replaced in place: %q", merged)
	}
	if strings.Contains(merged, "timeout2") == false || strings.Contains(merged, "5 秒后") {
		t.Fatalf("retry line was not replaced in place: %q", merged)
	}
	if strings.Index(merged, "开始下载") > strings.Index(merged, "下载完成") ||
		strings.Index(merged, "下载完成") > strings.Index(merged, "开始转发") ||
		strings.Index(merged, "开始转发") > strings.Index(merged, "转发完成") {
		t.Fatalf("timeline order = %q", merged)
	}
}

func TestProgressTimelineReusesSingleMessageAcrossStages(t *testing.T) {
	at := time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC)
	client := &Client{progressEditInterval: time.Second}
	transport := &fakeProgressTransport{}
	send := func(action string, delay time.Duration) {
		t.Helper()
		text := notifyfmt.TaskStage("tgbot", "tiktok", action, "1797978579076179336", at.Add(delay))
		key := streamProgressKey(text)
		if err := client.runProgress(context.Background(), transport, "user:7|"+key, text, at.Add(delay)); err != nil {
			t.Fatal(err)
		}
	}
	send("开始下载", 0)
	send("下载完成", 2*time.Second)
	if len(client.streamMsgs) != 1 {
		t.Fatalf("下载完成 must keep tracking state: %#v", client.streamMsgs)
	}
	send("开始转发", 4*time.Second)
	send("转发完成", 6*time.Second)
	if len(transport.sends) != 1 {
		t.Fatalf("sends = %d, want single initial message", len(transport.sends))
	}
	if len(transport.edits) != 3 {
		t.Fatalf("edits = %d, want 3 in-place edits", len(transport.edits))
	}
	for i, id := range transport.edits {
		if id != 1 {
			t.Fatalf("edit %d message id = %d, want 1", i, id)
		}
	}
	final := transport.editTexts[len(transport.editTexts)-1]
	for _, want := range []string{"开始下载", "下载完成", "开始转发", "转发完成", "任务编号：<code>1797978579076179336</code>"} {
		if !strings.Contains(final, want) {
			t.Fatalf("final edit missing %q: %q", want, final)
		}
	}
	if len(client.streamMsgs) != 0 {
		t.Fatalf("terminal timeline was not cleared: %#v", client.streamMsgs)
	}
}

func TestProgressTimelineThrottleKeepsStagesForTerminalEdit(t *testing.T) {
	at := time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC)
	client := &Client{progressEditInterval: 30 * time.Second}
	transport := &fakeProgressTransport{}
	run := func(action string, delay time.Duration) {
		t.Helper()
		text := notifyfmt.TaskStage("tgbot", "tiktok", action, "task-1", at.Add(delay))
		if err := client.runProgress(context.Background(), transport, "user:7|task-1", text, at.Add(delay)); err != nil {
			t.Fatal(err)
		}
	}
	run("开始下载", 0)
	run("下载完成", time.Second)
	if len(transport.edits) != 0 {
		t.Fatalf("non-terminal throttled edit should be deferred, got %d edits", len(transport.edits))
	}
	run("转发完成", 2*time.Second)
	if len(transport.edits) != 1 || !strings.Contains(transport.editTexts[0], "下载完成") || !strings.Contains(transport.editTexts[0], "转发完成") {
		t.Fatalf("terminal edit lost throttled stage: edits=%v texts=%v", transport.edits, transport.editTexts)
	}
}

func TestMergeProgressTextFoldsRemuxAndUploadProgress(t *testing.T) {
	at := time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC)
	stages := []string{
		notifyfmt.TaskStage("tgbot", "hlsdl-tg", "开始下载（yt-dlp）", "hlsdl-1", at),
		notifyfmt.TaskStage("tgbot", "hlsdl-tg", "下载进度：已写入 120.0 MiB · 4.0 MiB/s", "hlsdl-1", at.Add(time.Second)),
		notifyfmt.TaskStage("tgbot", "hlsdl-tg", "下载进度：已写入 240.0 MiB · 5.0 MiB/s", "hlsdl-1", at.Add(2*time.Second)),
		notifyfmt.TaskStage("tgbot", "hlsdl-tg", "重封装进度：已写入 100.0 MiB", "hlsdl-1", at.Add(3*time.Second)),
		notifyfmt.TaskStage("tgbot", "hlsdl-tg", "重封装进度：已写入 240.0 MiB", "hlsdl-1", at.Add(4*time.Second)),
		notifyfmt.TaskStage("tgbot", "hlsdl-tg", "上传进度：50.0 MiB / 240.0 MiB, 21%, 10 MiB/s, ETA 19s", "hlsdl-1", at.Add(5*time.Second)),
		notifyfmt.TaskStage("tgbot", "hlsdl-tg", "上传进度：120.0 MiB / 240.0 MiB, 50%, 12 MiB/s, ETA 10s", "hlsdl-1", at.Add(6*time.Second)),
	}
	merged := ""
	for _, s := range stages {
		merged = mergeProgressText(merged, s)
	}
	if strings.Contains(merged, "120.0 MiB · 4.0 MiB/s") || !strings.Contains(merged, "240.0 MiB · 5.0 MiB/s") {
		t.Fatalf("download progress not folded: %q", merged)
	}
	if strings.Contains(merged, "重封装进度：已写入 100.0 MiB") || !strings.Contains(merged, "重封装进度：已写入 240.0 MiB") {
		t.Fatalf("remux progress not folded: %q", merged)
	}
	if strings.Contains(merged, "21%") || !strings.Contains(merged, "50%") {
		t.Fatalf("upload progress not folded: %q", merged)
	}
	if strings.Index(merged, "下载进度") > strings.Index(merged, "重封装进度") ||
		strings.Index(merged, "重封装进度") > strings.Index(merged, "上传进度") {
		t.Fatalf("unexpected stage order: %q", merged)
	}
}

func TestProgressTimelineFailureReasonsAndEditFallback(t *testing.T) {
	at := time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC)
	client := &Client{progressEditInterval: time.Second}
	transport := &fakeProgressTransport{}
	start := notifyfmt.TaskStage("tgbot", "tiktok", "开始下载", "task-fail", at)
	if err := client.runProgress(context.Background(), transport, "user:7|task-fail", start, at); err != nil {
		t.Fatal(err)
	}
	failure := notifyfmt.TaskStage("tgbot", "tiktok", "转发失败：oversized replay preview does not support .mp4", "task-fail", at.Add(2*time.Second))
	if err := client.runProgress(context.Background(), transport, "user:7|task-fail", failure, at.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if len(transport.edits) != 1 || !strings.Contains(transport.editTexts[0], "转发失败：oversized replay preview does not support .mp4") {
		t.Fatalf("failure timeline = %v", transport.editTexts)
	}
	if len(client.streamMsgs) != 0 {
		t.Fatal("terminal failure must clear tracked state")
	}

	// When the edit fails (for example the message was deleted), the client must
	// send a fresh message and keep tracking the new message ID.
	transport2 := &fakeProgressTransport{editErr: errors.New("message not found")}
	client2 := &Client{progressEditInterval: time.Second}
	first := notifyfmt.TaskStage("tgbot", "tiktok", "开始下载", "task-edit", at)
	if err := client2.runProgress(context.Background(), transport2, "user:8|task-edit", first, at); err != nil {
		t.Fatal(err)
	}
	second := notifyfmt.TaskStage("tgbot", "tiktok", "开始转发", "task-edit", at.Add(2*time.Second))
	if err := client2.runProgress(context.Background(), transport2, "user:8|task-edit", second, at.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if len(transport2.sends) != 2 || len(transport2.edits) != 1 {
		t.Fatalf("edit failure fallback sends=%d edits=%d", len(transport2.sends), len(transport2.edits))
	}
	state := client2.streamMsgs["user:8|task-edit"]
	if state.msgID != 2 {
		t.Fatalf("fallback message id = %d, want 2", state.msgID)
	}
}

func TestStyledCodeMarkupProducesCopyableEntity(t *testing.T) {
	plain, entities := buildStyledContent("任务编号：<code>1797978579076179336</code>")
	if plain != "任务编号：1797978579076179336" {
		t.Fatalf("plain = %q", plain)
	}
	if len(entities) != 1 {
		t.Fatalf("entities = %#v", entities)
	}
	code, ok := entities[0].(*tg.MessageEntityCode)
	if !ok {
		t.Fatalf("entity type = %T", entities[0])
	}
	if code.Offset != len([]rune("任务编号：")) || code.Length != len("1797978579076179336") {
		t.Fatalf("code entity offset=%d length=%d", code.Offset, code.Length)
	}
}
