package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gotobot/internal/scheduler/queue"
	"gotobot/internal/scheduler/tasks"
)

func TestV1LoadedLegacyCompletionCannotReleaseOrRetrySource(t *testing.T) {
	for _, status := range []tasks.Status{tasks.StatusDone, tasks.StatusCleaned} {
		for _, shape := range []string{"bare", "previously_written_synthetic", "nested_pending", "nested_uploading"} {
			t.Run(string(status)+"/"+shape, func(t *testing.T) {
				root := t.TempDir()
				path := filepath.Join(root, "ledger.json")
				media := filepath.Join(root, "source.mp4")
				if err := os.WriteFile(media, []byte("original source"), 0o600); err != nil {
					t.Fatal(err)
				}
				target := tasks.Target{Kind: tasks.PeerChannel, ID: 81}
				record := tasks.Record{
					ID: "legacy-v1", Entry: "forward", Target: target, Status: status,
					ArtifactPaths: []string{media}, CreatedAt: time.Now().UTC().Add(-90 * 24 * time.Hour),
					Task: tasks.Task{ID: "legacy-v1", Kind: tasks.KindForward, Target: target,
						Status: status, MediaPaths: []string{media}, SourceOwnership: tasks.SourceOwnedExternal},
				}
				switch shape {
				case "previously_written_synthetic":
					delivery := tasks.Delivery{TargetID: "legacy:" + target.Key(), Target: target,
						Platform: tasks.PlatformTelegram, Required: true, Status: tasks.DeliveryDone}
					record.Deliveries = []tasks.Delivery{delivery}
					record.Task.Deliveries = []tasks.Delivery{delivery}
				case "nested_pending", "nested_uploading":
					record.Task.Deliveries = []tasks.Delivery{{TargetID: "legacy:" + target.Key(), Target: target,
						Platform: tasks.PlatformTelegram, Required: true, Status: tasks.DeliveryPending}}
					if shape == "nested_uploading" {
						record.Task.Deliveries[0].Status = tasks.DeliveryUploading
					}
				}
				data, err := json.Marshal([]tasks.Record{record})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, data, 0o600); err != nil {
					t.Fatal(err)
				}
				for cycle := 0; cycle < 2; cycle++ {
					ledger, err := tasks.NewLedger(path)
					if err != nil {
						t.Fatal(err)
					}
					q := queue.New(2)
					server := New(q, nil, &recordingRetryer{}, ledger, "secret", nil)
					req := httptest.NewRequest(http.MethodGet, "/api/v1/tasks/"+record.ID, nil)
					req.Header.Set("X-Auth-Token", "secret")
					res := httptest.NewRecorder()
					server.Handler().ServeHTTP(res, req)
					if res.Code != http.StatusOK {
						t.Fatalf("GET status=%d body=%s", res.Code, res.Body.String())
					}
					response := decodeTaskResponse(t, res)
					if response.TaskID != record.ID || !response.Terminal || response.RequiredDeliveriesComplete || response.UncertainDeliveries != 1 || response.Retryable || response.RetryableDeliveriesRemaining || response.SourceDisposition != tasks.DispositionRetain {
						t.Fatalf("cycle %d API promoted legacy flags into receipts: %#v", cycle, response)
					}
					if len(response.Deliveries) != 1 || response.Deliveries[0].Status != tasks.DeliveryUncertain {
						t.Fatalf("uncertain receipt missing from API: %#v", response.Deliveries)
					}
					retry := httptest.NewRequest(http.MethodPost, "/api/v1/tasks/"+record.ID+"/retry", nil)
					retry.Header.Set("X-Auth-Token", "secret")
					retried := httptest.NewRecorder()
					server.Handler().ServeHTTP(retried, retry)
					if retried.Code != http.StatusConflict {
						t.Fatalf("uncertain retry accepted: %d %s", retried.Code, retried.Body.String())
					}
					select {
					case duplicate := <-q.Pop():
						t.Fatalf("unknown completion was queued: %#v", duplicate)
					default:
					}
					if _, err := ledger.Update(record.ID, func(current *tasks.Record) { current.Warning = "reconciliation required" }); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := os.Stat(media); err != nil {
					t.Fatalf("API lost source media: %v", err)
				}
			})
		}
	}
}
