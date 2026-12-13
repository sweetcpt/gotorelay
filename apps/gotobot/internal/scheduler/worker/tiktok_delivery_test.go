package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	deliveryruntime "gotobot/internal/delivery"
	"gotobot/internal/media/download"
	"gotobot/internal/scheduler/tasks"
)

type mockTikTokUploader struct {
	calls       int
	failNext    bool
	uncertain   bool
	lastRequest deliveryruntime.Request
}

func TestTikTokBilibiliTemplateUsesCaptionAndSource(t *testing.T) {
	const sourceURL = "https://www.tiktok.com/@creator/video/123"
	task := tasks.Task{ProducerID: "collector", Text: "原视频文案\n\n" + sourceURL}
	delivery := tasks.Delivery{SourceDisplayName: "作者", SourceURL: sourceURL}
	if got := renderDeliveryTemplate("【{person}】{text}", task, delivery); got != "【作者】原视频文案" {
		t.Fatalf("rendered title = %q", got)
	}
	if got := renderDeliveryTemplate("{text}\n源视频: {source_url}", task, delivery); got != "原视频文案\n源视频: "+sourceURL {
		t.Fatalf("rendered description = %q", got)
	}
}

func (m *mockTikTokUploader) Upload(_ context.Context, req deliveryruntime.Request) (deliveryruntime.Result, error) {
	m.calls++
	m.lastRequest = req
	if m.uncertain {
		return deliveryruntime.Result{}, deliveryruntime.NewUncertainError("remote publish uncertain")
	}
	if m.failNext {
		m.failNext = false
		return deliveryruntime.Result{}, errors.New("temporary bili error")
	}
	return deliveryruntime.Result{
		ExternalID:        "BV1ab411c7xy",
		ExternalURL:       "https://www.bilibili.com/video/BV1ab411c7xy",
		RemoteState:       "0",
		ReceiptVerifiedAt: time.Now().UTC(),
		CollectionStatus:  "ADDED",
	}, nil
}

