package worker

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"gotobot/internal/config/site"
	deliveryruntime "gotobot/internal/delivery"
	"gotobot/internal/delivery/notifyfmt"
	"gotobot/internal/delivery/telegram"
	"gotobot/internal/media"
	"gotobot/internal/media/download"
	"gotobot/internal/media/processrun"
	"gotobot/internal/scheduler/queue"
	"gotobot/internal/scheduler/taskqueue"
	"gotobot/internal/scheduler/tasks"
	"gotobot/internal/socialcaption"
)

type RecentStore interface {
	Upsert(task tasks.Task) error
}

type EventDispatcher interface {
	Dispatch(context.Context, string, string) error
}

// defaultFailedArtifactRetention keeps a failed download available for an
// operator retry for a day; successful ones use the shorter 2h window.
const defaultFailedArtifactRetention = 24 * time.Hour

// defaultManagedArtifactRetention is the shared retention rule for a
// successfully delivered, bot-owned artifact, whether it came from a download
// or a collector forward. It aliases the single ledger-side definition so the
// download, forward, reconciliation and recovery paths cannot drift apart.
const defaultManagedArtifactRetention = tasks.DefaultManagedArtifactRetention

type Worker struct {
	queue                   *queue.Queue
	downloader              Downloader
	notifier                telegram.Notifier
	recent                  RecentStore
	ledger                  *tasks.Ledger
	protectContent          bool
	ffmpegPath              string
	ffprobePath             string
	externalRunner          func(context.Context, string, ...string) (string, error)
	maxUploadBytes          int64
	maxDownloadRetries      int
	retryDelay              time.Duration
	failedArtifactRetention time.Duration
	events                  EventDispatcher
	personResolver          func(platform, accountID string) string
	observeFixedDelivery    func(roomKey string, platform tasks.Platform, accountID string, succeeded bool, at time.Time) error
	uploaders               *deliveryruntime.Registry
	uploadPriority          []tasks.Platform
	scheduler               taskqueue.Scheduler
	lastDiskWarn            time.Time
	lastDiskProbeWarn       time.Time
	diskNotice              func(context.Context, string) error
	cancelMu                sync.Mutex
	cancels                 map[string]context.CancelFunc
	collectionMu            sync.Mutex
	reconcileMu             sync.Mutex
	wg                      sync.WaitGroup
}

func (w *Worker) SetEventDispatcher(dispatcher EventDispatcher) {
	w.events = dispatcher
}

// SetDiskNotice routes disk alerts to the configured management chat.
func (w *Worker) SetDiskNotice(notice func(context.Context, string) error) {
	w.diskNotice = notice
}

func (w *Worker) sendDiskNotice(ctx context.Context, message string) {
	if w.diskNotice == nil {
		return
	}
	if err := w.diskNotice(ctx, message); err != nil {
		log.Printf("dispatch disk notification failed: %v", err)
	}
}

func (w *Worker) SetPersonResolver(resolve func(platform, accountID string) string) {
	w.personResolver = resolve
}

// SetFixedDeliveryObserver records confirmed delivery outcomes in the admin
// history without participating in routing, retries or media lifecycle.
func (w *Worker) SetFixedDeliveryObserver(observer func(string, tasks.Platform, string, bool, time.Time) error) {
	w.observeFixedDelivery = observer
}

func (w *Worker) observeDelivery(task tasks.Task, delivery tasks.Delivery, succeeded bool) {
	if w.observeFixedDelivery == nil || delivery.AccountID == "" {
		return
	}
	platform := deliveryPlatform(delivery)
	if platform != tasks.PlatformBilibili && platform != tasks.PlatformAcfun {
		return
	}
	room := strings.TrimSpace(task.RoutingSource().Account)
	if room == "" {
		room = task.ID
	}
	if err := w.observeFixedDelivery(room, platform, delivery.AccountID, succeeded, time.Now().UTC()); err != nil {
		log.Printf("record redacted %s delivery history failed: %v", platform, err)
	}
}

func (w *Worker) SetUploadRegistry(registry *deliveryruntime.Registry) {
	w.uploaders = registry
}

func (w *Worker) SetUploadPriority(platforms []tasks.Platform) {
	w.uploadPriority = append([]tasks.Platform(nil), platforms...)
}

func (w *Worker) SetScheduler(scheduler taskqueue.Scheduler) {
	w.scheduler = scheduler
}

func (w *Worker) SetFFprobePath(path string) {
	w.ffprobePath = strings.TrimSpace(path)
}

type scopedOperationContextKey struct{}

func (w *Worker) dispatchEvent(ctx context.Context, eventType, message string) {
	if w.events == nil || ctx.Value(scopedOperationContextKey{}) == true {
		return
	}
	if err := w.events.Dispatch(ctx, eventType, message); err != nil {
		log.Printf("dispatch notification event %s failed: %v", eventType, err)
	}
}

func taskEventMessage(task tasks.Task, summary string) string {
	return taskEventMessageWithResolver(task, summary, nil)
}

func (w *Worker) taskEventMessage(task tasks.Task, summary string) string {
	return taskEventMessageWithResolver(task, summary, w.personResolver)
}

func taskEventMessageWithResolver(task tasks.Task, summary string, resolve func(platform, accountID string) string) string {
	source := task.RoutingSource()
	character := strings.TrimSpace(source.Account)
	if resolve != nil {
		if bound := strings.TrimSpace(resolve(source.Site, source.Account)); bound != "" {
			character = bound
		}
	}
	if character == "" {
		if task.UserID != 0 || strings.Contains(strings.ToLower(task.ProducerID), "telegram") {
			character = "tgbot"
		} else {
			character = "未知来源"
		}
	}
	site := notifyfmt.PlatformName(source.Site)
	action := strings.TrimSpace(summary)
	for _, stage := range []struct{ from, to string }{
		{"录制文件已完成，开始交付", "开始转发"},
		{"开始转发本地文件", "开始转发"},
		{"开始交付到", "开始转发"},
		{"交付结果不确定", "转发结果待确认"},
		{"交付失败", "转发失败"},
		{"交付完成", "转发完成"},
		{"下载开始", "开始下载"},
		{"下载完成", "下载完成"},
		{"下载失败", "下载失败"},
		{"转发失败", "转发失败"},
		{"转发完成", "转发完成"},
	} {
		if index := strings.Index(action, stage.from); index >= 0 {
			remainder := strings.Trim(strings.TrimSpace(action[index+len(stage.from):]), " ：:")
			action = stage.to
			if strings.Contains(stage.from, "失败") || strings.Contains(stage.from, "不确定") {
				if remainder != "" {
					action += "：" + compactErrorSummary(remainder, 120)
				}
			}
			break
		}
	}
	return notifyfmt.TaskStage(character, site, action, task.ID, time.Now())
}

// Downloader is the subset of download.Downloader that Worker needs.
// Using an interface makes worker unit tests replaceable without touching main.
type Downloader interface {
	Download(ctx context.Context, task tasks.Task) (download.Result, error)
	DownloadTagItem(ctx context.Context, task tasks.Task, itemIndex int) (download.Result, error)
	TaskTempDir(taskID string) string
}

func New(q *queue.Queue, downloader Downloader, notifier telegram.Notifier, recent RecentStore, ledger *tasks.Ledger, protectContent bool, ffmpegPath string, maxUploadSizeMB int64, maxDownloadRetries int, retryDelay time.Duration) *Worker {
	if maxDownloadRetries < 0 {
		maxDownloadRetries = 0
	}
	if retryDelay <= 0 {
		retryDelay = 5 * time.Second
	}
	return &Worker{
		queue:              q,
		downloader:         downloader,
		notifier:           notifier,
		recent:             recent,
		ledger:             ledger,
		protectContent:     protectContent,
		ffmpegPath:         ffmpegPath,
		maxUploadBytes:     maxUploadSizeMB * 1024 * 1024,
		maxDownloadRetries: maxDownloadRetries,
		retryDelay:         retryDelay,
	}
}

// Retry queues a failed managed task for another upload attempt.
func (w *Worker) Retry(ctx context.Context, task tasks.Task) error {
	if w.scheduler != nil {
		// PrepareRetry already persisted the new generation and pending outbox
		// entry. Scheduling here must only wake the dispatcher; advancing the
		// generation again can invalidate an in-flight enqueue or execution.
		w.scheduler.Wake()
		return nil
	}
	if w.queue == nil {
		return errors.New("task queue is not configured")
	}
	return w.queue.Push(task)
}

// ProcessQueuedRecord is the common entry point for Local and Asynq backends.
// Queue payloads contain only the durable record ID and generation.
func (w *Worker) ProcessQueuedRecord(ctx context.Context, job taskqueue.Job, backend string) error {
	if w.ledger == nil {
		return errors.New("task ledger is not configured")
	}
	record, accepted, err := w.ledger.MarkQueueRunning(job.RecordID, job.Generation, backend, time.Now().UTC())
	if err != nil {
		return err
	}
	if !accepted {
		return nil
	}
	w.handleTask(ctx, record.Task)
	latest, found := w.ledger.Get(job.RecordID)
	if !found {
		return fmt.Errorf("task ledger record %q disappeared after processing", job.RecordID)
	}
	if latest.Terminal() || latest.FailedBeforeDelivery() {
		// A source GET can exhaust download retries without ever reaching a
		// delivery. The target remains pending, so Terminal() is intentionally
		// false; the worker has nevertheless finished and must release its
		// queue lease. Do not claim any target completed.
		_, err = w.ledger.MarkQueueCompleted(job.RecordID, job.Generation, time.Now().UTC())
		return err
	}
	return nil
}

func (w *Worker) Run(ctx context.Context) {
	w.wg.Add(1)
	defer w.wg.Done()

	for task := range w.queue.Pop() {
		if ctx.Err() != nil {
			return
		}
		w.handleTask(ctx, task)
	}
}

func (w *Worker) Wait() {
	w.wg.Wait()
}

// StopAfterCurrent stops accepting new tasks: it closes the queue input so
// nothing further can be pushed, then drains every task that was already
// queued before Run returns. Tasks in flight finish normally.
func (w *Worker) StopAfterCurrent() {
	w.queue.CloseInput()
}

// ProcessForward 同步执行转发任务（供 API 同步模式调用）
func (w *Worker) ProcessForward(ctx context.Context, task *tasks.Task) error {
	*task = task.FreezeDeliveries()
	task.Status = tasks.StatusUploading
	task.Error = ""
	task.UpdatedAt = time.Now().UTC()
	_ = w.recent.Upsert(*task)
	w.recordTask(*task, task.MediaPaths)

	result := download.Result{Files: make([]download.FileResult, 0, len(task.MediaPaths))}
	for _, path := range task.MediaPaths {
		result.Files = append(result.Files, download.FileResult{Path: path})
	}
	if len(task.MediaPaths) > 0 {
		w.dispatchTaskEvent(ctx, "recording.completed", *task, "录制文件已完成，开始交付")
	}
	warning, err := w.deliverResult(ctx, task, result, task.MediaPaths, task.Text, "开始转发本地文件", "转发完成", "转发失败")
	if err != nil {
		if errors.Is(err, errDeliveryDeferred) {
			return nil
		}
		task.Status = tasks.StatusFailed
		task.Error = err.Error()
		task.Warning = warning
		task.UpdatedAt = time.Now().UTC()
		_ = w.recent.Upsert(*task)
		w.recordTask(*task, task.MediaPaths)
		return err
	}

	task.Status = tasks.StatusDone
	task.Error = ""
	task.Warning = warning
	task.UpdatedAt = time.Now().UTC()
	_ = w.recent.Upsert(*task)
	if err := w.completeForwardTask(task, task.MediaPaths); err != nil {
		return err
	}
	return nil
}

// completeForwardTask persists a finished collector forward. Unlike the
// download completion path it does not claim ownership: an externally owned
// file keeps its original lifecycle even after every target accepted it.
//
// A cleanup deadline is registered only when the persisted receipts prove every
// target settled and the file is bot-owned, in the same ledger update as the
// completion; an existing deadline is never moved forward by a duplicate receipt
// or a restart. A shared artifact is scheduled too — the janitor guards the
// actual deletion against live references, so once the other reference is
// released the expired artifact is reclaimed normally.
//
// A ledger write failure is returned to the caller instead of being swallowed:
// the media has already been delivered, so the completion record must be
// re-persisted (a later pass skips the done receipts and therefore does not
// re-publish) rather than reported as success with an unpersisted deadline.
func (w *Worker) completeForwardTask(task *tasks.Task, artifactPaths []string) error {
	w.reactOrigin(*task, "👍")
	if w.ledger == nil {
		return nil
	}
	now := time.Now().UTC()
	if sharedPath, shared := w.ledger.ArtifactSharedWithLiveRecord(task.ID, artifactPaths); shared {
		log.Printf("task %s forward completion schedules cleanup for shared artifact %s; deletion stays guarded until the other reference is released", task.ID, filepath.Base(sharedPath))
	}
	fingerprints := w.captureArtifactFingerprints(task.ID, *task, artifactPaths)
	if _, _, err := w.ledger.UpdateActive(task.ID, func(record *tasks.Record) {
		record.Status = tasks.StatusDone
		record.Error = ""
		record.Warning = task.Warning
		record.RetryCount = task.RetryCount
		record.Deliveries = mergeDeliveriesPreservingCollection(record.Deliveries, task.Deliveries)
		record.ArtifactPaths = append([]string(nil), artifactPaths...)
		applyArtifactFingerprints(record, fingerprints)
		applyManagedCleanupDeadline(record, now)
	}); err != nil {
		log.Printf("update task ledger %s failed: %v", task.ID, err)
		return err
	}
	return nil
}

