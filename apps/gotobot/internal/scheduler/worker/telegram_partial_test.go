package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	deliveryruntime "gotobot/internal/delivery"
	"gotobot/internal/media/download"
	"gotobot/internal/scheduler/tasks"
	"gotobot/internal/delivery/telegram"
)

type partialPublishNotifier struct {
	recordingNotifier
	mediaCalls, groupCalls, documentCalls    int
	failMediaAt, failGroupAt, failDocumentAt int
	groupErr                                 error
	sendErr                                  error
}

func (n *partialPublishNotifier) failure() error {
	if n.sendErr != nil {
		return n.sendErr
	}
	return errors.New("simulated pre-publish failure")
}

func (n *partialPublishNotifier) SendStandardMedia(ctx context.Context, target tasks.Target, path string, protect bool) error {
	n.mediaCalls++
	if n.mediaCalls == n.failMediaAt {
		return n.failure()
	}
	return n.recordingNotifier.SendStandardMedia(ctx, target, path, protect)
}

func (n *partialPublishNotifier) SendMediaGroup(ctx context.Context, target tasks.Target, paths []string, protect bool) error {
	n.groupCalls++
	if n.groupErr != nil {
		return n.groupErr
	}
	if n.groupCalls == n.failGroupAt {
		return n.failure()
	}
	return n.recordingNotifier.SendMediaGroup(ctx, target, paths, protect)
}

func (n *partialPublishNotifier) SendReplayDocument(ctx context.Context, target tasks.Target, path, _ string, protect bool) error {
	return n.SendDocument(ctx, target, path, protect)
}

func (n *partialPublishNotifier) SendDocument(ctx context.Context, target tasks.Target, path string, protect bool) error {
	n.documentCalls++
	if n.documentCalls == n.failDocumentAt {
		return n.failure()
	}
	return n.recordingNotifier.SendDocument(ctx, target, path, protect)
}

func (n *partialPublishNotifier) attempts() int {
	return n.mediaCalls + n.groupCalls + n.documentCalls
}

