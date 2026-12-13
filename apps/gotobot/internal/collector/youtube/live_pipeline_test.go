package youtube

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gotobot/internal/collector"
	"gotobot/internal/scheduler/queue"
	"gotobot/internal/scheduler/taskqueue"
	"gotobot/internal/scheduler/tasks"
	"gotobot/internal/delivery/telegram"
	"gotobot/internal/scheduler/worker"
)

type pipelineLiveProbe struct {
	entry            *LiveEntry
	currentFromFirst bool
	blockCall        int
	started          chan struct{}
	release          chan struct{}
	callStarted      chan int
	mu               sync.Mutex
	calls            int
	active           int
	maxActive        int
}

func (p *pipelineLiveProbe) CurrentLive(context.Context, string) (*LiveEntry, error) {
	p.mu.Lock()
	p.calls++
	call := p.calls
	p.active++
	if p.active > p.maxActive {
		p.maxActive = p.active
	}
	block := call == p.blockCall
	p.mu.Unlock()
	if p.callStarted != nil {
		p.callStarted <- call
	}
	defer func() {
		p.mu.Lock()
		p.active--
		p.mu.Unlock()
	}()
	if block {
		p.started <- struct{}{}
		<-p.release
	}
	if call == 1 && !p.currentFromFirst {
		return nil, nil
	}
	return p.entry, nil
}

type singleTargetPlanner struct{ target tasks.Target }

func (p singleTargetPlanner) Plan(task tasks.Task) (tasks.Task, error) {
	task.Target = p.target
	task.Deliveries = []tasks.Delivery{{
		TargetID: "telegram:legacy-youtube-fixture", Platform: tasks.PlatformTelegram,
		Target: p.target, Required: true, Status: tasks.DeliveryPending,
	}}
	return task, nil
}

type livePipelineNotifier struct {
	targets []tasks.Target
	texts   []string
	err     error
}

func (n *livePipelineNotifier) SendText(_ context.Context, target tasks.Target, text string) error {
	n.targets = append(n.targets, target)
	n.texts = append(n.texts, text)
	return n.err
}
func (*livePipelineNotifier) SendProgress(context.Context, tasks.Target, string) error { return nil }
func (*livePipelineNotifier) SendStandardMedia(context.Context, tasks.Target, string, bool) error {
	return nil
}
func (*livePipelineNotifier) SendDocument(context.Context, tasks.Target, string, bool) error {
	return nil
}
func (*livePipelineNotifier) SendReplayMedia(context.Context, tasks.Target, string, string, bool) error {
	return nil
}
func (*livePipelineNotifier) SendMediaGroup(context.Context, tasks.Target, []string, bool) error {
	return nil
}
func (*livePipelineNotifier) SendExternalURL(context.Context, tasks.Target, string, bool) error {
	return nil
}

type livePipelineRecent struct{}

func (livePipelineRecent) Upsert(tasks.Task) error { return nil }