// applyManagedCleanupDeadline delegates to the ledger rule so forward
// completion, OpenList reconciliation and crash recovery share one gate.
func applyManagedCleanupDeadline(record *tasks.Record, now time.Time) {
	record.ScheduleManagedCleanup(now)
}

type replayMediaSender interface {
	SendReplayMedia(context.Context, tasks.Target, string, string, bool) error
}

type instagramImageSender interface {
	SendReplayMedia(context.Context, tasks.Target, string, string, bool) error
	SendReplayDocument(context.Context, tasks.Target, string, string, bool) error
}

type xImagePostSender interface {
	SendMediaGroupWithCaption(context.Context, tasks.Target, []string, string, bool) error
	SendReplayMedia(context.Context, tasks.Target, string, string, bool) error
	SendReplayDocument(context.Context, tasks.Target, string, string, bool) error
}

// reactionSender is an optional capability of the Telegram notifier. Missing
// support simply disables reaction feedback; it never fails a task.
type reactionSender interface {
	SendReaction(ctx context.Context, target tasks.Target, msgID int, emoji string) error
}

// reactOrigin updates the 👀 reaction on the originating manual message to the
// terminal 👍/😢. It is best-effort and never blocks or fails the task.
func (w *Worker) reactOrigin(task tasks.Task, emoji string) {
	if w == nil || w.notifier == nil || task.OriginReactionMsgID == 0 || task.OriginReactionTarget.Empty() {
		return
	}
	sender, ok := w.notifier.(reactionSender)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := sender.SendReaction(ctx, task.OriginReactionTarget, task.OriginReactionMsgID, emoji); err != nil {
		log.Printf("[reaction] task %s %s failed (ignored): %v", task.ID, emoji, err)
	}
}

const replayCaptionUTF16Limit = 1024

func replayCaptionFits(text string) bool {
	return len(utf16.Encode([]rune(text))) <= replayCaptionUTF16Limit
}

// DeliverReplay sends one already-archived source message to exactly one
// Telegram target. It deliberately bypasses the normal task planner: a
// historical replay has its own target-scoped ledger and must not inherit a
// current room rule or the collector task's global de-duplication key.
//
// A replay item is successful only when its text and every media item have
// been accepted by Telegram. Supported images and videos use previewable
// Telegram media; callers persist their completed marker only after this
// method returns nil.
func (w *Worker) DeliverReplay(ctx context.Context, target tasks.Target, text, mediaCaption string, mediaPaths []string) error {
	if w == nil || w.notifier == nil {
		return errors.New("telegram notifier is not configured")
	}
	if target.Empty() {
		return errors.New("replay target is empty")
	}
	if len(mediaPaths) == 0 {
		if strings.TrimSpace(text) == "" {
			return nil
		}
		if err := w.notifier.SendText(ctx, target, text); err != nil {
			return deliveryruntime.NewUncertainError(fmt.Sprintf("send replay text: %v; reconcile the Telegram receipt before retrying", err))
		}
		return nil
	}
	mediaSender, ok := w.notifier.(replayMediaSender)
	if !ok {
		return errors.New("telegram notifier does not support replay media")
	}
	fullCaptionFits := replayCaptionFits(text)
	if !fullCaptionFits && strings.TrimSpace(text) != "" {
		if err := w.notifier.SendText(ctx, target, text); err != nil {
			return deliveryruntime.NewUncertainError(fmt.Sprintf("send replay text before media: %v; reconcile the Telegram receipt before retrying", err))
		}
	}
	for index, path := range mediaPaths {
		if strings.TrimSpace(path) == "" {
			return fmt.Errorf("replay media %d is unavailable", index+1)
		}
		caption := mediaCaption
		if index == 0 && fullCaptionFits {
			caption = text
		}
		// LINK posts must remain copyable and forwardable, independently of
		// content-protection preferences for unrelated bot deliveries.
		if err := mediaSender.SendReplayMedia(ctx, target, path, caption, false); err != nil {
			return deliveryruntime.NewUncertainError(fmt.Sprintf("send replay media %d: %v; reconcile all Telegram receipts before retrying", index+1, err))
		}
	}
	return nil
}

func (w *Worker) completeManagedTask(task *tasks.Task, artifactPaths []string) {
	w.reactOrigin(*task, "👍")
	task.Status = tasks.StatusDone
	task.Error = ""
	task.UpdatedAt = time.Now().UTC()
	_ = w.recent.Upsert(*task)
	if w.ledger == nil {
		return
	}
	fingerprints := w.captureArtifactFingerprints(task.ID, *task, artifactPaths)
	cleanupAfter := time.Now().UTC().Add(defaultManagedArtifactRetention)
	if _, _, err := w.ledger.UpdateActive(task.ID, func(record *tasks.Record) {
		record.Status = tasks.StatusDone
		record.Error = ""
		record.Warning = task.Warning
		record.RetryCount = task.RetryCount
		record.Deliveries = mergeDeliveriesPreservingCollection(record.Deliveries, task.Deliveries)
		record.ArtifactPaths = append([]string(nil), artifactPaths...)
		applyArtifactFingerprints(record, fingerprints)
		record.ManagedByTGBot = true
		record.CleanupAfter = cleanupAfter
	}); err != nil {
		log.Printf("update task ledger %s failed: %v", task.ID, err)
	}
}

// failManagedTask records a failed managed task and gives its downloaded
// artifact a retention deadline.
//
// The deadline is advisory, not a deletion order. Once a delivery has failed,
// janitor.eligibleForCleanup refuses to reap the artifact: the media may be the
// only copy left (sources expire, get deleted, or need a login), so reclaiming
// it requires an explicit human decision. The field stays because the panel
// shows it and because a record can be failed for non-delivery reasons, where
// the artifact really is disposable staging.
func (w *Worker) failManagedTask(task *tasks.Task, artifactPaths []string, failure error, warning string) {
	w.reactOrigin(*task, "😢")
	task.Status = tasks.StatusFailed
	task.Error = failure.Error()
	task.Warning = warning
	task.UpdatedAt = time.Now().UTC()
	_ = w.recent.Upsert(*task)
	if w.ledger == nil {
		return
	}
	fingerprints := w.captureArtifactFingerprints(task.ID, *task, artifactPaths)
	cleanupAfter := time.Now().UTC().Add(w.failedRetention())
	if _, _, err := w.ledger.UpdateActive(task.ID, func(record *tasks.Record) {
		record.Status = tasks.StatusFailed
		record.Error = task.Error
		record.Warning = warning
		record.RetryCount = task.RetryCount
		record.Deliveries = mergeDeliveriesPreservingCollection(record.Deliveries, task.Deliveries)
		record.ArtifactPaths = append([]string(nil), artifactPaths...)
		applyArtifactFingerprints(record, fingerprints)
		record.ManagedByTGBot = true
		record.CleanupAfter = cleanupAfter
	}); err != nil {
		log.Printf("update task ledger %s failed: %v", task.ID, err)
	}
}

// resetDeliveriesForNextItem clears the per-item delivery outcome so the next
// payload in a multi-item task fans out to every target again.
//
// It must only be called when the /tag cursor genuinely advances to a new item.
// Calling it while resuming the same item erases the Done marks of targets that
// already received that item, and the retry re-uploads to them.
func resetDeliveriesForNextItem(task *tasks.Task) {
	for index := range task.Deliveries {
		delivery := &task.Deliveries[index]
		delivery.Status = tasks.DeliveryPending
		delivery.Error = ""
	}
}

// failedRetention keeps a failed artifact around long enough for an operator
// retry, but not forever.
func (w *Worker) failedRetention() time.Duration {
	if w.failedArtifactRetention > 0 {
		return w.failedArtifactRetention
	}
	return defaultFailedArtifactRetention
}

// SetFailedArtifactRetention overrides how long a failed managed artifact is
// kept before the janitor reclaims it.
func (w *Worker) SetFailedArtifactRetention(d time.Duration) {
	if d > 0 {
		w.failedArtifactRetention = d
	}
}

func (w *Worker) recordTask(task tasks.Task, artifactPaths []string) error {
	if w.ledger == nil {
		return nil
	}
	var fingerprints map[string]tasks.ArtifactRef
	if artifactPaths != nil {
		fingerprints = w.captureArtifactFingerprints(task.ID, task, artifactPaths)
	}
	if _, _, err := w.ledger.UpdateActive(task.ID, func(record *tasks.Record) {
		record.Status = task.Status
		record.Error = task.Error
		record.Warning = task.Warning
		record.RetryCount = task.RetryCount
		record.Deliveries = mergeDeliveriesPreservingCollection(record.Deliveries, task.Deliveries)
		// The /tag item cursor only ever moves forward. Guarding the write
		// keeps a caller that builds a Task without the cursor from silently
		// rewinding progress and re-sending items that already completed.
		if task.TagNextIndex > record.Task.TagNextIndex {
			record.Task.TagNextIndex = task.TagNextIndex
		}
		if artifactPaths != nil {
			record.ArtifactPaths = append([]string(nil), artifactPaths...)
			applyArtifactFingerprints(record, fingerprints)
		}
	}); err != nil {
		log.Printf("update task ledger %s failed: %v", task.ID, err)
		return err
	}
	return nil
}

type artifactFingerprint struct {
	sizeBytes int64
	sha256    string
}

func (w *Worker) captureArtifactFingerprints(taskID string, task tasks.Task, paths []string) map[string]tasks.ArtifactRef {
	if len(paths) == 0 || task.ProducerID == "native-recording" {
		return nil
	}
	existingByPath := make(map[string]tasks.ArtifactRef)
	if w.ledger != nil {
		if rec, ok := w.ledger.Get(taskID); ok {
			for _, a := range rec.Artifacts {
				if p := filepath.Clean(strings.TrimSpace(a.Path)); p != "" {
					existingByPath[p] = a
				}
			}
			if rec.P3 != nil && len(paths) == 1 && strings.TrimSpace(rec.P3.Artifact.SHA256) != "" {
				p := filepath.Clean(strings.TrimSpace(paths[0]))
				if p != "" {
					existingByPath[p] = tasks.ArtifactRef{
						Path:      p,
						SizeBytes: rec.P3.Artifact.SizeBytes,
						SHA256:    strings.ToLower(strings.TrimSpace(rec.P3.Artifact.SHA256)),
					}
				}
			}
		}
	}
	out := make(map[string]tasks.ArtifactRef, len(paths))
	for _, raw := range paths {
		clean := filepath.Clean(strings.TrimSpace(raw))
		if clean == "." || clean == "" {
			continue
		}
		info, err := os.Lstat(clean)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if prev, ok := existingByPath[clean]; ok && strings.TrimSpace(prev.SHA256) != "" && (prev.SizeBytes <= 0 || prev.SizeBytes == info.Size()) {
			out[clean] = tasks.ArtifactRef{
				Path:      clean,
				SizeBytes: info.Size(),
				SHA256:    strings.ToLower(strings.TrimSpace(prev.SHA256)),
			}
			continue
		}
		if (task.ProducerID == tasks.ShowroomBilibiliProducer || task.ProducerID == tasks.ShowroomOpenListProducer) && len(paths) == 1 && tasks.ValidSourceSHA256(task.Source.ContentID) {
			out[clean] = tasks.ArtifactRef{
				Path:      clean,
				SizeBytes: info.Size(),
				SHA256:    strings.ToLower(strings.TrimSpace(task.Source.ContentID)),
			}
			continue
		}
		sum, err := hashFileSHA256(clean)
		if err != nil {
			continue
		}
		out[clean] = tasks.ArtifactRef{
			Path:      clean,
			SizeBytes: info.Size(),
			SHA256:    sum,
		}
	}
	return out
}

func hashFileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := media.CopyStream(context.Background(), h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func applyArtifactFingerprints(record *tasks.Record, fingerprints map[string]tasks.ArtifactRef) {
	if record == nil || len(fingerprints) == 0 {
		return
	}
	byPath := make(map[string]tasks.ArtifactRef, len(record.Artifacts))
	for _, a := range record.Artifacts {
		if p := filepath.Clean(strings.TrimSpace(a.Path)); p != "" {
			byPath[p] = a
		}
	}
	for clean, fp := range fingerprints {
		a := byPath[clean]
		a.Path = clean
		if fp.SizeBytes > 0 {
			a.SizeBytes = fp.SizeBytes
		}
		if fp.SHA256 != "" {
			a.SHA256 = fp.SHA256
		}
		byPath[clean] = a
	}
	merged := make([]tasks.ArtifactRef, 0, len(byPath))
	for _, a := range byPath {
		merged = append(merged, a)
	}
	record.Artifacts = merged
}

func mergeDeliveriesPreservingCollection(existing []tasks.Delivery, incoming []tasks.Delivery) []tasks.Delivery {
	out := cloneTaskDeliveries(incoming)
	if len(existing) == 0 {
		return out
	}
	for i := range out {
		cur := &out[i]
		if cur.Platform != tasks.PlatformBilibili || strings.TrimSpace(cur.ExternalID) == "" || strings.TrimSpace(cur.SeasonID) == "" {
			continue
		}
		for _, prev := range existing {
			if prev.Platform != tasks.PlatformBilibili ||
				prev.TargetID != cur.TargetID ||
				prev.AccountID != cur.AccountID ||
				prev.ExternalID != cur.ExternalID ||
				prev.SeasonID != cur.SeasonID {
				continue
			}
			if collectionProgressRank(prev) > collectionProgressRank(*cur) {
				cur.CollectionStatus = prev.CollectionStatus
				cur.CollectionError = prev.CollectionError
				cur.CollectionAttempts = prev.CollectionAttempts
				cur.CollectionNextRetryAt = prev.CollectionNextRetryAt
				if prev.UpdatedAt.After(cur.UpdatedAt) {
					cur.UpdatedAt = prev.UpdatedAt
				}
			}
			break
		}
	}
	return out
}

func collectionProgressRank(d tasks.Delivery) int {
	switch strings.ToUpper(strings.TrimSpace(d.CollectionStatus)) {
	case "ADDED", "EXISTS", "MANUAL":
		return 1000000
	case "RETRY":
		return 1000 + d.CollectionAttempts
	case "PENDING":
		return 100 + d.CollectionAttempts
	default:
		return d.CollectionAttempts
	}
}

const showroomTitleTemplate = "【{person}】SHOWROOM {title}-{day_seq}"

func showroomRecordingStamp(task tasks.Task) time.Time {
	jst := time.FixedZone("JST", 9*60*60)
	stamp := task.CreatedAt.In(jst)
	if len(task.MediaPaths) == 1 {
		if at, ok := media.ShowroomRecordingTime(task.MediaPaths[0]); ok {
			return at.In(jst)
		}
	}
	return stamp
}

func (w *Worker) showroomDaySequence(ctx context.Context, task tasks.Task) int {
	source := task.RoutingSource()
	site := strings.ToLower(strings.TrimSpace(source.Site))
	account := strings.ToLower(strings.TrimSpace(source.Account))
	if w == nil || w.ledger == nil || site == "" || account == "" {
		return 1
	}
	targetDate := showroomRecordingStamp(task).Format("2006-01-02")
	type seqItem struct {
		id        string
		contentID string
		stamp     time.Time
		createdAt time.Time
	}
	byKey := make(map[string]seqItem)
	add := func(t tasks.Task) {
		src := t.RoutingSource()
		if !strings.EqualFold(strings.TrimSpace(src.Site), site) || !strings.EqualFold(strings.TrimSpace(src.Account), account) {
			return
		}
		st := showroomRecordingStamp(t)
		if st.Format("2006-01-02") != targetDate {
			return
		}
		key := t.ID
		if key == "" {
			key = src.ContentID
		}
		byKey[key] = seqItem{
			id:        t.ID,
			contentID: src.ContentID,
			stamp:     st,
			createdAt: t.CreatedAt,
		}
	}
	_ = w.ledger.WalkRecords(ctx, func(rec tasks.Record) bool {
		if rec.Task.ID == "" {
			rec.Task.ID = rec.ID
		}
		if rec.Task.CreatedAt.IsZero() {
			rec.Task.CreatedAt = rec.CreatedAt
		}
		add(rec.Task)
		return true
	})
	add(task)
	items := make([]seqItem, 0, len(byKey))
	for _, it := range byKey {
		items = append(items, it)
	}
	sort.Slice(items, func(i, j int) bool {
		if !items[i].stamp.Equal(items[j].stamp) {
			return items[i].stamp.Before(items[j].stamp)
		}
		if !items[i].createdAt.Equal(items[j].createdAt) {
			return items[i].createdAt.Before(items[j].createdAt)
		}
		if items[i].contentID != items[j].contentID {
			return items[i].contentID < items[j].contentID
		}
		return items[i].id < items[j].id
	})
	for idx, it := range items {
		if (task.ID != "" && it.id == task.ID) || (task.ID == "" && it.contentID == source.ContentID) {
			return idx + 1
		}
	}
	return 1
}

func renderDeliveryDescription(task tasks.Task, delivery tasks.Delivery, daySeq string) string {
	template := delivery.Description
	if task.RoutingSource().Site == "showroom" && task.ProducerID == "native-recording" {
		template = strings.ReplaceAll(template, "{title}", showroomRecordingStamp(task).Format("20060102 150405"))
	}
	return renderDeliveryTemplate(template, task, delivery, "{day_seq}", daySeq)
}

func renderDeliveryTemplate(template string, task tasks.Task, delivery tasks.Delivery, extra ...string) string {
	source := task.RoutingSource()
	sourceURL := deliverySourceURL(task, delivery)
	text := strings.TrimSpace(task.Text)
	if sourceURL != "" && task.ProducerID == "collector" {
		if text == sourceURL {
			text = ""
		} else {
			text = strings.TrimSpace(strings.TrimSuffix(text, "\n\n"+sourceURL))
		}
	}
	person := strings.TrimSpace(delivery.SourceDisplayName)
	if person == "" {
		person = source.Account
	}
	stamp := time.Now()
	if source.Site == "showroom" && task.ProducerID == "native-recording" {
		// New captures carry their JST timestamp in the durable file name.
		// Older staged captures can only use the original task creation time.
		stamp = showroomRecordingStamp(task)
		template = strings.ReplaceAll(template, "{title}", stamp.Format("0102"))
	}
	pairs := []string{
		"{person}", person,
		"{date}", stamp.Format("2006-01-02"),
		"{datetime}", stamp.Format("2006-01-02 15:04:05"),
		"{site}", source.Site,
		"{account}", source.Account,
		"{content_id}", source.ContentID,
	}
	pairs = append(pairs, extra...)
	pairs = append(pairs, "{day_seq}", "1", "{text}", text, "{source_url}", sourceURL)
	return strings.TrimSpace(strings.NewReplacer(pairs...).Replace(template))
}

func deliverySourceURL(task tasks.Task, delivery tasks.Delivery) string {
	if sourceURL := strings.TrimSpace(delivery.SourceURL); sourceURL != "" {
		return sourceURL
	}
	return strings.TrimSpace(task.URL)
}

func deliveryPlatform(delivery tasks.Delivery) tasks.Platform {
	if delivery.Platform == "" {
		return tasks.PlatformTelegram
	}
	return delivery.Platform
}

func collectResultFiles(result download.Result) ([]string, error) {
	files := make([]string, 0, len(result.Files))
	for _, item := range result.Files {
		info, err := os.Stat(item.Path)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			files = append(files, item.Path)
			continue
		}
		entries, err := os.ReadDir(item.Path)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				files = append(files, filepath.Join(item.Path, entry.Name()))
			}
		}
	}
	if len(files) == 0 {
		return nil, errors.New("no media files for delivery")
	}
	return files, nil
}

func dependencyState(deliveries []tasks.Delivery, dependencies []string) (bool, string) {
	if len(dependencies) == 0 {
		return true, ""
	}
	statuses := make(map[string]tasks.DeliveryStatus, len(deliveries))
	for _, delivery := range deliveries {
		statuses[delivery.TargetID] = delivery.Status
	}
	for _, dependency := range dependencies {
		status, exists := statuses[dependency]
		if !exists {
			return false, "missing dependency " + dependency
		}
		if status == tasks.DeliveryFailed {
			return false, "dependency failed " + dependency
		}
		if status != tasks.DeliveryDone && status != tasks.DeliverySuccess {
			return false, ""
		}
	}
	return true, ""
}

