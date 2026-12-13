package tasks

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLedgerRetainsActiveQueueThroughReopenUntilExplicitCompletion(t *testing.T) {
	for _, state := range []QueueState{QueueRunning, QueueDispatching, QueueEnqueued} {
		for _, managed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/managed=%t", state, managed), func(t *testing.T) {
				root := t.TempDir()
				path := filepath.Join(root, "ledger.json")
				media := filepath.Join(root, "source.mp4")
				if err := os.WriteFile(media, []byte("source still in use"), 0o600); err != nil {
					t.Fatal(err)
				}
				owner := SourceOwnedExternal
				if managed {
					owner = SourceOwnedByTGBot
				}
				ledger, err := NewLedger(path)
				if err != nil {
					t.Fatal(err)
				}
				task := Task{ID: "queue-release", Kind: KindForward, MediaPaths: []string{media},
					SourceOwnership: owner, Target: Target{Kind: PeerChannel, ID: 81}}
				if _, _, err := ledger.CreateOrGet(RecordForTask(task, "api-v1", managed)); err != nil {
					t.Fatal(err)
				}
				now := time.Now().UTC()
				if _, err := ledger.Update(task.ID, func(record *Record) {
					record.Status = StatusDone
					record.CleanupAfter = now.Add(-time.Hour)
					record.Queue.State = state
					record.Queue.LeaseUntil = now.Add(7 * 24 * time.Hour)
					for i := range record.Deliveries {
						record.Deliveries[i].Status = DeliveryDone
						record.Deliveries[i].Attempts = 1
						record.Deliveries[i].UpdatedAt = now
					}
				}); err != nil {
					t.Fatal(err)
				}
				for cycle := 0; cycle < 2; cycle++ {
					ledger, err = NewLedger(path)
					if err != nil {
						t.Fatal(err)
					}
					record, _ := ledger.Get(task.ID)
					if record.Queue.State != state || !record.queueExecutionActive(now) || record.SuccessfulDeliveryCount() != 1 {
						t.Fatalf("cycle %d erased the live queue: %#v", cycle, record)
					}
					if !managed && record.SourceDisposition(now) != DispositionRetryLater {
						t.Fatalf("cycle %d released a live input: %#v", cycle, record)
					}
					if err := NewJanitor(ledger, root, time.Minute).CleanExpired(now); err != nil {
						t.Fatal(err)
					}
					assertExists(t, media)
					pruned, err := ledger.Prune(now.Add(48*time.Hour), PrunePolicy{Retention: time.Hour})
					if err != nil || pruned.ByAge != 0 {
						t.Fatalf("cycle %d pruned live queue evidence: %#v err=%v", cycle, pruned, err)
					}
					if _, err := ledger.Update(task.ID, func(current *Record) { current.Warning = "waiting for queue completion" }); err != nil {
						t.Fatal(err)
					}
				}
				record, _ := ledger.Get(task.ID)
				if _, err := ledger.MarkQueueCompleted(task.ID, record.Queue.Generation+1, now); err != nil {
					t.Fatal(err)
				}
				wrongGeneration, _ := ledger.Get(task.ID)
				if wrongGeneration.Queue.State != state {
					t.Fatal("stale completion released a different queue generation")
				}
				if _, err := ledger.MarkQueueCompleted(task.ID, record.Queue.Generation, now); err != nil {
					t.Fatal(err)
				}
				released, _ := ledger.Get(task.ID)
				if released.Queue.State != QueueCompleted || released.queueExecutionActive(now) {
					t.Fatalf("explicit queue completion did not release: %#v", released.Queue)
				}
				if managed {
					if err := NewJanitor(ledger, root, time.Minute).CleanExpired(now); err != nil {
						t.Fatal(err)
					}
					if _, err := os.Stat(media); !os.IsNotExist(err) {
						t.Fatalf("completed managed input was not reclaimed: %v", err)
					}
				} else {
					if released.SourceDisposition(now) != DispositionCallerMayDelete {
						t.Fatalf("completed external input did not release: %#v", released)
					}
					assertExists(t, media)
				}
			})
		}
	}
}
