package worker

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	deliveryruntime "gotobot/internal/delivery"
	"gotobot/internal/media/download"
	"gotobot/internal/scheduler/tasks"
)

type scriptedCollectionAdder struct {
	mu      sync.Mutex
	results []deliveryruntime.CollectionResult
	calls   int
	delay   time.Duration
}

func (s *scriptedCollectionAdder) AddToSeason(ctx context.Context, _, _, _ string) deliveryruntime.CollectionResult {
	if s.delay > 0 {
		select {
		case <-time.After(s.delay):
		case <-ctx.Done():
			return deliveryruntime.CollectionResult{Status: "RETRY", Error: ctx.Err().Error()}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	idx := s.calls
	s.calls++
	if idx < len(s.results) {
		return s.results[idx]
	}
	return deliveryruntime.CollectionResult{Status: "ADDED"}
}

func TestProcessPendingCollectionsBackoffManualAndRestartRecovery(t *testing.T) {
	dir := t.TempDir()
	ledgerPath := filepath.Join(dir, "ledger.json")
	ledger, err := tasks.NewLedger(ledgerPath)
	if err != nil {
		t.Fatalf("NewLedger: %v", err)
	}

	now := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	task := tasks.Task{
		ID:          "tiktok-col-1",
		Kind:        tasks.KindForward,
		Source:      tasks.RouteSource{Site: "tiktok", Account: "creator", ContentID: "900"},
		ExternalKey: "tiktok:creator:900",
		Status:      tasks.StatusDone,
		CreatedAt:   now,
		UpdatedAt:   now,
		Deliveries: []tasks.Delivery{{
			TargetID:          "bili:main",
			Platform:          tasks.PlatformBilibili,
			AccountID:         "bili-main",
			Required:          true,
			Status:            tasks.DeliveryDone,
			ExternalID:        "BV1xx411c7mD",
			ExternalURL:       "https://www.bilibili.com/video/BV1xx411c7mD",
			RemoteState:       "0",
			ReceiptVerifiedAt: now,
			SeasonID:          "9000011",
			CollectionStatus:  "RETRY",
		}},
	}
	if _, _, err := ledger.CreateOrGet(tasks.RecordForTask(task, "test", true)); err != nil {
		t.Fatalf("CreateOrGet: %v", err)
	}

	w := &Worker{ledger: ledger}
	adder := &scriptedCollectionAdder{
		results: []deliveryruntime.CollectionResult{
			{Status: "LOGIN_INVALID", Error: "cookie expired"},
			{Status: "RETRY", Error: "index delay"},
			{Status: "ADDED"},
		},
	}

	// 1. LOGIN_INVALID pauses with cooldown without burning attempts.
	if n := w.ProcessPendingCollections(context.Background(), adder, now, 3); n != 1 {
		t.Fatalf("processed = %d, want 1", n)
	}
	rec, _ := ledger.Get(task.ID)
	if rec.Deliveries[0].CollectionAttempts != 0 || rec.Deliveries[0].CollectionError != "cookie expired" || !rec.Deliveries[0].CollectionNextRetryAt.Equal(now.Add(collectionLoginCooldown)) {
		t.Fatalf("login_invalid should set cooldown without burning attempts: %#v", rec.Deliveries[0])
	}
	// During login cooldown, nothing is processed.
	if n := w.ProcessPendingCollections(context.Background(), adder, now.Add(5*time.Minute), 3); n != 0 {
		t.Fatalf("expected 0 during login cooldown, got %d", n)
	}

	// 2. After login cooldown, RETRY increments attempts and schedules +300s backoff.
	afterCooldown := now.Add(collectionLoginCooldown + time.Second)
	if n := w.ProcessPendingCollections(context.Background(), adder, afterCooldown, 3); n != 1 {
		t.Fatalf("processed = %d, want 1", n)
	}
	rec, _ = ledger.Get(task.ID)
	if rec.Deliveries[0].CollectionAttempts != 1 || rec.Deliveries[0].CollectionStatus != "RETRY" || !rec.Deliveries[0].CollectionNextRetryAt.Equal(afterCooldown.Add(300*time.Second)) {
		t.Fatalf("unexpected retry state: %#v", rec.Deliveries[0])
	}

	// 3. Before next_retry_at, nothing is processed.
	if n := w.ProcessPendingCollections(context.Background(), adder, afterCooldown.Add(60*time.Second), 3); n != 0 {
		t.Fatalf("expected 0 before next_retry_at, got %d", n)
	}

	// 4. Simulate service restart by reloading ledger from disk; due task finishes ADDED.
	reloadedLedger, err := tasks.NewLedger(ledgerPath)
	if err != nil {
		t.Fatalf("reload NewLedger: %v", err)
	}
	wRestarted := &Worker{ledger: reloadedLedger}
	if n := wRestarted.ProcessPendingCollections(context.Background(), adder, afterCooldown.Add(301*time.Second), 3); n != 1 {
		t.Fatalf("processed after restart = %d, want 1", n)
	}
	recAfter, _ := reloadedLedger.Get(task.ID)
	if recAfter.Deliveries[0].CollectionStatus != "ADDED" || recAfter.Deliveries[0].CollectionError != "" {
		t.Fatalf("expected ADDED after restart recovery, got %#v", recAfter.Deliveries[0])
	}

	// 5. 6 consecutive RETRY failures -> MANUAL.
	manualTask := task
	manualTask.ID = "tiktok-col-manual"
	manualTask.Source.ContentID = "901"
	manualTask.ExternalKey = "tiktok:creator:901"
	manualTask.Deliveries = []tasks.Delivery{{
		TargetID: "bili:main", Platform: tasks.PlatformBilibili, AccountID: "bili-main",
		Status: tasks.DeliveryDone, ExternalID: "BV1yy411c7mD",
		ExternalURL: "https://www.bilibili.com/video/BV1yy411c7mD", RemoteState: "-1", ReceiptVerifiedAt: now,
		SeasonID: "9000011", CollectionStatus: "PENDING",
	}}
	_, _, _ = reloadedLedger.CreateOrGet(tasks.RecordForTask(manualTask, "test", true))
	failAdder := &scriptedCollectionAdder{results: []deliveryruntime.CollectionResult{
		{Status: "RETRY", Error: "e1"}, {Status: "RETRY", Error: "e2"}, {Status: "RETRY", Error: "e3"},
		{Status: "RETRY", Error: "e4"}, {Status: "RETRY", Error: "e5"}, {Status: "RETRY", Error: "e6"},
	}}
	tCursor := now
	for i := 0; i < 6; i++ {
		wRestarted.ProcessPendingCollections(context.Background(), failAdder, tCursor, 3)
		tCursor = tCursor.Add(24 * time.Hour)
	}
	recM, _ := reloadedLedger.Get(manualTask.ID)
	if recM.Deliveries[0].CollectionStatus != "MANUAL" || recM.Deliveries[0].CollectionAttempts != 6 {
		t.Fatalf("expected MANUAL at 6 attempts, got %#v", recM.Deliveries[0])
	}
}

func TestCollectionReconcilerSafetyConcurrencyAndConditionalUpdate(t *testing.T) {
	dir := t.TempDir()
	ledgerPath := filepath.Join(dir, "ledger.json")
	ledger, err := tasks.NewLedger(ledgerPath)
	if err != nil {
		t.Fatalf("NewLedger: %v", err)
	}
	now := time.Now().UTC()

	// Unverified Bilibili receipt must not be processed by collection reconciler.
	unverified := tasks.Task{
		ID: "col-unverified", Kind: tasks.KindForward, Status: tasks.StatusDone, CreatedAt: now, UpdatedAt: now,
		Deliveries: []tasks.Delivery{{
			TargetID: "bili:main", Platform: tasks.PlatformBilibili, AccountID: "bili-main",
			Status: tasks.DeliveryDone, ExternalID: "BV1xx411c7mD", SeasonID: "9000011", CollectionStatus: "PENDING",
		}},
	}
	_, _, _ = ledger.CreateOrGet(tasks.RecordForTask(unverified, "test", true))

	// Verified task with a sibling Telegram delivery that updates concurrently.
	verified := tasks.Task{
		ID: "col-verified", Kind: tasks.KindForward, Status: tasks.StatusDone, CreatedAt: now, UpdatedAt: now,
		Deliveries: []tasks.Delivery{
			{TargetID: "tg:main", Platform: tasks.PlatformTelegram, Status: tasks.DeliveryPending},
			{
				TargetID: "bili:main", Platform: tasks.PlatformBilibili, AccountID: "bili-main",
				Status: tasks.DeliveryDone, ExternalID: "BV1xx411c7mD",
				ExternalURL: "https://www.bilibili.com/video/BV1xx411c7mD", RemoteState: "-1", ReceiptVerifiedAt: now,
				SeasonID: "9000011", CollectionStatus: "PENDING",
			},
		},
	}
	_, _, _ = ledger.CreateOrGet(tasks.RecordForTask(verified, "test", true))

	w := &Worker{ledger: ledger}
	adder := &scriptedCollectionAdder{
		delay:   25 * time.Millisecond,
		results: []deliveryruntime.CollectionResult{{Status: "ADDED"}},
	}

	// Run two reconcilers concurrently + update sibling Telegram delivery mid-flight.
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		w.ProcessPendingCollections(context.Background(), adder, now, 3)
	}()
	go func() {
		defer wg.Done()
		w.ProcessPendingCollections(context.Background(), adder, now, 3)
	}()
	go func() {
		defer wg.Done()
		time.Sleep(10 * time.Millisecond)
		_, _ = ledger.Update(verified.ID, func(r *tasks.Record) {
			r.Deliveries[0].Status = tasks.DeliveryDone
			r.Deliveries[0].ExternalID = "tg-msg-42"
		})
	}()
	wg.Wait()

	if adder.calls != 1 {
		t.Fatalf("expected exactly 1 AddToSeason call (unverified skipped + concurrent serialized), got %d", adder.calls)
	}
	got, _ := ledger.Get(verified.ID)
	if got.Deliveries[0].Status != tasks.DeliveryDone || got.Deliveries[0].ExternalID != "tg-msg-42" {
		t.Fatalf("collection reconciler clobbered concurrent sibling delivery: %#v", got.Deliveries[0])
	}
	if got.Deliveries[1].CollectionStatus != "ADDED" {
		t.Fatalf("expected ADDED collection status, got %#v", got.Deliveries[1])
	}
}

func TestRunCollectionReconcilerLifecycle(t *testing.T) {
	dir := t.TempDir()
	ledger, err := tasks.NewLedger(filepath.Join(dir, "ledger.json"))
	if err != nil {
		t.Fatalf("NewLedger: %v", err)
	}
	now := time.Now().UTC()
	task := tasks.Task{
		ID: "col-lifecycle", Kind: tasks.KindForward, Status: tasks.StatusDone, CreatedAt: now, UpdatedAt: now,
		Deliveries: []tasks.Delivery{{
			TargetID: "bili:main", Platform: tasks.PlatformBilibili, AccountID: "bili-main",
			Status: tasks.DeliveryDone, ExternalID: "BV1xx411c7mD",
			ExternalURL: "https://www.bilibili.com/video/BV1xx411c7mD", RemoteState: "0", ReceiptVerifiedAt: now,
			SeasonID: "9000011", CollectionStatus: "PENDING",
		}},
	}
	_, _, _ = ledger.CreateOrGet(tasks.RecordForTask(task, "test", true))

	w := &Worker{ledger: ledger}
	adder := &scriptedCollectionAdder{results: []deliveryruntime.CollectionResult{{Status: "ADDED"}}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		w.RunCollectionReconciler(ctx, adder, 15*time.Millisecond)
		close(done)
	}()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		rec, _ := ledger.Get(task.ID)
		if rec.Deliveries[0].CollectionStatus == "ADDED" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("RunCollectionReconciler did not exit on context cancel")
	}
	rec, _ := ledger.Get(task.ID)
	if rec.Deliveries[0].CollectionStatus != "ADDED" {
		t.Fatalf("expected ADDED from startup/ticker recovery, got %#v", rec.Deliveries[0])
	}
}