func (w *Worker) deliverResult(ctx context.Context, task *tasks.Task, result download.Result, artifactPaths []string, text, startMessage, completeMessage, failurePrefix string) (string, error) {
	*task = task.FreezeDeliveries()
	if len(task.Deliveries) == 0 {
		return "", errors.New("task has no delivery target")
	}

	for _, index := range tasks.PrioritizedDeliveryIndices(task.Deliveries, w.uploadPriority) {
		delivery := &task.Deliveries[index]
		// Only a delivery that has never run (pending) or is waiting for its
		// dependency is deliverable. Everything else is settled history:
		// delivered, failed, canceled, retention-expired, or explicitly
		// abandoned by an operator. Re-delivering any of those would publish
		// content the operator deliberately stopped.
		if delivery.Status != tasks.DeliveryPending && delivery.Status != tasks.DeliveryWaiting {
			continue
		}
		// A cancellation that committed while the download was finishing must
		// not publish anything: check before every target, and again right
		// before the send below.
		if w.taskCanceled(task.ID) {
			return "", errTaskCanceled
		}
		ready, dependencyFailure := dependencyState(task.Deliveries, delivery.DependsOn)
		if dependencyFailure != "" {
			delivery.Status = tasks.DeliveryFailed
			delivery.Error = dependencyFailure
			delivery.UpdatedAt = time.Now().UTC()
			if err := w.recordTask(*task, artifactPaths); err != nil {
				return "", fmt.Errorf("persist delivery dependency failure: %w", err)
			}
			continue
		}
		if !ready {
			delivery.Status = tasks.DeliveryWaiting
			delivery.UpdatedAt = time.Now().UTC()
			if err := w.recordTask(*task, artifactPaths); err != nil {
				return "", fmt.Errorf("persist delivery dependency wait: %w", err)
			}
			continue
		}

		if task.ProducerID == "native-recording" {
			if err := w.verifyRecordingTarget(ctx, task); err != nil {
				return "", err
			}
		}
		platform := deliveryPlatform(*delivery)
		previousDelivery := *delivery
		delivery.Status = tasks.DeliveryUploading
		delivery.Error = ""
		delivery.ExternalID = ""
		delivery.ExternalURL = ""
		delivery.RemotePaths = nil
		delivery.RemoteState = ""
		delivery.ReceiptVerifiedAt = time.Time{}
		delivery.Attempts++
		delivery.UpdatedAt = time.Now().UTC()
		if err := w.recordTask(*task, artifactPaths); err != nil {
			*delivery = previousDelivery
			return "", fmt.Errorf("persist delivery uploading state before external upload: %w", err)
		}
		if w.taskCanceled(task.ID) {
			return "", errTaskCanceled
		}
		if !silentSocialTask(*task) {
			w.dispatchTaskEvent(ctx, "delivery.started", *task, fmt.Sprintf("开始交付到 %s", platform))
		}

		deliveryCtx := w.observeExecution(ctx, task, "delivery", delivery)
		var deliveryErr error
		if platform == tasks.PlatformTelegram {
			if w.notifier == nil {
				deliveryErr = errors.New("telegram notifier is not configured")
			} else {
				deliveryTask := *task
				deliveryTask.Target = delivery.Target
				deliveryTask.Deliveries = nil
				textPublished := false
				instagramImages, attachInstagramCaption, imageErr := instagramImageFiles(*task, result, text)
				xImages, attachXCaption, xImageErr := xImageFiles(*task, result, text)
				if imageErr != nil {
					deliveryErr = imageErr
				} else if xImageErr != nil {
					deliveryErr = xImageErr
				}
				if startMessage != "" {
					w.sendTaskProgress(ctx, *task, delivery.Target, startMessage)
				}
				if deliveryErr == nil && !attachInstagramCaption && !attachXCaption && !isManualInstagramCaptureTask(*task) && strings.TrimSpace(text) != "" {
					if err := w.notifier.SendText(ctx, delivery.Target, text); err != nil {
						log.Printf("send text for task %s target %s failed: %v", task.ID, delivery.TargetID, err)
						// A typed rejection is retryable; an ambiguous publish receipt
						// must block replay. Neither outcome authorizes sending media
						// after the caption failed.
						deliveryErr = telegram.ClassifyPublishError(err)
					} else {
						textPublished = true
					}
				}
				if deliveryErr == nil {
					stopUploadProgress := w.startUploadProgress(deliveryCtx, *task, delivery.Target, tasks.PlatformTelegram, resultTotalBytes(result))
					if attachInstagramCaption {
						deliveryErr = w.uploadInstagramImages(deliveryCtx, deliveryTask, instagramImages, text)
					} else if attachXCaption {
						deliveryErr = w.uploadXImagePost(deliveryCtx, deliveryTask, xImages, text)
					} else {
						deliveryErr = w.uploadResult(deliveryCtx, deliveryTask, result)
					}
					stopUploadProgress()
					if deliveryErr != nil && textPublished && !deliveryruntime.IsUncertain(deliveryErr) {
						// The caption was already accepted. Retrying the whole
						// delivery would post that text a second time.
						deliveryErr = deliveryruntime.NewUncertainError("Telegram text was published but media delivery failed; reconcile remote messages before retrying")
					}
				}
			}
		} else if w.uploaders == nil {
			deliveryErr = errors.New("platform uploader registry is not configured")
		} else {
			files, err := collectResultFiles(result)
			if err == nil && (task.ProducerID == tasks.ShowroomBilibiliProducer || task.ProducerID == tasks.ShowroomOpenListProducer) {
				err = verifyDelegatedRecording(ctx, *task, files)
			}
			if err != nil {
				deliveryErr = err
			} else {
				daySeq := strconv.Itoa(w.showroomDaySequence(deliveryCtx, *task))
				title := renderDeliveryTemplate(delivery.TitleTemplate, *task, *delivery, "{day_seq}", daySeq)
				if title == "" {
					fallback := "【{person}】{site} {date}"
					if task.RoutingSource().Site == "showroom" && task.ProducerID == "native-recording" {
						fallback = showroomTitleTemplate
					}
					title = renderDeliveryTemplate(fallback, *task, *delivery, "{day_seq}", daySeq)
				}
				description := renderDeliveryDescription(*task, *delivery, daySeq)
				sourceURL := deliverySourceURL(*task, *delivery)
				var collectionAdder BilibiliCollectionAdder
				if platform == tasks.PlatformBilibili && strings.TrimSpace(delivery.SeasonID) != "" {
					if adder, ok := w.uploaders.Get(platform).(BilibiliCollectionAdder); ok {
						collectionAdder = adder
					}
				}
				requestSeasonID := delivery.SeasonID
				if collectionAdder != nil {
					// Persist the verified upload receipt before attempting any
					// collection mutation so an interrupted season call never
					// loses the verified BV receipt.
					requestSeasonID = ""
				}
				request := deliveryruntime.Request{
					SourceSite: task.RoutingSource().Site,
					Platform:   platform, AccountID: delivery.AccountID, Files: files,
					Title: title, Description: description,
					Tags: append([]string(nil), delivery.Tags...), SourceURL: sourceURL,
					RemoteDir: delivery.RemoteDir, Partition: delivery.Partition,
					SeasonID: requestSeasonID, Copyright: delivery.Copyright,
					DelaySeconds: delivery.BilibiliDTime, BilibiliLine: delivery.BilibiliLine,
					BilibiliSubmit: delivery.BilibiliSubmit, Dynamic: delivery.BilibiliDynamic,
					NoReprint: delivery.BilibiliNoReprint,
				}
				cleanupCover := func() {}
				if platform == tasks.PlatformBilibili && strings.EqualFold(task.RoutingSource().Site, "tiktok") {
					configureTikTokBilibili(&request, *task, *delivery)
					if len(files) > 0 {
						request.CoverPath, cleanupCover = w.tikTokBilibiliCover(deliveryCtx, files[0])
					}
				} else if platform == tasks.PlatformAcfun && len(files) > 0 {
					// AcFun createDouga requires an uploaded cover. Reuse the existing
					// bounded ffmpeg frame extractor so the native uploader receives a
					// temporary JPEG without decoding the video in the Go heap.
					request.CoverPath, cleanupCover = w.tikTokBilibiliCover(deliveryCtx, files[0])
				}
				stopUploadProgress := w.startUploadProgress(deliveryCtx, *task, task.Target, platform, filesTotalBytes(files))
				uploadResult, err := w.uploaders.Upload(deliveryCtx, request)
				stopUploadProgress()
				cleanupCover()
				// A known BV or remote path survives a failed readback. It is a
				// reconciliation candidate, not a successful receipt.
				if uploadResult.ExternalID != "" || uploadResult.ExternalURL != "" || len(uploadResult.RemotePaths) > 0 || uploadResult.RemoteState != "" || uploadResult.OpenListWebURL != "" || len(uploadResult.OpenListFiles) > 0 || !uploadResult.ReceiptVerifiedAt.IsZero() {
					delivery.ExternalID = uploadResult.ExternalID
					delivery.ExternalURL = uploadResult.ExternalURL
					delivery.RemotePaths = append([]string(nil), uploadResult.RemotePaths...)
					delivery.RemoteState = uploadResult.RemoteState
					delivery.OpenListWebURL = uploadResult.OpenListWebURL
					delivery.OpenListFiles = append([]tasks.OpenListFileLink(nil), uploadResult.OpenListFiles...)
					delivery.ReceiptVerifiedAt = uploadResult.ReceiptVerifiedAt
				}
				if err == nil && (task.ProducerID == tasks.ShowroomBilibiliProducer || task.ProducerID == tasks.ShowroomOpenListProducer) {
					if checkErr := verifyDelegatedRecording(ctx, *task, files); checkErr != nil {
						err = deliveryruntime.NewUncertainError("recording changed during submission; retain and reconcile")
						delivery.ReceiptVerifiedAt = time.Time{}
					}
				}
				if err != nil {
					deliveryErr = err
				} else if platform == tasks.PlatformBilibili && !delivery.VerifiedBilibiliReceipt() {
					deliveryErr = deliveryruntime.NewUncertainError("Bilibili submission has no verified archive readback; reconcile before retry")
				} else if platform == tasks.PlatformOpenList && !delivery.VerifiedOpenListReceipt() {
					deliveryErr = deliveryruntime.NewUncertainError("OpenList upload has no verified remote receipt; reconcile before retry")
				} else {
					delivery.ExternalID = uploadResult.ExternalID
					delivery.ExternalURL = uploadResult.ExternalURL
					if collectionAdder != nil {
						delivery.CollectionStatus = "PENDING"
						delivery.CollectionError = ""
					} else {
						delivery.CollectionStatus = uploadResult.CollectionStatus
						delivery.CollectionError = uploadResult.CollectionError
					}
				}
			}
		}

		if deliveryErr != nil {
			var cooldown *deliveryruntime.BilibiliCooldownError
			if platform == tasks.PlatformBilibili && errors.As(deliveryErr, &cooldown) && delivery.ExternalID == "" && delivery.ExternalURL == "" && len(delivery.RemotePaths) == 0 && delivery.ReceiptVerifiedAt.IsZero() && w.deferBilibiliForward(ctx, task, index, previousDelivery, cooldown.Until, cooldown.Error()) {
				return cooldown.Error(), errDeliveryDeferred
			}
			delivery.UpdatedAt = time.Now().UTC()
			if deliveryruntime.IsUncertain(deliveryErr) {
				// The publish outcome cannot be proven either way (for example
				// an upload killed after its progress went silent). Recording
				// a failure here would authorize a retry that could duplicate
				// a real publication; uncertainty keeps the media as evidence
				// and leaves the decision to an operator.
				delivery.Status = tasks.DeliveryUncertain
				delivery.Error = deliveryErr.Error()
				if err := w.recordTask(*task, artifactPaths); err != nil {
					return "", deliveryruntime.NewUncertainError(fmt.Sprintf("%s upload outcome is uncertain and its ledger state could not be saved: %v", platform, err))
				}
				if platform == tasks.PlatformTelegram && failurePrefix != "" && w.notifier != nil && w.events == nil {
					_ = w.notifier.SendText(ctx, delivery.Target, failurePrefix+": "+deliveryErr.Error())
				}
				w.dispatchTaskEvent(ctx, "delivery."+string(platform)+".uncertain", *task, fmt.Sprintf("%s 交付结果不确定，需要人工确认：%v", platform, deliveryErr))
				continue
			}
			delivery.Status = tasks.DeliveryFailed
			delivery.Error = deliveryErr.Error()
			if err := w.recordTask(*task, artifactPaths); err != nil {
				delivery.Status = tasks.DeliveryUncertain
				delivery.Error = fmt.Sprintf("%s failure could not be durably recorded; outcome is uncertain: %v", platform, err)
				delivery.UpdatedAt = time.Now().UTC()
				_ = w.recordTask(*task, artifactPaths)
				return "", deliveryruntime.NewUncertainError(delivery.Error)
			}
			if platform == tasks.PlatformTelegram && failurePrefix != "" && w.notifier != nil && w.events == nil {
				_ = w.notifier.SendText(ctx, delivery.Target, failurePrefix+": "+deliveryErr.Error())
			}
			w.dispatchTaskEvent(ctx, "delivery."+string(platform)+".failed", *task, fmt.Sprintf("%s 交付失败：%v", platform, deliveryErr))
			w.observeDelivery(*task, *delivery, false)
			continue
		}

		delivery.Status = tasks.DeliveryDone
		delivery.Error = ""
		delivery.UpdatedAt = time.Now().UTC()
		if err := w.recordTask(*task, artifactPaths); err != nil {
			delivery.Status = tasks.DeliveryUncertain
			delivery.Error = fmt.Sprintf("%s upload succeeded but its result could not be durably recorded: %v", platform, err)
			delivery.UpdatedAt = time.Now().UTC()
			_ = w.recordTask(*task, artifactPaths)
			return "", deliveryruntime.NewUncertainError(delivery.Error)
		}
		if platform == tasks.PlatformBilibili && strings.TrimSpace(delivery.SeasonID) != "" && strings.EqualFold(strings.TrimSpace(delivery.CollectionStatus), "PENDING") {
			if adder, ok := w.uploaders.Get(platform).(BilibiliCollectionAdder); ok {
				if colErr := w.applyCollectionToDelivery(ctx, task.ID, delivery, adder, time.Now().UTC()); colErr != nil {
					log.Printf("persist post-upload collection outcome task=%s err=%v", task.ID, colErr)
				}
			}
		}
		if platform == tasks.PlatformTelegram && completeMessage != "" && w.notifier != nil && w.events == nil && !silentSocialTask(*task) {
			_ = w.notifier.SendText(ctx, delivery.Target, completeMessage)
		}
		// Manual /get gd and /get gd-only tasks request exactly one archive
		// card to the requesting chat once their OpenList delivery is durably
		// Done. The persisted flag keeps crash recovery from re-sending it.
		if platform == tasks.PlatformOpenList && delivery.ArchiveNotify && !delivery.ArchiveNotified && w.notifier != nil {
			if sender, ok := w.notifier.(telegram.ArchiveCardSender); ok {
				card := telegram.ArchiveCardFromDelivery(*task, *delivery)
				if err := sender.SendArchiveCard(ctx, task.Target, card); err != nil {
					log.Printf("send archive card task=%s failed: %v", task.ID, err)
				} else {
					delivery.ArchiveNotified = true
					delivery.UpdatedAt = time.Now().UTC()
					if err := w.recordTask(*task, artifactPaths); err != nil {
						log.Printf("persist archive card receipt task=%s failed: %v", task.ID, err)
					}
				}
			}
		}
		if !silentSocialTask(*task) {
			w.dispatchTaskEvent(ctx, "delivery."+string(platform)+".completed", *task, fmt.Sprintf("%s 交付完成", platform))
		}
		w.observeDelivery(*task, *delivery, true)
	}

	status, warning := tasks.DeliveryOutcome(task.Deliveries)
	if status == tasks.StatusFailed {
		return warning, errors.New(warning)
	}
	return warning, nil
}

func silentSocialTask(task tasks.Task) bool {
	site := strings.ToLower(strings.TrimSpace(task.Source.Site))
	return task.UserID == 0 && (site == "instagram" || site == "x") && strings.TrimSpace(task.Source.Account) != "" && strings.TrimSpace(task.Source.ContentID) != ""
}

func instagramImageFiles(task tasks.Task, result download.Result, caption string) ([]string, bool, error) {
	if !silentSocialTask(task) || !strings.EqualFold(strings.TrimSpace(task.Source.Site), "instagram") ||
		strings.TrimSpace(caption) == "" || strings.TrimSpace(result.ExternalURL) != "" {
		return nil, false, nil
	}
	files, err := collectResultFiles(result)
	if err != nil {
		return nil, false, err
	}
	for _, path := range files {
		switch strings.ToLower(filepath.Ext(path)) {
		case ".jpg", ".jpeg", ".png", ".webp":
		default:
			return nil, false, nil
		}
	}
	// A single image keeps the preview+original pair. Multi-item posts go
	// through the album path so images and videos arrive together in one media
	// group with the caption attached exactly once (no separate-text + album
	// duplicate, matching the reported rui_tachihara whole-page Story case).
	if len(files) == 1 {
		return files, true, nil
	}
	return files, false, nil
}

func instagramTimestampLabel(caption string) string {
	for _, line := range strings.Split(caption, "\n") {
		line = strings.TrimSpace(line)
		if strings.Contains(line, " JST") {
			return line
		}
	}
	return "Instagram 原图"
}

func sanitizeUploadSegment(s string) string {
	s = strings.TrimSpace(s)
	s = strings.ReplaceAll(s, " ", "")
	s = strings.ReplaceAll(s, "\u3000", "")
	s = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return -1
		}
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|':
			return '-'
		}
		return r
	}, s)
	s = strings.Trim(s, ".-_ ")
	lower := strings.ToLower(s)
	if lower == "none" || lower == "null" {
		return ""
	}
	return s
}

func isTelegramBotTask(task tasks.Task) bool {
	return task.UserID != 0 || strings.Contains(strings.ToLower(task.ProducerID), "telegram")
}

func normalizeUploadPlatform(site, caption, contentID string) string {
	key := strings.ToLower(strings.TrimSpace(site))
	key = strings.TrimPrefix(key, "www.")
	key = strings.TrimSuffix(key, ".com")
	switch key {
	case "twitter", "x":
		return "x"
	case "tiktok":
		return "tiktok"
	case "instagram":
		if strings.Contains(caption, "#ins快拍") || strings.Contains(strings.ToLower(caption), "/stories/") || strings.Contains(strings.ToLower(contentID), "story") {
			return "ig-story"
		}
		return "ig"
	default:
		if platform := sanitizeUploadSegment(key); platform != "" {
			return platform
		}
		return "media"
	}
}

