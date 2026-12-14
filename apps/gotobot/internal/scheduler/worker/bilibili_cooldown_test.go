package worker

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	deliveryruntime "gotobot/internal/delivery"
	"gotobot/internal/scheduler/taskqueue"
	"gotobot/internal/scheduler/tasks"
	"gotobot/internal/store"
)

func TestBilibiliCooldownRequeuesForwardDurably(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "media.mp4")
			if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
				t.Fatal(err)
			}
			var ledger *tasks.Ledger
			var err error
			if backend == "sqlite" {
				db, e := store.OpenRuntime(context.Background(), filepath.Join(root, "runtime.db"))
				if e != nil {
					t.Fatal(e)
				}
				t.Cleanup(func() { _ = db.Close() })
				ledger, err = tasks.NewSQLiteLedger(db)
			} else {
				ledger, err = tasks.NewLedger(filepath.Join(root, "ledger.json"))
			}
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC().Truncate(time.Second)
			until := now.Add(time.Hour)
			task := tasks.Task{ID: "cooldown-test", Kind: tasks.KindForward, MediaPaths: []string{path}, Deliveries: []tasks.Delivery{{TargetID: "bili", Platform: tasks.PlatformBilibili, AccountID: "fixture", Required: true, Status: tasks.DeliveryPending}}}
			if _, _, err = ledger.CreateOrGetQueued(tasks.RecordForTask(task, "fixture", false), now); err != nil {
				t.Fatal(err)
			}
			claimed, ok, err := ledger.ClaimNextDispatch(now.Add(time.Second), time.Minute, false)
			if err != nil || !ok {
				t.Fatalf("claim: %v %v", ok, err)
			}
			uploader := &scriptedUploader{err: &deliveryruntime.BilibiliCooldownError{Until: until}}
			registry := deliveryruntime.NewRegistry()
			registry.Register(tasks.PlatformBilibili, uploader)
			w := &Worker{ledger: ledger, recent: &workerRecentStore{}, scheduler: &recordingScheduler{}, uploaders: registry}
			if err := w.ProcessQueuedRecord(context.Background(), taskqueue.Job{RecordID: task.ID, Generation: claimed.Queue.Generation}, "local"); err != nil {
				t.Fatal(err)
			}
			got, ok := ledger.Get(task.ID)
			if !ok || got.Status != tasks.StatusPending || got.Queue.State != tasks.QueueScheduled || got.Queue.Generation != claimed.Queue.Generation+1 || !got.Queue.ScheduledAt.Equal(until) || got.Deliveries[0].Status != tasks.DeliveryPending || got.Deliveries[0].Attempts != 0 || uploader.calls != 1 {
				t.Fatalf("deferred record: %+v; calls %d", got, uploader.calls)
			}
			if _, ok, err := ledger.ClaimNextDispatch(now.Add(2*time.Second), time.Minute, false); err != nil || ok {
				t.Fatalf("claimed during cooldown: %v %v", ok, err)
			}
			if _, ok, err := ledger.ClaimNextDispatch(until.Add(time.Second), time.Minute, false); err != nil || !ok {
				t.Fatalf("not runnable after cooldown: %v %v", ok, err)
			}
			if _, err := os.Stat(path); err != nil {
				t.Fatal("source media removed", err)
			}
		})
	}
}
