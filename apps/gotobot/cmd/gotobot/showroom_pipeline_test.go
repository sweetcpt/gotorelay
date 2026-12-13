package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gotobot/internal/collector"
	"gotobot/internal/collector/showroom"
	"gotobot/internal/config"
	"gotobot/internal/delivery/telegram"
	"gotobot/internal/media"
	"gotobot/internal/media/processrun"
	"gotobot/internal/scheduler/queue"
	"gotobot/internal/scheduler/tasks"
	"gotobot/internal/scheduler/worker"
	"gotobot/internal/server/ops"
)

type recordingProbe struct {
	telegram.Notifier
	replace bool
	sent    atomic.Int32
	second  chan struct{}
	release chan struct{}
}

func (p *recordingProbe) Upsert(tasks.Task) error { return nil }
func (p *recordingProbe) SendStandardMedia(ctx context.Context, _ tasks.Target, path string, _ bool) error {
	if _, err := os.Stat(path); err != nil {
		return err
	}
	n := p.sent.Add(1)
	if n == 1 && p.replace {
		return os.WriteFile(path, []byte("changed"), 0600)
	}
	if n == 2 {
		close(p.second)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-p.release:
		}
	}
	return nil
}
func (p *recordingProbe) SendDocument(ctx context.Context, target tasks.Target, path string, protect bool) error {
	return p.SendStandardMedia(ctx, target, path, protect)
}

func TestShowroomNativePipeline(t *testing.T) {
	for _, change := range []string{"", "changed", "changed-size", "between"} {
		t.Run("capture-"+change, func(t *testing.T) {
			root := t.TempDir()
			cfg := config.Config{TempDir: filepath.Join(root, "temp"), StateDir: filepath.Join(root, "state"), StreamlinkPath: "streamlink", ShowroomRecordingOwner: "go", QueueCapacity: 4, QueueConcurrency: 1, QueueDispatchInterval: 10 * time.Millisecond}
			db, err := openRuntimeStore(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			ledger, dispatch, backend, err := newTaskRuntime(cfg, db)
			if err != nil {
				t.Fatal(err)
			}
			manager, err := ops.NewManager(filepath.Join(root, "targets.json"), filepath.Join(root, "routes.json"), filepath.Join(root, "audit.json"))
			if err != nil {
				t.Fatal(err)
			}
			rule := ops.RouteRule{ID: "live", Name: "Live", Enabled: true, Priority: 1, Match: tasks.RouteSource{Site: "showroom", Account: "room"}}
			for i, id := range []string{"first", "second"} {
				if _, err := manager.CreateTarget(ops.Target{ID: id, DisplayName: id, Kind: tasks.PeerChannel, TelegramID: int64(i + 11), Enabled: true}); err != nil {
					t.Fatal(err)
				}
				rule.Destinations = append(rule.Destinations, ops.RouteDestination{TargetID: id, Required: true})
			}
			if _, err := manager.CreateRoute(rule); err != nil {
				t.Fatal(err)
			}
			rec, err := configuredRecorder(cfg, db, manager, dispatch)
			if err != nil {
				t.Fatal(err)
			}
			r := rec.(media.StreamlinkRecorder)
			var calls atomic.Int32
			r.ProbeDisk = func(string) (int64, error) { return 10 << 30, nil }
			r.Runner = func(_ context.Context, _ processrun.Options, _ string, args ...string) (processrun.Result, error) {
				calls.Add(1)
				return processrun.Result{}, os.WriteFile(args[1], []byte("initial"), 0600)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			coord, err := showroom.NewRecordingCoordinator(ctx, r)
			if err != nil {
				t.Fatal(err)
			}
			defer coord.Close()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprint(w, `{"is_onlive":true,"live_id":"event","room_url":"https://example.org/live"}`)
			}))
			defer srv.Close()
			source, err := showroom.NewCollector(showroom.Config{RoomID: "room", StatusURL: srv.URL, HTTPClient: srv.Client(), Recorder: coord})
			if err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if _, err := source.Fetch(ctx, collectors.CollectorState{}); err != nil {
					t.Fatal(err)
				}
			}
			var record tasks.Record
			for ctx.Err() == nil {
				if rows := ledger.Records(); len(rows) == 1 {
					record = rows[0]
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			if calls.Load() != 1 || len(record.Deliveries) != 2 || len(record.Artifacts) != 1 || record.Task.Source.ContentID != "event" {
				t.Fatalf("capture count=%d targets=%d artifacts=%d", calls.Load(), len(record.Deliveries), len(record.Artifacts))
			}
			a := record.Artifacts[0]
			if change != "" && change != "between" {
				if err := os.WriteFile(a.Path, []byte(change), 0600); err != nil {
					t.Fatal(err)
				}
			}
			probe := &recordingProbe{replace: change == "between", Notifier: telegram.NewNoopNotifier(), second: make(chan struct{}), release: make(chan struct{})}
			w := worker.New(queue.New(4), nil, probe, probe, ledger, false, "", 50, 0, time.Millisecond)
			var wg sync.WaitGroup
			wg.Go(func() { _ = dispatch.Run(ctx) })
			wg.Go(func() { _ = backend.Run(ctx, w) })
			defer func() { cancel(); wg.Wait() }()
			janitor := tasks.NewJanitor(ledger, cfg.TempDir, time.Minute)
			if change == "" {
				select {
				case <-probe.second:
				case <-ctx.Done():
					t.Fatal("second target never started")
				}
				if err := janitor.CleanExpired(time.Now().Add(48 * time.Hour)); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(a.Path); err != nil {
					t.Fatal("premature cleanup")
				}
			}
			close(probe.release)
			for ctx.Err() == nil {
				record, _ = ledger.Get(record.ID)
				if record.Queue.State == tasks.QueueCompleted {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			if record.Queue.State != tasks.QueueCompleted {
				t.Fatalf("stuck queue %v %v", record.Queue.State, record.Status)
			}
			if change != "" {
				want := int32(0)
				if change == "between" {
					want = 1
				}
				if record.SuccessfulDeliveryCount() != int(want) || probe.sent.Load() != want || record.Status != tasks.StatusFailed || record.Artifacts[0].SHA256 != a.SHA256 || record.Artifacts[0].State != tasks.ArtifactQuarantined {
					t.Fatalf("replacement sent=%d status=%s state=%s", probe.sent.Load(), record.Status, record.Artifacts[0].State)
				}
				return
			}
			if record.SuccessfulDeliveryCount() != 2 || probe.sent.Load() != 2 || record.CleanupAfter.IsZero() {
				t.Fatalf("receipts=%d sent=%d", record.SuccessfulDeliveryCount(), probe.sent.Load())
			}
			if err := janitor.CleanExpired(record.CleanupAfter.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(a.Path); !os.IsNotExist(err) {
				t.Fatal("verified file not reclaimed")
			}
		})
	}
}
