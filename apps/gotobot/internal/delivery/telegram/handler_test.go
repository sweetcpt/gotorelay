package telegram

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gotobot/internal/config"
	"gotobot/internal/scheduler/queue"
	"gotobot/internal/scheduler/tasks"
	"gotobot/internal/security"
	"gotobot/internal/store/state"
)

type memoryRecentStore struct{ items []tasks.Task }

func (s *memoryRecentStore) Upsert(task tasks.Task) error {
	s.items = append(s.items, task)
	return nil
}

func (s *memoryRecentStore) List() []tasks.Task { return append([]tasks.Task(nil), s.items...) }

type memorySubmitter struct {
	record         tasks.Record
	existing       bool
	existingRecord *tasks.Record
}

func (s *memorySubmitter) Submit(_ context.Context, record tasks.Record) (tasks.Record, bool, error) {
	s.record = record
	if s.existing && s.existingRecord != nil {
		return *s.existingRecord, true, nil
	}
	return record, s.existing, nil
}

type handlerPlanner struct{ target tasks.Target }

func (p handlerPlanner) Plan(task tasks.Task) (tasks.Task, error) {
	task.Deliveries = []tasks.Delivery{{TargetID: "routed", DisplayName: "Routed", Target: p.target, Required: true, Status: tasks.DeliveryPending}}
	return task, nil
}

