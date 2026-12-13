package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gotobot/internal/scheduler/queue"
	"gotobot/internal/scheduler/tasks"
)

func TestV1ReopenedReceiptWaitsForExplicitQueueCompletion(t *testing.T) {
	for _, state := range []tasks.QueueState{tasks.QueueRunning, tasks.QueueDispatching, tasks.QueueEnqueued} {
		t.Run(string(state), func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "ledger.json")
			media := filepath.Join(root, "source.mp4")
			if err := os.WriteFile(media, []byte("still in use"), 0o600); err != nil {
				t.Fatal(err)
			}
			ledger, err := tasks.NewLedger(path)
			if err != nil {
				t.Fatal(err)
			}
			task := tasks.Task{ID: "queue-receipt", Kind: tasks.KindForward, MediaPaths: []string{media},
				SourceOwnership: tasks.SourceOwnedExternal, Target: tasks.Target{Kind: tasks.PeerChannel, ID: 81}}
			if _, _, err := ledger.CreateOrGet(tasks.RecordForTask(task, "api-v1", false)); err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			if _, err := ledger.Update(task.ID, func(record *tasks.Record) {
				record.Status = tasks.StatusDone
				record.Queue.State = state
				record.Queue.LeaseUntil = now.Add(time.Hour)
				for i := range record.Deliveries {
					record.Deliveries[i].Status = tasks.DeliveryDone
					record.Deliveries[i].Attempts = 1
					record.Deliveries[i].UpdatedAt = now
				}
			}); err != nil {
				t.Fatal(err)
			}
			get := func(ledger *tasks.Ledger) taskResponse {
				server := New(queue.New(1), nil, &recordingRetryer{}, ledger, "secret", nil)
				req := httptest.NewRequest(http.MethodGet, "/api/v1/tasks/"+task.ID, nil)
				req.Header.Set("X-Auth-Token", "secret")
				res := httptest.NewRecorder()
				server.Handler().ServeHTTP(res, req)
				if res.Code != http.StatusOK {
					t.Fatalf("GET status=%d body=%s", res.Code, res.Body.String())
				}
				return decodeTaskResponse(t, res)
			}
			for cycle := 0; cycle < 2; cycle++ {
				ledger, err = tasks.NewLedger(path)
				if err != nil {
					t.Fatal(err)
				}
				response := get(ledger)
				if !response.Terminal || !response.RequiredDeliveriesComplete || response.UncertainDeliveries != 0 || response.Queue.State != state || response.SourceDisposition != tasks.DispositionRetryLater {
					t.Fatalf("cycle %d API released active queue: %#v", cycle, response)
				}
				if _, err := ledger.Update(task.ID, func(current *tasks.Record) { current.Warning = "awaiting queue release" }); err != nil {
					t.Fatal(err)
				}
			}
			record, _ := ledger.Get(task.ID)
			if _, err := ledger.MarkQueueCompleted(task.ID, record.Queue.Generation, now); err != nil {
				t.Fatal(err)
			}
			response := get(ledger)
			if response.SourceDisposition != tasks.DispositionCallerMayDelete || response.Queue.State != tasks.QueueCompleted {
				t.Fatalf("explicit queue completion did not release: %#v", response)
			}
			if _, err := os.Stat(media); err != nil {
				t.Fatalf("external source was removed: %v", err)
			}
		})
	}
}
