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

type scriptedUploader struct {
	err      error
	calls    int
	onUpload func()
}

type lostTextReceiptNotifier struct {
	recordingNotifier
	textCalls int
}

func (n *lostTextReceiptNotifier) SendText(context.Context, tasks.Target, string) error {
	n.textCalls++
	return errors.New("Telegram text receipt lost")
}

// A failed text RPC may have reached Telegram before its acknowledgment was
// lost. Publishing the media anyway would turn a partial delivery into a
// falsely successful one. Replaying it automatically could duplicate text.
func TestDeliverResultTextFailureKeepsDeliveryUncertainWithoutPublishingMedia(t *testing.T) {
	path := filepath.Join(t.TempDir(), "photo.jpg")
	if err := os.WriteFile(path, []byte("image"), 0o600); err != nil {
		t.Fatal(err)
	}
	notifier := &lostTextReceiptNotifier{}
	w := &Worker{notifier: notifier, recent: &workerRecentStore{}, maxUploadBytes: 1024 * 1024}
	task := (tasks.Task{ID: "text-uncertain", Kind: tasks.KindForward, Target: tasks.Target{Kind: tasks.PeerChannel, ID: 1}}).FreezeDeliveries()
	result := download.Result{Files: []download.FileResult{{Path: path}}}

	if _, err := w.deliverResult(context.Background(), &task, result, []string{path}, "post text", "", "", ""); err == nil {
		t.Fatal("an unconfirmed text send must not report success")
	}
	if len(task.Deliveries) != 1 || task.Deliveries[0].Status != tasks.DeliveryUncertain {
		t.Fatalf("delivery state = %#v, want uncertain", task.Deliveries)
	}
	if notifier.textCalls != 1 || notifier.standardMedia != 0 || notifier.mediaGroups != 0 || notifier.documents != 0 {
		t.Fatalf("send calls after text receipt loss: text=%d media=%d group=%d document=%d", notifier.textCalls, notifier.standardMedia, notifier.mediaGroups, notifier.documents)
	}
	if _, err := w.deliverResult(context.Background(), &task, result, []string{path}, "post text", "", "", ""); err == nil {
		t.Fatal("unreconciled retry must remain non-successful")
	}
	if notifier.textCalls != 1 || notifier.standardMedia != 0 {
		t.Fatal("uncertain delivery must not send text or media on automatic replay")
	}
}

func TestDeliverResultMediaFailureAfterAcceptedTextCannotDuplicateCaption(t *testing.T) {
	path := filepath.Join(t.TempDir(), "photo.jpg")
	if err := os.WriteFile(path, []byte("image"), 0o600); err != nil {
		t.Fatal(err)
	}
	notifier := &failingNotifier{}
	w := &Worker{notifier: notifier, recent: &workerRecentStore{}, maxUploadBytes: 1024 * 1024}
	task := (tasks.Task{ID: "caption-then-media-fail", Kind: tasks.KindForward, Target: tasks.Target{Kind: tasks.PeerChannel, ID: 1}}).FreezeDeliveries()
	result := download.Result{Files: []download.FileResult{{Path: path}}}
	if _, err := w.deliverResult(context.Background(), &task, result, []string{path}, "caption", "", "", ""); err == nil {
		t.Fatal("media failure after published text cannot report success")
	}
	if task.Deliveries[0].Status != tasks.DeliveryUncertain {
		t.Fatalf("delivery status = %s, want uncertain", task.Deliveries[0].Status)
	}
	if len(notifier.texts) != 1 {
		t.Fatalf("published captions = %d, want 1", len(notifier.texts))
	}
	_, _ = w.deliverResult(context.Background(), &task, result, []string{path}, "caption", "", "", "")
	if len(notifier.texts) != 1 {
		t.Fatal("uncertain media delivery must not publish caption twice")
	}
}

type secondFileReceiptFailureNotifier struct {
	recordingNotifier
	mediaAttempts int
}

