package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"gotobot/internal/delivery/notifyfmt"
	"gotobot/internal/server/ops"
	"gotobot/internal/scheduler/queue"
	"gotobot/internal/scheduler/taskqueue"
	"gotobot/internal/scheduler/tasks"
)

// normalizeTargetID 将 Bot API 格式的 chat_id 转为 MTProto 裸 channel ID。
// Bot API 用 -100xxxxxxxxx 表示频道，MTProto 需要去掉 -100 前缀的裸 ID。
func normalizeTargetID(cid int64) int64 {
	if cid < -1000000000000 {
		return -cid - 1000000000000
	}
	return cid
}

// Forwarder 同步转发接口，由 Worker 实现。
type Forwarder interface {
	ProcessForward(ctx context.Context, task *tasks.Task) error
}

// Retryer queues a failed managed task for another delivery attempt.
type Retryer interface {
	Retry(ctx context.Context, task tasks.Task) error
}

// TaskCanceler records an operator cancellation and aborts a running task.
// It is a separate interface so existing Retryer implementations (and tests)
// keep working unchanged.
type TaskCanceler interface {
	CancelTask(ctx context.Context, id string) (tasks.Record, error)
}

type Server struct {
	mcpMediaPlatforms      []string
	pythonForwardKey       string
	pythonForwardValidator func(context.Context, string, tasks.Task) error
	queue                      *queue.Queue
	forwarder                  Forwarder
	retryer                    Retryer
	canceler                   TaskCanceler
	ledger                     *tasks.Ledger
	token                      string // 空则不强制鉴权
	dashboard                  *ops.Dashboard
	planner                    tasks.Planner
	integrationToken           string
	p3Routes                   P3RouteProvider
	submitter                  taskqueue.Submitter
	showroomBilibiliViaGotoBot bool
	showroomOpenListViaGotoBot bool
	// managementNotifier delivers collector/stage notices to the verified
	// administrator targets without touching content channels.
	managementNotifier func(context.Context, string) error
	// forwardAllowedRoots limits POST /forward media paths; empty = unrestricted.
	forwardAllowedRoots []string
	// serving is the http.Server currently accepting connections, so Shutdown
	// can drain it. It is nil before Serve and after the server returns.
	serveMu sync.Mutex
	serving *http.Server
}

// New 构造统一 ingestion API。token 为空时不要求鉴权（仅本机回环时可接受）。
func New(q *queue.Queue, f Forwarder, retryer Retryer, ledger *tasks.Ledger, token string, dashboard *ops.Dashboard) *Server {
	return &Server{queue: q, forwarder: f, retryer: retryer, ledger: ledger, token: strings.TrimSpace(token), dashboard: dashboard}
}

// SetTaskCanceler installs the optional cancellation service. Without it the
// cancel endpoint answers 503 instead of pretending to work.
func (s *Server) SetTaskCanceler(canceler TaskCanceler) {
	s.canceler = canceler
}

// SetPlanner installs the optional P2 route planner. It is called during
// startup, before the server accepts requests.
func (s *Server) SetPlanner(planner tasks.Planner) {
	s.planner = planner
}

func (s *Server) SetShowroomBilibiliViaGotoBot(enabled bool) {
	s.showroomBilibiliViaGotoBot = enabled
}

func (s *Server) SetShowroomOpenListViaGotoBot(enabled bool) {
	s.showroomOpenListViaGotoBot = enabled
}

func (s *Server) SetSubmitter(submitter taskqueue.Submitter) {
	s.submitter = submitter
}

// SetManagementNotifier installs the background notification queue for
// collector stage notices. It is optional; without it /notify answers 503.
func (s *Server) SetManagementNotifier(notify func(context.Context, string) error) {
	s.managementNotifier = notify
}

// SetIntegrationToken enables the loopback-only Showroom integration API.
// It is intentionally separate from the legacy producer token.
func (s *Server) SetIntegrationToken(token string) {
	s.integrationToken = strings.TrimSpace(token)
}

type P3RouteProvider interface {
	RouteSnapshot(group, room string) tasks.RouteSnapshot
}

func (s *Server) SetP3RouteProvider(provider P3RouteProvider) { s.p3Routes = provider }

