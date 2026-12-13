package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gotobot/internal/media/download"
	"gotobot/internal/scheduler/tasks"
)

func TestWorkerObservesOnlyDurablyRecordedUploadOutcomes(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "clip.mp4")
	if err := os.WriteFile(path, []byte("clip"), 0o600); err != nil {
		t.Fatal(err)
	}
	ledger, task := seedDeliveryLedger(t, filepath.Join(root, "ledger.json"), path)
	task.Deliveries[0].AccountID = "upload-account"
	task.Source = tasks.RouteSource{Site: "showroom", Account: "room-1"}
	uploader := &scriptedUploader{err: errors.New("simulated upload rejection")}
	w := newLedgerBackedDeliveryWorker(ledger, uploader)
	var observations []bool
	w.SetFixedDeliveryObserver(func(room string, platform tasks.Platform, account string, succeeded bool, _ time.Time) error {
		if room != "room-1" || platform != tasks.PlatformBilibili || account != "upload-account" {
			t.Fatalf("wrong history identity %q %q %q", room, platform, account)
		}
		observations = append(observations, succeeded)
		return nil
	})
	result := download.Result{Files: []download.FileResult{{Path: path}}}
	_, _ = w.deliverResult(context.Background(), &task, result, []string{path}, "", "", "", "")
	if len(observations) != 1 || observations[0] {
		t.Fatalf("confirmed upload failure not recorded: %v", observations)
	}
	if record, ok := ledger.Get(task.ID); !ok || record.Deliveries[0].Status != tasks.DeliveryFailed {
		t.Fatalf("failure must be durable before history callback: %+v", record)
	}
	uploader.err = nil
	task.Deliveries[0].Status = tasks.DeliveryPending
	_, _ = w.deliverResult(context.Background(), &task, result, []string{path}, "", "", "", "")
	if len(observations) != 2 || !observations[1] {
		t.Fatalf("success did not resolve history: %v", observations)
	}
	if record, ok := ledger.Get(task.ID); !ok || record.Deliveries[0].Status != tasks.DeliveryDone {
		t.Fatalf("success not durable: %+v", record)
	}
}
