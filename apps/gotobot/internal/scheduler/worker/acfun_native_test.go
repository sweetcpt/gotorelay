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

type captureAcfunUploader struct {
	request    deliveryruntime.Request
	coverBytes []byte
}

func (u *captureAcfunUploader) Upload(_ context.Context, request deliveryruntime.Request) (deliveryruntime.Result, error) {
	u.request = request
	if request.CoverPath == "" {
		return deliveryruntime.Result{}, errors.New("missing AcFun cover")
	}
	data, err := os.ReadFile(request.CoverPath)
	if err != nil {
		return deliveryruntime.Result{}, err
	}
	u.coverBytes = append([]byte(nil), data...)
	return deliveryruntime.Result{
		ExternalID: "AC123", ExternalURL: "https://www.acfun.cn/v/ac123", ReceiptVerifiedAt: time.Now().UTC(),
	}, nil
}

func TestDeliverResultGeneratesCoverBeforeNativeAcfunUpload(t *testing.T) {
	dir := t.TempDir()
	video := filepath.Join(dir, "clip.mp4")
	if err := os.WriteFile(video, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	uploader := &captureAcfunUploader{}
	registry := deliveryruntime.NewRegistry()
	registry.Register(tasks.PlatformAcfun, uploader)
	w := &Worker{
		uploaders: registry, recent: &workerRecentStore{}, maxUploadBytes: 1024 * 1024,
		ffmpegPath: "ffmpeg-fixture",
		externalRunner: func(_ context.Context, name string, args ...string) (string, error) {
			if name != "ffmpeg-fixture" {
				return "", errors.New("unexpected external command")
			}
			if len(args) == 0 {
				return "", errors.New("missing ffmpeg output")
			}
			if err := os.WriteFile(args[len(args)-1], []byte("jpeg-cover"), 0o600); err != nil {
				return "", err
			}
			return "", nil
		},
	}
	task := tasks.Task{
		ID: "native-acfun-cover", Kind: tasks.KindGet,
		Deliveries: []tasks.Delivery{{
			TargetID: "acfun:main", Platform: tasks.PlatformAcfun, AccountID: "main",
			Required: true, Status: tasks.DeliveryPending,
		}},
	}.FreezeDeliveries()
	result := download.Result{Files: []download.FileResult{{Path: video}}}

	if _, err := w.deliverResult(context.Background(), &task, result, []string{video}, "", "", "", ""); err != nil {
		t.Fatal(err)
	}
	if string(uploader.coverBytes) != "jpeg-cover" {
		t.Fatalf("cover bytes = %q", uploader.coverBytes)
	}
	if uploader.request.CoverPath == "" {
		t.Fatal("AcFun request has no generated cover path")
	}
	if _, err := os.Stat(uploader.request.CoverPath); !os.IsNotExist(err) {
		t.Fatalf("temporary AcFun cover was not cleaned up: %v", err)
	}
}
