package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gotobot/internal/media/download"
	"gotobot/internal/scheduler/queue"
	"gotobot/internal/scheduler/tasks"
	"gotobot/internal/delivery/telegram"
)

type failingNotifier struct{ recordingNotifier }

func (*failingNotifier) SendStandardMedia(context.Context, tasks.Target, string, bool) error {
	return errors.New("telegram unavailable")
}

type recordingNotifier struct {
	standardMedia int
	standardPaths []string
	documents     int
	mediaGroups   int
	texts         []string
	replayDocs    []replayDocumentCall
	replayMedia   []replayMediaCall
}

type replayDocumentCall struct {
	path    string
	caption string
}

type replayMediaCall struct {
	path    string
	caption string
}

type selectiveNotifier struct {
	recordingNotifier
	failTargetID int64
}

type albumFailureNotifier struct {
	recordingNotifier
	groupCalls int
	mediaPaths []string
	groupErr   error
}

type workerRecentStore struct{}

func (*workerRecentStore) Upsert(tasks.Task) error { return nil }

func (n *recordingNotifier) SendText(_ context.Context, _ tasks.Target, text string) error {
	n.texts = append(n.texts, text)
	return nil
}
func (*recordingNotifier) SendProgress(context.Context, tasks.Target, string) error { return nil }
func (n *recordingNotifier) SendStandardMedia(_ context.Context, _ tasks.Target, path string, _ bool) error {
	n.standardMedia++
	n.standardPaths = append(n.standardPaths, filepath.Base(path))
	return nil
}
func (n *recordingNotifier) SendDocument(context.Context, tasks.Target, string, bool) error {
	n.documents++
	return nil
}
func (n *recordingNotifier) SendReplayDocument(_ context.Context, _ tasks.Target, path, caption string, _ bool) error {
	n.replayDocs = append(n.replayDocs, replayDocumentCall{path: filepath.Base(path), caption: caption})
	return nil
}
func (n *recordingNotifier) SendReplayMedia(_ context.Context, _ tasks.Target, path, caption string, _ bool) error {
	n.replayMedia = append(n.replayMedia, replayMediaCall{path: filepath.Base(path), caption: caption})
	return nil
}
func (n *recordingNotifier) SendMediaGroup(context.Context, tasks.Target, []string, bool) error {
	n.mediaGroups++
	return nil
}
func (*recordingNotifier) SendExternalURL(context.Context, tasks.Target, string, bool) error {
	return nil
}

type sequentialSplitRunner struct {
	t            *testing.T
	ffmpegCalls  int
	previousPart string
}

func (r *sequentialSplitRunner) run(_ context.Context, name string, args ...string) (string, error) {
	if name == "fake-ffprobe" {
		return "100", nil
	}
	if name != "fake-ffmpeg" {
		r.t.Fatalf("unexpected external command %q", name)
	}
	r.ffmpegCalls++
	if r.previousPart != "" {
		if _, err := os.Stat(r.previousPart); err == nil {
			r.t.Fatalf("previous part still exists when next part started: %s", r.previousPart)
		}
	}
	output := args[len(args)-1]
	sizes := []int{10, 10, 5}
	if strings.Contains(output, "%03d") {
		for index, size := range sizes {
			part := strings.Replace(output, "%03d", fmt.Sprintf("%03d", index), 1)
			if err := os.WriteFile(part, bytesOf(size), 0o600); err != nil {
				r.t.Fatal(err)
			}
		}
		return "", nil
	}
	index := r.ffmpegCalls - 1
	if index >= len(sizes) {
		r.t.Fatalf("generated too many parts: %d", r.ffmpegCalls)
	}
	if err := os.WriteFile(output, bytesOf(sizes[index]), 0o600); err != nil {
		r.t.Fatal(err)
	}
	r.previousPart = output
	return "", nil
}

func bytesOf(size int) []byte { return []byte(strings.Repeat("x", size)) }

func TestSplitAndUploadCutsUploadsAndDeletesOnePartAtATime(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "large.mp4")
	if err := os.WriteFile(path, bytesOf(25), 0o600); err != nil {
		t.Fatal(err)
	}
	notifier := &recordingNotifier{}
	runner := &sequentialSplitRunner{t: t}
	w := &Worker{
		notifier:       notifier,
		ffmpegPath:     "fake-ffmpeg",
		ffprobePath:    "fake-ffprobe",
		maxUploadBytes: 10,
		externalRunner: runner.run,
	}
	if err := w.splitAndUpload(context.Background(), tasks.Task{}, path, 25, false); err != nil {
		t.Fatalf("splitAndUpload: %v", err)
	}
	if runner.ffmpegCalls != 3 {
		t.Fatalf("ffmpeg calls = %d, want 3 (one part per call)", runner.ffmpegCalls)
	}
	if got, want := fmt.Sprint(notifier.standardPaths), "[part-000.mp4 part-001.mp4 part-002.mp4]"; got != want {
		t.Fatalf("uploaded parts = %s, want %s", got, want)
	}
	if _, err := os.Stat(filepath.Join(dir, ".parts-large")); !os.IsNotExist(err) {
		t.Fatalf("split directory remains: %v", err)
	}
}

func (n *selectiveNotifier) SendStandardMedia(_ context.Context, target tasks.Target, _ string, _ bool) error {
	n.standardMedia++
	if target.ID == n.failTargetID {
		return errors.New("telegram unavailable")
	}
	return nil
}

func (n *albumFailureNotifier) SendMediaGroup(context.Context, tasks.Target, []string, bool) error {
	n.groupCalls++
	return n.groupErr
}

func (n *albumFailureNotifier) SendStandardMedia(_ context.Context, _ tasks.Target, path string, _ bool) error {
	n.mediaPaths = append(n.mediaPaths, filepath.Base(path))
	return nil
}

