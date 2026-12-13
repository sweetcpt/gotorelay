package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	deliveryruntime "gotobot/internal/delivery"
	"gotobot/internal/media/download"
	"gotobot/internal/scheduler/tasks"
)

type deliveryHistoryUploader struct {
	err error
}

func (u deliveryHistoryUploader) Upload(context.Context, deliveryruntime.Request) (deliveryruntime.Result, error) {
	if u.err != nil {
		return deliveryruntime.Result{}, u.err
	}
	return deliveryruntime.Result{ExternalID: "BV1234567890", ExternalURL: "https://www.bilibili.com/video/BV1234567890", RemoteState: "-1", ReceiptVerifiedAt: time.Now().UTC()}, nil
}

type observedDelivery struct {
	room      string
	platform  tasks.Platform
	accountID string
	succeeded bool
}

func TestWorkerObservesOnlyConfirmedFixedDeliveryOutcomes(t *testing.T) {
	media := filepath.Join(t.TempDir(), "clip.mp4")
	if err := os.WriteFile(media, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name       string
		uploadErr  error
		wantCalls  int
		wantResult bool
	}{
		{name: "confirmed failure", uploadErr: errors.New("remote rejected upload"), wantCalls: 1, wantResult: false},
		{name: "confirmed success", wantCalls: 1, wantResult: true},
		{name: "uncertain outcome", uploadErr: deliveryruntime.NewUncertainError("publish outcome unknown"), wantCalls: 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			registry := deliveryruntime.NewRegistry()
			registry.Register(tasks.PlatformBilibili, deliveryHistoryUploader{err: tt.uploadErr})
			w := &Worker{uploaders: registry}
			var observed []observedDelivery
			w.SetFixedDeliveryObserver(func(room string, platform tasks.Platform, accountID string, succeeded bool, _ time.Time) error {
				observed = append(observed, observedDelivery{room: room, platform: platform, accountID: accountID, succeeded: succeeded})
				return nil
			})
			task := tasks.Task{
				ID:     "task-1",
				Source: tasks.RouteSource{Site: "showroom", Account: "room-a"},
				Deliveries: []tasks.Delivery{{
					TargetID:  "bilibili:bili-main",
					Platform:  tasks.PlatformBilibili,
					AccountID: "bili-main",
					Required:  true,
					Status:    tasks.DeliveryPending,
				}},
			}
			_, _ = w.deliverResult(context.Background(), &task, download.Result{Files: []download.FileResult{{Path: media}}}, []string{media}, "", "", "", "")
			if len(observed) != tt.wantCalls {
				t.Fatalf("observed calls = %#v, want %d", observed, tt.wantCalls)
			}
			if tt.wantCalls == 1 {
				got := observed[0]
				if got.room != "room-a" || got.platform != tasks.PlatformBilibili || got.accountID != "bili-main" || got.succeeded != tt.wantResult {
					t.Fatalf("observed outcome = %#v", got)
				}
			}
		})
	}
}