// SetForwardAllowedRoots stores canonical, existing directory roots.
//
// The roots are resolved once at startup. Media paths are resolved again for
// every request so symlinks cannot escape the configured media directories.
func (s *Server) SetForwardAllowedRoots(roots []string) {
	cleaned := make([]string, 0, len(roots))
	seen := make(map[string]struct{}, len(roots))
	for _, root := range roots {
		root = strings.TrimSpace(root)
		if root == "" {
			continue
		}
		abs, err := filepath.Abs(root)
		if err != nil {
			log.Printf("[API] ignoring invalid forward root %q: %v", root, err)
			continue
		}
		resolved, err := filepath.EvalSymlinks(abs)
		if err != nil {
			log.Printf("[API] ignoring unavailable forward root %q: %v", root, err)
			continue
		}
		info, err := os.Stat(resolved)
		if err != nil || !info.IsDir() {
			log.Printf("[API] ignoring non-directory forward root %q", root)
			continue
		}
		resolved = filepath.Clean(resolved)
		if _, ok := seen[resolved]; ok {
			continue
		}
		seen[resolved] = struct{}{}
		cleaned = append(cleaned, resolved)
	}
	s.forwardAllowedRoots = cleaned
}

// checkForwardPaths validates and canonicalizes regular files supplied to
// POST /forward.
func (s *Server) checkForwardPaths(paths []string) ([]string, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	if len(s.forwardAllowedRoots) == 0 {
		return nil, fmt.Errorf("forward_allowed_roots is not configured")
	}
	canonical := make([]string, 0, len(paths))
	for _, raw := range paths {
		resolved, err := canonicalForwardFile(raw, s.forwardAllowedRoots)
		if err != nil {
			return nil, err
		}
		canonical = append(canonical, resolved)
	}
	return canonical, nil
}

func randomIDSuffix() string {
	var buf [4]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "0000"
	}
	return hex.EncodeToString(buf[:])
}

func canonicalForwardFile(raw string, roots []string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("media path is empty")
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		return "", fmt.Errorf("resolve media path: %w", err)
	}
	linfo, err := os.Lstat(abs)
	if err != nil {
		return "", fmt.Errorf("stat media path: %w", err)
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("media path must not be a symbolic link")
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("resolve media symlinks: %w", err)
	}
	resolved = filepath.Clean(resolved)
	info, err := os.Stat(resolved)
	if err != nil {
		return "", fmt.Errorf("stat resolved media: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("media path must be a regular file")
	}
	if hasMultipleLinks(resolved, info) {
		return "", fmt.Errorf("media path must not be a hard link")
	}
	for _, root := range roots {
		rel, err := filepath.Rel(root, resolved)
		if err != nil {
			continue
		}
		if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			continue
		}
		return resolved, nil
	}
	return "", fmt.Errorf("media path outside allowed roots")
}

func (s *Server) Start(addr string) error {
	listener, err := s.Listen(addr)
	if err != nil {
		return err
	}
	return s.Serve(listener)
}

// Listen binds the API address without accepting connections yet, so a caller
// can fail startup on a port conflict instead of reporting itself healthy with
// no reachable control plane.
func (s *Server) Listen(addr string) (net.Listener, error) {
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("listen %s: %w", addr, err)
	}
	return listener, nil
}