func TestEnqueueGetDoesNotQueueNormalizedDuplicate(t *testing.T) {
	ledger, err := tasks.NewLedger(filepath.Join(t.TempDir(), "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	q := queue.New(2)
	h := &Handler{queue: q, recent: &memoryRecentStore{}, ledger: ledger}
	target := tasks.Target{Kind: tasks.PeerChannel, ID: 8}

	message, err := h.enqueueGet(context.Background(), target, 3, "https://EXAMPLE.com/video#one")
	if err != nil || !strings.Contains(message, "⏳") || !strings.Contains(message, "任务编号：<code>") || !strings.Contains(message, "入队") {
		t.Fatalf("first enqueue = %q, %v", message, err)
	}
	first := <-q.Pop()
	if first.URL != "https://EXAMPLE.com/video#one" {
		t.Fatalf("queued URL changed: %q", first.URL)
	}

	message, err = h.enqueueGet(context.Background(), target, 3, "https://example.com/video")
	if err != nil || message != "⏳ 任务正在排队中，未重复入队" {
		t.Fatalf("duplicate enqueue = %q, %v", message, err)
	}
	select {
	case duplicate := <-q.Pop():
		t.Fatalf("duplicate queued: %#v", duplicate)
	case <-time.After(20 * time.Millisecond):
	}
}

func TestEnqueueGetSubmitterDoesNotClaimExistingTaskWasQueued(t *testing.T) {
	recent := &memoryRecentStore{}
	submitter := &memorySubmitter{existing: true}
	h := &Handler{recent: recent}
	h.SetSubmitter(submitter)

	message, err := h.enqueueGet(context.Background(), tasks.Target{Kind: tasks.PeerChannel, ID: 8}, 3, "https://example.com/video")
	if err != nil {
		t.Fatal(err)
	}
	if message != "⏳ 任务正在排队中，未重复入队" {
		t.Fatalf("existing submitter response = %q", message)
	}
	if len(recent.items) != 0 {
		t.Fatalf("existing task was written to recent store: %#v", recent.items)
	}
}

func TestEnqueueTagSubmitterDoesNotClaimExistingTaskWasQueued(t *testing.T) {
	recent := &memoryRecentStore{}
	submitter := &memorySubmitter{existing: true}
	runtimeCfg, err := state.NewRuntimeConfigStore(filepath.Join(t.TempDir(), "runtime.json"), config.Config{MaxTagCount: 10, DefaultTagCount: 2})
	if err != nil {
		t.Fatal(err)
	}
	h := &Handler{recent: recent, runtimeCfg: runtimeCfg}
	h.SetSubmitter(submitter)

	message, err := h.enqueueTag(context.Background(), tasks.Target{Kind: tasks.PeerChannel, ID: 8}, 3, []string{"instagram", "creator"})
	if err != nil {
		t.Fatal(err)
	}
	if message != "⏳ tag 任务正在排队中，未重复入队（上限 2）" {
		t.Fatalf("existing tag submitter response = %q", message)
	}
	if len(recent.items) != 0 {
		t.Fatalf("existing tag task was written to recent store: %#v", recent.items)
	}
}

func TestEnqueueTagLegacyLedgerDoesNotClaimExistingTaskWasQueued(t *testing.T) {
	ledger, err := tasks.NewLedger(filepath.Join(t.TempDir(), "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	runtimeCfg, err := state.NewRuntimeConfigStore(filepath.Join(t.TempDir(), "runtime.json"), config.Config{MaxTagCount: 10, DefaultTagCount: 2})
	if err != nil {
		t.Fatal(err)
	}
	recent := &memoryRecentStore{}
	h := &Handler{queue: queue.New(2), recent: recent, ledger: ledger, runtimeCfg: runtimeCfg}
	target := tasks.Target{Kind: tasks.PeerChannel, ID: 8}

	if message, err := h.enqueueTag(context.Background(), target, 3, []string{"instagram", "creator"}); err != nil || !strings.Contains(message, "任务编号：<code>") || !strings.Contains(message, "上限 2") {
		t.Fatalf("first tag enqueue = %q, %v", message, err)
	}
	<-h.queue.Pop()
	message, err := h.enqueueTag(context.Background(), target, 3, []string{"instagram", "creator"})
	if err != nil {
		t.Fatal(err)
	}
	if message != "⏳ tag 任务正在排队中，未重复入队（上限 2）" {
		t.Fatalf("existing tag ledger response = %q", message)
	}
	if len(recent.items) != 1 {
		t.Fatalf("existing tag task changed recent store: %#v", recent.items)
	}
}

func TestEnqueueGetFreezesPlannerSnapshot(t *testing.T) {
	ledger, err := tasks.NewLedger(filepath.Join(t.TempDir(), "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	q := queue.New(1)
	h := &Handler{queue: q, recent: &memoryRecentStore{}, ledger: ledger}
	h.SetPlanner(handlerPlanner{target: tasks.Target{Kind: tasks.PeerChannel, ID: 55, Title: "Routed"}})

	if _, err := h.enqueueGet(context.Background(), tasks.Target{Kind: tasks.PeerChannel, ID: 8}, 3, "https://example.test/video"); err != nil {
		t.Fatal(err)
	}
	queued := <-q.Pop()
	if len(queued.Deliveries) != 1 || queued.Deliveries[0].TargetID != "routed" {
		t.Fatalf("queued deliveries = %#v", queued.Deliveries)
	}
	record, found := ledger.Get(queued.ID)
	if !found || len(record.Deliveries) != 1 || record.Deliveries[0].TargetID != "routed" {
		t.Fatalf("ledger record = %#v", record)
	}
}

func TestTelegramInstagramPublicOptIn(t *testing.T) {
	whitelist, err := state.NewWhitelistStore(filepath.Join(t.TempDir(), "whitelist.json"), []int64{3})
	if err != nil {
		t.Fatal(err)
	}
	q := queue.New(10)
	h := &Handler{queue: q, recent: &memoryRecentStore{}, auth: security.New(whitelist)}
	const link = "https://www.instagram.com/p/FIXTURE/?igsh=tracking"
	const story = "https://www.instagram.com/stories/user/123/?igsh=tracking"
	for _, tc := range []struct {
		text           string
		user           int64
		accept, public bool
		wantURL        string
	}{
		{link, 3, true, true, "https://www.instagram.com/p/FIXTURE/"},
		{"/get " + link, 3, true, true, "https://www.instagram.com/p/FIXTURE/"},
		{"/get public " + link, 3, true, true, "https://www.instagram.com/p/FIXTURE/"},
		{story, 3, true, true, "https://www.instagram.com/stories/user/123/"},
		{"/get public " + story, 3, true, true, "https://www.instagram.com/stories/user/123/"},
		{"/get public " + link, 4, false, false, ""},
		{"/get public https://www.instagram.com/user/", 3, false, false, ""},
	} {
		msg, err := h.HandleMessage(context.Background(), IncomingMessage{Text: tc.text, Chat: tasks.Target{Kind: tasks.PeerUser, ID: 3}, From: tasks.Target{Kind: tasks.PeerUser, ID: tc.user}})
		if err != nil || strings.Contains(msg, "任务编号：<code>") != tc.accept {
			t.Fatalf("%q: %q %v", tc.text, msg, err)
		}
		select {
		case item := <-q.Pop():
			if !tc.accept || item.TelegramPublicInstagram != tc.public {
				t.Fatalf("%q: incorrect routing", tc.text)
			}
			if tc.wantURL != "" && item.URL != tc.wantURL {
				t.Fatalf("unexpected outbound URL: got %s, want %s", item.URL, tc.wantURL)
			}
		default:
			if tc.accept {
				t.Fatal("missing queued item")
			}
		}
	}
}

func TestEnqueueGetAllowsRedownloadAfterTaskDone(t *testing.T) {
	ledger, err := tasks.NewLedger(filepath.Join(t.TempDir(), "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	q := queue.New(2)
	h := &Handler{queue: q, recent: &memoryRecentStore{}, ledger: ledger}
	target := tasks.Target{Kind: tasks.PeerChannel, ID: 8}

	msg, err := h.enqueueGet(context.Background(), target, 3, "https://www.tiktok.com/@demo/video/123456")
	if err != nil || !strings.Contains(msg, "任务编号：<code>") {
		t.Fatalf("first enqueue = %q, %v", msg, err)
	}
	first := <-q.Pop()
	if _, err := ledger.Update(first.ID, func(rec *tasks.Record) {
		rec.Status = tasks.StatusDone
		rec.Task.Status = tasks.StatusDone
		rec.Queue.State = tasks.QueueCompleted
		for i := range rec.Deliveries {
			rec.Deliveries[i].Status = tasks.DeliverySuccess
			rec.Deliveries[i].ExternalID = "msg-1"
		}
	}); err != nil {
		t.Fatal(err)
	}

	msg, err = h.enqueueGet(context.Background(), target, 3, "https://www.tiktok.com/@demo/video/123456")
	if err != nil || !strings.Contains(msg, "任务编号：<code>") {
		t.Fatalf("redownload after done = %q, %v", msg, err)
	}
	second := <-q.Pop()
	if second.ID == first.ID {
		t.Fatalf("expected new task ID on redownload, got %q", second.ID)
	}
}

func TestNextTaskIDNanoStrictlyIncreasing(t *testing.T) {
	prev := nextTaskIDNano()
	for i := 0; i < 64; i++ {
		curr := nextTaskIDNano()
		if curr <= prev {
			t.Fatalf("expected strictly increasing task IDs: prev=%d curr=%d (iter=%d)", prev, curr, i)
		}
		prev = curr
	}
}

func TestEnqueueGetReportsExistingTaskRealStatus(t *testing.T) {
	cases := []struct {
		name   string
		record tasks.Record
		want   string
	}{
		{
			name:   "pending",
			record: tasks.Record{Status: tasks.StatusPending},
			want:   "⏳ 任务正在排队中，未重复入队",
		},
		{
			name:   "downloading",
			record: tasks.Record{Status: tasks.StatusDownloading},
			want:   "⬇️ 任务正在下载中，未重复入队",
		},
		{
			name: "downloaded_waiting_upload_with_pending_delivery",
			record: tasks.Record{
				Status:     tasks.StatusDone,
				Artifacts:  []tasks.ArtifactRef{{Path: "/tmp/video.mp4", State: tasks.ArtifactReady}},
				Deliveries: []tasks.Delivery{{Status: tasks.DeliveryPending}},
			},
			want: "📦 任务已下载完成，等待上传，未重复入队",
		},
		{
			name: "downloaded_waiting_upload_from_downloading",
			record: tasks.Record{
				Status:     tasks.StatusDownloading,
				Artifacts:  []tasks.ArtifactRef{{Path: "/tmp/video.mp4", State: tasks.ArtifactReady}},
				Deliveries: []tasks.Delivery{{Status: tasks.DeliveryPending}},
			},
			want: "📦 任务已下载完成，等待上传，未重复入队",
		},
		{
			name: "downloading_with_bare_artifact_paths",
			record: tasks.Record{
				Status:        tasks.StatusDownloading,
				ArtifactPaths: []string{"/tmp/video.mp4"},
				Deliveries:    []tasks.Delivery{{Status: tasks.DeliveryPending}},
			},
			want: "⬇️ 任务正在下载中，未重复入队",
		},
		{
			name: "downloading_with_creating_artifact",
			record: tasks.Record{
				Status:     tasks.StatusDownloading,
				Artifacts:  []tasks.ArtifactRef{{Path: "/tmp/video.mp4", State: tasks.ArtifactCreating}},
				Deliveries: []tasks.Delivery{{Status: tasks.DeliveryPending}},
			},
			want: "⬇️ 任务正在下载中，未重复入队",
		},
		{
			name: "pending_with_verifying_artifact",
			record: tasks.Record{
				Status:     tasks.StatusPending,
				Artifacts:  []tasks.ArtifactRef{{Path: "/tmp/video.mp4", State: tasks.ArtifactVerifying}},
				Deliveries: []tasks.Delivery{{Status: tasks.DeliveryPending}},
			},
			want: "⏳ 任务正在排队中，未重复入队",
		},
		{
			name:   "uploading_status",
			record: tasks.Record{Status: tasks.StatusUploading},
			want:   "📤 任务正在上传中，未重复入队",
		},
		{
			name: "uploading_delivery",
			record: tasks.Record{
				Status:     tasks.StatusPending,
				Deliveries: []tasks.Delivery{{Status: tasks.DeliveryUploading}},
			},
			want: "📤 任务正在上传中，未重复入队",
		},
		{
			name: "uploading_overrides_done_and_pending",
			record: tasks.Record{
				Status: tasks.StatusDone,
				Deliveries: []tasks.Delivery{
					{Status: tasks.DeliveryUploading},
					{Status: tasks.DeliveryPending},
				},
			},
			want: "📤 任务正在上传中，未重复入队",
		},
		{
			name: "uncertain_delivery",
			record: tasks.Record{
				Status:     tasks.StatusUploading,
				Deliveries: []tasks.Delivery{{Status: tasks.DeliveryUncertain}},
			},
			want: "⚠️ 任务投递结果待确认，未重复入队",
		},
		{
			name: "uncertain_overrides_done_and_failed",
			record: tasks.Record{
				Status: tasks.StatusDone,
				Deliveries: []tasks.Delivery{
					{Status: tasks.DeliveryUncertain},
					{Status: tasks.DeliveryFailed},
				},
			},
			want: "⚠️ 任务投递结果待确认，未重复入队",
		},
		{
			name: "failed_partial_success",
			record: tasks.Record{
				Status: tasks.StatusFailed,
				Deliveries: []tasks.Delivery{
					{Status: tasks.DeliverySuccess},
					{Status: tasks.DeliveryFailed},
				},
			},
			want: "⚠️ 任务部分目标已成功、部分失败，未重复入队",
		},
		{
			name:   "failed",
			record: tasks.Record{Status: tasks.StatusFailed},
			want:   "❌ 任务已失败，未重复入队",
		},
		{
			name:   "canceled",
			record: tasks.Record{Status: tasks.StatusCanceled},
			want:   "🚫 任务已取消，未重复入队",
		},
		{
			name: "canceled_with_partial_success",
			record: tasks.Record{
				Status:     tasks.StatusCanceled,
				Deliveries: []tasks.Delivery{{Status: tasks.DeliverySuccess}},
			},
			want: "⚠️ 任务已取消（部分目标已成功），未重复入队",
		},
		{
			name:   "done",
			record: tasks.Record{Status: tasks.StatusDone},
			want:   "✅ 任务已完成，未重复入队",
		},
		{
			name: "done_with_partial_success_and_failed",
			record: tasks.Record{
				Status: tasks.StatusDone,
				Deliveries: []tasks.Delivery{
					{Status: tasks.DeliverySuccess},
					{Status: tasks.DeliveryFailed},
				},
			},
			want: "⚠️ 任务部分目标已成功、部分失败，未重复入队",
		},
		{
			name: "done_with_failed_delivery",
			record: tasks.Record{
				Status:     tasks.StatusDone,
				Deliveries: []tasks.Delivery{{Status: tasks.DeliveryFailed}},
			},
			want: "❌ 任务已失败，未重复入队",
		},
		{
			name: "cleanup_pending_with_pending_delivery_no_ready_artifact",
			record: tasks.Record{
				Status:        tasks.StatusCleanupPending,
				ArtifactPaths: []string{"/tmp/video.mp4"},
				Deliveries:    []tasks.Delivery{{Status: tasks.DeliveryPending}},
			},
			want: "⏳ 任务还有待投递目标，未重复入队",
		},
		{
			name: "cleaned_with_failed_delivery",
			record: tasks.Record{
				Status:     tasks.StatusCleaned,
				Deliveries: []tasks.Delivery{{Status: tasks.DeliveryFailed}},
			},
			want: "❌ 任务已失败，未重复入队",
		},
		{
			name:   "cleanup_pending",
			record: tasks.Record{Status: tasks.StatusCleanupPending},
			want:   "✅ 任务已完成，未重复入队",
		},
		{
			name:   "cleaned",
			record: tasks.Record{Status: tasks.StatusCleaned},
			want:   "✅ 任务已完成，未重复入队",
		},
		{
			name:   "unknown_fallback",
			record: tasks.Record{},
			want:   "ℹ️ 任务已存在，未重复入队",
		},
	}

	target := tasks.Target{Kind: tasks.PeerChannel, ID: 8}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := tc.record
			submitter := &memorySubmitter{existing: true, existingRecord: &rec}
			h := &Handler{recent: &memoryRecentStore{}}
			h.SetSubmitter(submitter)

			got, err := h.enqueueGet(context.Background(), target, 3, "https://example.com/video")
			if err != nil {
				t.Fatalf("enqueueGet error = %v", err)
			}
			if got != tc.want {
				t.Fatalf("enqueueGet = %q, want %q", got, tc.want)
			}
		})
	}
}