func buildSocialUploadFilename(task tasks.Task, caption, rawPath string, index int) string {
	person := ""
	for _, d := range task.Deliveries {
		if name := sanitizeUploadSegment(d.SourceDisplayName); name != "" {
			person = name
			break
		}
	}
	if person == "" {
		person = sanitizeUploadSegment(strings.TrimPrefix(task.Source.Account, "@"))
	}
	site := strings.TrimSpace(task.Source.Site)
	if site == "" {
		site = task.RoutingSource().Site
	}
	platform := normalizeUploadPlatform(site, caption, task.Source.ContentID)
	if person == "" || strings.EqualFold(sanitizeUploadSegment(person), platform) {
		if isTelegramBotTask(task) && !strings.EqualFold(platform, "tgbot") {
			person = "tgbot"
		} else {
			person = "media"
		}
	}

	jst := time.FixedZone("JST", 9*60*60)
	ts := ""
	for _, line := range strings.Split(caption, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasSuffix(line, " JST") {
			if parsed, err := time.ParseInLocation("2006-01-02 15:04:05 JST", line, jst); err == nil {
				ts = parsed.Format("20060102_150405")
				break
			}
		}
	}
	if ts == "" {
		if !task.CreatedAt.IsZero() {
			ts = task.CreatedAt.In(jst).Format("20060102_150405")
		} else {
			ts = time.Now().In(jst).Format("20060102_150405")
		}
	}

	ext := strings.ToLower(filepath.Ext(rawPath))
	if ext == "" {
		ext = ".bin"
	}
	return fmt.Sprintf("%s-%s-%s-%02d%s", person, platform, ts, index+1, ext)
}

func withUploadFilename(rawPath, filename string) (string, func(), error) {
	noop := func() {}
	if strings.TrimSpace(filename) == "" || filepath.Base(rawPath) == filename {
		return rawPath, noop, nil
	}
	tmpDir, err := os.MkdirTemp("", "gotorelay-rename-*")
	if err != nil {
		return rawPath, noop, err
	}
	cleanup := func() { _ = os.RemoveAll(tmpDir) }
	dst := filepath.Join(tmpDir, filename)
	// Use a symlink rather than os.Link so Linux does not bump the source
	// inode's ctime_ns / nlink and trip external recorder source_identity gates.
	linkTarget := rawPath
	if abs, absErr := filepath.Abs(rawPath); absErr == nil {
		linkTarget = abs
	}
	if err := os.Symlink(linkTarget, dst); err == nil {
		return dst, cleanup, nil
	}
	srcFile, err := os.Open(rawPath)
	if err != nil {
		cleanup()
		return rawPath, noop, err
	}
	defer srcFile.Close()
	dstFile, err := os.Create(dst)
	if err != nil {
		cleanup()
		return rawPath, noop, err
	}
	if _, err := io.Copy(dstFile, srcFile); err != nil {
		_ = dstFile.Close()
		cleanup()
		return rawPath, noop, err
	}
	if err := dstFile.Close(); err != nil {
		cleanup()
		return rawPath, noop, err
	}
	return dst, cleanup, nil
}

func buildSocialUploadArchiveName(task tasks.Task, count int) string {
	sample := buildSocialUploadFilename(task, task.Text, "archive.zip", 0)
	base := strings.TrimSuffix(sample, "-01.zip")
	if base == "" || base == sample {
		base = "media-archive"
	}
	return fmt.Sprintf("%s-%02dp.zip", base, count)
}

func socialSourceLabel(task tasks.Task) string {
	person := ""
	for _, d := range task.Deliveries {
		if name := sanitizeUploadSegment(d.SourceDisplayName); name != "" {
			person = name
			break
		}
	}
	if person == "" {
		person = sanitizeUploadSegment(strings.TrimPrefix(task.Source.Account, "@"))
	}
	platform := strings.ToLower(strings.TrimSpace(task.Source.Site))
	switch platform {
	case "twitter", "x":
		platform = "X"
	case "instagram":
		platform = "IG"
	}
	if person != "" && platform != "" {
		return person + " · " + platform
	}
	if person != "" {
		return person
	}
	if platform != "" {
		return platform
	}
	return "原图"
}

func (w *Worker) uploadInstagramImages(ctx context.Context, task tasks.Task, paths []string, caption string) (resultErr error) {
	sender, ok := w.notifier.(instagramImageSender)
	if !ok {
		return errors.New("telegram notifier does not support Instagram preview and original delivery")
	}
	published := false
	defer func() { resultErr = partialTelegramError(resultErr, published) }()
	timestamp := instagramTimestampLabel(caption)
	for index, path := range paths {
		previewCaption := caption
		if index > 0 {
			previewCaption = timestamp + " · #ins快拍"
		}
		if err := sender.SendReplayMedia(ctx, task.Target, path, previewCaption, w.protectContent); err != nil {
			return err
		}
		published = true
		uploadName := buildSocialUploadFilename(task, caption, path, index)
		docPath, cleanup, err := withUploadFilename(path, uploadName)
		if err != nil {
			docPath = path
			cleanup = func() {}
		}
		sendErr := sender.SendReplayDocument(ctx, task.Target, docPath, timestamp+" · 原图文件", w.protectContent)
		cleanup()
		if sendErr != nil {
			return sendErr
		}
	}
	return nil
}

func xImageFiles(task tasks.Task, result download.Result, caption string) ([]string, bool, error) {
	if !silentSocialTask(task) || !strings.EqualFold(strings.TrimSpace(task.Source.Site), "x") ||
		strings.TrimSpace(caption) == "" || strings.TrimSpace(result.ExternalURL) != "" {
		return nil, false, nil
	}
	files, err := collectResultFiles(result)
	if err != nil {
		return nil, false, err
	}
	for _, path := range files {
		switch strings.ToLower(filepath.Ext(path)) {
		case ".jpg", ".jpeg", ".png", ".webp":
		default:
			return nil, false, nil
		}
	}
	return files, len(files) > 0, nil
}

func (w *Worker) uploadXImagePost(ctx context.Context, task tasks.Task, paths []string, caption string) (resultErr error) {
	sender, ok := w.notifier.(xImagePostSender)
	if !ok {
		return errors.New("telegram notifier does not support captioned image albums and original files")
	}
	if !replayCaptionFits(caption) {
		return errors.New("X post text exceeds Telegram's image album caption limit")
	}
	if len(paths) == 0 {
		return errors.New("X image post has no image files")
	}
	published := false
	defer func() { resultErr = partialTelegramError(resultErr, published) }()
	for start := 0; start < len(paths); start += 10 {
		end := min(start+10, len(paths))
		groupCaption := ""
		if start == 0 {
			groupCaption = caption
		}
		if err := sender.SendMediaGroupWithCaption(ctx, task.Target, paths[start:end], groupCaption, w.protectContent); err != nil {
			if !telegram.IsRecoverableAlbumError(err) {
				return err
			}
			for index, path := range paths[start:end] {
				itemCaption := ""
				if start == 0 && index == 0 {
					itemCaption = caption
				}
				if fallbackErr := sender.SendReplayMedia(ctx, task.Target, path, itemCaption, w.protectContent); fallbackErr != nil {
					return fallbackErr
				}
				published = true
			}
		} else {
			published = true
		}
	}
	for index, path := range paths {
		fileCaption := fmt.Sprintf("原图文件 %d/%d", index+1, len(paths))
		uploadName := buildSocialUploadFilename(task, caption, path, index)
		docPath, cleanup, err := withUploadFilename(path, uploadName)
		if err != nil {
			docPath = path
			cleanup = func() {}
		}
		sendErr := sender.SendReplayDocument(ctx, task.Target, docPath, fileCaption, w.protectContent)
		cleanup()
		if sendErr != nil {
			return sendErr
		}
		published = true
	}
	return nil
}

func (w *Worker) sendTaskProgress(ctx context.Context, task tasks.Task, target tasks.Target, message string) {
	if w.notifier != nil && w.events == nil && !silentSocialTask(task) {
		_ = w.notifier.SendProgress(ctx, target, message)
	}
}

// isPrivateTelegramTask reports whether the task originated from a private
// Telegram chat that should receive a streaming status card for its own task.
func isPrivateTelegramTask(task tasks.Task) bool {
	if task.UserID != 0 {
		return true
	}
	return task.Target.Kind == tasks.PeerUser && task.Target.ID != 0 && !task.Target.IsSelf
}

// sendPrivateTaskProgress forwards one already-formatted status card update to
// the requesting private chat. Management-channel event dispatch is separate;
// this closes the loop for manual /get and /tag requests.
func (w *Worker) sendPrivateTaskProgress(ctx context.Context, task tasks.Task, message string) {
	if w.notifier == nil || w.events == nil || !isPrivateTelegramTask(task) || silentSocialTask(task) || task.Target.Empty() {
		return
	}
	if err := w.notifier.SendProgress(ctx, task.Target, message); err != nil {
		log.Printf("send private task progress task=%s failed: %v", task.ID, err)
	}
}

func (w *Worker) dispatchTaskEvent(ctx context.Context, eventType string, task tasks.Task, summary string) {
	message := w.taskEventMessage(task, summary)
	w.dispatchEvent(ctx, eventType, message)
	w.sendPrivateTaskProgress(ctx, task, message)
}

func (w *Worker) sendProgressToActiveDeliveries(ctx context.Context, task tasks.Task, message string) {
	if w.notifier == nil || w.events != nil {
		return
	}
	for _, delivery := range task.FreezeDeliveries().Deliveries {
		if deliveryPlatform(delivery) != tasks.PlatformTelegram {
			continue
		}
		if !tasks.DeliveryStatusActive(delivery.Status) {
			continue
		}
		w.sendTaskProgress(ctx, task, delivery.Target, message)
	}
}

func (w *Worker) sendTextToActiveDeliveries(ctx context.Context, task tasks.Task, message string) {
	if w.notifier == nil {
		return
	}
	for _, delivery := range task.FreezeDeliveries().Deliveries {
		if deliveryPlatform(delivery) != tasks.PlatformTelegram {
			continue
		}
		if !tasks.DeliveryStatusActive(delivery.Status) {
			continue
		}
		_ = w.notifier.SendText(ctx, delivery.Target, message)
	}
}

func (w *Worker) sendTextToAllDeliveries(ctx context.Context, task tasks.Task, message string) {
	if w.notifier == nil {
		return
	}
	for _, delivery := range task.FreezeDeliveries().Deliveries {
		if deliveryPlatform(delivery) != tasks.PlatformTelegram {
			continue
		}
		_ = w.notifier.SendText(ctx, delivery.Target, message)
	}
}

func cloneTaskDeliveries(deliveries []tasks.Delivery) []tasks.Delivery {
	return append([]tasks.Delivery(nil), deliveries...)
}

func (w *Worker) handleTask(ctx context.Context, task tasks.Task) {
	if task.MCPScoped {
		ctx = context.WithValue(ctx, scopedOperationContextKey{}, true)
	}
	ctx, releaseCancel := w.beginCancelable(ctx, task.ID)
	defer releaseCancel()
	task = task.FreezeDeliveries()
	if task.Kind == tasks.KindForward {
		w.handleForwardTask(ctx, task)
		return
	}
	if task.Kind == tasks.KindGet && len(task.MediaPaths) > 0 {
		w.handleManagedArtifactRetry(ctx, task)
		return
	}

	// 不论成功/失败，结束后清理临时文件
	taskTempDir := w.downloader.TaskTempDir(task.ID)
	// 磁盘准入：临时目录此刻还不存在，探测最近的已存在父目录。
	if w.applyDiskGuard(ctx, task, taskTempDir) {
		return
	}
	if task.Kind == tasks.KindTag {
		w.handleTagTask(ctx, task)
		return
	}
	keepTaskTemp := false
	defer func() {
		if d := taskTempDir; d != "" && !keepTaskTemp {
			_ = os.RemoveAll(d)
		}
	}()

	task.Status = tasks.StatusDownloading
	task.UpdatedAt = time.Now().UTC()
	_ = w.recent.Upsert(task)
	w.recordTask(task, nil)
	w.sendProgressToActiveDeliveries(ctx, task, "任务开始执行")
	if !silentSocialTask(task) {
		w.dispatchTaskEvent(ctx, "download.start", task, "下载开始")
	}

	progressCtx, stopProgress := context.WithCancel(ctx)
	progressDone := make(chan struct{})
	go func() {
		defer close(progressDone)
		w.reportDownloadProgress(progressCtx, task)
	}()

	result, err := w.downloader.Download(w.observeExecution(ctx, &task, "download", nil), task)
	stopProgress()
	<-progressDone
	if err != nil {
		if w.taskCanceled(task.ID) {
			// Cancellation is not a failure: keep the ledger as canceled, do not
			// retry, and do not claim the download failed.
			w.sendTextToActiveDeliveries(ctx, task, "任务已取消")
			return
		}
		if w.diskPauseMessage(task.ID) != "" {
			// The disk guard already stopped this download, persisted the pause
			// and re-queued it. Reporting a failure would be a lie and would
			// consume a retry.
			return
		}
		if w.maybeRetryDownload(ctx, task, err) {
			return
		}
		w.dispatchTaskEvent(ctx, "download.failed", task, "下载失败："+compactErrorSummary(err.Error(), 120))
		if w.events == nil {
			w.sendTextToActiveDeliveries(ctx, task, "任务失败: "+err.Error())
		}
		return
	}
	if w.taskCanceled(task.ID) {
		// The operator canceled while the download was finishing. Publishing now
		// would deliver a task that was explicitly stopped.
		w.sendTextToActiveDeliveries(ctx, task, "任务已取消")
		return
	}
	artifactPaths := resultPaths(result)
	keepTaskTemp = len(artifactPaths) > 0
	if strings.TrimSpace(task.Text) == "" && isManualInstagramCaptureTask(task) {
		task.Text = formatInstagramDeliveryText(task, result.Instagram)
	}

	if !silentSocialTask(task) {
		w.dispatchTaskEvent(ctx, "download.complete", task, "下载完成")
	}
	task.Status = tasks.StatusUploading
	task.UpdatedAt = time.Now().UTC()
	_ = w.recent.Upsert(task)
	w.recordTask(task, artifactPaths)
	warning, deliveryErr := w.deliverResult(ctx, &task, result, artifactPaths, task.Text, "下载完成，开始上传", "任务完成", "上传失败")
	if deliveryErr != nil {
		if errors.Is(deliveryErr, errTaskCanceled) || w.taskCanceled(task.ID) {
			w.sendTextToActiveDeliveries(ctx, task, "任务已取消")
			return
		}
		w.failManagedTask(&task, artifactPaths, deliveryErr, warning)
		return
	}

	task.Warning = warning
	w.completeManagedTask(&task, artifactPaths)
}