// Serve serves the API on an already-bound listener.
//
// It returns nil when the server is stopped through Shutdown, so a normal stop
// is never mistaken for a fatal control-plane failure. Any other error means the
// API is no longer reachable and the caller should bring the process down.
func (s *Server) Serve(listener net.Listener) error {
	if listener == nil {
		return errors.New("api server listener is required")
	}
	server := s.HTTPServer()
	s.serveMu.Lock()
	s.serving = server
	s.serveMu.Unlock()
	defer func() {
		s.serveMu.Lock()
		s.serving = nil
		s.serveMu.Unlock()
	}()

	log.Printf("API server listening on %s (auth=%v)", listener.Addr(), s.token != "")
	if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// Shutdown stops the API server gracefully when it is serving. It is a no-op
// otherwise, so it is safe on a process that never bound the control plane.
func (s *Server) Shutdown(ctx context.Context) error {
	s.serveMu.Lock()
	server := s.serving
	s.serveMu.Unlock()
	if server == nil {
		return nil
	}
	if err := server.Shutdown(ctx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// HTTPServer constructs the producer API server with its request limits.
func (s *Server) HTTPServer() *http.Server {
	return &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		// WriteTimeout=0：sync forward 可能上传 GB 级大文件，由 ctx 控制取消
		WriteTimeout: 0,
		IdleTimeout:  60 * time.Second,
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/forward", s.guard(s.handleForward))
	mux.HandleFunc("/notify", s.guard(s.handleNotify))
	mux.HandleFunc("/health", s.handleHealth) // 不鉴权，便于 systemd / 监控探活
	mux.HandleFunc("/tasks/", s.guard(s.handleTask))
	mux.HandleFunc("/api/v1/tasks", s.guard(s.handleV1TasksCollection))
	mux.HandleFunc("/api/v1/tasks/", s.guard(s.handleV1Task))
	mux.HandleFunc("/integrations/showroom/v1/recordings", s.integrationGuard(s.handleRecordingCreate))
	mux.HandleFunc("/integrations/showroom/v1/recordings/", s.integrationGuard(s.handleRecordingSubresource))
	mux.HandleFunc("/integrations/showroom/v1/deliveries/claim", s.integrationGuard(s.handleDeliveryClaim))
	mux.HandleFunc("/integrations/showroom/v1/deliveries/", s.integrationGuard(s.handleDeliverySubresource))
	if s.dashboard != nil {
		s.dashboard.Register(mux)
	}
	return mux
}

// guard 包装：限制 body 大小 + 校验 X-Auth-Token（如配置）。
func (s *Server) guard(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.token == "" && !requestIsLoopback(r) {
			http.Error(w, "Loopback only when legacy auth is disabled", http.StatusForbidden)
			return
		}
		if s.token != "" {
			got := r.Header.Get("X-Auth-Token")
			if got == "" {
				got = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			}
			if subtle.ConstantTimeCompare([]byte(got), []byte(s.token)) != 1 {
				http.Error(w, "Unauthorized", http.StatusUnauthorized)
				return
			}
		}
		// /forward / 未来扩展接口的 body 都不会大（JSON 元数据），64KB 足够
		r.Body = http.MaxBytesReader(w, r.Body, 64*1024)
		h(w, r)
	}
}

// handleNotify accepts one short stage notice from a local collector
// (idol-monitor) and hands it to the background notification queue. The call
// only proves the notice was accepted; actual delivery is logged separately.
func (s *Server) handleNotify(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.managementNotifier == nil {
		http.Error(w, "notification queue is not configured", http.StatusServiceUnavailable)
		return
	}
	var payload notifyfmt.Event
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&payload); err != nil {
		http.Error(w, "Invalid request body: "+err.Error(), http.StatusBadRequest)
		return
	}
	payload.Character = strings.TrimSpace(payload.Character)
	payload.Platform = strings.TrimSpace(payload.Platform)
	payload.Stage = strings.TrimSpace(payload.Stage)
	payload.TaskID = strings.TrimSpace(payload.TaskID)
	payload.Status = strings.TrimSpace(payload.Status)
	payload.Error = strings.TrimSpace(payload.Error)
	if payload.Character == "" || payload.Platform == "" || payload.Stage == "" || payload.OccurredAt.IsZero() {
		http.Error(w, "character, platform, stage and occurred_at are required", http.StatusBadRequest)
		return
	}
	if len(payload.Character) > 100 || len(payload.Platform) > 30 || len(payload.Stage) > 100 || len(payload.TaskID) > 160 || len(payload.Error) > 240 {
		http.Error(w, "notification field is too long", http.StatusBadRequest)
		return
	}
	if payload.Status != "" && payload.Status != "started" && payload.Status != "completed" && payload.Status != "failed" && payload.Status != "uncertain" && payload.Status != "reported" {
		http.Error(w, "invalid notification status", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.managementNotifier(ctx, payload.Format()); err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleForward(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var task tasks.Task
	operation := ""
	if r.Header.Get("X-MCP-Python-Operation") != "" || r.Header.Get("X-MCP-Python-Signature") != "" {
		var err error
		task, operation, err = s.decodePythonForward(r)
		if err != nil {
			http.Error(w, "Python owner request denied", http.StatusForbidden)
			return
		}
	} else if err := json.NewDecoder(r.Body).Decode(&task); err != nil {
		http.Error(w, "Invalid request body: "+err.Error(), http.StatusBadRequest)
		return
	}

	// This provenance is set by the authenticated Telegram handler, not JSON clients.
	task.TelegramPublicInstagram = false

	// 标准化频道 ID：Bot API 格式 -100xxx 转 MTProto 裸 ID
	if task.Target.Kind == tasks.PeerChannel {
		task.Target.ID = normalizeTargetID(task.Target.ID)
	}

	if task.ID == "" {
		// Legacy recorder clients submit a stable source identity but no task
		// ID. Retrying a timed-out sync /forward request must not create a
		// second Telegram publication for the same recording.
		if task.URL == "" {
			task.ID = legacyForwardSourceTaskID(task.Source)
		}
		if task.ID == "" {
			// Truly anonymous requests still need distinct IDs. Millisecond
			// timestamps alone can collide during bursts.
			task.ID = "api-" + time.Now().Format("20060102-150405.000") + "-" + randomIDSuffix()
		}
	}

	if task.URL != "" {
		task.Kind = tasks.KindGet
	} else {
		task.Kind = tasks.KindForward
		if len(task.MediaPaths) == 0 && strings.TrimSpace(task.Text) == "" {
			http.Error(w, "media_paths, text, or url is required", http.StatusBadRequest)
			return
		}
		canonicalPaths, err := s.checkForwardPaths(task.MediaPaths)
		if err != nil {
			log.Printf("[API] rejected forward task %s: %v", task.ID, err)
			http.Error(w, "Media path is not allowed", http.StatusForbidden)
			return
		}
		task.MediaPaths = canonicalPaths
	}

	task.Status = tasks.StatusPending
	task.CreatedAt = time.Now().UTC()
	task.UpdatedAt = task.CreatedAt
	if s.planner != nil {
		planned, err := s.planner.Plan(task)
		if err != nil {
			http.Error(w, "Route planning failed: "+err.Error(), http.StatusInternalServerError)
			return
		}
		task = planned
	} else {
		task = task.FreezeDeliveries()
	}
	if operation != "" {
		if err := s.pythonForwardValidator(r.Context(), operation, task); err != nil {
			http.Error(w, "Python owner route or claim rejected", http.StatusConflict)
			return
		}
	}
	managedByTGBot := task.Kind == tasks.KindGet

	// 同步模式保留旧行为，仅作为迁移期兼容接口。
	if r.URL.Query().Get("sync") == "true" {
		if s.ledger != nil {
			record, existing, err := s.ledger.CreateOrGet(tasks.RecordForTask(task, "forward", managedByTGBot))
			if err != nil {
				if errors.Is(err, tasks.ErrIdempotencyConflict) {
					http.Error(w, "Idempotency conflict: source or task ID requires reconciliation", http.StatusConflict)
					return
				}
				http.Error(w, "Task ledger error: "+err.Error(), http.StatusInternalServerError)
				return
			}
			if existing {
				writeTaskResponse(w, http.StatusOK, record)
				return
			}
		}

		if s.forwarder == nil {
			s.markFailed(task.ID, "Sync mode not available: forwarder not configured")
			http.Error(w, "Sync mode not available: forwarder not configured", http.StatusServiceUnavailable)
			return
		}

		log.Printf("processing sync forward task %s with %d files", task.ID, len(task.MediaPaths))
		w.Header().Set("Content-Type", "application/json")
		processErr := s.forwarder.ProcessForward(r.Context(), &task)
		if processErr != nil {
			log.Printf("sync forward task %s failed: %v", task.ID, processErr)
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"status": "failed",
				"id":     task.ID,
				"error":  processErr.Error(),
			})
			return
		}

		log.Printf("sync forward task %s completed", task.ID)
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"status": "done",
			"id":     task.ID,
		})
		return
	}

	// 异步模式：先持久化到 ledger outbox，再由 dispatcher 投递到后端。
	if s.submitter != nil {
		record, existing, err := s.submitter.Submit(r.Context(), tasks.RecordForTask(task, "forward", managedByTGBot))
		if err != nil {
			if errors.Is(err, tasks.ErrIdempotencyConflict) {
				http.Error(w, "Idempotency conflict: source or task ID requires reconciliation", http.StatusConflict)
				return
			}
			log.Printf("submit forward task %s failed: %v", task.ID, err)
			http.Error(w, "Task submission failed", http.StatusInternalServerError)
			return
		}
		if existing {
			writeTaskResponse(w, http.StatusOK, record)
			return
		}
		log.Printf("accepted durable forward task %s with %d files", task.ID, len(task.MediaPaths))
		writeTaskResponse(w, http.StatusAccepted, record)
		return
	}

	if s.ledger != nil {
		record, existing, err := s.ledger.CreateOrGet(tasks.RecordForTask(task, "forward", managedByTGBot))
		if err != nil {
			if errors.Is(err, tasks.ErrIdempotencyConflict) {
				http.Error(w, "Idempotency conflict: source or task ID requires reconciliation", http.StatusConflict)
				return
			}
			http.Error(w, "Task ledger error: "+err.Error(), http.StatusInternalServerError)
			return
		}
		if existing {
			writeTaskResponse(w, http.StatusOK, record)
			return
		}
	}
	if s.queue == nil {
		http.Error(w, "Queue unavailable", http.StatusServiceUnavailable)
		return
	}
	if err := s.queue.Push(task); err != nil {
		log.Printf("failed to push forward task %s: %v", task.ID, err)
		s.markFailed(task.ID, "Queue error: "+err.Error())
		http.Error(w, "Queue error: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "queued", "id": task.ID})
}

// legacyForwardSourceTaskID is a compatibility key for source-identifiable
// local media/text forwards. Do not lowercase the content ID: platforms may
// use case-sensitive media IDs. Explicit task IDs and the API v1 producer
// contract remain authoritative.
func legacyForwardSourceTaskID(source tasks.RouteSource) string {
	site := strings.ToLower(strings.TrimSpace(source.Site))
	account := strings.ToLower(strings.TrimSpace(source.Account))
	contentID := strings.TrimSpace(source.ContentID)
	if site == "" || account == "" || contentID == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(site + "\x00" + account + "\x00" + contentID))
	return "source-forward-" + hex.EncodeToString(sum[:16])
}

func (s *Server) handleTask(w http.ResponseWriter, r *http.Request) {
	if s.ledger == nil {
		http.Error(w, "Task ledger not configured", http.StatusServiceUnavailable)
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/tasks/")
	if path == "" {
		http.NotFound(w, r)
		return
	}
	if strings.HasSuffix(path, "/cancel") {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		s.cancelTask(w, r, strings.TrimSuffix(path, "/cancel"))
		return
	}
	if strings.HasSuffix(path, "/retry") {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		s.retryTask(w, r, strings.TrimSuffix(path, "/retry"))
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	record, found := s.ledger.Get(path)
	if !found {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(record)
}

// cancelTask is the panel-facing cancel action. It reuses the same guard as the
// v1 endpoint so the UI cannot bypass the "no upload in flight" rule.
func (s *Server) cancelTask(w http.ResponseWriter, r *http.Request, id string) {
	if s.canceler == nil {
		http.Error(w, "Cancel unavailable", http.StatusServiceUnavailable)
		return
	}
	if _, found := s.ledger.Get(id); !found {
		http.NotFound(w, r)
		return
	}
	record, err := s.canceler.CancelTask(r.Context(), id)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(record)
}

func (s *Server) retryTask(w http.ResponseWriter, r *http.Request, id string) {
	record, found := s.ledger.Get(id)
	if !found {
		http.NotFound(w, r)
		return
	}
	if !record.Retryable(time.Now().UTC()) {
		http.Error(w, "Task is not retryable while its artifact is retained", http.StatusConflict)
		return
	}
	if s.retryer == nil {
		http.Error(w, "Retry unavailable", http.StatusServiceUnavailable)
		return
	}
	updated, err := s.ledger.PrepareRetry(id, time.Now().UTC())
	if err != nil {
		http.Error(w, "Task ledger error: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if err := s.retryer.Retry(r.Context(), updated.Task); err != nil {
		s.markFailed(id, "Retry queue error: "+err.Error())
		http.Error(w, "Retry queue error: "+err.Error(), http.StatusInternalServerError)
		return
	}
	writeTaskResponse(w, http.StatusAccepted, updated)
}

func (s *Server) markFailed(id, message string) {
	if s.ledger == nil || id == "" {
		return
	}
	if _, err := s.ledger.Update(id, func(record *tasks.Record) {
		record.Status = tasks.StatusFailed
		record.Error = message
		now := time.Now().UTC()
		for i := range record.Deliveries {
			delivery := &record.Deliveries[i]
			if delivery.Status == tasks.DeliveryPending || delivery.Status == tasks.DeliveryUploading || delivery.Status == tasks.DeliveryWaiting {
				delivery.Status = tasks.DeliveryFailed
				delivery.Error = message
				delivery.UpdatedAt = now
			}
		}
	}); err != nil {
		log.Printf("update task ledger %s failed: %v", id, err)
	}
}

func writeTaskResponse(w http.ResponseWriter, status int, record tasks.Record) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"status": string(record.Status),
		"id":     record.ID,
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
}