func TestTikTokMultiTargetDeliveryPartialRetryAndUncertainSafety(t *testing.T) {
	dir := t.TempDir()
	mediaFile := filepath.Join(dir, "tiktok.mp4")
	if err := os.WriteFile(mediaFile, []byte("video-bytes"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	ledger, err := tasks.NewLedger(filepath.Join(dir, "ledger.json"))
	if err != nil {
		t.Fatalf("NewLedger: %v", err)
	}
	tg := &recordingNotifier{}
	bili := &mockTikTokUploader{failNext: true}
	reg := deliveryruntime.NewRegistry()
	reg.Register(tasks.PlatformBilibili, bili)

	w := &Worker{
		notifier:       tg,
		recent:         &workerRecentStore{},
		maxUploadBytes: 1024 * 1024,
		uploaders:      reg,
		ledger:         ledger,
	}
	task := tasks.Task{
		ID:          "tiktok-multi-1",
		Kind:        tasks.KindForward,
		Source:      tasks.RouteSource{Site: "tiktok", Account: "demo_creator_1", ContentID: "777"},
		URL:         "https://www.tiktok.com/@demo_creator_1/video/777",
		Text:        "New TikTok dance #idol",
		ExternalKey: "tiktok:demo_creator_1:777",
		Status:      tasks.StatusPending,
		CreatedAt:   time.Now().UTC(),
		UpdatedAt:   time.Now().UTC(),
		Deliveries: []tasks.Delivery{
			{TargetID: "tg:main", Platform: tasks.PlatformTelegram, Target: tasks.Target{Kind: tasks.PeerChannel, ID: -1001}, Required: true, Status: tasks.DeliveryPending},
			{TargetID: "bili:main", Platform: tasks.PlatformBilibili, AccountID: "bili-main", Required: true, Status: tasks.DeliveryPending, TitleTemplate: "【示例成员13】{text}", Tags: []string{"示例成员13", "TikTok"}, SeasonID: "9000011"},
		},
	}
	if _, _, err := ledger.CreateOrGet(tasks.RecordForTask(task, "test", true)); err != nil {
		t.Fatalf("CreateOrGet: %v", err)
	}

	result := download.Result{Files: []download.FileResult{{Path: mediaFile, Size: 2048}}}

	// First run: Telegram succeeds, Bilibili fails.
	if _, err := w.deliverResult(context.Background(), &task, result, []string{mediaFile}, "New TikTok dance", "", "", ""); err == nil {
		t.Fatal("expected partial delivery failure on first run")
	}
	if task.Deliveries[0].Status != tasks.DeliveryDone || task.Deliveries[1].Status != tasks.DeliveryFailed {
		t.Fatalf("unexpected delivery statuses after partial failure: %s, %s", task.Deliveries[0].Status, task.Deliveries[1].Status)
	}
	tgCallsAfterFirst := len(tg.texts) + tg.standardMedia + tg.mediaGroups + tg.documents

	// Second run (after retry scheduler resets failed delivery to pending):
	// only Bilibili retries; Telegram must NOT be duplicated.
	task.Deliveries[1].Status = tasks.DeliveryPending
	if _, err := w.deliverResult(context.Background(), &task, result, []string{mediaFile}, "New TikTok dance", "", "", ""); err != nil {
		t.Fatalf("second deliverResult: %v", err)
	}
	tgCallsAfterSecond := len(tg.texts) + tg.standardMedia + tg.mediaGroups + tg.documents
	if tgCallsAfterSecond != tgCallsAfterFirst {
		t.Fatalf("Telegram duplicated! calls %d -> %d", tgCallsAfterFirst, tgCallsAfterSecond)
	}
	if task.Deliveries[1].Status != tasks.DeliveryDone || task.Deliveries[1].ExternalID != "BV1ab411c7xy" || task.Deliveries[1].CollectionStatus != "ADDED" {
		t.Fatalf("unexpected Bilibili delivery after retry: %#v", task.Deliveries[1])
	}
	wantTags := []string{"示例成员13", "TikTok", "idol"}
	if req := bili.lastRequest; req.Title != "【示例成员13】New TikTok dance" ||
		req.Description != "New TikTok dance #idol\n\n源视频: "+task.URL ||
		req.SourceURL != task.URL || req.Partition != 20 || !slices.Equal(req.Tags, wantTags) {
		t.Fatalf("unexpected TikTok publication format: %#v", req)
	}
	if bili.lastRequest.SeasonID != "9000011" {
		t.Fatalf("expected SeasonID=9000011 passed to uploader, got %q", bili.lastRequest.SeasonID)
	}

	// Uncertain outcome must NOT be retried automatically.
	biliUncertain := &mockTikTokUploader{uncertain: true}
	reg2 := deliveryruntime.NewRegistry()
	reg2.Register(tasks.PlatformBilibili, biliUncertain)
	w2 := &Worker{notifier: tg, recent: &workerRecentStore{}, maxUploadBytes: 1024 * 1024, uploaders: reg2, ledger: ledger}
	task2 := tasks.Task{
		ID:          "tiktok-uncertain-1",
		Kind:        tasks.KindForward,
		Source:      tasks.RouteSource{Site: "tiktok", Account: "demo_creator_1", ContentID: "778"},
		URL:         "https://www.tiktok.com/@demo_creator_1/video/778",
		ExternalKey: "tiktok:demo_creator_1:778",
		Status:      tasks.StatusPending,
		CreatedAt:   time.Now().UTC(),
		UpdatedAt:   time.Now().UTC(),
		Deliveries:  []tasks.Delivery{{TargetID: "bili:main", Platform: tasks.PlatformBilibili, AccountID: "bili-main", Required: true, Status: tasks.DeliveryPending}},
	}
	if _, _, err := ledger.CreateOrGet(tasks.RecordForTask(task2, "test", true)); err != nil {
		t.Fatalf("CreateOrGet task2: %v", err)
	}
	_, _ = w2.deliverResult(context.Background(), &task2, result, []string{mediaFile}, "caption", "", "", "")
	if task2.Deliveries[0].Status != tasks.DeliveryUncertain {
		t.Fatalf("expected DeliveryUncertain, got %s", task2.Deliveries[0].Status)
	}
	// Re-running must not invoke uploader again for DeliveryUncertain.
	_, _ = w2.deliverResult(context.Background(), &task2, result, []string{mediaFile}, "caption", "", "", "")
	if biliUncertain.calls != 1 {
		t.Fatalf("uncertain delivery was retried automatically! calls=%d", biliUncertain.calls)
	}
}

func TestTikTokBilibiliCollectorCaption(t *testing.T) {
	const sourceURL = "https://www.tiktok.com/@creator/video/123"
	for _, tc := range []struct {
		name, caption, title string
	}{
		{"hashtags only", "#アイドル #TikTok", "【测试】#アイドル #TikTok"},
		{"empty", "", "【测试】视频更新_123"},
		{"long", strings.Repeat("あ", 90), string([]rune("【测试】" + strings.Repeat("あ", 90))[:74]) + "..."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := sourceURL
			if tc.caption != "" {
				text = tc.caption + "\n\n" + sourceURL
			}
			task := tasks.Task{
				ProducerID: "collector",
				Source:     tasks.RouteSource{Site: "tiktok", Account: "creator", ContentID: "123"},
				Text:       text,
			}
			req := deliveryruntime.Request{}
			configureTikTokBilibili(&req, task, tasks.Delivery{
				SourceDisplayName: "测试",
				Description:       "{text}\n\n源视频: {source_url}",
				Tags:              []string{"TikTok"},
			})
			if req.Title != tc.title || req.Description != strings.TrimSpace(tc.caption+"\n\n源视频: "+sourceURL) ||
				req.SourceURL != sourceURL || req.Partition != 20 || req.BilibiliLine != "tx" || req.BilibiliSubmit != "web" {
				t.Fatalf("unexpected TikTok publication format: %#v", req)
			}
			if tc.name == "hashtags only" && !slices.Equal(req.Tags, []string{"TikTok", "アイドル"}) {
				t.Fatalf("unexpected tags: %v", req.Tags)
			}
		})
	}
}

func TestWorkerDeliverResultPropagatesBilibiliTemplateFields(t *testing.T) {
	dir := t.TempDir()
	mediaFile := filepath.Join(dir, "clip.mp4")
	if err := os.WriteFile(mediaFile, []byte("video-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	ledger, err := tasks.NewLedger(filepath.Join(dir, "ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	bili := &mockTikTokUploader{}
	reg := deliveryruntime.NewRegistry()
	reg.Register(tasks.PlatformBilibili, bili)
	w := &Worker{
		notifier:       &recordingNotifier{},
		recent:         &workerRecentStore{},
		maxUploadBytes: 1024 * 1024,
		uploaders:      reg,
		ledger:         ledger,
	}
	task := tasks.Task{
		ID:     "bili-template-1",
		Kind:   tasks.KindGet,
		URL:    "https://x.com/creator/status/1",
		Source: tasks.RouteSource{Site: "x", Account: "creator", ContentID: "1"},
		Status: tasks.StatusPending,
		Deliveries: []tasks.Delivery{{
			TargetID:          "bilibili:bili-main",
			Platform:          tasks.PlatformBilibili,
			AccountID:         "bili-main",
			Required:          true,
			Status:            tasks.DeliveryPending,
			Partition:         20,
			Copyright:         2,
			BilibiliDTime:     14400,
			BilibiliLine:      "bda2",
			BilibiliSubmit:    "app",
			BilibiliDynamic:   "动态测试",
			BilibiliNoReprint: true,
		}},
	}
	if _, _, err := ledger.CreateOrGet(tasks.RecordForTask(task, "test", true)); err != nil {
		t.Fatal(err)
	}
	if _, err := w.deliverResult(context.Background(), &task, download.Result{Files: []download.FileResult{{Path: mediaFile, Size: 11}}}, []string{mediaFile}, "caption", "", "", ""); err != nil {
		t.Fatalf("deliverResult: %v", err)
	}
	req := bili.lastRequest
	if req.Partition != 20 || req.Copyright != 2 || req.DelaySeconds != 14400 ||
		req.BilibiliLine != "bda2" || req.BilibiliSubmit != "app" || req.Dynamic != "动态测试" || !req.NoReprint {
		t.Fatalf("worker dropped Bilibili template fields: %#v", req)
	}
}
