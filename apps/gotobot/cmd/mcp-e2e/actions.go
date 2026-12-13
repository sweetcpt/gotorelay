package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gotobot/internal/server/api"
	"gotobot/internal/collector"
	"gotobot/internal/media/download"
	"gotobot/internal/server/mcpaction"
	"gotobot/internal/server/mcpquery/taskread"
	"gotobot/internal/server/ops"
	"gotobot/internal/scheduler/taskqueue"
	"gotobot/internal/scheduler/tasks"
	"gotobot/internal/delivery/telegram"
	"gotobot/internal/scheduler/worker"
)

const writeToken = "fixture-write-only-not-production-0123456789"
const approvalToken = "fixture-owner-only-not-production-0123456789"

func fixtureAlias(prefix, id string) string {
	b, _ := json.Marshal([]string{"gotorelay-read-v1", "fixture-owner", "fixture-node"})
	h := hmac.New(sha256.New, []byte(key))
	h.Write(b)
	return taskread.KeyedAlias(h.Sum(nil), prefix, id)
}

type fixtureBoundary struct {
	root               string
	ledger             *tasks.Ledger
	downloads          atomic.Int64
	sends              atomic.Int64
	checks             atomic.Int64
	polls              atomic.Int64
	clock              atomic.Int64
	cancelNextDownload atomic.Bool
	interruptedTaskID  atomic.Value
	mediaSends         atomic.Int64
	diskNotices        atomic.Int64
}

func (b *fixtureBoundary) Download(ctx context.Context, task tasks.Task) (download.Result, error) {
	if task.ProducerID != "mcp-guarded-media-v1" && !task.MCPScoped {
		return download.Result{}, errors.New("unexpected fixture download")
	}
	b.downloads.Add(1)
	if b.cancelNextDownload.Swap(false) {
		// Simulate cancellation inside an upstream download operation while
		// the worker's own context remains live. Never contact a real service.
		b.interruptedTaskID.Store(task.ID)
		return download.Result{}, context.Canceled
	}
	dir := b.TaskTempDir(task.ID)
	if e := os.MkdirAll(dir, 0700); e != nil {
		return download.Result{}, e
	}
	path := filepath.Join(dir, "fixture.mp4")
	if e := os.WriteFile(path, []byte("isolated synthetic media"), 0600); e != nil {
		return download.Result{}, e
	}
	return download.Result{Files: []download.FileResult{{Path: path, Size: 24}}}, nil
}
func (b *fixtureBoundary) DownloadTagItem(context.Context, tasks.Task, int) (download.Result, error) {
	return download.Result{}, errors.New("unexpected fixture tag download")
}
func (b *fixtureBoundary) TaskTempDir(id string) string { return filepath.Join(b.root, "work", id) }
func (b *fixtureBoundary) Live(_ context.Context, room string) (bool, error) {
	b.checks.Add(1)
	return room == "fixture_room", nil
}
func (b *fixtureBoundary) CheckAccount(_ context.Context, platform, id string) (string, error) {
	if platform != "bilibili" || id != "fixture-upload" {
		return "", errors.New("unexpected fixture check")
	}
	b.checks.Add(1)
	return "valid", nil
}
func (b *fixtureBoundary) SourceKey() string { return "x:demo_public" }
func (b *fixtureBoundary) Fetch(_ context.Context, _ collectors.CollectorState) (collectors.FetchResult, error) {
	b.polls.Add(1)
	now := time.Now().UTC()
	return collectors.FetchResult{Cursor: "fixture-next", Posts: []collectors.CollectedPost{{Source: collectors.SourceIdentity{Platform: "x", Account: "demo_public", ContentID: "fixture-live-poll"}, Kind: "post", Text: "Offline fixture post", Media: []collectors.MediaCandidate{{ID: "fixture-video", Type: "video", LocalPath: filepath.Join(b.root, "collector-fixture.mp4")}}, PublishedAt: now, DiscoveredAt: now}}}, nil
}

type fixtureSender struct {
	telegram.Notifier
	b *fixtureBoundary
}

