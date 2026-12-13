package acceptance

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gotobot/internal/server/api"
	"gotobot/internal/collector"
	deliveryruntime "gotobot/internal/delivery"
	"gotobot/internal/media/download"
	"gotobot/internal/server/ops"
	"gotobot/internal/scheduler/queue"
	"gotobot/internal/store"
	"gotobot/internal/scheduler/taskqueue"
	"gotobot/internal/scheduler/tasks"
	"gotobot/internal/scheduler/worker"
)

type stubRecentStore struct{}

func (*stubRecentStore) Upsert(tasks.Task) error { return nil }

type recordingTelegramNotifier struct {
	mu           sync.Mutex
	mediaSent    []string
	messagesSent []string
}

func (n *recordingTelegramNotifier) SendText(_ context.Context, _ tasks.Target, text string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.messagesSent = append(n.messagesSent, text)
	return nil
}
func (*recordingTelegramNotifier) SendProgress(context.Context, tasks.Target, string) error {
	return nil
}
func (n *recordingTelegramNotifier) SendStandardMedia(_ context.Context, _ tasks.Target, path string, _ bool) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.mediaSent = append(n.mediaSent, filepath.Base(path))
	return nil
}
func (n *recordingTelegramNotifier) SendDocument(_ context.Context, _ tasks.Target, path string, _ bool) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.mediaSent = append(n.mediaSent, filepath.Base(path))
	return nil
}
func (n *recordingTelegramNotifier) SendReplayDocument(_ context.Context, _ tasks.Target, path, _ string, _ bool) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.mediaSent = append(n.mediaSent, filepath.Base(path))
	return nil
}
func (n *recordingTelegramNotifier) SendReplayMedia(_ context.Context, _ tasks.Target, path, _ string, _ bool) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.mediaSent = append(n.mediaSent, filepath.Base(path))
	return nil
}
func (n *recordingTelegramNotifier) SendMediaGroup(_ context.Context, _ tasks.Target, paths []string, _ bool) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, p := range paths {
		n.mediaSent = append(n.mediaSent, filepath.Base(p))
	}
	return nil
}
func (*recordingTelegramNotifier) SendExternalURL(context.Context, tasks.Target, string, bool) error {
	return nil
}

type scriptedCollector struct {
	key   string
	mu    sync.Mutex
	steps []collectors.FetchResult
}

func (c *scriptedCollector) SourceKey() string { return c.key }

func (c *scriptedCollector) Fetch(context.Context, collectors.CollectorState) (collectors.FetchResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.steps) == 0 {
		return collectors.FetchResult{}, nil
	}
	next := c.steps[0]
	c.steps = c.steps[1:]
	return next, nil
}

type openListMock struct {
	server     *httptest.Server
	mu         sync.RWMutex
	remote     map[string][]byte
	omitHash   atomic.Bool
	rejectRead atomic.Bool
}