func TestLiveNotificationFlowsThroughRuntimeArchivePlannerWorkerAndReceipt(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want tasks.DeliveryStatus
	}{
		{name: "accepted receipt", want: tasks.DeliveryDone},
		{name: "lost receipt is uncertain", err: errors.New("telegram acknowledgment lost"), want: tasks.DeliveryUncertain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rss := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`<feed xmlns="http://www.w3.org/2005/Atom"/>`))
			}))
			defer rss.Close()
			probe := &pipelineLiveProbe{entry: &LiveEntry{ID: "live-video-1", URL: "https://www.youtube.com/watch?v=live-video-1", Title: "Current program"}, callStarted: make(chan int, 8)}
			collector, err := NewCollector(Config{
				AccountID: "UCabcdefghijklmnopqrstuv", TargetURL: "https://www.youtube.com/channel/UCabcdefghijklmnopqrstuv",
				RSSURLTemplate: rss.URL + "/feeds?channel_id=%s", HTTPClient: rss.Client(), LiveEnabled: true, LiveProbe: probe,
			})
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			state, err := collectors.NewStateStore(filepath.Join(dir, "collector-state.json"))
			if err != nil {
				t.Fatal(err)
			}
			ledger, err := tasks.NewLedger(filepath.Join(dir, "task-ledger.json"))
			if err != nil {
				t.Fatal(err)
			}
			backend := taskqueue.NewLocalBackend(8, 1)
			dispatcher := taskqueue.NewDispatcher(ledger, backend, time.Hour)
			target := tasks.Target{Kind: tasks.PeerChannel, ID: -100777}
			planner := singleTargetPlanner{target: target}
			submitter := collectors.NewPostSubmitter(planner, dispatcher)
			archive, err := collectors.NewArchiveStore(collectors.ArchiveConfig{
				Path: filepath.Join(dir, "collector-archive.json"), MediaRoot: filepath.Join(dir, "media"),
			})
			if err != nil {
				t.Fatal(err)
			}
			handler := collectors.NewArchivePostHandler(archive, nil, submitter, collectors.ArchiveHandlerConfig{MediaRoot: filepath.Join(dir, "media")})
			runtime := collectors.NewRuntime(state, collectors.RetryPolicy{}, time.Now, collectors.RuntimeSchedule{Collector: collector})
			runtime.SetHandler(handler)
			const sourceKey = "youtube:ucabcdefghijklmnopqrstuv"
			if report := runtime.RunOneBySource(context.Background(), sourceKey); report.Error != nil || report.Baseline != 0 {
				t.Fatalf("initial no-live scan failed: %#v (%v)", report, report.Error)
			}
			if call := <-probe.callStarted; call != 1 {
				t.Fatalf("initial probe call = %d, want 1", call)
			}
			// Reopen the persisted cursor and Runtime, then launch overlapping
			// scheduled/manual scans. The per-source lock must serialize probes.
			state, err = collectors.NewStateStore(filepath.Join(dir, "collector-state.json"))
			if err != nil {
				t.Fatal(err)
			}
			probe.blockCall = 2
			probe.started = make(chan struct{}, 1)
			probe.release = make(chan struct{})
			collector, err = NewCollector(Config{
				AccountID: "UCabcdefghijklmnopqrstuv", TargetURL: "https://www.youtube.com/channel/UCabcdefghijklmnopqrstuv",
				RSSURLTemplate: rss.URL + "/feeds?channel_id=%s", HTTPClient: rss.Client(), LiveEnabled: true, LiveProbe: probe,
			})
			if err != nil {
				t.Fatal(err)
			}
			runtime = collectors.NewRuntime(state, collectors.RetryPolicy{}, time.Now, collectors.RuntimeSchedule{Collector: collector})
			runtime.SetHandler(handler)
			firstDone := make(chan collectors.RunReport, 1)
			go func() { firstDone <- runtime.RunOneBySource(context.Background(), sourceKey) }()
			<-probe.started
			if call := <-probe.callStarted; call != 2 {
				t.Fatalf("first post-restart probe call = %d, want 2", call)
			}
			secondDone := make(chan collectors.RunReport, 1)
			go func() { secondDone <- runtime.RunOneBySource(context.Background(), sourceKey) }()
			select {
			case call := <-probe.callStarted:
				if call == 3 {
					t.Fatal("concurrent source scans entered the live probe at the same time")
				}
			case <-time.After(30 * time.Millisecond):
			}
			close(probe.release)
			firstReport, secondReport := <-firstDone, <-secondDone
			if firstReport.Error != nil || firstReport.Handled != 1 || secondReport.Error != nil || secondReport.Handled != 0 {
				t.Fatalf("concurrent restarted scans = %#v / %#v", firstReport, secondReport)
			}
			probe.mu.Lock()
			maxActive := probe.maxActive
			probe.mu.Unlock()
			if maxActive != 1 {
				t.Fatalf("maximum concurrent live probes = %d, want source-serialized 1", maxActive)
			}
			records := ledger.Records()
			if len(records) != 1 {
				t.Fatalf("ledger records = %d, want 1: %#v", len(records), records)
			}
			record := records[0]
			if record.Task.Source.Site != "youtube" || record.Task.Source.ContentID != "live:live-video-1" ||
				record.Task.PayloadClass != tasks.PayloadText || len(record.Task.MediaPaths) != 0 ||
				len(record.Deliveries) != 1 || record.Deliveries[0].Target.ID != target.ID {
				t.Fatalf("live notice did not become one URL-only task for the explicit mock route: %#v", record)
			}
			archived, found, err := archive.Get("youtube:ucabcdefghijklmnopqrstuv:live:live-video-1")
			if err != nil || !found || archived.Status != collectors.ArchiveTaskCreated || archived.TaskID != record.ID {
				t.Fatalf("archive/task link missing: record=%#v found=%t err=%v", archived, found, err)
			}

			notifier := &livePipelineNotifier{err: tc.err}
			taskWorker := worker.New((*queue.Queue)(nil), nil, notifier, livePipelineRecent{}, ledger, false, "", 0, 0, 0)
			task := record.Task
			deliveryErr := taskWorker.ProcessForward(context.Background(), &task)
			updated, ok := ledger.Get(record.ID)
			if !ok || len(updated.Deliveries) != 1 || updated.Deliveries[0].Status != tc.want {
				t.Fatalf("worker receipt state = %#v, expected %s; err=%v", updated.Deliveries, tc.want, deliveryErr)
			}
			publications := 0
			for index, text := range notifier.texts {
				if !strings.Contains(text, probe.entry.URL) {
					continue // Worker progress/status text is not the source publication.
				}
				publications++
				if notifier.targets[index].ID != target.ID || !strings.Contains(text, "Current program") {
					t.Fatalf("source publication was not routed with its caption: target=%#v text=%q", notifier.targets[index], text)
				}
			}
			if publications != 1 {
				t.Fatalf("source publications = %d, want one; targets=%#v texts=%#v", publications, notifier.targets, notifier.texts)
			}
			if tc.want == tasks.DeliveryUncertain {
				if deliveryErr == nil {
					t.Fatalf("lost publish receipt should return uncertain: %v", deliveryErr)
				}
			} else if deliveryErr != nil || updated.Deliveries[0].Status != tasks.DeliveryDone {
				t.Fatalf("accepted Telegram receipt not recorded: delivery=%#v err=%v", updated.Deliveries[0], deliveryErr)
			}
		})
	}
}

var _ telegram.Notifier = (*livePipelineNotifier)(nil)