func (n fixtureSender) SendText(_ context.Context, target tasks.Target, message string) error {
	if target.ID != -100123456789 && target.ID != -100123456780 {
		return errors.New("unexpected fixture destination")
	}
	n.b.sends.Add(1)
	// Disk diagnostics depend on the host filesystem and the platform's
	// statfs implementation; count them separately from business delivery.
	if strings.HasPrefix(message, "磁盘空间检测失败（探测路径 ") ||
		strings.HasPrefix(message, "磁盘空间偏低(剩余 ") {
		n.b.diskNotices.Add(1)
	}
	return nil
}
func (n fixtureSender) SendStandardMedia(_ context.Context, target tasks.Target, _ string, _ bool) error {
	if target.ID != -100123456789 && target.ID != -100123456780 {
		return errors.New("unexpected fixture destination")
	}
	n.b.sends.Add(1)
	n.b.mediaSends.Add(1)
	return nil
}
func (n fixtureSender) SendDocument(ctx context.Context, target tasks.Target, path string, protect bool) error {
	return n.SendStandardMedia(ctx, target, path, protect)
}
func (n fixtureSender) SendExternalURL(context.Context, tasks.Target, string, bool) error {
	return errors.New("external URL forbidden")
}
func (n fixtureSender) SendMediaGroup(ctx context.Context, target tasks.Target, _ []string, protect bool) error {
	return n.SendStandardMedia(ctx, target, "", protect)
}
func (n fixtureSender) SendReplayMedia(context.Context, tasks.Target, string, string, bool) error {
	return errors.New("replay forbidden")
}

type fixtureInstagramRecovery struct {
	generation atomic.Int64
}

func (p *fixtureInstagramRecovery) InstagramRecoveryState(context.Context) (int64, int64, string, error) {
	generation := p.generation.Load()
	if generation == 2 {
		return generation, 2, "active", nil
	}
	return generation, 2, "paused", nil
}

func (p *fixtureInstagramRecovery) RecoverPool(_ context.Context, previous, next int64, verified bool) error {
	if !verified || previous != 1 || next != 2 || !p.generation.CompareAndSwap(previous, next) {
		return errors.New("fixture generation mismatch")
	}
	return nil
}

func (p *fixtureInstagramRecovery) RecoverAccount(context.Context, string, int64, int64, bool) error {
	return errors.New("fixture only allows pool recovery")
}

