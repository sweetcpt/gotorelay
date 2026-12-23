package worker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	deliveryruntime "gotobot/internal/delivery"
	"gotobot/internal/delivery/telegram"
	"gotobot/internal/media/download"
	"gotobot/internal/scheduler/tasks"
)

type archiveCardUploader struct{ result deliveryruntime.Result }

func (u *archiveCardUploader) Upload(context.Context, deliveryruntime.Request) (deliveryruntime.Result, error) {
	return u.result, nil
}

type archiveCardNotifier struct {
	recordingNotifier
	cards   []telegram.ArchiveCard
	targets []tasks.Target
}

func (n *archiveCardNotifier) SendArchiveCard(_ context.Context, target tasks.Target, card telegram.ArchiveCard) error {
	n.cards = append(n.cards, card)
	n.targets = append(n.targets, target)
	return nil
}

func TestArchiveCardSentOnceInBothEventModes(t *testing.T) {
	for _, eventsConfigured := range []bool{false, true} {
		name := "events-disabled"
		if eventsConfigured {
			name = "events-enabled"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			media := filepath.Join(dir, "clip.mp4")
			if err := os.WriteFile(media, []byte("media"), 0o600); err != nil {
				t.Fatal(err)
			}
			ledger, err := tasks.NewLedger(filepath.Join(dir, "ledger.json"))
			if err != nil {
				t.Fatal(err)
			}
			requester := tasks.Target{Kind: tasks.PeerUser, ID: 3}
			uploader := &archiveCardUploader{result: deliveryruntime.Result{
				ExternalID:        "/Archive/clip.mp4",
				RemotePaths:       []string{"/Archive/clip.mp4"},
				RemoteState:       "verified:hash",
				OpenListWebURL:    "https://play.example.com/Archive/clip.mp4",
				OpenListFiles:     []tasks.OpenListFileLink{{RemotePath: "/Archive/clip.mp4", DirectURL: "https://play.example.com/d/Archive/clip.mp4?sign=sig"}},
				ReceiptVerifiedAt: time.Now().UTC(),
			}}
			registry := deliveryruntime.NewRegistry()
			registry.Register(tasks.PlatformOpenList, uploader)
			notifier := &archiveCardNotifier{}
			w := &Worker{ledger: ledger, uploaders: registry, notifier: notifier, recent: &workerRecentStore{}, maxUploadBytes: 1 << 20}
			if eventsConfigured {
				w.events = &eventCapture{}
			}
			task := tasks.Task{
				ID: "archive-card-task", Kind: tasks.KindGet, Target: requester, UserID: 3,
				URL: "https://example.com/video", Status: tasks.StatusUploading,
				Deliveries: []tasks.Delivery{{
					TargetID: "openlist:openlist-gdrive", Platform: tasks.PlatformOpenList, AccountID: "openlist-gdrive",
					RemoteDir: "Archive", ArchiveNotify: true, Required: true, Status: tasks.DeliveryPending,
				}},
			}.FreezeDeliveries()
			record := tasks.RecordForTask(task, "test", true)
			record.ArtifactPaths = []string{media}
			if _, _, err := ledger.CreateOrGet(record); err != nil {
				t.Fatal(err)
			}
			result := download.Result{Files: []download.FileResult{{Path: media}}}

			if _, err := w.deliverResult(context.Background(), &task, result, []string{media}, "", "", "", ""); err != nil {
				t.Fatal(err)
			}
			if len(notifier.cards) != 1 || notifier.targets[0].ID != requester.ID {
				t.Fatalf("cards=%d targets=%#v", len(notifier.cards), notifier.targets)
			}
			card := notifier.cards[0]
			for _, want := range []string{
				`href="https://example.com/video">原链接</a>`,
				`href="https://play.example.com/Archive/clip.mp4">OpenList 网页</a>`,
				`href="https://play.example.com/d/Archive/clip.mp4?sign=sig">VLC 直链</a>`,
				"\n\n#tgbot #归档",
			} {
				if !strings.Contains(card.Text, want) {
					t.Fatalf("card text missing %q: %q", want, card.Text)
				}
			}
			if strings.Contains(card.Text, ">https://") || strings.Count(card.Text, "#tgbot") != 1 || strings.Count(card.Text, "#归档") != 1 {
				t.Fatalf("card must use compact entity links and deduped tags: %q", card.Text)
			}
			if card.DirectURL != "https://play.example.com/d/Archive/clip.mp4?sign=sig" || card.WebURL == "" {
				t.Fatalf("card buttons = %#v", card)
			}
			if !task.Deliveries[0].ArchiveNotified {
				t.Fatal("archive notified flag was not persisted on delivery")
			}
			persisted, ok := ledger.Get(task.ID)
			if !ok || !persisted.Deliveries[0].ArchiveNotified {
				t.Fatalf("ledger did not persist archive notified flag: %#v", persisted)
			}

			// A second pass with the settled record must not send a duplicate card.
			recovered := task
			recovered.Deliveries = persisted.Deliveries
			if _, err := w.deliverResult(context.Background(), &recovered, result, []string{media}, "", "", "", ""); err != nil {
				t.Fatal(err)
			}
			if len(notifier.cards) != 1 {
				t.Fatalf("duplicate archive card sent: %d", len(notifier.cards))
			}
		})
	}
}