func (n *secondFileReceiptFailureNotifier) SendStandardMedia(ctx context.Context, target tasks.Target, path string, protect bool) error {
	n.mediaAttempts++
	if n.mediaAttempts == 2 {
		return errors.New("second media receipt lost")
	}
	return n.recordingNotifier.SendStandardMedia(ctx, target, path, protect)
}

func TestDeliverResultSecondMediaFileFailureCannotReplayFirstFile(t *testing.T) {
	dir := t.TempDir()
	files := []download.FileResult{}
	for _, name := range []string{"first.jpg", "second.jpg"} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("image"), 0o600); err != nil {
			t.Fatal(err)
		}
		files = append(files, download.FileResult{Path: path})
	}
	notifier := &secondFileReceiptFailureNotifier{}
	w := &Worker{notifier: notifier, recent: &workerRecentStore{}, maxUploadBytes: 1024 * 1024}
	task := (tasks.Task{ID: "partial-multi-file", Kind: tasks.KindForward, Target: tasks.Target{Kind: tasks.PeerChannel, ID: 1}}).FreezeDeliveries()
	result := download.Result{Files: files}
	if _, err := w.deliverResult(context.Background(), &task, result, nil, "", "", "", ""); err == nil {
		t.Fatal("partial multi-file delivery cannot report success")
	}
	if task.Deliveries[0].Status != tasks.DeliveryUncertain {
		t.Fatalf("partial delivery status = %s, want uncertain", task.Deliveries[0].Status)
	}
	_, _ = w.deliverResult(context.Background(), &task, result, nil, "", "", "", "")
	if notifier.mediaAttempts != 2 {
		t.Fatalf("media attempts = %d, want 2 (no automatic duplicate)", notifier.mediaAttempts)
	}
}

func (u *scriptedUploader) Upload(ctx context.Context, request deliveryruntime.Request) (deliveryruntime.Result, error) {
	u.calls++
	if u.onUpload != nil {
		u.onUpload()
	}
	if u.err != nil {
		return deliveryruntime.Result{}, u.err
	}
	return deliveryruntime.Result{ExternalID: "BV1234567890", ExternalURL: "https://www.bilibili.com/video/BV1234567890", RemoteState: "-1", ReceiptVerifiedAt: time.Now().UTC()}, nil
}

func seedDeliveryLedger(t *testing.T, path, mediaPath string) (*tasks.Ledger, tasks.Task) {
	t.Helper()
	ledger, err := tasks.NewLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	task := tasks.Task{
		ID: "ledger-delivery-test", Kind: tasks.KindGet,
		Status:     tasks.StatusUploading,
		Target:     tasks.Target{Kind: tasks.PeerChannel, ID: 1},
		MediaPaths: []string{mediaPath},
		Deliveries: []tasks.Delivery{{
			TargetID: "bilibili", Platform: tasks.PlatformBilibili,
			Required: true, Status: tasks.DeliveryPending,
			Target: tasks.Target{Kind: tasks.PeerChannel, ID: 2},
		}},
	}.FreezeDeliveries()
	record := tasks.RecordForTask(task, "test", true)
	record.ArtifactPaths = []string{mediaPath}
	if _, _, err := ledger.CreateOrGet(record); err != nil {
		t.Fatal(err)
	}
	return ledger, task
}

// blockLedgerFile makes the atomic replacement fail without changing the
// durable ledger bytes. The rename is restored before the test exits.
func blockLedgerFile(t *testing.T, path string) func() {
	t.Helper()
	backup := path + ".preserved"
	if err := os.Rename(path, backup); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		_ = os.Rename(backup, path)
		t.Fatal(err)
	}
	return func() {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			t.Errorf("remove ledger write blocker: %v", err)
		}
		if err := os.Rename(backup, path); err != nil {
			t.Errorf("restore durable ledger: %v", err)
		}
	}
}

func newLedgerBackedDeliveryWorker(ledger *tasks.Ledger, uploader *scriptedUploader) *Worker {
	registry := deliveryruntime.NewRegistry()
	registry.Register(tasks.PlatformBilibili, uploader)
	return &Worker{ledger: ledger, uploaders: registry, recent: &workerRecentStore{}, maxUploadBytes: 1024 * 1024}
}