func newOpenListMock(t *testing.T) *openListMock {
	t.Helper()
	m := &openListMock{remote: map[string][]byte{}}
	m.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/d/") && r.Header.Get("Authorization") != "test-openlist-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/fs/mkdir":
			_, _ = w.Write([]byte(`{"code":200,"message":"success","data":null}`))
		case "/api/fs/list":
			var req struct {
				Path string `json:"path"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			prefix := strings.TrimRight(req.Path, "/") + "/"
			var entries []map[string]any
			m.mu.RLock()
			for p, data := range m.remote {
				if strings.HasPrefix(p, prefix) {
					rel := strings.TrimPrefix(p, prefix)
					if !strings.Contains(rel, "/") {
						entries = append(entries, map[string]any{"name": rel, "size": len(data), "is_dir": false})
					}
				}
			}
			m.mu.RUnlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "message": "success", "data": map[string]any{"content": entries}})
		case "/api/fs/put":
			p, _ := url.PathUnescape(r.Header.Get("File-Path"))
			data, _ := io.ReadAll(r.Body)
			m.mu.Lock()
			m.remote[p] = data
			m.mu.Unlock()
			_, _ = w.Write([]byte(`{"code":200,"message":"success","data":null}`))
		case "/api/fs/get":
			var req struct {
				Path string `json:"path"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			m.mu.RLock()
			data, ok := m.remote[req.Path]
			m.mu.RUnlock()
			if !ok {
				_, _ = w.Write([]byte(`{"code":404,"message":"object not found"}`))
				return
			}
			payload := map[string]any{
				"name": filepath.Base(req.Path),
				"path": req.Path,
				"size": len(data),
			}
			if !m.omitHash.Load() {
				sum := md5.Sum(data)
				payload["sign"] = "signed"
				payload["hash_info"] = map[string]string{"md5": hex.EncodeToString(sum[:])}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "message": "success", "data": payload})
		default:
			if strings.HasPrefix(r.URL.Path, "/d/") {
				if m.rejectRead.Load() {
					http.Error(w, "range unavailable", http.StatusServiceUnavailable)
					return
				}
				p, _ := url.PathUnescape(strings.TrimPrefix(r.URL.EscapedPath(), "/d/"))
				m.mu.RLock()
				data, ok := m.remote["/"+p]
				if !ok {
					data, ok = m.remote[p]
				}
				m.mu.RUnlock()
				if !ok || len(data) == 0 {
					http.NotFound(w, r)
					return
				}
				start, end := 0, len(data)-1
				_, _ = fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &start, &end)
				if end >= len(data) {
					end = len(data) - 1
				}
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(data[start : end+1])
				return
			}
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(m.server.Close)
	return m
}

