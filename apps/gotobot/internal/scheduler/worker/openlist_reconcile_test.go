package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	deliveryruntime "gotobot/internal/delivery"
	"gotobot/internal/scheduler/tasks"
)

type scriptedOpenListReconciler struct {
	result deliveryruntime.Result
	err    error
	calls  int
	pairs  []deliveryruntime.OpenListReconcileFile
}

func (s *scriptedOpenListReconciler) Upload(context.Context, deliveryruntime.Request) (deliveryruntime.Result, error) {
	return deliveryruntime.Result{}, errors.New("reconciliation must not upload")
}

func (s *scriptedOpenListReconciler) ReconcileOpenListFiles(_ context.Context, _ string, pairs []deliveryruntime.OpenListReconcileFile) (deliveryruntime.Result, error) {
	s.calls++
	s.pairs = append([]deliveryruntime.OpenListReconcileFile(nil), pairs...)
	return s.result, s.err
}

func newOpenListReconcileFixture(t *testing.T, remotePaths []string) (*Worker, *scriptedOpenListReconciler, string) {
	t.Helper()
	dir := t.TempDir()
	ledger, err := tasks.NewLedger(filepath.Join(dir, "ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	media := filepath.Join(dir, "clip.mp4")
	if err := os.WriteFile(media, []byte("retained media"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	record := tasks.Record{
		ID: "ol-uncertain", Status: tasks.StatusFailed, ManagedByTGBot: true,
		ArtifactPaths: []string{media}, CleanupAfter: now.Add(time.Hour),
		CreatedAt: now.Add(-time.Hour), UpdatedAt: now,
		Task: tasks.Task{ID: "ol-uncertain", Kind: tasks.KindGet, Status: tasks.StatusFailed, MediaPaths: []string{media}, CreatedAt: now, UpdatedAt: now},
		Deliveries: []tasks.Delivery{{
			TargetID: "ol:target", Platform: tasks.PlatformOpenList, Required: true,
			AccountID: "target", Status: tasks.DeliveryUncertain, Attempts: 1,
			ExternalID: "/archive/clip.mp4", RemotePaths: remotePaths,
			RemoteState: "verified:size_only", ReceiptVerifiedAt: now.Add(-time.Minute),
			Error: "upload interrupted", UpdatedAt: now,
		}},
	}
	if _, _, err := ledger.CreateOrGet(record); err != nil {
		t.Fatal(err)
	}
	script := &scriptedOpenListReconciler{}
	registry := deliveryruntime.NewRegistry()
	registry.Register(tasks.PlatformOpenList, script)
	return &Worker{ledger: ledger, uploaders: registry}, script, media
}

func TestReconcileOpenListTaskDeliveryPersistsPerFileEvidence(t *testing.T) {
	w, script, media := newOpenListReconcileFixture(t, []string{"/archive/clip.mp4"})
	verifiedAt := time.Now().UTC()
	script.result = deliveryruntime.Result{
		ExternalID: "/archive/clip.mp4", ExternalURL: "https://example.test/archive/clip.mp4",
		RemotePaths: []string{"/archive/clip.mp4"}, RemoteState: "verified:hash",
		ReceiptVerifiedAt: verifiedAt,
	}
	record, err := w.ReconcileOpenListTaskDelivery(context.Background(), "ol-uncertain", "")
	if err != nil {
		t.Fatal(err)
	}
	if script.calls != 1 || len(script.pairs) != 1 || script.pairs[0].LocalPath != media {
		t.Fatalf("reconcile pairs = %#v calls=%d", script.pairs, script.calls)
	}
	if len(record.Deliveries) != 1 || record.Deliveries[0].Status != tasks.DeliveryDone {
		t.Fatalf("delivery = %#v", record.Deliveries)
	}
	if record.Deliveries[0].RemoteState != "verified:hash" || record.Deliveries[0].Error != "" ||
		record.Deliveries[0].ReceiptVerifiedAt.IsZero() || record.Status != tasks.StatusDone || record.CleanupAfter.IsZero() {
		t.Fatalf("persisted reconciliation = %#v", record)
	}

	// A settled delivery cannot be reconciled again into a second receipt.
	if _, err := w.ReconcileOpenListTaskDelivery(context.Background(), "ol-uncertain", ""); err == nil {
		t.Fatal("settled delivery must not be reconciled twice")
	}
	if script.calls != 1 {
		t.Fatalf("reconcile calls = %d", script.calls)
	}
}

func TestReconcileOpenListTaskDeliveryKeepsUncertainOnFailure(t *testing.T) {
	w, script, _ := newOpenListReconcileFixture(t, []string{"/archive/clip.mp4"})
	script.err = errors.New("driver hash differs")
	record, err := w.ReconcileOpenListTaskDelivery(context.Background(), "ol-uncertain", "ol:target")
	if err == nil || !strings.Contains(err.Error(), "driver hash differs") {
		t.Fatalf("expected reconciliation failure, got %v", err)
	}
	if len(record.Deliveries) != 1 || record.Deliveries[0].Status != tasks.DeliveryUncertain {
		t.Fatalf("failed reconciliation must keep the delivery frozen: %#v", record.Deliveries)
	}
	if !strings.Contains(record.Deliveries[0].Error, "driver hash differs") ||
		record.Deliveries[0].RemoteState != "" || !record.Deliveries[0].ReceiptVerifiedAt.IsZero() {
		t.Fatalf("weak receipt was not cleared on failure: %#v", record.Deliveries[0])
	}
}

func TestReconcileOpenListTaskDeliveryFallsBackToSinglePersistedPath(t *testing.T) {
	w, script, _ := newOpenListReconcileFixture(t, nil)
	script.result = deliveryruntime.Result{ExternalID: "/archive/clip.mp4", RemotePaths: []string{"/archive/clip.mp4"}, RemoteState: "verified:hash", ReceiptVerifiedAt: time.Now().UTC()}
	if _, err := w.ReconcileOpenListTaskDelivery(context.Background(), "ol-uncertain", ""); err != nil {
		t.Fatal(err)
	}
	if len(script.pairs) != 1 || script.pairs[0].RemotePath != "/archive/clip.mp4" {
		t.Fatalf("legacy fallback pairs = %#v", script.pairs)
	}
}

func TestOpenListReconcilePairsRejectsMissingOriginalMediaWithCompactedPaths(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing.mp4")
	retained := filepath.Join(dir, "retained.mp4")
	if err := os.WriteFile(retained, []byte("retained media"), 0o600); err != nil {
		t.Fatal(err)
	}
	if pairs, err := openListReconcilePairs(
		[]string{missing, retained},
		[]string{"/archive/retained.mp4"},
		"",
	); err == nil {
		t.Fatalf("compacted evidence incorrectly reconciled missing original media: %#v", pairs)
	}
}

// TestReconcileOpenListSharedArtifactScheduledAndCleanedAfterRelease pins the
// rule shared with ProcessForward: reconciliation registers the deadline even
// when the file is shared (the janitor guards deletion), so a released share is
// reclaimed after the window instead of leaking forever.
func TestReconcileOpenListSharedArtifactScheduledAndCleanedAfterRelease(t *testing.T) {
	dir := t.TempDir()
	ledger, err := tasks.NewLedger(filepath.Join(dir, "ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	media := filepath.Join(dir, "clip.mp4")
	if err := os.WriteFile(media, []byte("retained media"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	record := tasks.Record{
		ID: "ol-shared", Status: tasks.StatusFailed, ManagedByTGBot: true,
		ArtifactPaths: []string{media}, CreatedAt: now.Add(-time.Hour), UpdatedAt: now,
		Task: tasks.Task{ID: "ol-shared", Kind: tasks.KindGet, Status: tasks.StatusFailed, MediaPaths: []string{media}, CreatedAt: now, UpdatedAt: now},
		Deliveries: []tasks.Delivery{{
			TargetID: "ol:target", Platform: tasks.PlatformOpenList, Required: true,
			AccountID: "target", Status: tasks.DeliveryUncertain, Attempts: 1,
			ExternalID: "/archive/clip.mp4", RemotePaths: []string{"/archive/clip.mp4"},
			RemoteState: "verified:size_only", ReceiptVerifiedAt: now.Add(-time.Minute),
			Error: "upload interrupted", UpdatedAt: now,
		}},
	}
	if _, _, err := ledger.CreateOrGet(record); err != nil {
		t.Fatal(err)
	}
	sharer := tasks.Task{ID: "ol-sharer", Kind: tasks.KindForward, MediaPaths: []string{media}, Target: tasks.Target{Kind: tasks.PeerChannel, ID: 9}}
	if _, _, err := ledger.CreateOrGet(tasks.RecordForTask(sharer, "replay", false)); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Update("ol-sharer", func(r *tasks.Record) {
		r.Status = tasks.StatusUploading
		r.ArtifactPaths = []string{media}
	}); err != nil {
		t.Fatal(err)
	}

	script := &scriptedOpenListReconciler{result: deliveryruntime.Result{
		ExternalID: "/archive/clip.mp4", RemotePaths: []string{"/archive/clip.mp4"},
		RemoteState: "verified:hash", ReceiptVerifiedAt: time.Now().UTC(),
	}}
	registry := deliveryruntime.NewRegistry()
	registry.Register(tasks.PlatformOpenList, script)
	w := &Worker{ledger: ledger, uploaders: registry}

	got, err := w.ReconcileOpenListTaskDelivery(context.Background(), "ol-shared", "")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != tasks.StatusDone || got.CleanupAfter.IsZero() {
		t.Fatalf("reconciled shared artifact must be scheduled: %#v", got)
	}

	janitor := tasks.NewJanitor(ledger, filepath.Dir(media), time.Minute)
	if err := janitor.CleanExpired(got.CleanupAfter.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(media); err != nil {
		t.Fatalf("shared artifact removed before release: %v", err)
	}
	if _, err := ledger.Update("ol-sharer", func(r *tasks.Record) {
		r.Status = tasks.StatusCleaned
		r.ArtifactPaths = nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := janitor.CleanExpired(got.CleanupAfter.Add(2 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(media); !os.IsNotExist(err) {
		t.Fatalf("released shared artifact was not cleaned up: %v", err)
	}
}
