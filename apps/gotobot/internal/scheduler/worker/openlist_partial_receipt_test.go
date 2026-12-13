package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	deliveryruntime "gotobot/internal/delivery"
	"gotobot/internal/media/download"
	"gotobot/internal/scheduler/tasks"
)

type partialOpenListUploader struct {
	uploadCalls    int
	reconcileCalls int
	pairs          []deliveryruntime.OpenListReconcileFile
}

func (u *partialOpenListUploader) Upload(context.Context, deliveryruntime.Request) (deliveryruntime.Result, error) {
	u.uploadCalls++
	return deliveryruntime.Result{RemotePaths: []string{"/archive/clip.mp4"}}, deliveryruntime.NewUncertainError("partial OpenList upload")
}

func (u *partialOpenListUploader) ReconcileOpenListFiles(_ context.Context, _ string, pairs []deliveryruntime.OpenListReconcileFile) (deliveryruntime.Result, error) {
	u.reconcileCalls++
	u.pairs = append([]deliveryruntime.OpenListReconcileFile(nil), pairs...)
	if len(pairs) != 1 {
		return deliveryruntime.Result{}, errors.New("unexpected reconcile pair count")
	}
	return deliveryruntime.Result{
		ExternalID: "/archive/clip.mp4", RemotePaths: []string{"/archive/clip.mp4"},
		RemoteState: "verified:hash", ReceiptVerifiedAt: time.Now().UTC(),
	}, nil
}

func TestOpenListPartialReceiptPersistsAndReconcilesWithoutRepublish(t *testing.T) {
	dir := t.TempDir()
	media := filepath.Join(dir, "clip.mp4")
	if err := os.WriteFile(media, []byte("media"), 0o600); err != nil {
		t.Fatal(err)
	}
	ledger, err := tasks.NewLedger(filepath.Join(dir, "ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	uploader := &partialOpenListUploader{}
	registry := deliveryruntime.NewRegistry()
	registry.Register(tasks.PlatformOpenList, uploader)
	w := &Worker{ledger: ledger, uploaders: registry, recent: &workerRecentStore{}, maxUploadBytes: 1024 * 1024}
	task := tasks.Task{
		ID: "openlist-partial-receipt", Kind: tasks.KindGet, Status: tasks.StatusUploading,
		MediaPaths: []string{media},
		Deliveries: []tasks.Delivery{{
			TargetID: "openlist:target", Platform: tasks.PlatformOpenList, AccountID: "target",
			Required: true, Status: tasks.DeliveryPending,
		}},
	}.FreezeDeliveries()
	record := tasks.RecordForTask(task, "test", true)
	record.ArtifactPaths = []string{media}
	if _, _, err := ledger.CreateOrGet(record); err != nil {
		t.Fatal(err)
	}
	result := download.Result{Files: []download.FileResult{{Path: media}}}

	if _, err := w.deliverResult(context.Background(), &task, result, []string{media}, "", "", "", ""); err == nil {
		t.Fatal("partial OpenList upload must remain visibly uncertain")
	}
	if len(task.Deliveries) != 1 || task.Deliveries[0].Status != tasks.DeliveryUncertain {
		t.Fatalf("delivery = %#v", task.Deliveries)
	}
	if !reflect.DeepEqual(task.Deliveries[0].RemotePaths, []string{"/archive/clip.mp4"}) {
		t.Fatalf("persisted remote paths = %#v", task.Deliveries[0].RemotePaths)
	}
	persisted, ok := ledger.Get(task.ID)
	if !ok || len(persisted.Deliveries) != 1 || persisted.Deliveries[0].Status != tasks.DeliveryUncertain ||
		!reflect.DeepEqual(persisted.Deliveries[0].RemotePaths, []string{"/archive/clip.mp4"}) {
		t.Fatalf("durable partial receipt = %#v", persisted.Deliveries)
	}

	reconciled, err := w.ReconcileOpenListTaskDelivery(context.Background(), task.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if uploader.uploadCalls != 1 || uploader.reconcileCalls != 1 {
		t.Fatalf("upload/reconcile calls = %d/%d, want 1/1", uploader.uploadCalls, uploader.reconcileCalls)
	}
	if len(uploader.pairs) != 1 || uploader.pairs[0].LocalPath != media || uploader.pairs[0].RemotePath != "/archive/clip.mp4" {
		t.Fatalf("reconcile pairs = %#v", uploader.pairs)
	}
	if reconciled.Deliveries[0].Status != tasks.DeliveryDone || reconciled.Deliveries[0].RemoteState != "verified:hash" || reconciled.Deliveries[0].ReceiptVerifiedAt.IsZero() {
		t.Fatalf("reconciled delivery = %#v", reconciled.Deliveries[0])
	}
}