func TestDeliverResultDoesNotUploadWhenUploadingStateCannotBeSaved(t *testing.T) {
	root := t.TempDir()
	ledgerPath := filepath.Join(root, "ledger.json")
	mediaPath := filepath.Join(root, "sample.mp4")
	if err := os.WriteFile(mediaPath, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	ledger, task := seedDeliveryLedger(t, ledgerPath, mediaPath)
	uploader := &scriptedUploader{}
	w := newLedgerBackedDeliveryWorker(ledger, uploader)
	result := download.Result{Files: []download.FileResult{{Path: mediaPath}}}

	restore := blockLedgerFile(t, ledgerPath)
	_, err := w.deliverResult(context.Background(), &task, result, []string{mediaPath}, "", "", "", "")
	restore()
	if err == nil {
		t.Fatal("deliverResult must stop when the uploading state cannot be persisted")
	}
	if uploader.calls != 0 {
		t.Fatalf("upload calls = %d, want 0 when the pre-upload ledger save fails", uploader.calls)
	}
	if _, err := os.Stat(mediaPath); err != nil {
		t.Fatalf("media should remain available: %v", err)
	}
	if disk, err := tasks.NewLedger(ledgerPath); err != nil {
		t.Fatal(err)
	} else if record, ok := disk.Get(task.ID); !ok || record.Deliveries[0].Status != tasks.DeliveryPending {
		t.Fatalf("durable delivery after failed pre-upload save = %#v, want pending", record.Deliveries)
	}
}

func TestSuccessfulUploadWithResultSaveFailureRecoversUncertainWithoutRepublish(t *testing.T) {
	root := t.TempDir()
	ledgerPath := filepath.Join(root, "ledger.json")
	mediaPath := filepath.Join(root, "sample.mp4")
	if err := os.WriteFile(mediaPath, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	ledger, task := seedDeliveryLedger(t, ledgerPath, mediaPath)
	restore := func() {}
	uploader := &scriptedUploader{onUpload: func() { restore = blockLedgerFile(t, ledgerPath) }}
	w := newLedgerBackedDeliveryWorker(ledger, uploader)
	result := download.Result{Files: []download.FileResult{{Path: mediaPath}}}
	_, err := w.deliverResult(context.Background(), &task, result, []string{mediaPath}, "", "", "", "")
	restore()
	if err == nil || !deliveryruntime.IsUncertain(err) {
		t.Fatalf("result save failure after upload = %v, want uncertain", err)
	}
	if uploader.calls != 1 {
		t.Fatalf("upload calls = %d, want exactly 1", uploader.calls)
	}
	if _, err := os.Stat(mediaPath); err != nil {
		t.Fatalf("media must be retained after uncertain upload: %v", err)
	}

	restarted, err := tasks.NewLedger(ledgerPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := restarted.RecoverQueueOnStartup(time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	recovered, ok := restarted.Get(task.ID)
	if !ok || recovered.Deliveries[0].Status != tasks.DeliveryUncertain || recovered.Queue.State != tasks.QueueBlocked {
		t.Fatalf("recovered state = delivery %v queue %s, want uncertain/blocked", recovered.Deliveries, recovered.Queue.State)
	}
	// A restarted worker sees only the persisted uncertainty and cannot issue a
	// second upload for the same delivery.
	retryWorker := newLedgerBackedDeliveryWorker(restarted, uploader)
	recoveredTask := recovered.Task
	_, _ = retryWorker.deliverResult(context.Background(), &recoveredTask, result, []string{mediaPath}, "", "", "", "")
	if uploader.calls != 1 {
		t.Fatalf("upload calls after restart = %d, want 1 (no duplicate publish)", uploader.calls)
	}
}

// TestDeliverResultRecordsUncertainOutcome pins the 3-C2 rule: when an upload
// dies in a way that cannot prove the remote publish outcome (for example a
// stall kill after output went silent), the delivery is recorded as
// uncertain — never as a retryable failure, which would authorize an
// automatic retransmission.
func TestDeliverResultRecordsUncertainOutcome(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sample.mp4")
	if err := os.WriteFile(path, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	notifier := &recordingNotifier{}
	registry := deliveryruntime.NewRegistry()
	registry.Register(tasks.PlatformBilibili, &scriptedUploader{err: deliveryruntime.NewUncertainError("upload stalled: no real progress for 15m")})
	w := &Worker{notifier: notifier, recent: &workerRecentStore{}, maxUploadBytes: 1024 * 1024, uploaders: registry}

	task := (tasks.Task{ID: "uncertain-1", Kind: tasks.KindGet, Target: tasks.Target{Kind: tasks.PeerChannel, ID: 1}}).FreezeDeliveries()
	task.Deliveries = []tasks.Delivery{{
		TargetID: "bilibili",
		Platform: tasks.PlatformBilibili,
		Required: false,
		Status:   tasks.DeliveryPending,
		Target:   tasks.Target{Kind: tasks.PeerChannel, ID: 2},
	}}
	result := download.Result{Files: []download.FileResult{{Path: path}}}
	// An uncertain outcome fails the task visibly, so deliverResult reports
	// the warning as an error on purpose.
	if _, err := w.deliverResult(context.Background(), &task, result, nil, "", "", "", ""); err == nil {
		t.Fatal("an uncertain delivery must fail the task visibly")
	}
	if task.Deliveries[0].Status != tasks.DeliveryUncertain {
		t.Fatalf("delivery status = %s, want uncertain", task.Deliveries[0].Status)
	}
	if task.Deliveries[0].Error == "" {
		t.Fatal("delivery error must carry the stall detail")
	}

	// The uncertain delivery must also fail the task visibly instead of
	// leaving it pending or done.
	status, message := tasks.DeliveryOutcome(task.Deliveries)
	if status != tasks.StatusFailed {
		t.Fatalf("task status = %s, want failed for an uncertain delivery", status)
	}
	if message == "" {
		t.Fatal("the uncertain outcome must be explained in the task warning")
	}

	// And an uncertain delivery must never authorize a retry.
	record := tasks.RecordForTask(task, "telegram", true)
	record.Status = status
	record.Task.Status = status
	if record.Retryable(time.Now().UTC()) {
		t.Fatal("an uncertain delivery must not be retryable")
	}
}

// TestDeliverResultOrdinaryFailureStaysRetryable makes sure the uncertain
// path did not swallow ordinary failures.
func TestDeliverResultOrdinaryFailureStaysRetryable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sample.mp4")
	if err := os.WriteFile(path, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	notifier := &recordingNotifier{}
	registry := deliveryruntime.NewRegistry()
	registry.Register(tasks.PlatformBilibili, &scriptedUploader{err: errors.New("http 500")})
	w := &Worker{notifier: notifier, recent: &workerRecentStore{}, maxUploadBytes: 1024 * 1024, uploaders: registry}

	task := (tasks.Task{ID: "failed-1", Kind: tasks.KindGet, Target: tasks.Target{Kind: tasks.PeerChannel, ID: 1}}).FreezeDeliveries()
	task.Deliveries = []tasks.Delivery{{
		TargetID: "bilibili",
		Platform: tasks.PlatformBilibili,
		Required: false,
		Status:   tasks.DeliveryPending,
		Target:   tasks.Target{Kind: tasks.PeerChannel, ID: 2},
	}}
	if _, err := w.deliverResult(context.Background(), &task, download.Result{Files: []download.FileResult{{Path: path}}}, nil, "", "", "", ""); err != nil {
		t.Fatalf("deliverResult: %v", err)
	}
	if task.Deliveries[0].Status != tasks.DeliveryFailed {
		t.Fatalf("delivery status = %s, want failed", task.Deliveries[0].Status)
	}
}