func wireActions(root string, d *ops.Dashboard, manager *ops.Manager, ledger *tasks.Ledger, registry *ops.SourceRegistry, source ops.Source, state *collectors.StateStore, archive *collectors.ArchiveStore) (*fixtureBoundary, *api.Server, []mcpaction.Grant, func()) {
	instagram := &fixtureInstagramRecovery{}
	instagram.generation.Store(1)
	d.SetInstagramPoolRecovery(instagram)
	b := &fixtureBoundary{root: root, ledger: ledger}
	check(os.WriteFile(filepath.Join(root, "collector-fixture.mp4"), []byte("offline synthetic collector media"), 0600))
	p := func(n string) string { return filepath.Join(root, n) }
	backend := taskqueue.NewLocalBackend(20, 1)
	dispatcher := taskqueue.NewDispatcher(ledger, backend, 24*time.Hour)
	notifier := fixtureSender{telegram.NewNoopNotifier(), b}
	w := worker.New(nil, b, notifier, must(tasks.NewRecentStore(p("recent.json"), 100)), ledger, false, "", 50, 0, time.Second)
	w.SetScheduler(dispatcher)
	d.SetAdmin(manager, ledger, w)
	d.SetTaskCanceler(w)
	d.SetMCPShowroomProbe(b)
	d.SetMCPAccountProbe(b)
	write(p("y2a/bilibili/fixture-upload.json"), map[string]string{"SESSDATA": "offline-fixture", "bili_jct": "offline-fixture", "DedeUserID": "123"})
	write(p("priority.json"), tasks.TransferPriorities{Upload: []tasks.Platform{tasks.PlatformTelegram, tasks.PlatformBilibili}})
	d.SetMCPPriorityPath(p("priority.json"))
	r := collectors.NewRuntime(state, collectors.RetryPolicy{}, time.Now, collectors.RuntimeSchedule{Collector: b, Interval: time.Hour})
	r.SetHandler(collectors.NewArchivePostHandler(archive, nil, collectors.NewPostSubmitter(manager, dispatcher), collectors.ArchiveHandlerConfig{MediaRoot: root}))
	d.SetCollectorRuntime(r)
	d.SetNativeSourceSeeds([]ops.Source{source})
	d.AttachCollectorSourceControl()
	a := api.New(nil, w, w, ledger, "fixture-legacy-token", d)
	a.SetPlanner(manager)
	a.SetSubmitter(dispatcher)
	a.SetTaskCanceler(w)
	// Real routing/ledger/worker through isolated download and send boundaries.
	a.SetMCPMediaPlatforms([]string{"tiktok", "x", "instagram", "youtube", "bilibili"})
	for i, platform := range []string{"x", "instagram", "youtube", "bilibili"} {
		must(manager.CreateRoute(ops.RouteRule{
			ID: "fixture-media-" + platform, Name: "Media fixture " + platform, Priority: 20 + i,
			Enabled: true, Match: tasks.RouteSource{Site: platform},
			Destinations: []ops.RouteDestination{{TargetID: "fixture-target", Required: true}},
		}))
	}

	t := fixtureAlias("tgt_", "fixture-target")
	t2 := fixtureAlias("tgt_", "fixture-retry-target")
	pending, _ := ledger.Get("fixture-002")
	cancelTargets := []string{}
	for _, d := range pending.Deliveries {
		cancelTargets = append(cancelTargets, fixtureAlias("tgt_", d.TargetID))
	}
	acct := fixtureAlias("acct_", "fixture-upload")
	src := fixtureAlias("src_", source.ID)
	per := fixtureAlias("per_", "fixture-person")
	other := fixtureAlias("src_", "fixture-source-2")
	grants := []mcpaction.Grant{
		{Action: "submit_media", Objects: []string{"new:media"}, Related: []string{t}},
		{Action: "redeliver_target", Objects: []string{"fixture-redeliver"}, Related: []string{t2}},
		{Action: "resolve_task", Objects: []string{"fixture-redeliver", "fixture-z-history"}, Related: []string{fixtureAlias("tgt_", "fixture-bili"), t2}},
		{Action: "retry_task", Objects: []string{"fixture-001"}, Related: []string{t2}},
		{Action: "cancel_task", Objects: []string{"fixture-002"}, Related: cancelTargets},
		{Action: "run_collector", Objects: []string{src}, Related: []string{t}},
		{Action: "create_person", Objects: []string{"new:person"}},
		{Action: "rename_person", Objects: []string{per}, Direct: true},
		{Action: "bind_source", Objects: []string{per}, Related: []string{other}},
		{Action: "create_source", Objects: []string{"new:source"}},
		{Action: "set_source_enabled", Objects: []string{src, other}, Related: []string{t}},
		{Action: "set_monitor_config", Objects: []string{"x"}},
		{Action: "recover_instagram_pool", Objects: []string{"instagram_shared"}},
		{Action: "add_recorder_room", Objects: []string{"new:showroom_room"}},
		{Action: "update_streamlink_target", Objects: []string{fixtureAlias("slt_", "fixture-stream")}},
		{Action: "set_streamlink_settings", Objects: []string{"streamlink"}},
		{Action: "probe_showroom", Objects: []string{fixtureAlias("room_", "fixture_room")}, Direct: true},
		{Action: "probe_streamlink", Objects: []string{fixtureAlias("slt_", "fixture-stream")}, Direct: true},
		{Action: "verify_account", Objects: []string{acct}, Direct: true},
		{Action: "set_upload_priority", Objects: []string{"upload_priority"}},
		{Action: "create_route", Objects: []string{"new:route"}, Related: []string{t}},
		{Action: "update_route", Objects: []string{fixtureAlias("route_", "fixture-route")}, Related: []string{t}},
		{Action: "set_delivery_rule", Objects: []string{fixtureAlias("acct_", "demo_public"), other}, Related: []string{t, acct}},
		{Action: "set_notification_rule", Objects: []string{fixtureAlias("notify_", "fixture-notification"), "new:notification_rule"}, Related: []string{t}},
		{Action: "set_target_enabled", Objects: []string{t}},
		{Action: "set_account_enabled", Objects: []string{acct}},
		{Action: "set_integration_enabled", Objects: []string{"showroom"}},
	}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); check(backend.Run(ctx, w)) }()
	go func() { defer wg.Done(); check(dispatcher.Run(ctx)) }()
	return b, a, grants, func() { cancel(); wg.Wait() }
}
func (b *fixtureBoundary) now() time.Time { return time.Now().UTC().Add(time.Duration(b.clock.Load())) }
func (b *fixtureBoundary) counts() string {
	// Complete previously accepted asynchronous collector work before taking
	// a side-effect counter snapshot. Otherwise a late delivery may be
	// attributed to the next read-only preview. Do not drive the queue here.
	deadline := time.Now().Add(6 * time.Second)
	for {
		pending := false
		for _, rec := range b.ledger.Records() {
			if (rec.Task.ProducerID == "collector" || rec.Task.MCPScoped || rec.ID == "fixture-001") &&
				rec.Queue.State != tasks.QueueCompleted && rec.Queue.State != tasks.QueueBlocked {
				pending = true
				break
			}
		}
		if !pending {
			break
		}
		if time.Now().After(deadline) {
			panic("fixture collector queue failed to settle")
		}
		time.Sleep(10 * time.Millisecond)
	}

	notices := b.diskNotices.Load()
	return fmt.Sprintf("%d %d %d %d %d", b.downloads.Load(), b.sends.Load()-notices, b.polls.Load(), b.checks.Load(), notices)
}