func (w *Worker) handleManagedArtifactRetry(ctx context.Context, task tasks.Task) {
	task = task.FreezeDeliveries()
	if strings.TrimSpace(task.Text) == "" && isManualInstagramCaptureTask(task) {
		task.Text = formatInstagramDeliveryText(task, nil)
	}
	task.Status = tasks.StatusUploading
	task.Error = ""
	task.UpdatedAt = time.Now().UTC()
	_ = w.recent.Upsert(task)
	w.recordTask(task, task.MediaPaths)

	result := download.Result{Files: make([]download.FileResult, 0, len(task.MediaPaths))}
	for _, path := range task.MediaPaths {
		result.Files = append(result.Files, download.FileResult{Path: path})
	}
	warning, deliveryErr := w.deliverResult(ctx, &task, result, task.MediaPaths, task.Text, "下载完成，开始上传", "任务完成", "上传失败")
	if deliveryErr != nil {
		if errors.Is(deliveryErr, errTaskCanceled) || w.taskCanceled(task.ID) {
			w.sendTextToActiveDeliveries(ctx, task, "任务已取消")
			return
		}
		w.failManagedTask(&task, task.MediaPaths, deliveryErr, warning)
		return
	}
	task.Warning = warning
	w.completeManagedTask(&task, task.MediaPaths)
}

func resultPaths(result download.Result) []string {
	paths := make([]string, 0, len(result.Files))
	for _, file := range result.Files {
		if file.Path != "" {
			paths = append(paths, file.Path)
		}
	}
	return paths
}

// maybeRetryDownload 下载失败时把任务重新入队延迟重试。
// 返回 true 表示已安排重试；false 表示已用尽重试次数，调用方应判任务失败。
func (w *Worker) maybeRetryDownload(ctx context.Context, task tasks.Task, err error) bool {
	// An operator cancellation or worker shutdown owns its own state transition.
	// A downloader may independently return context.Canceled while our context
	// is still live; silently returning then strands a durable queue lease.
	if w.taskCanceled(task.ID) || errors.Is(ctx.Err(), context.Canceled) {
		return false
	}
	// The product decision is "at most 3 total attempts including the first",
	// so the retry budget is 2. Config may be stricter (0 or 1) but can no
	// longer exceed the cap, which is what a `max_download_retries: 3` value
	// used to mean (4 attempts).
	retryBudget := w.maxDownloadRetries
	if errors.Is(err, context.Canceled) {
		// No implicit retry after an upstream interruption. Persist the actual
		// failure so the queue can settle and an operator can inspect it.
		err = fmt.Errorf("download_interrupted: %w", err)
		retryBudget = 0
	}
	// Scoped media never rotates cookies or blindly repeats an approved request.
	if task.MCPScoped || task.ProducerID == site.MCPMediaProducer {
		retryBudget = 0
	}
	if retryBudget > maxDownloadAttemptsTotal-1 {
		retryBudget = maxDownloadAttemptsTotal - 1
	}
	if retryBudget <= 0 || task.RetryCount >= retryBudget {
		task.Status = tasks.StatusFailed
		task.Error = err.Error()
		task.UpdatedAt = time.Now().UTC()
		_ = w.recent.Upsert(task)
		w.recordTask(task, nil)
		return false
	}

	task.RetryCount++
	task.Status = tasks.StatusPending
	task.Error = err.Error()
	task.UpdatedAt = time.Now().UTC()
	_ = w.recent.Upsert(task)
	w.recordTask(task, nil)
	delay := w.retryDelay + time.Duration(rand.Int63n(int64(w.retryDelay)))
	retryMessage := fmt.Sprintf("下载重试（第 %d/%d 次，%d 秒后）：%s",
		task.RetryCount, w.maxDownloadRetries, delay/time.Second, compactErrorSummary(err.Error(), 120))
	if silentSocialTask(task) {
		w.dispatchTaskEvent(ctx, "download.failed", task, "下载失败："+compactErrorSummary(err.Error(), 120))
		if w.events == nil {
			w.sendTextToActiveDeliveries(ctx, task, retryMessage)
		}
	} else {
		w.sendProgressToActiveDeliveries(ctx, task, retryMessage)
		w.sendPrivateTaskProgress(ctx, task, w.taskEventMessage(task, retryMessage))
	}

	if w.scheduler != nil {
		if scheduleErr := w.scheduler.Schedule(ctx, task.ID, time.Now().UTC().Add(delay)); scheduleErr != nil {
			task.Status = tasks.StatusFailed
			task.Error = "重试调度失败: " + scheduleErr.Error()
			task.UpdatedAt = time.Now().UTC()
			_ = w.recent.Upsert(task)
			w.recordTask(task, nil)
			if w.events == nil {
				w.sendTextToActiveDeliveries(ctx, task, "重试调度失败，任务已终止: "+truncateError(scheduleErr.Error(), 120))
			}
			return false
		}
		log.Printf("retry task %s scheduled after %s (attempt %d/%d)", task.ID, delay, task.RetryCount, w.maxDownloadRetries)
		return true
	}

	// Legacy fallback used only by old tests and compatibility tools.
	select {
	case <-time.After(delay):
	case <-ctx.Done():
		task.Status = tasks.StatusFailed
		task.Error = ctx.Err().Error()
		task.UpdatedAt = time.Now().UTC()
		_ = w.recent.Upsert(task)
		w.recordTask(task, nil)
		return false
	}
	task.Status = tasks.StatusPending
	task.Error = ""
	task.UpdatedAt = time.Now().UTC()
	_ = w.recent.Upsert(task)
	w.recordTask(task, nil)
	if w.queue == nil {
		return false
	}
	if queueErr := w.queue.Push(task); queueErr != nil {
		task.Status = tasks.StatusFailed
		task.Error = "重试入队失败: " + queueErr.Error()
		task.UpdatedAt = time.Now().UTC()
		_ = w.recent.Upsert(task)
		w.recordTask(task, nil)
		return false
	}
	return true
}

func truncateError(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}

func compactErrorSummary(s string, max int) string {
	return truncateError(strings.Join(strings.Fields(s), " "), max)
}

func (w *Worker) handleForwardTask(ctx context.Context, task tasks.Task) {
	if err := w.ProcessForward(ctx, &task); err != nil {
		log.Printf("forward task %s failed: %v", task.ID, err)
	}
}

func (w *Worker) reportDownloadProgress(ctx context.Context, task tasks.Task) {
	const (
		initialDelay     = 2 * time.Second
		progressInterval = 5 * time.Second
		minDeltaBytes    = 512 * 1024
		barWidth         = 20
		barStepBytes     = 100 * 1024 * 1024
	)

	timer := time.NewTimer(initialDelay)
	defer timer.Stop()

	var (
		ticker    *time.Ticker
		tickCh    <-chan time.Time
		lastBytes int64 = -1
	)

	for {
		select {
		case <-ctx.Done():
			if ticker != nil {
				ticker.Stop()
			}
			return
		case <-timer.C:
			ticker = time.NewTicker(progressInterval)
			tickCh = ticker.C
			if w.stopIfDiskCritical(ctx, task) {
				return
			}
			w.sendDownloadProgress(ctx, task, &lastBytes, minDeltaBytes, barWidth, barStepBytes)
		case <-tickCh:
			if w.stopIfDiskCritical(ctx, task) {
				return
			}
			w.sendDownloadProgress(ctx, task, &lastBytes, minDeltaBytes, barWidth, barStepBytes)
		}
	}
}

func (w *Worker) sendDownloadProgress(ctx context.Context, task tasks.Task, lastBytes *int64, minDeltaBytes int64, barWidth int, barStepBytes int64) {
	size, err := dirSize(w.downloader.TaskTempDir(task.ID))
	if err != nil || size <= 0 {
		return
	}
	if *lastBytes >= 0 && size-*lastBytes < minDeltaBytes {
		return
	}
	*lastBytes = size

	filled := int(size / barStepBytes)
	if filled > barWidth {
		filled = barWidth
	}
	if filled < 1 {
		filled = 1
	}
	bar := "[" + strings.Repeat("#", filled) + strings.Repeat(".", barWidth-filled) + "]"
	msg := fmt.Sprintf("下载进度 %s %.1f MB", bar, float64(size)/(1024*1024))
	w.sendProgressToActiveDeliveries(ctx, task, msg)
	if w.events != nil {
		w.sendPrivateTaskProgress(ctx, task, w.taskEventMessage(task, msg))
	}
}

func filesTotalBytes(paths []string) int64 {
	var total int64
	for _, p := range paths {
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			total += info.Size()
		}
	}
	return total
}

func resultTotalBytes(result download.Result) int64 {
	var total int64
	for _, f := range result.Files {
		if f.Size > 0 {
			total += f.Size
			continue
		}
		if info, err := os.Stat(f.Path); err == nil && !info.IsDir() {
			total += info.Size()
		}
	}
	return total
}