func waitForCondition(t *testing.T, timeout time.Duration, desc string, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if check() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func TestPipelineCollectionDownloadQueueMultiTargetReceiptAndCleanupGate(t *testing.T) {
	t.Run("legacy", func(t *testing.T) { testPipelineCollection(t, false) })
	t.Run("sqlite", func(t *testing.T) { testPipelineCollection(t, true) })
}

func testPipelineCollection(t *testing.T, sqlite bool) {
	root := t.TempDir()
	mediaRoot := filepath.Join(root, "media")
	stateDir := filepath.Join(root, "state")
	if err := os.MkdirAll(mediaRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatal(err)
	}

	mediaBytes := []byte("pipeline-acceptance-media-payload-0123456789")
	mediaServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(mediaBytes)
	}))
	defer mediaServer.Close()

	olMock := newOpenListMock(t)

	accounts, err := ops.NewAccountStore(filepath.Join(stateDir, "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := accounts.UpsertTelegramTarget(ops.TelegramTarget{
		ID: "tg-main", ChatID: -100123456, DisplayName: "Main Channel",
		Enabled: true, Verification: ops.TargetVerified,
	}); err != nil {
		t.Fatal(err)
	}
	if err := accounts.UpsertOpenListTarget(ops.OpenListTarget{
		ID: "ol-archive", DisplayName: "Archive Drive", BaseURL: olMock.server.URL,
		MountPath: "/archive", AccountID: "ol-archive", VerifyMode: "hash", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := accounts.UpsertRoomRule(ops.RoomDeliveryRule{
		RoomKey: "creator-1", SourcePlatform: ops.PlatformX,
		TelegramEnabled: true, TelegramTargetIDs: []string{"tg-main"},
		OpenListEnabled: true, OpenListTargetIDs: []string{"ol-archive"},
		OpenListRemoteDir: "2026/11",
	}); err != nil {
		t.Fatal(err)
	}

	manager, err := ops.NewManager(
		filepath.Join(stateDir, "ops-targets.json"),
		filepath.Join(stateDir, "ops-routes.json"),
		filepath.Join(stateDir, "ops-audit.json"),
	)
	if err != nil {
		t.Fatal(err)
	}
	manager.SetRoomRules(accounts)
	if err := manager.SetRouteAuthority("account_store_only"); err != nil {
		t.Fatal(err)
	}

	ledgerPath := filepath.Join(stateDir, "task-ledger.json")
	var runtimeStore *store.Store
	var ledger *tasks.Ledger
	var dispatcher *taskqueue.Dispatcher
	var backend *taskqueue.LocalBackend
	if sqlite {
		ledgerPath = filepath.Join(stateDir, "gotorelay.db")
		runtimeStore, err = store.OpenRuntime(t.Context(), ledgerPath)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if runtimeStore != nil {
				_ = runtimeStore.Close()
			}
		})
		ledger, err = tasks.NewSQLiteLedger(runtimeStore)
		dispatcher, backend = taskqueue.NewSQLiteRuntime(ledger, 16, 1, 20*time.Millisecond)
	} else {
		ledger, err = tasks.NewLedger(ledgerPath)
		backend = taskqueue.NewLocalBackend(16, 1)
		dispatcher = taskqueue.NewDispatcher(ledger, backend, 20*time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	notifier := &recordingTelegramNotifier{}
	w := worker.New(queue.New(4), nil, notifier, &stubRecentStore{}, ledger, false, "", 50, 1, time.Millisecond)
	registry := deliveryruntime.NewRegistry()
	registry.Register(tasks.PlatformOpenList, deliveryruntime.NewOpenListUploader("", nil, deliveryruntime.OpenListTargetConfig{
		ID: "ol-archive", BaseURL: olMock.server.URL, MountPath: "/archive",
		Token: "test-openlist-token", VerifyMode: "auto",
	}))
	w.SetUploadRegistry(registry)

	ctx, cancel := context.WithCancel(t.Context())
	var running sync.WaitGroup
	running.Go(func() { _ = dispatcher.Run(ctx) })
	running.Go(func() { _ = backend.Run(ctx, w) })
	t.Cleanup(func() {
		cancel()
		running.Wait()
	})

	var stateStore *collectors.StateStore
	var archiveStore *collectors.ArchiveStore
	if sqlite {
		stateStore, err = collectors.NewSQLiteStateStore(runtimeStore)
		if err != nil {
			t.Fatal(err)
		}
		archiveStore, err = collectors.NewSQLiteArchiveStore(runtimeStore, mediaRoot)
	} else {
		stateStore, err = collectors.NewStateStore(filepath.Join(stateDir, "collectors.json"))
		if err != nil {
			t.Fatal(err)
		}
		archiveStore, err = collectors.NewArchiveStore(collectors.ArchiveConfig{
			Path:      filepath.Join(stateDir, "archive.json"),
			MediaRoot: mediaRoot,
		})
	}
	if err != nil {
		t.Fatal(err)
	}
	submitter := collectors.NewPostSubmitter(manager, dispatcher)
	handler := collectors.NewArchivePostHandler(
		archiveStore,
		collectors.NewMediaDownloader(mediaServer.Client(), 1024*1024),
		submitter,
		collectors.ArchiveHandlerConfig{MediaRoot: mediaRoot},
	)

	collector := &scriptedCollector{
		key: "x:creator-1",
		steps: []collectors.FetchResult{
			{
				Cursor: "cursor-1",
				Posts: []collectors.CollectedPost{{
					Source: collectors.SourceIdentity{Platform: "x", Account: "creator-1", ContentID: "baseline-post"},
					Text:   "baseline post",
				}},
			},
			{
				Cursor: "cursor-2",
				Posts: []collectors.CollectedPost{{
					Source: collectors.SourceIdentity{Platform: "x", Account: "creator-1", ContentID: "new-post-1"},
					Text:   "new post verified",
					Media:  []collectors.MediaCandidate{{ID: "m1", Type: "video", URL: mediaServer.URL + "/clip1.mp4"}},
				}},
			},
			{
				Cursor: "cursor-3",
				Posts: []collectors.CollectedPost{{
					Source: collectors.SourceIdentity{Platform: "x", Account: "creator-1", ContentID: "new-post-2"},
					Text:   "new post uncertain",
					Media:  []collectors.MediaCandidate{{ID: "m2", Type: "video", URL: mediaServer.URL + "/clip2.mp4"}},
				}},
			},
		},
	}

	rt := collectors.NewRuntime(stateStore, collectors.RetryPolicy{}, time.Now, collectors.RuntimeSchedule{Collector: collector})
	rt.SetHandler(handler)

	// Step 1: Baseline poll must not create a delivery task.
	baselineReport := rt.RunOne(ctx, collector)
	if baselineReport.Error != nil {
		t.Fatalf("baseline poll failed: %v", baselineReport.Error)
	}
	if len(ledger.Records()) != 0 {
		t.Fatalf("baseline poll unexpectedly created tasks: %#v", ledger.Records())
	}

	// Step 2: Collected post flows through download -> queue -> multi-target delivery -> verified receipts.
	report1 := rt.RunOne(ctx, collector)
	if report1.Error != nil {
		t.Fatalf("poll 1 failed: %v", report1.Error)
	}
	arch1, ok, err := archiveStore.Get("x:creator-1:new-post-1")
	if err != nil || !ok || arch1.TaskID == "" {
		t.Fatalf("archive record missing task: ok=%t err=%v rec=%#v", ok, err, arch1)
	}
	waitForCondition(t, 5*time.Second, "post-1 delivery and queue completion", func() bool {
		rec, found := ledger.Get(arch1.TaskID)
		return found && rec.Status == tasks.StatusDone && rec.Queue.State == tasks.QueueCompleted
	})
	rec1, _ := ledger.Get(arch1.TaskID)
	if len(rec1.Deliveries) != 2 || rec1.SuccessfulDeliveryCount() != 2 || rec1.UncertainDeliveryCount() != 0 {
		t.Fatalf("unexpected deliveries for post-1: %#v", rec1.Deliveries)
	}
	if len(rec1.ArtifactPaths) != 1 {
		t.Fatalf("missing artifact paths: %#v", rec1.ArtifactPaths)
	}

	// Step 3: When OpenList cannot provide strong verification, delivery stays uncertain
	// across ledger reopen and transitions to done only after explicit reconciliation.
	olMock.omitHash.Store(true)
	olMock.rejectRead.Store(true)
	report2 := rt.RunOne(ctx, collector)
	if report2.Error != nil {
		t.Fatalf("poll 2 failed: %v", report2.Error)
	}
	arch2, ok, err := archiveStore.Get("x:creator-1:new-post-2")
	if err != nil || !ok || arch2.TaskID == "" {
		t.Fatalf("archive record 2 missing task: ok=%t err=%v rec=%#v", ok, err, arch2)
	}
	waitForCondition(t, 5*time.Second, "post-2 uncertain delivery and queue completion", func() bool {
		rec, found := ledger.Get(arch2.TaskID)
		return found && rec.Queue.State == tasks.QueueCompleted && rec.UncertainDeliveryCount() == 1
	})

	// Reopen ledger from disk to ensure uncertain state is durable and never falsely released.
	var reopenedLedger *tasks.Ledger
	if sqlite {
		cancel()
		running.Wait()
		if err := runtimeStore.Close(); err != nil {
			t.Fatal(err)
		}
		runtimeStore = nil
		reopened, err := store.OpenRuntime(t.Context(), ledgerPath)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = reopened.Close() })
		reopenedLedger, err = tasks.NewSQLiteLedger(reopened)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := reopenedLedger.RecoverQueueOnStartup(time.Now()); err != nil {
			t.Fatal(err)
		}
	} else {
		reopenedLedger, err = tasks.NewLedger(ledgerPath)
	}
	if err != nil {
		t.Fatal(err)
	}
	reopenedRec2, found := reopenedLedger.Get(arch2.TaskID)
	if !found || reopenedRec2.UncertainDeliveryCount() != 1 {
		t.Fatalf("reopened record lost uncertain state: %#v", reopenedRec2)
	}

	// Restore OpenList hash verification and run explicit reconciliation.
	olMock.omitHash.Store(false)
	olMock.rejectRead.Store(false)
	wReconcile := worker.New(queue.New(1), nil, notifier, &stubRecentStore{}, reopenedLedger, false, "", 50, 1, time.Millisecond)
	wReconcile.SetUploadRegistry(registry)
	reconciled, err := wReconcile.ReconcileOpenListTaskDelivery(t.Context(), arch2.TaskID, "openlist:ol-archive")
	if err != nil {
		t.Fatalf("reconcile openlist: %v", err)
	}
	if reconciled.Status != tasks.StatusDone || reconciled.UncertainDeliveryCount() != 0 || reconciled.SuccessfulDeliveryCount() != 2 {
		t.Fatalf("unexpected reconciled state: %#v", reconciled)
	}
}