func TestTelegramDirectoryPartialPublicationPersistsAcrossRestart(t *testing.T) {
	for _, tt := range []struct {
		name              string
		images, documents int
		notifier          partialPublishNotifier
		want              tasks.DeliveryStatus
	}{
		{"second album", 20, 0, partialPublishNotifier{failGroupAt: 2}, tasks.DeliveryUncertain},
		{"album then single", 11, 0, partialPublishNotifier{failMediaAt: 1}, tasks.DeliveryUncertain},
		{"fallback second item", 2, 0, partialPublishNotifier{groupErr: telegram.NewRecoverableAlbumError(errors.New("MEDIA_INVALID")), failMediaAt: 2}, tasks.DeliveryUncertain},
		{"media then document", 1, 1, partialPublishNotifier{failDocumentAt: 1}, tasks.DeliveryUncertain},
		{"second document", 0, 2, partialPublishNotifier{failDocumentAt: 2}, tasks.DeliveryUncertain},
		{"archive delivery", 6, 0, partialPublishNotifier{failDocumentAt: 1}, tasks.DeliveryUncertain},
		{"single lost receipt", 1, 0, partialPublishNotifier{failMediaAt: 1, sendErr: deliveryruntime.NewUncertainError("receipt lost")}, tasks.DeliveryUncertain},
		{"first pre-publish failure", 1, 0, partialPublishNotifier{failMediaAt: 1}, tasks.DeliveryFailed},
	} {
		t.Run(tt.name, func(t *testing.T) {
			media := t.TempDir()
			for i := 0; i < tt.images; i++ {
				if err := os.WriteFile(filepath.Join(media, fmt.Sprintf("image-%02d.jpg", i)), []byte("image"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			for i := 0; i < tt.documents; i++ {
				if err := os.WriteFile(filepath.Join(media, fmt.Sprintf("document-%02d.txt", i)), []byte("document"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			ledgerPath := filepath.Join(t.TempDir(), "ledger.json")
			ledger, err := tasks.NewLedger(ledgerPath)
			if err != nil {
				t.Fatal(err)
			}
			task := (tasks.Task{ID: "directory-partial", Kind: tasks.KindForward, Status: tasks.StatusPending,
				Target: tasks.Target{Kind: tasks.PeerChannel, ID: 1}, MediaPaths: []string{media}}).FreezeDeliveries()
			record := tasks.RecordForTask(task, "test", false)
			record.ArtifactPaths = []string{media}
			if _, _, err := ledger.CreateOrGet(record); err != nil {
				t.Fatal(err)
			}
			notifier := &tt.notifier
			w := &Worker{notifier: notifier, ledger: ledger, recent: &workerRecentStore{}, maxUploadBytes: 1024 * 1024}
			result := download.Result{Files: []download.FileResult{{Path: media}}}
			if _, err := w.deliverResult(context.Background(), &task, result, []string{media}, "", "", "", ""); err == nil {
				t.Fatal("failed publication must not report success")
			}
			if got := task.Deliveries[0].Status; got != tt.want {
				t.Fatalf("status = %s, want %s", got, tt.want)
			}
			if _, err := os.Stat(media); err != nil {
				t.Fatalf("source media was not retained: %v", err)
			}
			reopened, err := tasks.NewLedger(ledgerPath)
			if err != nil {
				t.Fatal(err)
			}
			persisted, ok := reopened.Get(task.ID)
			if !ok || persisted.Deliveries[0].Status != tt.want {
				t.Fatalf("durable status = %#v, want %s", persisted.Deliveries, tt.want)
			}
			if tt.want != tasks.DeliveryUncertain {
				return
			}
			if _, _, err := reopened.RecoverQueueOnStartup(time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
			recovered, _ := reopened.Get(task.ID)
			before := notifier.attempts()
			retry := &Worker{notifier: notifier, ledger: reopened, recent: &workerRecentStore{}, maxUploadBytes: 1024 * 1024}
			_, _ = retry.deliverResult(context.Background(), &recovered.Task, result, []string{media}, "", "", "", "")
			if notifier.attempts() != before {
				t.Fatal("uncertain directory was republished after restart")
			}
			if got := recovered.SourceDisposition(time.Now().UTC()); got == tasks.DispositionCallerMayDelete {
				t.Fatal("uncertain source was released for deletion")
			}
		})
	}
}

func TestTelegramSplitFailureAfterAcceptedPartIsUncertain(t *testing.T) {
	for _, mode := range []string{"second upload", "second cut", "missav second upload"} {
		t.Run(mode, func(t *testing.T) {
			media := filepath.Join(t.TempDir(), "video.mp4")
			if err := os.WriteFile(media, bytesOf(25), 0o600); err != nil {
				t.Fatal(err)
			}
			notifier := &partialPublishNotifier{}
			if mode != "second cut" {
				notifier.failMediaAt = 2
			}
			cuts := 0
			runner := func(_ context.Context, name string, args ...string) (string, error) {
				if name == "fake-ffprobe" {
					return "100", nil
				}
				output := args[len(args)-1]
				if strings.Contains(output, "%03d") {
					for i := 0; i < 2; i++ {
						if err := os.WriteFile(strings.ReplaceAll(output, "%03d", fmt.Sprintf("%03d", i)), bytesOf(10), 0o600); err != nil {
							return "", err
						}
					}
					return "", nil
				}
				cuts++
				if mode == "second cut" && cuts == 2 {
					return "", errors.New("simulated ffmpeg failure")
				}
				return "", os.WriteFile(output, bytesOf(10), 0o600)
			}
			w := &Worker{notifier: notifier, maxUploadBytes: 10, ffmpegPath: "fake-ffmpeg", ffprobePath: "fake-ffprobe", externalRunner: runner}
			var err error
			if mode == "missav second upload" {
				err = w.splitAndUploadMissAV(context.Background(), tasks.Task{}, media, missAVSplitThreshold*2)
			} else {
				err = w.splitAndUpload(context.Background(), tasks.Task{}, media, 25, false)
			}
			if !deliveryruntime.IsUncertain(err) {
				t.Fatalf("partial split outcome = %v, want uncertain", err)
			}
			if _, err := os.Stat(media); err != nil {
				t.Fatalf("original video must survive a partial split upload: %v", err)
			}
		})
	}
}