type uploadThenCollectionSpy struct {
	ledger     *tasks.Ledger
	taskID     string
	sawSavedBV bool
}

func (u *uploadThenCollectionSpy) Upload(_ context.Context, req deliveryruntime.Request) (deliveryruntime.Result, error) {
	if req.SeasonID != "" {
		return deliveryruntime.Result{}, context.Canceled
	}
	return deliveryruntime.Result{
		ExternalID:        "BV1ab411c7xy",
		ExternalURL:       "https://www.bilibili.com/video/BV1ab411c7xy",
		RemoteState:       "-1",
		ReceiptVerifiedAt: time.Now().UTC(),
	}, nil
}

func (u *uploadThenCollectionSpy) AddToSeason(_ context.Context, _, _, _ string) deliveryruntime.CollectionResult {
	rec, ok := u.ledger.Get(u.taskID)
	if ok && len(rec.Deliveries) == 1 && rec.Deliveries[0].Status == tasks.DeliveryDone && rec.Deliveries[0].VerifiedBilibiliReceipt() {
		u.sawSavedBV = true
	}
	return deliveryruntime.CollectionResult{Status: "RETRY", Error: "collection temp failure"}
}

func TestWorkerPersistsVerifiedReceiptBeforeCollectionOp(t *testing.T) {
	dir := t.TempDir()
	mediaFile := filepath.Join(dir, "video.mp4")
	if err := os.WriteFile(mediaFile, []byte("video-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	ledger, err := tasks.NewLedger(filepath.Join(dir, "ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	spy := &uploadThenCollectionSpy{ledger: ledger, taskID: "persist-before-col"}
	reg := deliveryruntime.NewRegistry()
	reg.Register(tasks.PlatformBilibili, spy)
	w := &Worker{recent: &workerRecentStore{}, uploaders: reg, ledger: ledger}

	task := tasks.Task{
		ID: "persist-before-col", Kind: tasks.KindForward, Status: tasks.StatusPending,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
		Deliveries: []tasks.Delivery{{
			TargetID: "bili:main", Platform: tasks.PlatformBilibili, AccountID: "bili-main",
			Required: true, Status: tasks.DeliveryPending, SeasonID: "9000011",
		}},
	}
	_, _, _ = ledger.CreateOrGet(tasks.RecordForTask(task, "test", true))

	result := download.Result{Files: []download.FileResult{{Path: mediaFile, Size: 11}}}
	if _, err := w.deliverResult(context.Background(), &task, result, []string{mediaFile}, "title", "", "", ""); err != nil {
		t.Fatalf("deliverResult failed: %v", err)
	}
	if !spy.sawSavedBV {
		t.Fatal("verified upload receipt was not persisted to ledger before AddToSeason ran")
	}
	rec, _ := ledger.Get(task.ID)
	if rec.Deliveries[0].Status != tasks.DeliveryDone || rec.Deliveries[0].CollectionStatus != "RETRY" {
		t.Fatalf("expected DeliveryDone with collection RETRY, got %#v", rec.Deliveries[0])
	}
}

func TestWorkerPopulatesArtifactFingerprintsAndPreservesBackgroundCollection(t *testing.T) {
	dir := t.TempDir()
	mediaFile := filepath.Join(dir, "real-worker-artifact.mp4")
	mediaBytes := []byte("real-worker-generated-media-bytes")
	if err := os.WriteFile(mediaFile, mediaBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	ledger, err := tasks.NewLedger(filepath.Join(dir, "ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	task := tasks.Task{
		ID: "worker-fp-and-col", Kind: tasks.KindGet, Status: tasks.StatusPending,
		MediaPaths: []string{mediaFile}, CreatedAt: now, UpdatedAt: now,
		Deliveries: []tasks.Delivery{{
			TargetID: "bili:main", Platform: tasks.PlatformBilibili, AccountID: "bili-main",
			Required: true, Status: tasks.DeliveryDone, ExternalID: "BV1xx411c7mD",
			ExternalURL: "https://www.bilibili.com/video/BV1xx411c7mD", RemoteState: "0",
			ReceiptVerifiedAt: now, SeasonID: "9000011", CollectionStatus: "PENDING",
		}},
	}
	if _, _, err := ledger.CreateOrGet(tasks.RecordForTask(task, "test", true)); err != nil {
		t.Fatal(err)
	}

	w := &Worker{recent: &workerRecentStore{}, ledger: ledger}
	// Simulate background reconciler marking CollectionStatus = ADDED in the ledger
	// while Worker still holds the stale task.Deliveries (CollectionStatus = PENDING).
	if _, err := ledger.Update(task.ID, func(r *tasks.Record) {
		r.Deliveries[0].CollectionStatus = "ADDED"
		r.Task.Deliveries[0].CollectionStatus = "ADDED"
	}); err != nil {
		t.Fatal(err)
	}

	w.completeManagedTask(&task, []string{mediaFile})
	got, ok := ledger.Get(task.ID)
	if !ok {
		t.Fatal("record missing")
	}
	if got.Deliveries[0].CollectionStatus != "ADDED" {
		t.Fatalf("Worker overwrote background ADDED collection status with stale snapshot: %#v", got.Deliveries[0])
	}
	if len(got.Artifacts) != 1 || got.Artifacts[0].SizeBytes != int64(len(mediaBytes)) || got.Artifacts[0].SHA256 == "" {
		t.Fatalf("Worker did not populate real ArtifactRef fingerprint: %#v", got.Artifacts)
	}

	// Mutate file on disk; Janitor must block deletion and quarantine the artifact.
	if err := os.WriteFile(mediaFile, []byte("tampered-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	janitor := tasks.NewJanitor(ledger, dir, time.Minute)
	if err := janitor.CleanExpired(now.Add(3 * time.Hour)); err == nil {
		t.Fatal("expected janitor to block deletion on tampered real-task artifact")
	}
	if _, statErr := os.Stat(mediaFile); statErr != nil {
		t.Fatalf("tampered file was deleted: %v", statErr)
	}
}

func TestCollectionReconcilerHandlesEmptyStatusAndLegacySuccess(t *testing.T) {
	dir := t.TempDir()
	ledger, err := tasks.NewLedger(filepath.Join(dir, "ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	rec := tasks.Record{
		ID: "legacy-success-empty-col", Status: tasks.StatusDone, CreatedAt: now, UpdatedAt: now,
		Task: tasks.Task{ID: "legacy-success-empty-col", Kind: tasks.KindForward, Status: tasks.StatusDone, CreatedAt: now, UpdatedAt: now},
		Deliveries: []tasks.Delivery{{
			TargetID: "bili:main", Platform: tasks.PlatformBilibili, AccountID: "bili-main",
			Status: tasks.DeliverySuccess, ExternalID: "BV1xx411c7mD",
			ExternalURL: "https://www.bilibili.com/video/BV1xx411c7mD", RemoteState: "0",
			ReceiptVerifiedAt: now, SeasonID: "9000011", CollectionStatus: "",
		}},
	}
	if _, _, err := ledger.CreateOrGet(rec); err != nil {
		t.Fatal(err)
	}
	w := &Worker{ledger: ledger}
	adder := &scriptedCollectionAdder{results: []deliveryruntime.CollectionResult{{Status: "ADDED"}}}
	processed, err := w.ProcessPendingCollectionsWithError(context.Background(), adder, now, 3)
	if err != nil {
		t.Fatalf("ProcessPendingCollectionsWithError: %v", err)
	}
	if processed != 1 || adder.calls != 1 {
		t.Fatalf("processed=%d calls=%d, want 1/1", processed, adder.calls)
	}
	got, _ := ledger.Get(rec.ID)
	if got.Deliveries[0].CollectionStatus != "ADDED" {
		t.Fatalf("CollectionStatus = %q, want ADDED", got.Deliveries[0].CollectionStatus)
	}
}