type stubGetDownloader struct {
	root string
	file string
}

func (d *stubGetDownloader) Download(_ context.Context, task tasks.Task) (download.Result, error) {
	return download.Result{Files: []download.FileResult{{Path: d.file}}}, nil
}

func (d *stubGetDownloader) DownloadTagItem(context.Context, tasks.Task, int) (download.Result, error) {
	return download.Result{}, nil
}

func (d *stubGetDownloader) TaskTempDir(taskID string) string {
	return filepath.Join(d.root, "task-"+taskID)
}

func TestManagedDownloadCleanupGateBlocksUncertainUntilReconciled(t *testing.T) {
	t.Run("legacy", func(t *testing.T) { testManagedDownloadCleanup(t, false) })
	t.Run("sqlite", func(t *testing.T) { testManagedDownloadCleanup(t, true) })
}

func testManagedDownloadCleanup(t *testing.T, sqlite bool) {
	root := t.TempDir()
	mediaRoot := filepath.Join(root, "downloads")
	if err := os.MkdirAll(mediaRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	uncertainFile := filepath.Join(mediaRoot, "managed-uncertain.mp4")
	if err := os.WriteFile(uncertainFile, []byte("managed-uncertain-media-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	verifiedFile := filepath.Join(mediaRoot, "managed-verified.mp4")
	if err := os.WriteFile(verifiedFile, []byte("managed-verified-media-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}

	olMock := newOpenListMock(t)
	olMock.omitHash.Store(true)
	olMock.rejectRead.Store(true)

	var (
		ledger     *tasks.Ledger
		dispatcher *taskqueue.Dispatcher
		backend    *taskqueue.LocalBackend
		err        error
	)
	if sqlite {
		db, openErr := store.OpenRuntime(t.Context(), filepath.Join(root, "gotorelay.db"))
		if openErr != nil {
			t.Fatal(openErr)
		}
		t.Cleanup(func() { _ = db.Close() })
		ledger, err = tasks.NewSQLiteLedger(db)
		dispatcher, backend = taskqueue.NewSQLiteRuntime(ledger, 8, 1, 20*time.Millisecond)
	} else {
		ledger, err = tasks.NewLedger(filepath.Join(root, "ledger.json"))
		backend = taskqueue.NewLocalBackend(8, 1)
		dispatcher = taskqueue.NewDispatcher(ledger, backend, 20*time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	notifier := &recordingTelegramNotifier{}
	dl := &stubGetDownloader{root: mediaRoot, file: uncertainFile}
	w := worker.New(queue.New(4), dl, notifier, &stubRecentStore{}, ledger, false, "", 50, 0, time.Millisecond)
	registry := deliveryruntime.NewRegistry()
	registry.Register(tasks.PlatformOpenList, deliveryruntime.NewOpenListUploader("", nil, deliveryruntime.OpenListTargetConfig{
		ID: "ol-archive", BaseURL: olMock.server.URL, MountPath: "/archive",
		Token: "test-openlist-token", VerifyMode: "auto",
	}))
	w.SetUploadRegistry(registry)

	ctx, cancel := context.WithCancel(t.Context())
	var running sync.WaitGroup
	running.Go(func() { _ = dispatcher.Run(ctx) })
	running.Go(func() { _ = backend.Run(ctx, w) })
	t.Cleanup(func() {
		cancel()
		running.Wait()
	})

	uncertainTask := tasks.Task{
		ID: "managed-get-uncertain", Kind: tasks.KindGet, URL: "https://example.test/post/uncertain",
		SourceOwnership: tasks.SourceOwnedByTGBot,
		Deliveries: []tasks.Delivery{
			{TargetID: "tg-main", Target: tasks.Target{Kind: tasks.PeerChannel, ID: 123456}, Platform: tasks.PlatformTelegram, Required: true, Status: tasks.DeliveryPending},
			{TargetID: "openlist:ol-archive", Platform: tasks.PlatformOpenList, AccountID: "ol-archive", Required: true, Status: tasks.DeliveryPending},
		},
	}
	if _, _, err := dispatcher.Submit(ctx, tasks.RecordForTask(uncertainTask, "acceptance", true)); err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, 5*time.Second, "managed-get uncertain delivery", func() bool {
		rec, ok := ledger.Get(uncertainTask.ID)
		return ok && rec.Queue.State == tasks.QueueCompleted && rec.UncertainDeliveryCount() == 1
	})

	janitor := tasks.NewJanitor(ledger, mediaRoot, time.Minute)
	if err := janitor.CleanExpired(time.Now().UTC().Add(48 * time.Hour)); err != nil {
		t.Fatalf("janitor clean with uncertain delivery: %v", err)
	}
	if _, statErr := os.Stat(uncertainFile); statErr != nil {
		t.Fatalf("janitor deleted managed media while OpenList receipt was uncertain: %v", statErr)
	}

	// Second managed download receives verified Telegram + OpenList hash receipts,
	// so Janitor must delete only that verified artifact after retention expiry.
	olMock.omitHash.Store(false)
	olMock.rejectRead.Store(false)
	dl.file = verifiedFile
	verifiedTask := tasks.Task{
		ID: "managed-get-verified", Kind: tasks.KindGet, URL: "https://example.test/post/verified",
		SourceOwnership: tasks.SourceOwnedByTGBot,
		Deliveries: []tasks.Delivery{
			{TargetID: "tg-main", Target: tasks.Target{Kind: tasks.PeerChannel, ID: 123456}, Platform: tasks.PlatformTelegram, Required: true, Status: tasks.DeliveryPending},
			{TargetID: "openlist:ol-archive", Platform: tasks.PlatformOpenList, AccountID: "ol-archive", Required: true, Status: tasks.DeliveryPending},
		},
	}
	if _, _, err := dispatcher.Submit(ctx, tasks.RecordForTask(verifiedTask, "acceptance", true)); err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, 5*time.Second, "managed-get verified delivery", func() bool {
		rec, ok := ledger.Get(verifiedTask.ID)
		return ok && rec.Status == tasks.StatusDone && rec.Queue.State == tasks.QueueCompleted && rec.SuccessfulDeliveryCount() == 2
	})
	verifiedRec, _ := ledger.Get(verifiedTask.ID)
	if err := janitor.CleanExpired(verifiedRec.CleanupAfter.Add(time.Minute)); err != nil {
		t.Fatalf("janitor clean verified delivery: %v", err)
	}
	if _, statErr := os.Stat(verifiedFile); !os.IsNotExist(statErr) {
		t.Fatalf("janitor did not delete verified managed media: %v", statErr)
	}
	if _, statErr := os.Stat(uncertainFile); statErr != nil {
		t.Fatalf("janitor unexpectedly deleted uncertain managed media: %v", statErr)
	}
	cleaned, _ := ledger.Get(verifiedTask.ID)
	if cleaned.Status != tasks.StatusCleaned {
		t.Fatalf("final status = %s, want cleaned", cleaned.Status)
	}
}

type staticPlanner struct{ deliveries []tasks.Delivery }

func (p staticPlanner) Plan(task tasks.Task) (tasks.Task, error) {
	task.Deliveries = append([]tasks.Delivery(nil), p.deliveries...)
	return task, nil
}

func TestRecordingHandoffQueueAndExternalCleanupBoundary(t *testing.T) {
	root := t.TempDir()
	recordingDir := filepath.Join(root, "recordings")
	if err := os.MkdirAll(recordingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	mediaPath := filepath.Join(recordingDir, "room_20261125_210000.mp4")
	mediaPayload := []byte("showroom-recorded-stream-bytes")
	if err := os.WriteFile(mediaPath, mediaPayload, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(mediaPayload)
	mediaSHA := hex.EncodeToString(sum[:])

	olMock := newOpenListMock(t)
	ledger, err := tasks.NewLedger(filepath.Join(root, "ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	backend := taskqueue.NewLocalBackend(8, 1)
	dispatcher := taskqueue.NewDispatcher(ledger, backend, 20*time.Millisecond)
	w := worker.New(queue.New(4), nil, &recordingTelegramNotifier{}, &stubRecentStore{}, ledger, false, "", 50, 1, time.Millisecond)
	registry := deliveryruntime.NewRegistry()
	registry.Register(tasks.PlatformOpenList, deliveryruntime.NewOpenListUploader("", nil, deliveryruntime.OpenListTargetConfig{
		ID: "ol-archive", BaseURL: olMock.server.URL, MountPath: "/archive",
		Token: "test-openlist-token", VerifyMode: "auto",
	}))
	w.SetUploadRegistry(registry)

	server := api.New(queue.New(4), nil, nil, ledger, "api-secret", nil)
	server.SetSubmitter(dispatcher)
	server.SetForwardAllowedRoots([]string{recordingDir})
	server.SetShowroomOpenListViaGotoBot(true)
	server.SetPlanner(staticPlanner{deliveries: []tasks.Delivery{{
		TargetID: "openlist:ol-archive", Platform: tasks.PlatformOpenList, AccountID: "ol-archive",
		Status: tasks.DeliveryPending, Required: true,
	}}})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = dispatcher.Run(ctx) }()
	go func() { _ = backend.Run(ctx, w) }()

	httpServer := httptest.NewServer(server.Handler())
	defer httpServer.Close()

	body := fmt.Sprintf(
		`{"producer_id":"showroom-openlist","route_mode":"showroom_openlist","delivery_target_id":"openlist:ol-archive","payload_class":"media","source_ownership":"external","media_paths":[%q],"source":{"site":"showroom","account":"room-1","content_id":%q}}`,
		mediaPath, mediaSHA,
	)
	post := func() (*http.Response, map[string]any) {
		req, _ := http.NewRequest(http.MethodPost, httpServer.URL+"/api/v1/tasks", strings.NewReader(body))
		req.Header.Set("X-Auth-Token", "api-secret")
		req.Header.Set("Idempotency-Key", tasks.ShowroomOpenListKey("room-1", filepath.Base(mediaPath)))
		res, reqErr := httpServer.Client().Do(req)
		if reqErr != nil {
			t.Fatal(reqErr)
		}
		defer res.Body.Close()
		var decoded map[string]any
		if decErr := json.NewDecoder(res.Body).Decode(&decoded); decErr != nil {
			t.Fatal(decErr)
		}
		return res, decoded
	}

	firstRes, firstJSON := post()
	if firstRes.StatusCode != http.StatusAccepted {
		t.Fatalf("first POST status=%d body=%#v", firstRes.StatusCode, firstJSON)
	}
	taskID, _ := firstJSON["task_id"].(string)
	if taskID == "" {
		t.Fatalf("missing task_id in response: %#v", firstJSON)
	}

	secondRes, secondJSON := post()
	if secondRes.StatusCode != http.StatusOK || secondJSON["task_id"] != taskID {
		t.Fatalf("idempotent retry mismatch: status=%d body=%#v", secondRes.StatusCode, secondJSON)
	}

	var statusPayload map[string]any
	waitForCondition(t, 5*time.Second, "recording OpenList delivery completion", func() bool {
		req, _ := http.NewRequest(http.MethodGet, httpServer.URL+"/api/v1/tasks/"+taskID, nil)
		req.Header.Set("X-Auth-Token", "api-secret")
		res, reqErr := httpServer.Client().Do(req)
		if reqErr != nil {
			return false
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return false
		}
		if err := json.NewDecoder(res.Body).Decode(&statusPayload); err != nil {
			return false
		}
		return statusPayload["terminal"] == true && statusPayload["source_disposition"] == "caller_may_delete"
	})

	// External recordings must never be deleted directly by GotoBot's janitor.
	janitor := tasks.NewJanitor(ledger, root, time.Minute)
	if err := janitor.CleanExpired(time.Now().UTC().Add(48 * time.Hour)); err != nil {
		t.Fatalf("janitor clean external task: %v", err)
	}
	if _, statErr := os.Stat(mediaPath); statErr != nil {
		t.Fatalf("janitor deleted externally owned recording: %v", statErr)
	}
}