func (w *Worker) startUploadProgress(ctx context.Context, task tasks.Task, target tasks.Target, platform tasks.Platform, totalBytes int64) func() {
	if w.notifier == nil || silentSocialTask(task) {
		return func() {}
	}
	const (
		initialDelay   = 4 * time.Second
		uploadInterval = 6 * time.Second
	)
	upCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	started := time.Now()
	go func() {
		defer close(done)
		timer := time.NewTimer(initialDelay)
		defer timer.Stop()
		var (
			ticker *time.Ticker
			tickCh <-chan time.Time
		)
		emit := func() {
			elapsed := time.Since(started).Round(time.Second)
			var msg string
			if totalBytes > 0 {
				msg = fmt.Sprintf("上传进度：正在上传到 %s（%.1f MB，已耗时 %s）", platform, float64(totalBytes)/(1024*1024), elapsed)
			} else {
				msg = fmt.Sprintf("上传进度：正在上传到 %s（已耗时 %s）", platform, elapsed)
			}
			if w.events != nil {
				w.sendPrivateTaskProgress(upCtx, task, w.taskEventMessage(task, msg))
			} else if !target.Empty() {
				w.sendTaskProgress(upCtx, task, target, msg)
			}
		}
		for {
			select {
			case <-upCtx.Done():
				if ticker != nil {
					ticker.Stop()
				}
				return
			case <-timer.C:
				ticker = time.NewTicker(uploadInterval)
				tickCh = ticker.C
				emit()
			case <-tickCh:
				emit()
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

func dirSize(root string) (int64, error) {
	var total int64
	err := filepath.Walk(root, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if info.IsDir() {
			return nil
		}
		total += info.Size()
		return nil
	})
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	return total, err
}

func (w *Worker) handleTagTask(ctx context.Context, task tasks.Task) {
	task = task.FreezeDeliveries()
	taskTempDir := w.downloader.TaskTempDir(task.ID)
	retainArtifacts := false
	defer func() {
		if !retainArtifacts {
			_ = os.RemoveAll(taskTempDir)
		}
	}()
	task.Status = tasks.StatusDownloading
	task.UpdatedAt = time.Now().UTC()
	_ = w.recent.Upsert(task)
	w.recordTask(task, nil)

	// A /tag request is one Task covering Count items. The item cursor is
	// durable, so an automatic retry or a process restart resumes at the first
	// item that has not reached every target instead of replaying item 1.
	start := task.TagStartIndex()
	for i := start; i <= task.Count; i++ {
		w.sendProgressToActiveDeliveries(ctx, task, "正在处理第 "+fmt.Sprintf("%d/%d", i, task.Count)+" 项")

		dlProgCtx, stopDLProg := context.WithCancel(ctx)
		dlProgDone := make(chan struct{})
		go func() {
			defer close(dlProgDone)
			w.reportDownloadProgress(dlProgCtx, task)
		}()
		result, err := w.downloader.DownloadTagItem(w.observeExecution(ctx, &task, "download", nil), task, i)
		stopDLProg()
		<-dlProgDone
		if err != nil {
			if w.maybeRetryDownload(ctx, task, err) {
				return
			}
			w.sendTextToActiveDeliveries(ctx, task, "任务失败: "+err.Error())
			return
		}

		if w.taskCanceled(task.ID) {
			w.sendTextToActiveDeliveries(ctx, task, "任务已取消")
			return
		}
		retainArtifacts = true
		task.Status = tasks.StatusUploading
		task.UpdatedAt = time.Now().UTC()
		_ = w.recent.Upsert(task)
		w.recordTask(task, nil)
		// Delivery state is deliberately NOT reset here. Resuming a partially
		// delivered item must keep its Done targets so deliverResult skips
		// them; only advancing the cursor below starts a fresh item.
		warning, deliveryErr := w.deliverResult(ctx, &task, result, []string{taskTempDir}, "", "下载完成，开始上传", "", "上传失败")
		if deliveryErr != nil {
			if errors.Is(deliveryErr, errTaskCanceled) || w.taskCanceled(task.ID) {
				w.sendTextToActiveDeliveries(ctx, task, "任务已取消")
				return
			}
			w.failManagedTask(&task, []string{taskTempDir}, deliveryErr, warning)
			return
		}

		// Item i reached every target. Advance the cursor and clear the
		// per-item delivery outcome in a single durable write, so the two can
		// never disagree: a crash before it replays item i (all targets still
		// Done, so nothing is re-sent), and a crash after it starts item i+1
		// with clean delivery state.
		//
		// The reset is skipped for the final item so the Done marks that
		// completeManagedTask persists still describe the finished task.
		task.TagNextIndex = i + 1
		if i < task.Count {
			resetDeliveriesForNextItem(&task)
		}
		task.Status = tasks.StatusDownloading
		task.Error = ""
		task.Warning = warning
		task.UpdatedAt = time.Now().UTC()
		_ = w.recent.Upsert(task)
		w.recordTask(task, nil)
	}

	retainArtifacts = true
	w.completeManagedTask(&task, []string{taskTempDir})
	if w.events == nil {
		w.sendTextToAllDeliveries(ctx, task, "任务完成")
	}
}

// maxDownloadAttemptsTotal is the product cap on download attempts, counting
// the first try. Config can only make it stricter.
const maxDownloadAttemptsTotal = 3

const missAVSplitThreshold = int64(2000) * 1024 * 1024 // 2000MB — MissAV 专用分片阈值

func (w *Worker) uploadResult(ctx context.Context, task tasks.Task, result download.Result) error {
	if strings.TrimSpace(result.ExternalURL) != "" {
		return w.notifier.SendExternalURL(ctx, task.Target, result.ExternalURL, w.protectContent)
	}

	isMissAV := strings.Contains(strings.ToLower(task.URL), "missav")

	for index, file := range result.Files {
		if err := w.processAndUpload(ctx, task, file.Path, isMissAV); err != nil {
			if index > 0 && !deliveryruntime.IsUncertain(err) {
				// One or more previous files have been accepted remotely. An
				// ordinary retry would re-publish those files.
				return deliveryruntime.NewUncertainError("Telegram multi-file delivery was partially published; reconcile remote messages before retrying")
			}
			return err
		}
	}
	return nil
}

func (w *Worker) processAndUpload(ctx context.Context, task tasks.Task, root string, isMissAV bool) (resultErr error) {
	published := false
	defer func() { resultErr = partialTelegramError(resultErr, published) }()

	info, err := os.Stat(root)
	if err != nil {
		return err
	}

	var files []string
	if !info.IsDir() {
		files = append(files, root)
	} else {
		entries, err := os.ReadDir(root)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				files = append(files, filepath.Join(root, entry.Name()))
			}
		}
		if len(files) == 0 {
			return errors.New("没有可上传的文件，下载结果为空或已被下载器跳过")
		}
	}

	var standardFiles, documentFiles, images []string
	for _, f := range files {
		if shouldSendAsDocument(f) {
			documentFiles = append(documentFiles, f)
			continue
		}
		standardFiles = append(standardFiles, f)
		ext := strings.ToLower(filepath.Ext(f))
		if ext == ".jpg" || ext == ".jpeg" || ext == ".png" || ext == ".webp" {
			images = append(images, f)
		}
	}

	// Photo/video files are sent exactly once as media. Other file types are sent once as documents.
	manualInstagramCaption := ""
	if isManualInstagramCaptureTask(task) {
		manualInstagramCaption = strings.TrimSpace(task.Text)
	}
	for i := 0; i < len(standardFiles); i += 10 {
		end := i + 10
		if end > len(standardFiles) {
			end = len(standardFiles)
		}
		chunk := standardFiles[i:end]
		if len(chunk) == 1 {
			if err := w.uploadSingle(ctx, task, chunk[0], false, isMissAV); err != nil {
				return err
			}
			published = true
			continue
		}
		sendGroup := w.notifier.SendMediaGroup
		groupCaption := ""
		if i == 0 && manualInstagramCaption != "" {
			if sender, ok := w.notifier.(interface {
				SendMediaGroupWithCaption(context.Context, tasks.Target, []string, string, bool) error
			}); ok {
				sendGroup = nil
				groupCaption = manualInstagramCaption
				if err := sender.SendMediaGroupWithCaption(ctx, task.Target, chunk, groupCaption, w.protectContent); err != nil {
					if telegram.IsRecoverableAlbumError(err) {
						if fallbackErr := w.uploadAlbumFallback(ctx, task, chunk, isMissAV); fallbackErr != nil {
							return fallbackErr
						}
						published = true
						continue
					}
					return err
				}
				published = true
				continue
			}
		}
		if err := sendGroup(ctx, task.Target, chunk, w.protectContent); err != nil {
			if telegram.IsRecoverableAlbumError(err) {
				if fallbackErr := w.uploadAlbumFallback(ctx, task, chunk, isMissAV); fallbackErr != nil {
					return fallbackErr
				}
				published = true
				continue
			}
			return err
		}
		published = true
	}
	for _, f := range documentFiles {
		if err := w.uploadFile(ctx, task, f, true); err != nil {
			return err
		}
		published = true
	}

	// Keep a full archive for image-heavy jobs with mandatory source naming;
	// include every image (never drop the first two) and rename entries inside.
	if !isMissAV && len(images) > 5 {
		archiveDir, err := os.MkdirTemp(filepath.Dir(images[0]), ".tgbot-image-archive-")
		if err != nil {
			return fmt.Errorf("create image archive directory: %w", err)
		}
		defer os.RemoveAll(archiveDir)
		zipName := buildSocialUploadArchiveName(task, len(images))
		zipPath := filepath.Join(archiveDir, zipName)
		entryNames := make([]string, len(images))
		for i, imgPath := range images {
			entryNames[i] = buildSocialUploadFilename(task, task.Text, imgPath, i)
		}
		w.sendTaskProgress(ctx, task, task.Target, fmt.Sprintf("检测到 %d 张图片，正在全量打包为 %s...", len(images), zipName))
		if err := w.zipFilesNamed(images, entryNames, zipPath); err != nil {
			return fmt.Errorf("create image archive: %w", err)
		}
		archiveSuffix := fmt.Sprintf("原图打包 共 %d 张", len(images))
		caption := fmt.Sprintf("%s · %s", socialSourceLabel(task), archiveSuffix)
		if isManualInstagramCaptureTask(task) && strings.TrimSpace(task.Text) != "" {
			caption = withInstagramCaptionSuffix(task.Text, archiveSuffix)
		}
		if replaySender, ok := w.notifier.(interface {
			SendReplayDocument(context.Context, tasks.Target, string, string, bool) error
		}); ok {
			if err := replaySender.SendReplayDocument(ctx, task.Target, zipPath, caption, w.protectContent); err != nil {
				return fmt.Errorf("send image archive: %w", err)
			}
		} else if err := w.notifier.SendDocument(ctx, task.Target, zipPath, w.protectContent); err != nil {
			return fmt.Errorf("send image archive: %w", err)
		}
	}

	return nil
}

func (w *Worker) uploadAlbumFallback(ctx context.Context, task tasks.Task, files []string, isMissAV bool) (resultErr error) {
	published := false
	defer func() { resultErr = partialTelegramError(resultErr, published) }()

	for index, path := range files {
		if err := w.uploadSingle(ctx, task, path, false, isMissAV); err != nil {
			info, statErr := os.Stat(path)
			size := int64(-1)
			if statErr == nil {
				size = info.Size()
			}
			return fmt.Errorf("album fallback item=%d type=%s size=%d: %w", index+1, strings.ToLower(filepath.Ext(path)), size, err)
		}
		published = true
	}
	return nil
}

func shouldSendAsDocument(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".jpg", ".jpeg", ".png", ".webp", ".gif", ".mp4", ".mov", ".m4v", ".webm":
		return false
	default:
		return true
	}
}

// uploadSingle uploads a single file. For MissAV, uses a 2000MB split threshold
// to ensure large videos are chunked before uploading.
func (w *Worker) uploadSingle(ctx context.Context, task tasks.Task, path string, forceDocument, isMissAV bool) error {
	if isMissAV && !forceDocument {
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		if info.Size() > missAVSplitThreshold {
			log.Printf("[MissAV] 文件 %.1fMB > 2000MB，启用分片上传: %s",
				float64(info.Size())/(1024*1024), filepath.Base(path))
			return w.splitAndUploadMissAV(ctx, task, path, info.Size())
		}
	}
	return w.uploadFile(ctx, task, path, forceDocument)
}

// splitAndUploadMissAV splits a large MissAV video into minimum parts ≤ 2000MB each,
// applies faststart to each part for Telegram preview, then uploads.
func (w *Worker) splitAndUploadMissAV(ctx context.Context, task tasks.Task, path string, size int64) (resultErr error) {
	published := false
	defer func() { resultErr = partialTelegramError(resultErr, published) }()

	if strings.TrimSpace(w.ffmpegPath) == "" {
		return fmt.Errorf("[MissAV] 文件 %.1fMB > 2000MB，但未配置 ffmpeg 无法切片", float64(size)/(1024*1024))
	}

	duration, err := w.probeDuration(ctx, path)
	if err != nil || duration <= 0 {
		return fmt.Errorf("[MissAV] 无法探测视频时长，无法分片: %s", filepath.Base(path))
	}

	splitDir := filepath.Join(filepath.Dir(path), ".missav-parts-"+strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)))
	if err := os.MkdirAll(splitDir, 0o755); err != nil {
		return err
	}
	defer os.RemoveAll(splitDir)

	// Use 2000MB threshold for part count calculation
	partsNeeded := int(math.Ceil(float64(size) / float64(missAVSplitThreshold)))
	if partsNeeded < 2 {
		partsNeeded = 2
	}

	var parts []string
	for attempt := 0; attempt < 5; attempt++ {
		pattern := filepath.Join(splitDir, "part-%03d"+filepath.Ext(path))
		clearDirFiles(splitDir)
		segmentSeconds := duration / float64(partsNeeded)
		if segmentSeconds < 5 {
			segmentSeconds = 5
		}

		w.sendTaskProgress(ctx, task, task.Target,
			fmt.Sprintf("[MissAV] 文件 %.1fMB > 2000MB，正在无损切片为 %d 份...",
				float64(size)/(1024*1024), partsNeeded))

		args := []string{
			"-hide_banner", "-loglevel", "error",
			"-i", path,
			"-c", "copy",
			"-map", "0",
			"-f", "segment",
			"-reset_timestamps", "1",
			"-segment_time", strconv.FormatFloat(segmentSeconds, 'f', 3, 64),
			pattern,
		}
		if out, runErr := w.runExternal(ctx, w.ffmpegPath, args...); runErr != nil {
			return fmt.Errorf("[MissAV] 切片失败: %s", firstNonEmpty(strings.TrimSpace(out), runErr.Error()))
		}

		parts, err = collectParts(splitDir, missAVSplitThreshold)
		if err == nil {
			break
		}
		log.Printf("[MissAV] 切片后仍有超限，重试 (attempt %d, parts=%d): %v", attempt+1, partsNeeded*2, err)
		partsNeeded *= 2
	}
	if err != nil {
		return err
	}

	// Apply faststart to each part for Telegram inline preview
	for i, part := range parts {
		w.sendTaskProgress(ctx, task, task.Target,
			fmt.Sprintf("[MissAV] 正在处理分片 %d/%d 以支持预览...", i+1, len(parts)))
		tmpPath := part + ".tmp.mp4"
		args := []string{
			"-hide_banner", "-loglevel", "error",
			"-i", part,
			"-c", "copy",
			"-movflags", "+faststart",
			tmpPath,
		}
		if _, runErr := w.runExternal(ctx, w.ffmpegPath, args...); runErr != nil {
			log.Printf("[MissAV] faststart 处理失败 (part %d): %v, 使用原始分片", i+1, runErr)
			_ = os.Remove(tmpPath)
			continue
		}
		_ = os.Remove(part)
		_ = os.Rename(tmpPath, part)
	}

	// Upload each part as video (Standard Send = Telegram compresses + previewable)
	for i, part := range parts {
		w.sendTaskProgress(ctx, task, task.Target,
			fmt.Sprintf("[MissAV] 正在上传分片 %d/%d: %s", i+1, len(parts), filepath.Base(part)))
		if err := w.notifier.SendStandardMedia(ctx, task.Target, part, w.protectContent); err != nil {
			return fmt.Errorf("[MissAV] 上传分片 %d/%d 失败: %w", i+1, len(parts), err)
		}
		published = true
		_ = os.Remove(part)
	}
	return nil
}