func TestProcessAndUploadFallsBackOnceAfterRecoverableAlbumError(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"01.jpg", "02.mp4"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("media"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	notifier := &albumFailureNotifier{groupErr: telegram.NewRecoverableAlbumError(errors.New("MEDIA_EMPTY"))}
	w := &Worker{notifier: notifier, maxUploadBytes: 1024 * 1024}

	if err := w.processAndUpload(context.Background(), tasks.Task{}, dir, false); err != nil {
		t.Fatalf("processAndUpload: %v", err)
	}
	if notifier.groupCalls != 1 {
		t.Fatalf("album calls = %d, want 1", notifier.groupCalls)
	}
	if got, want := fmt.Sprint(notifier.mediaPaths), "[01.jpg 02.mp4]"; got != want {
		t.Fatalf("fallback order = %s, want %s", got, want)
	}
}

func TestDeliverReplaySendsEveryAttachmentAsPreviewableMediaWithTime(t *testing.T) {
	dir := t.TempDir()
	paths := []string{filepath.Join(dir, "one.jpg"), filepath.Join(dir, "two.mp4"), filepath.Join(dir, "note.txt")}
	for _, path := range paths {
		if err := os.WriteFile(path, []byte("media"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	notifier := &recordingNotifier{}
	w := &Worker{notifier: notifier}
	const fullCaption = "#示例成员10\n2026-08-10 19:18:02 JST\noriginal text"
	const mediaCaption = "#示例成员10\n2026-08-10 19:18:02 JST"
	if err := w.DeliverReplay(context.Background(), tasks.Target{Kind: tasks.PeerChannel, ID: 42}, fullCaption, mediaCaption, paths); err != nil {
		t.Fatalf("DeliverReplay: %v", err)
	}
	if len(notifier.texts) != 0 || notifier.mediaGroups != 0 || notifier.standardMedia != 0 || notifier.documents != 0 || len(notifier.replayDocs) != 0 {
		t.Fatalf("replay did not use preview media transport: texts=%d group=%d standard=%d documents=%d forced_docs=%d", len(notifier.texts), notifier.mediaGroups, notifier.standardMedia, notifier.documents, len(notifier.replayDocs))
	}
	if got, want := len(notifier.replayMedia), len(paths); got != want {
		t.Fatalf("preview replay media = %d, want %d", got, want)
	}
	for index, call := range notifier.replayMedia {
		wantCaption := mediaCaption
		if index == 0 {
			wantCaption = fullCaption
		}
		if call.caption != wantCaption {
			t.Fatalf("preview media %d caption = %q, want %q", index+1, call.caption, wantCaption)
		}
	}
}

func TestDeliverReplaySendsFormattedTextWhenNoMedia(t *testing.T) {
	notifier := &recordingNotifier{}
	w := &Worker{notifier: notifier}
	const text = "#示例成员10\n2026-08-10 19:18:02 JST\noriginal text"
	if err := w.DeliverReplay(context.Background(), tasks.Target{Kind: tasks.PeerChannel, ID: 42}, text, "#示例成员10\n2026-08-10 19:18:02 JST", nil); err != nil {
		t.Fatalf("DeliverReplay: %v", err)
	}
	if got, want := fmt.Sprint(notifier.texts), "["+text+"]"; got != want {
		t.Fatalf("replay text = %q, want %q", got, want)
	}
	if len(notifier.replayDocs) != 0 {
		t.Fatalf("text-only replay sent %d documents", len(notifier.replayDocs))
	}
}

func TestDeliverReplaySendsLongBodyBeforeOriginalDocuments(t *testing.T) {
	dir := t.TempDir()
	paths := []string{filepath.Join(dir, "one.jpg"), filepath.Join(dir, "two.mp4")}
	for _, path := range paths {
		if err := os.WriteFile(path, []byte("media"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	notifier := &recordingNotifier{}
	w := &Worker{notifier: notifier}
	text := "#示例成员10\n2026-08-10 19:18:02 JST\n" + strings.Repeat("長", 1100)
	const mediaCaption = "#示例成员10\n2026-08-10 19:18:02 JST"
	if err := w.DeliverReplay(context.Background(), tasks.Target{Kind: tasks.PeerChannel, ID: 42}, text, mediaCaption, paths); err != nil {
		t.Fatalf("DeliverReplay: %v", err)
	}
	if got, want := fmt.Sprint(notifier.texts), "["+text+"]"; got != want {
		t.Fatalf("long replay text = %q, want %q", got, want)
	}
	for index, call := range notifier.replayMedia {
		if call.caption != mediaCaption {
			t.Fatalf("long replay document %d caption = %q, want %q", index+1, call.caption, mediaCaption)
		}
	}
}

func TestProcessAndUploadDoesNotDuplicateVideoAsDocument(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sample.mp4")
	if err := os.WriteFile(path, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	notifier := &recordingNotifier{}
	w := &Worker{notifier: notifier, maxUploadBytes: 1024 * 1024}

	if err := w.processAndUpload(context.Background(), tasks.Task{}, path, false); err != nil {
		t.Fatal(err)
	}
	if notifier.standardMedia != 1 {
		t.Fatalf("standard media sends = %d, want 1", notifier.standardMedia)
	}
	if notifier.documents != 0 {
		t.Fatalf("document sends = %d, want 0", notifier.documents)
	}
}

func TestProcessForwardRecordsExternalFileWithoutTakingDeletionOwnership(t *testing.T) {
	ledger, err := tasks.NewLedger(filepath.Join(t.TempDir(), "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "recording.mp4")
	if err := os.WriteFile(path, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	task := tasks.Task{ID: "forward-1", Kind: tasks.KindForward, Target: tasks.Target{Kind: tasks.PeerChannel, ID: 1}, MediaPaths: []string{path}}
	if _, _, err := ledger.CreateOrGet(tasks.RecordForTask(task, "forward", false)); err != nil {
		t.Fatal(err)
	}
	w := &Worker{notifier: &recordingNotifier{}, recent: &workerRecentStore{}, ledger: ledger, maxUploadBytes: 1024 * 1024}
	if err := w.ProcessForward(context.Background(), &task); err != nil {
		t.Fatal(err)
	}
	record, found := ledger.Get(task.ID)
	if !found || record.Status != tasks.StatusDone || record.ManagedByTGBot || len(record.ArtifactPaths) != 1 {
		t.Fatalf("ledger record = %#v", record)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("external file deleted: %v", err)
	}
	if !record.CleanupAfter.IsZero() {
		t.Fatalf("external forward must not be given a bot cleanup deadline: %s", record.CleanupAfter)
	}
}

// managedForwardFixture creates the exact shape a collector-produced forward
// has: bot-owned media, a stable producer identity, and a frozen Telegram route.
func managedForwardFixture(t *testing.T, id string) (*tasks.Ledger, tasks.Task, string) {
	t.Helper()
	root := t.TempDir()
	ledger, err := tasks.NewLedger(filepath.Join(root, "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, id+".mp4")
	if err := os.WriteFile(path, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	task := tasks.Task{
		ID: id, Kind: tasks.KindForward,
		Target:          tasks.Target{Kind: tasks.PeerChannel, ID: 1},
		MediaPaths:      []string{path},
		SourceOwnership: tasks.SourceOwnedByTGBot,
		ProducerID:      "collector",
		ExternalKey:     id,
		PayloadClass:    tasks.PayloadMedia,
		Status:          tasks.StatusPending,
	}
	if _, _, err := ledger.CreateOrGet(tasks.RecordForTask(task, "collector", true)); err != nil {
		t.Fatal(err)
	}
	return ledger, task, path
}

func TestProcessForwardManagedSuccessSchedulesTwoHourCleanup(t *testing.T) {
	ledger, task, artifact := managedForwardFixture(t, "forward-managed")
	w := &Worker{notifier: &recordingNotifier{}, recent: &workerRecentStore{}, ledger: ledger, maxUploadBytes: 1024 * 1024}

	if err := w.ProcessForward(context.Background(), &task); err != nil {
		t.Fatal(err)
	}
	record, found := ledger.Get(task.ID)
	if !found || record.Status != tasks.StatusDone {
		t.Fatalf("forward record = %#v", record)
	}
	if record.CleanupAfter.IsZero() {
		t.Fatal("managed forward success must persist a cleanup deadline")
	}
	if delta := time.Until(record.CleanupAfter); delta < tasks.DefaultManagedArtifactRetention-time.Minute || delta > tasks.DefaultManagedArtifactRetention+5*time.Second {
		t.Fatalf("cleanup after = %s, want ~%s", record.CleanupAfter, tasks.DefaultManagedArtifactRetention)
	}

	// The deadline is a retention window, not an instruction to delete from the
	// upload callback: the file must still exist before it expires.
	janitor := tasks.NewJanitor(ledger, filepath.Dir(artifact), time.Minute)
	if err := janitor.CleanExpired(record.CleanupAfter.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(artifact); err != nil {
		t.Fatalf("artifact removed before its deadline: %v", err)
	}

	// After the deadline only this record's own file is removed.
	if err := janitor.CleanExpired(record.CleanupAfter.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(artifact); !os.IsNotExist(err) {
		t.Fatalf("expired artifact still exists: %v", err)
	}
	cleaned, _ := ledger.Get(task.ID)
	if cleaned.Status != tasks.StatusCleaned {
		t.Fatalf("cleaned record status = %s, want %s", cleaned.Status, tasks.StatusCleaned)
	}
}

func TestProcessForwardSchedulesCleanupWhenLastReceiptArrivesLater(t *testing.T) {
	ledger, task, _ := managedForwardFixture(t, "forward-late-receipt")
	task = task.FreezeDeliveries()
	// The first target already published in an earlier pass. The remaining
	// required target is the last receipt this pass must settle.
	task.Deliveries = []tasks.Delivery{
		{
			TargetID: "first", DisplayName: "First", Required: true,
			Target:   tasks.Target{Kind: tasks.PeerChannel, ID: 1},
			Platform: tasks.PlatformTelegram, Status: tasks.DeliverySuccess,
			Attempts: 1, UpdatedAt: time.Now().UTC(),
		},
		{
			TargetID: "last", DisplayName: "Last", Required: true,
			Target:   tasks.Target{Kind: tasks.PeerChannel, ID: 2},
			Platform: tasks.PlatformTelegram, Status: tasks.DeliveryPending,
		},
	}
	if _, err := ledger.Update(task.ID, func(record *tasks.Record) {
		record.Deliveries = append([]tasks.Delivery(nil), task.Deliveries...)
	}); err != nil {
		t.Fatal(err)
	}
	notifier := &recordingNotifier{}
	w := &Worker{notifier: notifier, recent: &workerRecentStore{}, ledger: ledger, maxUploadBytes: 1024 * 1024}

	if err := w.ProcessForward(context.Background(), &task); err != nil {
		t.Fatal(err)
	}
	if notifier.standardMedia != 1 {
		t.Fatalf("uploads = %d, want only the last pending target", notifier.standardMedia)
	}
	record, _ := ledger.Get(task.ID)
	if record.Status != tasks.StatusDone || record.CleanupAfter.IsZero() {
		t.Fatalf("last-receipt completion = %#v", record)
	}
}

func TestProcessForwardDoesNotScheduleCleanupUntilEveryRequiredReceiptIsVerified(t *testing.T) {
	ledger, task, artifact := managedForwardFixture(t, "forward-incomplete")
	task = task.FreezeDeliveries()
	task.Deliveries = []tasks.Delivery{
		{
			TargetID: "done", DisplayName: "Done", Required: true,
			Target:   tasks.Target{Kind: tasks.PeerChannel, ID: 1},
			Platform: tasks.PlatformTelegram, Status: tasks.DeliverySuccess,
			Attempts: 1, UpdatedAt: time.Now().UTC(),
		},
		{
			TargetID: "skipped", DisplayName: "Skipped", Required: true,
			Target:   tasks.Target{Kind: tasks.PeerChannel, ID: 2},
			Platform: tasks.PlatformTelegram, Status: tasks.DeliverySkipped,
		},
	}
	if _, err := ledger.Update(task.ID, func(record *tasks.Record) {
		record.Deliveries = append([]tasks.Delivery(nil), task.Deliveries...)
	}); err != nil {
		t.Fatal(err)
	}
	w := &Worker{notifier: &recordingNotifier{}, recent: &workerRecentStore{}, ledger: ledger, maxUploadBytes: 1024 * 1024}

	if err := w.ProcessForward(context.Background(), &task); err != nil {
		t.Fatal(err)
	}
	record, _ := ledger.Get(task.ID)
	if !record.CleanupAfter.IsZero() {
		t.Fatalf("incomplete required receipt got a cleanup deadline: %#v", record)
	}
	janitor := tasks.NewJanitor(ledger, filepath.Dir(artifact), time.Minute)
	if err := janitor.CleanExpired(time.Now().UTC().Add(48 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(artifact); err != nil {
		t.Fatalf("incomplete receipt artifact was removed: %v", err)
	}
}

func TestProcessForwardSchedulesCleanupForSharedArtifactButWaitsForRelease(t *testing.T) {
	ledger, task, artifact := managedForwardFixture(t, "forward-shared")
	sharer := tasks.Task{
		ID: "replay-reference", Kind: tasks.KindForward,
		Target: tasks.Target{Kind: tasks.PeerChannel, ID: 9}, MediaPaths: []string{artifact},
	}
	if _, _, err := ledger.CreateOrGet(tasks.RecordForTask(sharer, "replay", false)); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Update(sharer.ID, func(record *tasks.Record) {
		record.Status = tasks.StatusUploading
		record.ArtifactPaths = []string{artifact}
	}); err != nil {
		t.Fatal(err)
	}
	w := &Worker{notifier: &recordingNotifier{}, recent: &workerRecentStore{}, ledger: ledger, maxUploadBytes: 1024 * 1024}

	if err := w.ProcessForward(context.Background(), &task); err != nil {
		t.Fatal(err)
	}
	record, _ := ledger.Get(task.ID)
	// A shared artifact is still scheduled: the janitor guards the deletion,
	// not the deadline, and this is what lets a released share be reclaimed.
	if record.CleanupAfter.IsZero() {
		t.Fatal("shared artifact must still get a cleanup deadline")
	}

	janitor := tasks.NewJanitor(ledger, filepath.Dir(artifact), time.Minute)
	// While the shared reference is live, the expired deadline must not delete.
	if err := janitor.CleanExpired(record.CleanupAfter.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(artifact); err != nil {
		t.Fatalf("shared artifact removed while another record still references it: %v", err)
	}

	// Release the share: the same expired deadline now lets the janitor reclaim
	// the artifact without any additional deadline being registered.
	if _, err := ledger.Update(sharer.ID, func(record *tasks.Record) {
		record.Status = tasks.StatusCleaned
		record.ArtifactPaths = nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := janitor.CleanExpired(record.CleanupAfter.Add(2 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(artifact); !os.IsNotExist(err) {
		t.Fatalf("released shared artifact was not cleaned up: %v", err)
	}
}

func TestProcessForwardCompletionSaveFailureBackfillsWithoutResending(t *testing.T) {
	root := t.TempDir()
	ledgerPath := filepath.Join(root, "task-ledger.json")
	ledger, err := tasks.NewLedger(ledgerPath)
	if err != nil {
		t.Fatal(err)
	}
	media := filepath.Join(root, "clip.mp4")
	if err := os.WriteFile(media, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	// The media was already delivered in an earlier pass: the receipt is done
	// and persisted, but the completion record (done status + deadline) is not.
	task := tasks.Task{
		ID: "forward-save-fail", Kind: tasks.KindForward,
		SourceOwnership: tasks.SourceOwnedByTGBot, ProducerID: "collector", ExternalKey: "forward-save-fail",
		Target:     tasks.Target{Kind: tasks.PeerChannel, ID: 1},
		MediaPaths: []string{media}, Status: tasks.StatusUploading,
		Deliveries: []tasks.Delivery{{
			TargetID: "tg", DisplayName: "tg", Required: true,
			Target:   tasks.Target{Kind: tasks.PeerChannel, ID: 1},
			Platform: tasks.PlatformTelegram, Status: tasks.DeliveryDone, Attempts: 1, UpdatedAt: now,
		}},
	}
	record := tasks.RecordForTask(task, "collector", true)
	record.Status = tasks.StatusUploading
	record.Deliveries = append([]tasks.Delivery(nil), task.Deliveries...)
	record.ArtifactPaths = []string{media}
	if _, _, err := ledger.CreateOrGet(record); err != nil {
		t.Fatal(err)
	}

	notifier := &recordingNotifier{}
	w := &Worker{notifier: notifier, recent: &workerRecentStore{}, ledger: ledger, maxUploadBytes: 1024 * 1024}

	// The completion write fails: the task must not be reported as success.
	restore := blockLedgerFile(t, ledgerPath)
	err = w.ProcessForward(context.Background(), &task)
	restore()
	if err == nil {
		t.Fatal("a completion write failure must not be reported as success")
	}
	if notifier.standardMedia != 0 || len(notifier.texts) != 0 {
		t.Fatalf("a persisted done receipt must not be re-sent: media=%d texts=%v", notifier.standardMedia, notifier.texts)
	}
	if got, _ := ledger.Get(task.ID); got.Status == tasks.StatusDone || !got.CleanupAfter.IsZero() {
		t.Fatalf("failed completion must not persist done/deadline: %#v", got)
	}

	// A later pass back-fills the completion record without re-publishing.
	if err := w.ProcessForward(context.Background(), &task); err != nil {
		t.Fatalf("backfill pass: %v", err)
	}
	if notifier.standardMedia != 0 || len(notifier.texts) != 0 {
		t.Fatalf("backfill re-sent the done receipt: media=%d texts=%v", notifier.standardMedia, notifier.texts)
	}
	got, _ := ledger.Get(task.ID)
	if got.Status != tasks.StatusDone || got.CleanupAfter.IsZero() {
		t.Fatalf("backfill did not persist the completion: %#v", got)
	}
}

func TestProcessForwardRepeatAndRestartKeepOriginalCleanupDeadline(t *testing.T) {
	ledger, task, artifact := managedForwardFixture(t, "forward-repeat")
	w := &Worker{notifier: &recordingNotifier{}, recent: &workerRecentStore{}, ledger: ledger, maxUploadBytes: 1024 * 1024}
	if err := w.ProcessForward(context.Background(), &task); err != nil {
		t.Fatal(err)
	}
	first, _ := ledger.Get(task.ID)
	if first.CleanupAfter.IsZero() {
		t.Fatal("first completion did not set a deadline")
	}

	time.Sleep(5 * time.Millisecond)
	if err := w.ProcessForward(context.Background(), &task); err != nil {
		t.Fatal(err)
	}
	repeated, _ := ledger.Get(task.ID)
	if !repeated.CleanupAfter.Equal(first.CleanupAfter) {
		t.Fatalf("repeat extended cleanup deadline: %s -> %s", first.CleanupAfter, repeated.CleanupAfter)
	}

	// A restart reloads the same ledger; a duplicate receipt must still not
	// postpone the original deadline.
	restarted, err := tasks.NewLedger(filepath.Join(filepath.Dir(artifact), "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	reloaded, found := restarted.Get(task.ID)
	if !found {
		t.Fatal("record disappeared after restart")
	}
	restartTask := reloaded.Task
	restartWorker := &Worker{notifier: &recordingNotifier{}, recent: &workerRecentStore{}, ledger: restarted, maxUploadBytes: 1024 * 1024}
	if err := restartWorker.ProcessForward(context.Background(), &restartTask); err != nil {
		t.Fatal(err)
	}
	afterRestart, _ := restarted.Get(task.ID)
	if !afterRestart.CleanupAfter.Equal(first.CleanupAfter) {
		t.Fatalf("restart extended cleanup deadline: %s -> %s", first.CleanupAfter, afterRestart.CleanupAfter)
	}
}

func TestManagedSuccessSchedulesTwoHourCleanup(t *testing.T) {
	ledger, err := tasks.NewLedger(filepath.Join(t.TempDir(), "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	task := tasks.Task{ID: "get-1", Kind: tasks.KindGet, Target: tasks.Target{Kind: tasks.PeerChannel, ID: 1}}
	if _, _, err := ledger.CreateOrGet(tasks.RecordForTask(task, "telegram", true)); err != nil {
		t.Fatal(err)
	}
	w := &Worker{recent: &workerRecentStore{}, ledger: ledger}
	artifact := filepath.Join(t.TempDir(), "downloaded.mp4")
	if err := os.WriteFile(artifact, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.completeManagedTask(&task, []string{artifact})
	record, found := ledger.Get(task.ID)
	if !found || record.Status != tasks.StatusDone || !record.ManagedByTGBot || len(record.ArtifactPaths) != 1 {
		t.Fatalf("ledger record = %#v", record)
	}
	if delta := time.Until(record.CleanupAfter); delta < tasks.DefaultManagedArtifactRetention-time.Minute || delta > tasks.DefaultManagedArtifactRetention+5*time.Second {
		t.Fatalf("cleanup after = %s, delta=%s", record.CleanupAfter, delta)
	}
}

func TestRetainedManagedArtifactRetryUploadsWithoutRedownloading(t *testing.T) {
	ledger, err := tasks.NewLedger(filepath.Join(t.TempDir(), "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	artifact := filepath.Join(t.TempDir(), "downloaded.mp4")
	if err := os.WriteFile(artifact, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	task := tasks.Task{ID: "retry-1", Kind: tasks.KindGet, Text: "source caption", Target: tasks.Target{Kind: tasks.PeerChannel, ID: 1}, MediaPaths: []string{artifact}}
	if _, _, err := ledger.CreateOrGet(tasks.RecordForTask(task, "telegram", true)); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Update(task.ID, func(r *tasks.Record) {
		r.Status = tasks.StatusFailed
		r.ArtifactPaths = []string{artifact}
	}); err != nil {
		t.Fatal(err)
	}
	notifier := &recordingNotifier{}
	w := &Worker{notifier: notifier, recent: &workerRecentStore{}, ledger: ledger, maxUploadBytes: 1024 * 1024}
	w.handleTask(context.Background(), task)
	record, found := ledger.Get(task.ID)
	if !found || record.Status != tasks.StatusDone || len(record.ArtifactPaths) != 1 {
		t.Fatalf("ledger record = %#v", record)
	}
	captionCount := 0
	for _, text := range notifier.texts {
		if text == "source caption" {
			captionCount++
		}
	}
	if captionCount != 1 {
		t.Fatalf("retry caption deliveries = %#v", notifier.texts)
	}
}

func TestManagedUploadFailureStaysRetryableAndKeepsArtifact(t *testing.T) {
	ledger, err := tasks.NewLedger(filepath.Join(t.TempDir(), "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	artifact := filepath.Join(t.TempDir(), "downloaded.mp4")
	if err := os.WriteFile(artifact, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	task := tasks.Task{ID: "upload-fail-1", Kind: tasks.KindGet, Target: tasks.Target{Kind: tasks.PeerChannel, ID: 1}, MediaPaths: []string{artifact}}
	if _, _, err := ledger.CreateOrGet(tasks.RecordForTask(task, "telegram", true)); err != nil {
		t.Fatal(err)
	}
	w := &Worker{notifier: &failingNotifier{}, recent: &workerRecentStore{}, ledger: ledger, maxUploadBytes: 1024 * 1024}
	w.handleTask(context.Background(), task)

	record, found := ledger.Get(task.ID)
	if !found || record.Status != tasks.StatusFailed || len(record.ArtifactPaths) != 1 || record.ArtifactPaths[0] != artifact {
		t.Fatalf("ledger record = %#v", record)
	}
	if _, err := os.Stat(artifact); err != nil {
		t.Fatalf("managed artifact removed after failed upload: %v", err)
	}
}

func TestWorkerRequiredAndOptionalDeliveryOutcomes(t *testing.T) {
	ledger, err := tasks.NewLedger(filepath.Join(t.TempDir(), "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "recording.mp4")
	if err := os.WriteFile(path, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	required := tasks.Target{Kind: tasks.PeerChannel, ID: 1, Title: "Required"}
	optional := tasks.Target{Kind: tasks.PeerChannel, ID: 2, Title: "Optional"}
	task := tasks.Task{
		ID:         "fanout-1",
		Kind:       tasks.KindForward,
		Target:     required,
		MediaPaths: []string{path},
		Deliveries: []tasks.Delivery{
			{TargetID: "required", DisplayName: "Required", Target: required, Required: true, Status: tasks.DeliveryPending},
			{TargetID: "optional", DisplayName: "Optional", Target: optional, Required: false, Status: tasks.DeliveryPending},
		},
	}
	if _, _, err := ledger.CreateOrGet(tasks.RecordForTask(task, "forward", false)); err != nil {
		t.Fatal(err)
	}
	notifier := &selectiveNotifier{failTargetID: optional.ID}
	w := &Worker{notifier: notifier, recent: &workerRecentStore{}, ledger: ledger, maxUploadBytes: 1024 * 1024}
	if err := w.ProcessForward(context.Background(), &task); err != nil {
		t.Fatalf("optional failure should not fail required delivery: %v", err)
	}

	record, found := ledger.Get(task.ID)
	if !found {
		t.Fatal("missing task ledger record")
	}
	if record.Status != tasks.StatusDone || record.Warning == "" {
		t.Fatalf("overall record = %#v, want done with warning", record)
	}
	if len(record.Deliveries) != 2 || record.Deliveries[0].Status != tasks.DeliveryDone || record.Deliveries[1].Status != tasks.DeliveryFailed {
		t.Fatalf("delivery results = %#v", record.Deliveries)
	}
}

func TestFailedManagedTaskGetsBoundedRetention(t *testing.T) {
	// A permanently failed download used to keep no cleanup deadline at all,
	// so the janitor never reclaimed its temp directory.
	ledger, err := tasks.NewLedger(filepath.Join(t.TempDir(), "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	task := tasks.Task{ID: "get-fail-1", Kind: tasks.KindGet, Target: tasks.Target{Kind: tasks.PeerChannel, ID: 1}}
	if _, _, err := ledger.CreateOrGet(tasks.RecordForTask(task, "telegram", true)); err != nil {
		t.Fatal(err)
	}
	w := &Worker{recent: &workerRecentStore{}, ledger: ledger}
	artifact := filepath.Join(t.TempDir(), "downloaded.mp4")
	if err := os.WriteFile(artifact, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}

	w.failManagedTask(&task, []string{artifact}, errors.New("send media: FLOOD_WAIT"), "")

	record, found := ledger.Get(task.ID)
	if !found || record.Status != tasks.StatusFailed {
		t.Fatalf("ledger record = %#v", record)
	}
	if !record.ManagedByTGBot {
		t.Fatal("failed managed task must stay bot-owned so the janitor can reclaim it")
	}
	if record.CleanupAfter.IsZero() {
		t.Fatal("failed managed task must carry a cleanup deadline")
	}
	if delta := time.Until(record.CleanupAfter); delta < 23*time.Hour || delta > 24*time.Hour+5*time.Second {
		t.Fatalf("cleanup after = %s, delta = %s, want ~24h", record.CleanupAfter, delta)
	}
	// It must remain retryable during the window.
	if !record.Retryable(time.Now().UTC()) {
		t.Fatal("failed task with a live artifact must stay retryable")
	}
}

func TestFailedArtifactRetentionIsConfigurable(t *testing.T) {
	ledger, err := tasks.NewLedger(filepath.Join(t.TempDir(), "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	task := tasks.Task{ID: "get-fail-2", Kind: tasks.KindGet, Target: tasks.Target{Kind: tasks.PeerChannel, ID: 1}}
	if _, _, err := ledger.CreateOrGet(tasks.RecordForTask(task, "telegram", true)); err != nil {
		t.Fatal(err)
	}
	w := &Worker{recent: &workerRecentStore{}, ledger: ledger}
	w.SetFailedArtifactRetention(30 * time.Minute)

	w.failManagedTask(&task, []string{"/tmp/whatever"}, errors.New("boom"), "")

	record, _ := ledger.Get(task.ID)
	if delta := time.Until(record.CleanupAfter); delta > 31*time.Minute {
		t.Fatalf("cleanup after = %s, delta = %s, want ~30m", record.CleanupAfter, delta)
	}
}

func TestMultiItemTaskDeliversEveryItem(t *testing.T) {
	// Regression: /tag reused one Task across items, so after item 1 marked the
	// delivery Done, deliverResult skipped every later item and still reported
	// success. Items 2..N were downloaded but never sent.
	dir := t.TempDir()
	notifier := &recordingNotifier{}
	w := &Worker{notifier: notifier, recent: &workerRecentStore{}, maxUploadBytes: 1024 * 1024}

	task := tasks.Task{
		ID:     "tag-1",
		Kind:   tasks.KindTag,
		Target: tasks.Target{Kind: tasks.PeerChannel, ID: 1},
	}
	task = task.FreezeDeliveries()

	const items = 3
	for i := 1; i <= items; i++ {
		path := filepath.Join(dir, fmt.Sprintf("item-%d.mp4", i))
		if err := os.WriteFile(path, []byte("video"), 0o600); err != nil {
			t.Fatal(err)
		}
		result := download.Result{Files: []download.FileResult{{Path: path}}}

		resetDeliveriesForNextItem(&task)
		if _, err := w.deliverResult(context.Background(), &task, result, []string{dir}, "", "", "", ""); err != nil {
			t.Fatalf("item %d delivery: %v", i, err)
		}
	}

	if notifier.standardMedia != items {
		t.Fatalf("uploads = %d, want %d (one per item)", notifier.standardMedia, items)
	}
}

func TestDeliverResultStillSkipsAlreadyDoneTargetOnRetry(t *testing.T) {
	// The skip that caused the bug above is still required for operator
	// retries: a target that already received the artifact must not get it twice.
	path := filepath.Join(t.TempDir(), "sample.mp4")
	if err := os.WriteFile(path, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	notifier := &recordingNotifier{}
	w := &Worker{notifier: notifier, recent: &workerRecentStore{}, maxUploadBytes: 1024 * 1024}

	task := (tasks.Task{ID: "get-1", Kind: tasks.KindGet, Target: tasks.Target{Kind: tasks.PeerChannel, ID: 1}}).FreezeDeliveries()
	result := download.Result{Files: []download.FileResult{{Path: path}}}

	if _, err := w.deliverResult(context.Background(), &task, result, nil, "", "", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := w.deliverResult(context.Background(), &task, result, nil, "", "", "", ""); err != nil {
		t.Fatal(err)
	}
	if notifier.standardMedia != 1 {
		t.Fatalf("uploads = %d, want 1 (second call must skip the done target)", notifier.standardMedia)
	}
}

type fakeDownloader struct {
	results []download.Result
	idx     int
	tempDir string
}

func (f *fakeDownloader) Download(context.Context, tasks.Task) (download.Result, error) {
	if f.idx >= len(f.results) {
		return download.Result{}, errors.New("no result")
	}
	r := f.results[f.idx]
	f.idx++
	return r, nil
}

func (f *fakeDownloader) DownloadTagItem(context.Context, tasks.Task, int) (download.Result, error) {
	if f.idx >= len(f.results) {
		return download.Result{}, errors.New("no result")
	}
	r := f.results[f.idx]
	f.idx++
	return r, nil
}

func (f *fakeDownloader) TaskTempDir(string) string { return f.tempDir }

// blockingNotifier blocks the first media send until release is closed, so a
// test can hold the worker mid-task while pushing more work into the queue.
type blockingNotifier struct {
	recordingNotifier
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (n *blockingNotifier) SendStandardMedia(_ context.Context, _ tasks.Target, _ string, _ bool) error {
	n.once.Do(func() { close(n.entered) })
	<-n.release
	n.standardMedia++
	return nil
}

func TestWorkerDrainsQueueOnShutdown(t *testing.T) {
	q := queue.New(10)
	notifier := &blockingNotifier{
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	w := New(q, nil, notifier, &workerRecentStore{}, nil, false, "", 1, 0, 0)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.Run(ctx)

	dir := t.TempDir()
	writeFile := func(id string) string {
		p := filepath.Join(dir, id+".mp4")
		if err := os.WriteFile(p, []byte("fwd"), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	first := tasks.Task{Kind: tasks.KindForward, ID: "drain-1", Target: tasks.Target{Kind: tasks.PeerChannel, ID: 1}, MediaPaths: []string{writeFile("drain-1")}}
	if err := q.Push(first); err != nil {
		t.Fatal(err)
	}
	select {
	case <-notifier.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("first task did not start processing")
	}

	// The worker is single-threaded and still inside the first task, so the
	// second task is provably still queued when StopAfterCurrent runs.
	second := tasks.Task{Kind: tasks.KindForward, ID: "drain-2", Target: tasks.Target{Kind: tasks.PeerChannel, ID: 2}, MediaPaths: []string{writeFile("drain-2")}}
	if err := q.Push(second); err != nil {
		t.Fatal(err)
	}

	w.StopAfterCurrent()
	close(notifier.release)

	done := make(chan struct{})
	go func() {
		w.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not stop")
	}
	if notifier.standardMedia != 2 {
		t.Fatalf("processed = %d, want 2 (queued task must be drained after stop)", notifier.standardMedia)
	}
}

func TestFailedManagedArtifactRetryResetsCleanupDeadline(t *testing.T) {
	ledger, err := tasks.NewLedger(filepath.Join(t.TempDir(), "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	artifact := filepath.Join(t.TempDir(), "downloaded.mp4")
	if err := os.WriteFile(artifact, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	task := tasks.Task{ID: "retry-fail-1", Kind: tasks.KindGet, Target: tasks.Target{Kind: tasks.PeerChannel, ID: 1}, MediaPaths: []string{artifact}}
	if _, _, err := ledger.CreateOrGet(tasks.RecordForTask(task, "telegram", true)); err != nil {
		t.Fatal(err)
	}
	// Simulate previous success to set an old CleanupAfter (simulate stale)
	if _, err := ledger.Update(task.ID, func(r *tasks.Record) {
		r.Status = tasks.StatusDone
		r.CleanupAfter = time.Now().UTC().Add(2 * time.Hour)
		r.ArtifactPaths = []string{artifact}
	}); err != nil {
		t.Fatal(err)
	}
	w := New(queue.New(1), nil, &failingNotifier{}, &workerRecentStore{}, ledger, false, "", 1, 0, 0)
	w.handleManagedArtifactRetry(context.Background(), task)
	record, found := ledger.Get(task.ID)
	if !found || record.Status != tasks.StatusFailed {
		t.Fatalf("ledger record = %#v", record)
	}
	if record.CleanupAfter.IsZero() {
		t.Fatal("failed retry must reset cleanup deadline")
	}
	if delta := time.Until(record.CleanupAfter); delta < 23*time.Hour || delta > 24*time.Hour+5*time.Second {
		t.Fatalf("cleanup after = %s, delta = %s, want ~24h", record.CleanupAfter, delta)
	}
}

func TestFailedTagTaskSchedulesCleanup(t *testing.T) {
	ledger, err := tasks.NewLedger(filepath.Join(t.TempDir(), "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	task := tasks.Task{ID: "tag-fail-1", Kind: tasks.KindTag, Target: tasks.Target{Kind: tasks.PeerChannel, ID: 1}, Count: 1, Site: "db", Tag: "test"}
	if _, _, err := ledger.CreateOrGet(tasks.RecordForTask(task, "tag", true)); err != nil {
		t.Fatal(err)
	}
	tempDir := t.TempDir()
	path := filepath.Join(tempDir, "item-001.mp4")
	if err := os.WriteFile(path, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	fd := &fakeDownloader{
		results: []download.Result{{Files: []download.FileResult{{Path: path}}}},
		tempDir: tempDir,
	}
	w := New(queue.New(1), fd, &failingNotifier{}, &workerRecentStore{}, ledger, false, "", 1, 0, 0)
	w.handleTagTask(context.Background(), task)

	record, found := ledger.Get(task.ID)
	if !found || record.Status != tasks.StatusFailed {
		t.Fatalf("ledger record = %#v", record)
	}
	if !record.ManagedByTGBot {
		t.Fatal("managed tag task must stay bot-owned")
	}
	if record.CleanupAfter.IsZero() {
		t.Fatal("failed managed tag task must carry a cleanup deadline")
	}
}

// tagItemDownloader serves one prepared result per /tag item index and records
// the order in which the worker asked for them, so a test can prove exactly
// which items were re-downloaded after a failure.
type tagItemDownloader struct {
	tempDir   string
	results   map[int]download.Result
	failures  map[int]error
	requested []int
}

func (d *tagItemDownloader) Download(context.Context, tasks.Task) (download.Result, error) {
	return download.Result{}, errors.New("tag test downloader only serves DownloadTagItem")
}

func (d *tagItemDownloader) DownloadTagItem(_ context.Context, _ tasks.Task, itemIndex int) (download.Result, error) {
	d.requested = append(d.requested, itemIndex)
	if err := d.failures[itemIndex]; err != nil {
		return download.Result{}, err
	}
	result, ok := d.results[itemIndex]
	if !ok {
		return download.Result{}, fmt.Errorf("no prepared result for item %d", itemIndex)
	}
	return result, nil
}

func (d *tagItemDownloader) TaskTempDir(string) string { return d.tempDir }

// tagSend records one accepted media upload so a test can assert both how many
// times an item was sent and which target received it.
type tagSend struct {
	targetID int64
	path     string
}

// tagNotifier records the (target, artifact) pair of every upload attempt and
// can be told to reject specific ones.
type tagNotifier struct {
	recordingNotifier
	// fail decides whether an upload attempt is rejected.
	fail  func(targetID int64, path string) bool
	sends []tagSend
}

func (n *tagNotifier) SendStandardMedia(_ context.Context, target tasks.Target, path string, _ bool) error {
	n.standardMedia++
	base := filepath.Base(path)
	n.sends = append(n.sends, tagSend{targetID: target.ID, path: base})
	if n.fail != nil && n.fail(target.ID, base) {
		return errors.New("telegram unavailable")
	}
	return nil
}

func (n *tagNotifier) sendsForItem(itemPath string) int {
	count := 0
	for _, send := range n.sends {
		if send.path == itemPath {
			count++
		}
	}
	return count
}

// newTagFixture writes one media file per item and returns a tag task plus a
// ledger that already holds it, the way the Telegram /tag handler leaves it.
func newTagFixture(t *testing.T, id string, count int, deliveries []tasks.Delivery) (*tasks.Ledger, string, map[int]download.Result) {
	t.Helper()
	ledger, err := tasks.NewLedger(filepath.Join(t.TempDir(), "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	tempDir := t.TempDir()
	results := make(map[int]download.Result, count)
	for i := 1; i <= count; i++ {
		path := filepath.Join(tempDir, fmt.Sprintf("item-%d.mp4", i))
		if err := os.WriteFile(path, []byte("video"), 0o600); err != nil {
			t.Fatal(err)
		}
		results[i] = download.Result{Files: []download.FileResult{{Path: path}}}
	}
	task := tasks.Task{
		ID:         id,
		Kind:       tasks.KindTag,
		Target:     tasks.Target{Kind: tasks.PeerChannel, ID: 1},
		Count:      count,
		Site:       "db",
		Tag:        "test",
		Deliveries: deliveries,
	}
	if _, _, err := ledger.CreateOrGet(tasks.RecordForTask(task, "tag", true)); err != nil {
		t.Fatal(err)
	}
	return ledger, tempDir, results
}

// TestTagTaskResumesFromCheckpointAfterRestart is the core P0 regression for
// /tag: items that already reached every target must not be re-sent when the
// task is retried or the process restarts.
func TestTagTaskResumesFromCheckpointAfterRestart(t *testing.T) {
	ledger, tempDir, results := newTagFixture(t, "tag-resume", 3, nil)

	notifier := &tagNotifier{}
	// First pass: item 3 cannot be downloaded and there is no retry budget, so
	// the task fails with items 1 and 2 already delivered.
	first := &tagItemDownloader{
		tempDir:  tempDir,
		results:  map[int]download.Result{1: results[1], 2: results[2]},
		failures: map[int]error{3: errors.New("download item 3 failed")},
	}
	w := New(queue.New(1), first, notifier, &workerRecentStore{}, ledger, false, "", 1, 0, 0)
	record, _ := ledger.Get("tag-resume")
	w.handleTagTask(context.Background(), record.Task)

	if notifier.standardMedia != 2 {
		t.Fatalf("first pass uploads = %d, want 2", notifier.standardMedia)
	}
	failed, found := ledger.Get("tag-resume")
	if !found || failed.Status != tasks.StatusFailed {
		t.Fatalf("record after first pass = %#v", failed)
	}
	if failed.Task.TagNextIndex != 3 {
		t.Fatalf("persisted cursor = %d, want 3", failed.Task.TagNextIndex)
	}

	// Simulate a process restart: the worker starts again from the durable
	// record alone.
	second := &tagItemDownloader{
		tempDir:  tempDir,
		results:  map[int]download.Result{3: results[3]},
		failures: map[int]error{},
	}
	w2 := New(queue.New(1), second, notifier, &workerRecentStore{}, ledger, false, "", 1, 0, 0)
	reloaded, _ := ledger.Get("tag-resume")
	w2.handleTagTask(context.Background(), reloaded.Task)

	if len(second.requested) != 1 || second.requested[0] != 3 {
		t.Fatalf("re-downloaded items = %v, want [3]", second.requested)
	}
	if notifier.standardMedia != 3 {
		t.Fatalf("total uploads = %d, want 3 (items 1 and 2 must not be re-sent)", notifier.standardMedia)
	}
	if got := notifier.sendsForItem("item-1.mp4"); got != 1 {
		t.Fatalf("item 1 sent %d times, want 1", got)
	}
	if got := notifier.sendsForItem("item-2.mp4"); got != 1 {
		t.Fatalf("item 2 sent %d times, want 1", got)
	}
	if got := notifier.sendsForItem("item-3.mp4"); got != 1 {
		t.Fatalf("item 3 sent %d times, want 1", got)
	}

	done, _ := ledger.Get("tag-resume")
	if done.Status != tasks.StatusDone {
		t.Fatalf("final status = %s, want %s", done.Status, tasks.StatusDone)
	}
	if done.Task.TagNextIndex != 4 {
		t.Fatalf("final cursor = %d, want 4", done.Task.TagNextIndex)
	}
	for _, delivery := range done.Deliveries {
		if delivery.Status != tasks.DeliveryDone {
			t.Fatalf("final delivery = %#v, want done", delivery)
		}
	}
}

// TestTagItemPartialDeliveryRetryOnlyResendsFailedTarget covers the case where
// one item reached only some of its targets: the retry must finish the missing
// target without re-uploading to the target that already has the artifact.
func TestTagItemPartialDeliveryRetryOnlyResendsFailedTarget(t *testing.T) {
	deliveries := []tasks.Delivery{
		{TargetID: "target-a", Target: tasks.Target{Kind: tasks.PeerChannel, ID: 1}, Platform: tasks.PlatformTelegram, Required: true},
		{TargetID: "target-b", Target: tasks.Target{Kind: tasks.PeerChannel, ID: 2}, Platform: tasks.PlatformTelegram, Required: true},
	}
	ledger, tempDir, results := newTagFixture(t, "tag-partial", 2, deliveries)

	// target-b rejects item 2 only, so item 1 is delivered to both targets
	// while item 2 reaches target-a alone.
	notifier := &tagNotifier{fail: func(targetID int64, path string) bool {
		return targetID == 2 && path == "item-2.mp4"
	}}
	first := &tagItemDownloader{tempDir: tempDir, results: results, failures: map[int]error{}}
	w := New(queue.New(1), first, notifier, &workerRecentStore{}, ledger, false, "", 1, 0, 0)
	record, _ := ledger.Get("tag-partial")
	w.handleTagTask(context.Background(), record.Task)

	failed, found := ledger.Get("tag-partial")
	if !found || failed.Status != tasks.StatusFailed {
		t.Fatalf("record after first pass = %#v", failed)
	}
	if failed.Task.TagNextIndex != 2 {
		t.Fatalf("cursor after partial item = %d, want 2 (item 2 is not finished)", failed.Task.TagNextIndex)
	}
	if got := notifier.sendsForItem("item-2.mp4"); got != 2 {
		t.Fatalf("item 2 attempts in first pass = %d, want 2 (one per target)", got)
	}

	// Operator retry: target-b is the only failed delivery, so it is the only
	// one reset.
	if _, err := ledger.PrepareRetry("tag-partial", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	notifier.fail = nil
	second := &tagItemDownloader{tempDir: tempDir, results: results, failures: map[int]error{}}
	w2 := New(queue.New(1), second, notifier, &workerRecentStore{}, ledger, false, "", 1, 0, 0)
	retried, _ := ledger.Get("tag-partial")
	w2.handleTagTask(context.Background(), retried.Task)

	if len(second.requested) != 1 || second.requested[0] != 2 {
		t.Fatalf("re-downloaded items = %v, want [2] (item 1 already finished)", second.requested)
	}
	if got := notifier.sendsForItem("item-1.mp4"); got != 2 {
		t.Fatalf("item 1 attempts = %d, want 2 (must not be re-sent after the retry)", got)
	}
	if got := notifier.sendsForItem("item-2.mp4"); got != 3 {
		t.Fatalf("item 2 attempts = %d, want 3 (two in the first pass plus the one retry)", got)
	}
	// target-a already had item 2, so the retry must have addressed target-b only.
	last := notifier.sends[len(notifier.sends)-1]
	if last.targetID != 2 || last.path != "item-2.mp4" {
		t.Fatalf("last upload = %#v, want target 2 with item-2.mp4", last)
	}

	done, _ := ledger.Get("tag-partial")
	if done.Status != tasks.StatusDone {
		t.Fatalf("final status = %s, want %s", done.Status, tasks.StatusDone)
	}
	for _, delivery := range done.Deliveries {
		if delivery.Status != tasks.DeliveryDone {
			t.Fatalf("final delivery = %#v, want done", delivery)
		}
	}
}

// TestTagCrashBeforeCheckpointDoesNotResendItem models the window where an item
// was fully delivered but the cursor write had not happened yet. The durable
// state says "item 1" while every target is already Done; resuming must skip
// the re-send, not replay it.
func TestTagCrashBeforeCheckpointDoesNotResendItem(t *testing.T) {
	ledger, tempDir, results := newTagFixture(t, "tag-crash", 2, nil)

	// Reproduce the crash state: item 1 delivered, cursor never advanced.
	if _, err := ledger.Update("tag-crash", func(record *tasks.Record) {
		record.Status = tasks.StatusPending
		record.Deliveries = []tasks.Delivery{{
			TargetID:  "legacy:peer:1",
			Target:    tasks.Target{Kind: tasks.PeerChannel, ID: 1},
			Platform:  tasks.PlatformTelegram,
			Required:  true,
			Status:    tasks.DeliveryDone,
			Attempts:  1,
			UpdatedAt: time.Now().UTC(),
		}}
	}); err != nil {
		t.Fatal(err)
	}
	record, _ := ledger.Get("tag-crash")
	if record.Task.TagNextIndex != 0 {
		t.Fatalf("precondition: cursor = %d, want 0", record.Task.TagNextIndex)
	}

	notifier := &tagNotifier{}
	downloader := &tagItemDownloader{tempDir: tempDir, results: results, failures: map[int]error{}}
	w := New(queue.New(1), downloader, notifier, &workerRecentStore{}, ledger, false, "", 1, 0, 0)
	w.handleTagTask(context.Background(), record.Task)

	if got := notifier.sendsForItem("item-1.mp4"); got != 0 {
		t.Fatalf("item 1 re-sent %d times after the crash window, want 0", got)
	}
	if got := notifier.sendsForItem("item-2.mp4"); got != 1 {
		t.Fatalf("item 2 sent %d times, want 1", got)
	}
	done, _ := ledger.Get("tag-crash")
	if done.Status != tasks.StatusDone || done.Task.TagNextIndex != 3 {
		t.Fatalf("final record = %#v", done)
	}
}

// TestTagTaskDeliversEveryItemEndToEnd locks in the happy path through the real
// handler: every item reaches every target and the task still finishes with
// done deliveries, not with the per-item reset left in place.
func TestTagTaskDeliversEveryItemEndToEnd(t *testing.T) {
	deliveries := []tasks.Delivery{
		{TargetID: "target-a", Target: tasks.Target{Kind: tasks.PeerChannel, ID: 1}, Platform: tasks.PlatformTelegram, Required: true},
		{TargetID: "target-b", Target: tasks.Target{Kind: tasks.PeerChannel, ID: 2}, Platform: tasks.PlatformTelegram, Required: true},
	}
	const items = 3
	ledger, tempDir, results := newTagFixture(t, "tag-all", items, deliveries)

	notifier := &tagNotifier{}
	downloader := &tagItemDownloader{tempDir: tempDir, results: results, failures: map[int]error{}}
	w := New(queue.New(1), downloader, notifier, &workerRecentStore{}, ledger, false, "", 1, 0, 0)
	record, _ := ledger.Get("tag-all")
	w.handleTagTask(context.Background(), record.Task)

	if want := items * len(deliveries); notifier.standardMedia != want {
		t.Fatalf("uploads = %d, want %d", notifier.standardMedia, want)
	}
	if len(downloader.requested) != items {
		t.Fatalf("downloaded items = %v, want 1..%d", downloader.requested, items)
	}
	for i := 1; i <= items; i++ {
		if downloader.requested[i-1] != i {
			t.Fatalf("downloaded items = %v, want 1..%d in order", downloader.requested, items)
		}
	}

	done, found := ledger.Get("tag-all")
	if !found || done.Status != tasks.StatusDone {
		t.Fatalf("final record = %#v", done)
	}
	if done.Task.TagNextIndex != items+1 {
		t.Fatalf("final cursor = %d, want %d", done.Task.TagNextIndex, items+1)
	}
	for _, delivery := range done.Deliveries {
		if delivery.Status != tasks.DeliveryDone {
			t.Fatalf("final delivery = %#v, want done", delivery)
		}
	}
}

// TestTagCursorNeverRewinds makes sure a caller that builds a Task without the
// cursor cannot silently rewind progress and cause items to be re-sent.
func TestTagCursorNeverRewinds(t *testing.T) {
	ledger, _, _ := newTagFixture(t, "tag-rewind", 5, nil)
	w := &Worker{ledger: ledger}

	if _, err := ledger.Update("tag-rewind", func(record *tasks.Record) {
		record.Task.TagNextIndex = 3
	}); err != nil {
		t.Fatal(err)
	}

	w.recordTask(tasks.Task{ID: "tag-rewind", Kind: tasks.KindTag, Count: 5}, nil)
	record, _ := ledger.Get("tag-rewind")
	if record.Task.TagNextIndex != 3 {
		t.Fatalf("cursor after a zero-valued update = %d, want 3", record.Task.TagNextIndex)
	}

	w.recordTask(tasks.Task{ID: "tag-rewind", Kind: tasks.KindTag, Count: 5, TagNextIndex: 4}, nil)
	record, _ = ledger.Get("tag-rewind")
	if record.Task.TagNextIndex != 4 {
		t.Fatalf("cursor after an advancing update = %d, want 4", record.Task.TagNextIndex)
	}
}