func (w *Worker) uploadFile(ctx context.Context, task tasks.Task, path string, forceDocument bool) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if w.maxUploadBytes > 0 && info.Size() > w.maxUploadBytes {
		return w.splitAndUpload(ctx, task, path, info.Size(), forceDocument)
	}

	if forceDocument {
		uploadName := buildSocialUploadFilename(task, task.Text, path, 0)
		docPath, cleanup, renameErr := withUploadFilename(path, uploadName)
		if renameErr != nil {
			docPath = path
			cleanup = func() {}
		}
		defer cleanup()
		return w.notifier.SendDocument(ctx, task.Target, docPath, w.protectContent)
	}
	if (task.UserID != 0 || strings.TrimSpace(task.URL) != "") && buildDirectMediaCaption(task, path) != "" {
		caption := buildDirectMediaCaption(task, path)
		if replaySender, ok := w.notifier.(interface {
			SendReplayMedia(context.Context, tasks.Target, string, string, bool) error
		}); ok {
			if err := replaySender.SendReplayMedia(ctx, task.Target, path, caption, w.protectContent); err != nil {
				return err
			}
			if isDirectVideoFile(path) {
				return w.sendOriginalVideoDocument(ctx, task, path)
			}
			return nil
		}
	}
	if err := w.notifier.SendStandardMedia(ctx, task.Target, path, w.protectContent); err != nil {
		return err
	}
	if isDirectVideoFile(path) {
		return w.sendOriginalVideoDocument(ctx, task, path)
	}
	return nil
}

func isDirectVideoFile(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".mp4", ".mkv", ".mov", ".webm":
		return true
	default:
		return false
	}
}

func (w *Worker) sendOriginalVideoDocument(ctx context.Context, task tasks.Task, path string) error {
	uploadName := buildSocialUploadFilename(task, task.Text, path, 0)
	docPath, cleanup, renameErr := withUploadFilename(path, uploadName)
	if renameErr != nil {
		docPath = path
		cleanup = func() {}
	}
	defer cleanup()
	caption := "📦 原画无损文档 · " + filepath.Base(docPath)
	if isManualInstagramCaptureTask(task) && strings.TrimSpace(task.Text) != "" {
		caption = withInstagramCaptionSuffix(task.Text, "📦 原画无损文档")
	}
	if docSender, ok := w.notifier.(interface {
		SendReplayDocument(context.Context, tasks.Target, string, string, bool) error
	}); ok {
		return docSender.SendReplayDocument(ctx, task.Target, docPath, caption, w.protectContent)
	}
	return w.notifier.SendDocument(ctx, task.Target, docPath, w.protectContent)
}

func isPlaceholderMediaBase(base string) bool {
	lower := strings.ToLower(strings.TrimSpace(base))
	switch lower {
	case "", "none", "null", "source", "tmp", "temp":
		return true
	}
	if lower != "" {
		allDigits := true
		for _, r := range lower {
			if r < '0' || r > '9' {
				allDigits = false
				break
			}
		}
		if allDigits {
			return true
		}
	}
	return strings.HasPrefix(lower, "none_") || strings.HasPrefix(lower, "source_") ||
		strings.HasPrefix(lower, "tmp_") || strings.HasPrefix(lower, "temp_")
}

func buildDirectMediaCaption(task tasks.Task, path string) string {
	if isManualInstagramCaptureTask(task) && strings.TrimSpace(task.Text) != "" {
		return strings.TrimSpace(task.Text)
	}
	source := task.RoutingSource()
	person := sanitizeUploadSegment(strings.TrimPrefix(source.Account, "@"))
	for _, d := range task.Deliveries {
		if name := sanitizeUploadSegment(d.SourceDisplayName); name != "" {
			person = name
			break
		}
	}
	platform := socialcaption.PlatformTag(source.Site)
	subtype := socialcaption.SubtypeTag(platform, "", false)
	if subtype == "" && platform != "" {
		subtype = strings.ToLower(platform)
	}
	base := strings.TrimSpace(strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)))
	body := ""
	if !isPlaceholderMediaBase(base) {
		body = base
	}
	src := strings.TrimSpace(task.URL)
	if src == "" {
		for _, d := range task.Deliveries {
			if u := strings.TrimSpace(d.SourceURL); u != "" {
				src = u
				break
			}
		}
	}
	if src == "" && strings.HasPrefix(strings.TrimSpace(task.Text), "http") {
		src = strings.TrimSpace(task.Text)
	}
	return socialcaption.Render(socialcaption.Input{
		Person:       person,
		Platform:     platform,
		Subtype:      subtype,
		URL:          src,
		Body:         body,
		PublishedAt:  task.CreatedAt,
		IncludeTgbot: true,
	})
}

func (w *Worker) splitAndUpload(ctx context.Context, task tasks.Task, path string, size int64, forceDocument bool) (resultErr error) {
	published := false
	defer func() { resultErr = partialTelegramError(resultErr, published) }()

	if strings.TrimSpace(w.ffmpegPath) == "" {
		return fmt.Errorf("文件 %.1fMB 超出上传限制，且未配置 ffmpeg 自动切片: %s", float64(size)/(1024*1024), filepath.Base(path))
	}

	// Check if ffmpeg is executable
	if w.externalRunner == nil {
		if _, err := exec.LookPath(w.ffmpegPath); err != nil {
			return fmt.Errorf("ffmpeg 路径无效或未安装: %s (%v)", w.ffmpegPath, err)
		}
	}

	duration, err := w.probeDuration(ctx, path)
	if err != nil || duration <= 0 {
		return fmt.Errorf("文件 %.1fMB 超出上传限制，且无法探测时长切片: %s", float64(size)/(1024*1024), filepath.Base(path))
	}

	splitDir := filepath.Join(filepath.Dir(path), ".parts-"+strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)))
	if err := os.MkdirAll(splitDir, 0o755); err != nil {
		return err
	}
	defer os.RemoveAll(splitDir)

	partsNeeded := int(math.Ceil(float64(size) / float64(w.maxUploadBytes)))
	if partsNeeded < 2 {
		partsNeeded = 2
	}

	w.sendTaskProgress(ctx, task, task.Target,
		fmt.Sprintf("文件 %.1fMB 超限，预计切成 %d 份；将逐份切片、上传并删除", float64(size)/(1024*1024), partsNeeded))

	offset := 0.0
	remainingParts := partsNeeded
	for partIndex := 0; remainingParts > 0 && offset < duration; partIndex++ {
		plannedDuration := (duration - offset) / float64(remainingParts)
		if plannedDuration < 1 {
			plannedDuration = 1
		}
		part := filepath.Join(splitDir, fmt.Sprintf("part-%03d%s", partIndex, filepath.Ext(path)))
		actualDuration, err := w.cutUploadPart(ctx, path, part, offset, plannedDuration)
		if err != nil {
			return fmt.Errorf("自动切片失败: %w", err)
		}

		w.sendTaskProgress(ctx, task, task.Target,
			fmt.Sprintf("正在上传分片 %d/%d: %s", partIndex+1, partsNeeded, filepath.Base(part)))
		if forceDocument {
			err = w.notifier.SendDocument(ctx, task.Target, part, w.protectContent)
		} else {
			err = w.notifier.SendStandardMedia(ctx, task.Target, part, w.protectContent)
		}
		if err != nil {
			return err
		}
		published = true
		if err := os.Remove(part); err != nil {
			return fmt.Errorf("删除已上传分片 %s 失败: %w", filepath.Base(part), err)
		}

		offset += actualDuration
		remainingParts--
		if actualDuration < plannedDuration*0.99 {
			remainingParts++
			partsNeeded++
		}
	}
	if offset+0.5 < duration {
		return fmt.Errorf("自动切片未覆盖完整视频: offset=%.3fs duration=%.3fs", offset, duration)
	}
	return nil
}

func (w *Worker) cutUploadPart(ctx context.Context, source, output string, offset, duration float64) (float64, error) {
	partDuration := duration
	for attempt := 0; attempt < 8; attempt++ {
		_ = os.Remove(output)
		args := []string{
			"-hide_banner", "-loglevel", "error",
			"-ss", strconv.FormatFloat(offset, 'f', 3, 64),
			"-i", source,
			"-t", strconv.FormatFloat(partDuration, 'f', 3, 64),
			"-c", "copy",
			"-map", "0",
			"-movflags", "+faststart",
			"-avoid_negative_ts", "make_zero",
			"-y", output,
		}
		if out, runErr := w.runExternal(ctx, w.ffmpegPath, args...); runErr != nil {
			return 0, fmt.Errorf("生成分片失败: %s", firstNonEmpty(strings.TrimSpace(out), runErr.Error()))
		}
		info, err := os.Stat(output)
		if err != nil {
			return 0, fmt.Errorf("生成分片后文件不存在: %w", err)
		}
		if info.Size() <= 0 {
			return 0, errors.New("生成分片为空")
		}
		if info.Size() <= w.maxUploadBytes {
			return partDuration, nil
		}

		ratio := float64(w.maxUploadBytes) / float64(info.Size()) * 0.9
		if ratio >= 0.95 {
			ratio = 0.8
		}
		partDuration *= ratio
		if partDuration < 1 {
			return 0, fmt.Errorf("自动切片后仍有分片超过限制: %s %.1fMB", filepath.Base(output), float64(info.Size())/(1024*1024))
		}
	}
	return 0, fmt.Errorf("自动切片后仍有分片超过限制，重试次数耗尽: %s", filepath.Base(output))
}

func (w *Worker) probeDuration(ctx context.Context, path string) (float64, error) {
	ffprobePath := strings.TrimSpace(w.ffprobePath)
	if ffprobePath == "" {
		ffprobePath = "ffprobe"
	}
	if w.externalRunner == nil {
		if _, err := exec.LookPath(ffprobePath); err != nil {
			return 0, fmt.Errorf("ffprobe path is invalid or unavailable: %s: %w", ffprobePath, err)
		}
	}

	probeCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := w.runExternal(probeCtx, ffprobePath,
		"-v", "error",
		"-show_entries", "format=duration",
		"-of", "default=noprint_wrappers=1:nokey=1",
		path,
	)
	if err != nil {
		return 0, err
	}
	return strconv.ParseFloat(strings.TrimSpace(out), 64)
}

func (w *Worker) runExternal(ctx context.Context, name string, args ...string) (string, error) {
	if w.externalRunner != nil {
		return w.externalRunner(ctx, name, args...)
	}
	return runExternal(ctx, name, args...)
}

func runExternal(ctx context.Context, name string, args ...string) (string, error) {
	result, err := processrun.RunWithOptions(ctx, processrun.Options{
		CombinedOutput:   true,
		MaxCombinedBytes: processrun.DefaultMaxOutputBytes,
	}, name, args...)
	return result.Combined, err
}

func collectParts(dir string, maxBytes int64) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var parts []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		info, err := entry.Info()
		if err != nil {
			return nil, err
		}
		if info.Size() > maxBytes {
			return nil, fmt.Errorf("自动切片后仍有分片超过限制: %s %.1fMB", entry.Name(), float64(info.Size())/(1024*1024))
		}
		parts = append(parts, path)
	}
	sort.Strings(parts)
	if len(parts) == 0 {
		return nil, errors.New("自动切片后没有生成任何分片")
	}
	return parts, nil
}

func clearDirFiles(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		_ = os.Remove(filepath.Join(dir, entry.Name()))
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func (w *Worker) zipFiles(files []string, zipPath string) (resultErr error) {
	return w.zipFilesNamed(files, nil, zipPath)
}

func (w *Worker) zipFilesNamed(files []string, names []string, zipPath string) (resultErr error) {
	newZipFile, err := os.Create(zipPath)
	if err != nil {
		return err
	}
	zipWriter := zip.NewWriter(newZipFile)
	// The ZIP central directory is written by Close. Its failure must be
	// reported before this archive is treated as successfully generated.
	defer func() {
		resultErr = errors.Join(resultErr, zipWriter.Close(), newZipFile.Close())
	}()

	for i, file := range files {
		entryName := ""
		if i < len(names) {
			entryName = names[i]
		}
		if err := addFileToZip(zipWriter, file, entryName); err != nil {
			return err
		}
	}
	return nil
}

func addFileToZip(zipWriter *zip.Writer, filename, entryName string) error {
	fileToZip, err := os.Open(filename)
	if err != nil {
		return err
	}
	defer fileToZip.Close()

	info, err := fileToZip.Stat()
	if err != nil {
		return err
	}

	header, err := zip.FileInfoHeader(info)
	if err != nil {
		return err
	}
	if strings.TrimSpace(entryName) != "" {
		header.Name = entryName
	} else {
		header.Name = filepath.Base(filename)
	}
	header.Method = zip.Deflate

	writer, err := zipWriter.CreateHeader(header)
	if err != nil {
		return err
	}
	_, err = media.CopyStream(context.Background(), writer, fileToZip)
	return err
}
