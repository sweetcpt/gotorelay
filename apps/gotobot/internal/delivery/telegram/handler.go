package telegram

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gotobot/internal/config"
	"gotobot/internal/config/site"
	"gotobot/internal/delivery/notifyfmt"
	"gotobot/internal/media/instagram"
	"gotobot/internal/scheduler/queue"
	"gotobot/internal/scheduler/taskqueue"
	"gotobot/internal/scheduler/tasks"
	"gotobot/internal/security"
	"gotobot/internal/store/state"
)

type WhitelistWriter interface {
	Upsert(entry state.WhitelistEntry) error
	Remove(userID int64) error
	List() []state.WhitelistEntry
}

type RecentLister interface {
	List() []tasks.Task
	Upsert(task tasks.Task) error
}

type UsernameResolver interface {
	ResolveUsername(ctx context.Context, username string) (tasks.Target, error)
}

// Reactor updates the 👀/👍/😢 reaction on the originating chat message.
// Optional and best-effort: a nil reactor disables reaction feedback.
type Reactor interface {
	SendReaction(ctx context.Context, chat tasks.Target, msgID int, emoji string) error
}

// OpenListLinkResolver resolves the OpenList browser web entry and signed /d/
// direct URL for a file uploaded out-of-band (for example by HLSDL rclone move).
type OpenListLinkResolver interface {
	ResolvePlaybackLinks(ctx context.Context, remoteDest, filename string) (webURL, directURL string, err error)
}

const (
	// archiveOpenListTargetID is the dedicated OpenList destination created for
	// /get gd and /get gd-only. It is deliberately separate from the existing
	// openlist-tgdrive target so the 32 Showroom rules keep their own route.
	archiveOpenListTargetID  = "openlist-gdrive"
	archiveOpenListRemoteDir = "Archive"
)

var lastTaskIDNano atomic.Int64

// nextTaskIDNano returns a strictly increasing Unix-nanosecond task ID so
// consecutive tasks created within the same clock tick (common on Windows)
// cannot collide in the ledger.
func nextTaskIDNano() int64 {
	now := time.Now().UnixNano()
	for {
		prev := lastTaskIDNano.Load()
		next := now
		if next <= prev {
			next = prev + 1
		}
		if lastTaskIDNano.CompareAndSwap(prev, next) {
			return next
		}
	}
}

type Handler struct {
	cfg           config.Config
	queue         *queue.Queue
	auth          *security.Service
	whitelist     WhitelistWriter
	recent        RecentLister
	ledger        *tasks.Ledger
	runtimeCfg    *state.RuntimeConfigStore
	resolver      UsernameResolver
	planner       tasks.Planner
	submitter     taskqueue.Submitter
	reactor       Reactor
	notifier      Notifier
	openListLinks OpenListLinkResolver
	lifecycleCtx  context.Context
	hlsdlOnce     sync.Once
	hlsdl         *hlsdlManager
}

// SetPlanner installs an optional route planner before Telegram tasks enter
// the ledger. Existing callers retain legacy one-target behavior when unset.
func (h *Handler) SetPlanner(planner tasks.Planner) {
	h.planner = planner
}

func (h *Handler) SetSubmitter(submitter taskqueue.Submitter) {
	h.submitter = submitter
}

func (h *Handler) SetNotifier(notifier Notifier) {
	h.notifier = notifier
}

func (h *Handler) SetLifecycleContext(ctx context.Context) {
	h.lifecycleCtx = ctx
}

// SetReactor installs the best-effort message-reaction transport.
func (h *Handler) SetReactor(reactor Reactor) {
	h.reactor = reactor
}

// SetOpenListLinkResolver installs the shared OpenList target/credential
// resolver so HLSDL reuses existing OpenList targets for signed /d/ links.
func (h *Handler) SetOpenListLinkResolver(resolver OpenListLinkResolver) {
	h.openListLinks = resolver
}

// react applies a reaction to the originating message; any failure is logged and
// ignored so it can never block task submission.
func (h *Handler) react(ctx context.Context, chat tasks.Target, msgID int, emoji string) {
	if h.reactor == nil || msgID == 0 || chat.Empty() {
		return
	}
	if err := h.reactor.SendReaction(ctx, chat, msgID, emoji); err != nil {
		log.Printf("[reaction] %s on message %d skipped (ignored): %v", emoji, msgID, err)
	}
}

func NewHandler(cfg config.Config, q *queue.Queue, authz *security.Service, whitelist WhitelistWriter, recent RecentLister, ledger *tasks.Ledger, runtimeCfg *state.RuntimeConfigStore, resolver UsernameResolver) *Handler {
	return &Handler{
		cfg:        cfg,
		queue:      q,
		auth:       authz,
		whitelist:  whitelist,
		recent:     recent,
		ledger:     ledger,
		runtimeCfg: runtimeCfg,
		resolver:   resolver,
	}
}

func (h *Handler) HandleMessage(ctx context.Context, msg IncomingMessage) (string, error) {
	text := strings.TrimSpace(msg.Text)
	if text == "" {
		return "", nil
	}
	if strings.HasPrefix(text, "/") {
		return h.handleCommand(ctx, msg, text)
	}
	if !h.auth.IsAllowed(msg.From.ID) {
		return fmt.Sprintf("你没有权限使用这个机器人\n你的 user_id: %d", msg.From.ID), nil
	}
	if isHLSDLPastedPayload(text) {
		return h.handleHLSDLPayload(ctx, msg.Chat, msg.From.ID, text)
	}
	return h.enqueueGet(ctx, msg.Chat, msg.From.ID, text, msg.ID)
}

func (h *Handler) handleCommand(ctx context.Context, msg IncomingMessage, text string) (string, error) {
	_ = ctx
	parts := strings.Fields(text)
	cmd := strings.ToLower(strings.Split(parts[0], "@")[0])
	args := parts[1:]

	switch cmd {
	case "/start", "/help":
		return "/get <url>（Instagram 帖子/Reel/Story/Highlight 默认走第三方免 Cookie 解析）\n/get gd <url>（Telegram + 归档到 openlist-gdrive）\n/get gd-only <url>（仅归档，完成后回传链接卡片）\n/tag <site> <tag> [count]\n/hlsdl status | cancel [id] | dest [remote:path]\n/allow @username | reply\n/deny @username | reply\n/list\n/config\n/recent", nil
	case "/hlsdl":
		if !h.auth.IsAllowed(msg.From.ID) {
			return fmt.Sprintf("你没有权限使用这个命令\n你的 user_id: %d", msg.From.ID), nil
		}
		return h.handleHLSDLCommand(args)
	case "/get":
		if !h.auth.IsAllowed(msg.From.ID) {
			return fmt.Sprintf("你没有权限使用这个命令\n你的 user_id: %d", msg.From.ID), nil
		}
		if len(args) > 0 && (strings.EqualFold(args[0], "gd") || strings.EqualFold(args[0], "gd-only")) {
			if len(args) != 2 {
				return "用法: /get gd <url>（Telegram + 归档）或 /get gd-only <url>（仅归档）", nil
			}
			return h.enqueueGetWithArchive(ctx, msg.Chat, msg.From.ID, args[1], strings.EqualFold(args[0], "gd-only"))
		}
		if len(args) > 0 && strings.EqualFold(args[0], "public") {
			if len(args) != 2 || instagram.ThirdPartyDownloadURL(args[1]) == "" {
				return "用法: /get <Instagram 帖子/Reel/Story/Highlight 链接>（已默认走第三方解析）", nil
			}
			return h.enqueueGetWithMode(ctx, msg.Chat, msg.From.ID, instagram.ThirdPartyDownloadURL(args[1]), true, msg.ID)
		}
		if len(args) == 0 {
			return "用法: /get <url>", nil
		}
		return h.enqueueGet(ctx, msg.Chat, msg.From.ID, strings.Join(args, " "), msg.ID)
	case "/tag":
		if !h.auth.IsAllowed(msg.From.ID) {
			return fmt.Sprintf("你没有权限使用这个命令\n你的 user_id: %d", msg.From.ID), nil
		}
		return h.enqueueTag(ctx, msg.Chat, msg.From.ID, args)
	case "/allow":
		if !h.auth.IsAdmin(msg.From.ID) {
			return fmt.Sprintf("只有管理员可以加白名单\n你的 user_id: %d", msg.From.ID), nil
		}
		return h.allowUser(ctx, args, msg.Reply)
	case "/deny":
		if !h.auth.IsAdmin(msg.From.ID) {
			return fmt.Sprintf("只有管理员可以移除白名单\n你的 user_id: %d", msg.From.ID), nil
		}
		return h.denyUser(ctx, args, msg.Reply)
	case "/list":
		if !h.auth.IsAdmin(msg.From.ID) {
			return fmt.Sprintf("只有管理员可以查看白名单\n你的 user_id: %d", msg.From.ID), nil
		}
		return h.listUsers(), nil
	case "/config":
		if !h.auth.IsAdmin(msg.From.ID) {
			return fmt.Sprintf("只有管理员可以查看配置\n你的 user_id: %d", msg.From.ID), nil
		}
		return h.showConfig(), nil
	case "/recent":
		if !h.auth.IsAdmin(msg.From.ID) {
			return fmt.Sprintf("只有管理员可以查看最近任务\n你的 user_id: %d", msg.From.ID), nil
		}
		return h.showRecent(), nil
	default:
		return "未知命令", nil
	}
}

func (h *Handler) enqueueGet(ctx context.Context, chat tasks.Target, userID int64, rawURL string, msgID ...int) (string, error) {
	id := 0
	if len(msgID) > 0 {
		id = msgID[0]
	}
	return h.enqueueGetWithMode(ctx, chat, userID, rawURL, false, id)
}

func (h *Handler) enqueueGetWithMode(ctx context.Context, chat tasks.Target, userID int64, rawURL string, publicInstagram bool, msgID int) (string, error) {
	normalizedURL, err := site.NormalizeMediaURL(rawURL)
	if err != nil {
		return "仅支持 http/https 链接，请检查 URL", nil
	}
	// Acknowledge the manual link message immediately; the worker later updates
	// this same reaction to 👍 on success or 😢 on failure.
	h.react(ctx, chat, msgID, "👀")
	if canonicalIG := instagram.ThirdPartyDownloadURL(normalizedURL); canonicalIG != "" {
		normalizedURL = canonicalIG
		publicInstagram = true
	}
	task := tasks.Task{
		ID:                      strconv.FormatInt(nextTaskIDNano(), 10),
		Kind:                    tasks.KindGet,
		TelegramPublicInstagram: publicInstagram,
		ChatID:                  chat.ID,
		Target:                  chat,
		UserID:                  userID,
		URL:                     normalizedURL,
		Status:                  tasks.StatusPending,
		CreatedAt:               time.Now().UTC(),
		UpdatedAt:               time.Now().UTC(),
	}
	planned, err := h.planTask(task)
	if err != nil {
		return "", err
	}
	task = planned
	task.OriginReactionTarget = chat
	task.OriginReactionMsgID = msgID
	return h.submitGetTask(ctx, task)
}

// submitGetTask persists a frozen task through the same dedupe/ledger/queue
// path for both plain /get and the explicit archive modes.
func (h *Handler) submitGetTask(ctx context.Context, task tasks.Task) (string, error) {
	if h.submitter != nil {
		existingRecord, existing, err := h.submitter.Submit(ctx, tasks.RecordForTask(task, "telegram", true))
		if err != nil {
			return "", err
		}
		if existing {
			return existingTaskMessage(existingRecord, "任务", ""), nil
		}
		if err := h.recent.Upsert(task); err != nil {
			log.Printf("enqueueGet: recent store upsert failed (non-fatal): %v", err)
		}
		return initialTaskStatusMessage(task, "入队"), nil
	}
	if h.ledger != nil {
		existingRecord, existing, err := h.ledger.CreateOrGet(tasks.RecordForTask(task, "telegram", true))
		if err != nil {
			return "", err
		}
		if existing {
			return existingTaskMessage(existingRecord, "任务", ""), nil
		}
	}
	if err := h.recent.Upsert(task); err != nil {
		log.Printf("enqueueGet: recent store upsert failed (non-fatal): %v", err)
	}
	if h.queue == nil {
		return "", errors.New("task queue is not configured")
	}
	if err := h.queue.Push(task); err != nil {
		h.markLedgerFailed(task.ID, "Queue error: "+err.Error())
		return "", err
	}
	return initialTaskStatusMessage(task, "入队"), nil
}

// enqueueGetWithArchive builds an explicit delivery plan for /get gd and
// /get gd-only. The plan deliberately bypasses ops.Manager.Plan so Showroom
// route rules cannot redirect these manual archive tasks. Both modes upload
// the full media to the dedicated openlist-gdrive target; only /get gd also
// sends the media to the requesting Telegram chat.
func (h *Handler) enqueueGetWithArchive(ctx context.Context, chat tasks.Target, userID int64, rawURL string, onlyArchive bool) (string, error) {
	normalizedURL, err := site.NormalizeMediaURL(rawURL)
	if err != nil {
		return "仅支持 http/https 链接，请检查 URL", nil
	}
	if canonicalIG := instagram.ThirdPartyDownloadURL(normalizedURL); canonicalIG != "" {
		normalizedURL = canonicalIG
	}
	task := tasks.Task{
		ID:                      strconv.FormatInt(nextTaskIDNano(), 10),
		Kind:                    tasks.KindGet,
		TelegramPublicInstagram: true,
		ChatID:                  chat.ID,
		Target:                  chat,
		UserID:                  userID,
		URL:                     normalizedURL,
		Status:                  tasks.StatusPending,
		CreatedAt:               time.Now().UTC(),
		UpdatedAt:               time.Now().UTC(),
	}
	deliveries := make([]tasks.Delivery, 0, 2)
	if !onlyArchive {
		deliveries = append(deliveries, tasks.Delivery{
			Target:   chat,
			Platform: tasks.PlatformTelegram,
			Required: true,
			Status:   tasks.DeliveryPending,
		})
	}
	deliveries = append(deliveries, tasks.Delivery{
		TargetID:      "openlist:" + archiveOpenListTargetID,
		DisplayName:   archiveOpenListTargetID,
		Platform:      tasks.PlatformOpenList,
		AccountID:     archiveOpenListTargetID,
		Required:      true,
		Status:        tasks.DeliveryPending,
		RemoteDir:     archiveOpenListRemoteDir,
		ArchiveNotify: true,
	})
	task.Deliveries = deliveries
	return h.submitGetTask(ctx, task.FreezeDeliveries())
}

func (h *Handler) enqueueTag(ctx context.Context, chat tasks.Target, userID int64, args []string) (string, error) {
	if len(args) < 2 {
		return "用法: /tag <site> <tag> [count]", nil
	}
	count := h.runtimeCfg.Get().DefaultTagCount
	if len(args) >= 3 {
		if parsed, err := strconv.Atoi(args[len(args)-1]); err == nil && parsed > 0 {
			count = parsed
			args = args[:len(args)-1]
		}
	}
	if count > h.runtimeCfg.Get().MaxTagCount {
		count = h.runtimeCfg.Get().MaxTagCount
	}
	task := tasks.Task{
		ID:        strconv.FormatInt(nextTaskIDNano(), 10),
		Kind:      tasks.KindTag,
		ChatID:    chat.ID,
		Target:    chat,
		UserID:    userID,
		Site:      args[0],
		Tag:       strings.Join(args[1:], " "),
		Count:     count,
		Status:    tasks.StatusPending,
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}
	planned, err := h.planTask(task)
	if err != nil {
		return "", err
	}
	task = planned
	if h.submitter != nil {
		existingRecord, existing, err := h.submitter.Submit(ctx, tasks.RecordForTask(task, "telegram", true))
		if err != nil {
			return "", err
		}
		if existing {
			return existingTaskMessage(existingRecord, "tag 任务", fmt.Sprintf("（上限 %d）", count)), nil
		}
		if err := h.recent.Upsert(task); err != nil {
			log.Printf("enqueueTag: recent store upsert failed (non-fatal): %v", err)
		}
		return initialTaskStatusMessage(task, fmt.Sprintf("tag 任务入队（上限 %d）", count)), nil
	}
	if h.ledger != nil {
		existingRecord, existing, err := h.ledger.CreateOrGet(tasks.RecordForTask(task, "telegram", true))
		if err != nil {
			return "", err
		}
		if existing {
			return existingTaskMessage(existingRecord, "tag 任务", fmt.Sprintf("（上限 %d）", count)), nil
		}
	}
	if err := h.recent.Upsert(task); err != nil {
		log.Printf("enqueueTag: recent store upsert failed (non-fatal): %v", err)
	}
	if h.queue == nil {
		return "", errors.New("task queue is not configured")
	}
	if err := h.queue.Push(task); err != nil {
		h.markLedgerFailed(task.ID, "Queue error: "+err.Error())
		return "", err
	}
	return initialTaskStatusMessage(task, fmt.Sprintf("tag 任务入队（上限 %d）", count)), nil
}

func initialTaskStatusMessage(task tasks.Task, action string) string {
	source := task.RoutingSource()
	character := strings.TrimSpace(source.Account)
	if character == "" {
		if task.UserID != 0 || strings.Contains(strings.ToLower(task.ProducerID), "telegram") {
			character = "tgbot"
		} else {
			character = "未知来源"
		}
	}
	return notifyfmt.TaskStage(character, source.Site, action, task.ID, time.Now())
}

func existingTaskMessage(record tasks.Record, label, suffix string) string {
	if record.UncertainDeliveryCount() > 0 {
		return fmt.Sprintf("⚠️ %s投递结果待确认，未重复入队%s", label, suffix)
	}
	if record.Status == tasks.StatusUploading || hasUploadingDelivery(record) {
		return fmt.Sprintf("📤 %s正在上传中，未重复入队%s", label, suffix)
	}
	failedCount := record.FailedDeliveryCount()
	pendingCount := record.PendingDeliveryCount()
	successCount := record.SuccessfulDeliveryCount()

	switch record.Status {
	case tasks.StatusDownloading:
		if hasReadyDownloadArtifacts(record) && pendingCount > 0 {
			return fmt.Sprintf("📦 %s已下载完成，等待上传，未重复入队%s", label, suffix)
		}
		return fmt.Sprintf("⬇️ %s正在下载中，未重复入队%s", label, suffix)
	case tasks.StatusPending:
		if hasReadyDownloadArtifacts(record) && pendingCount > 0 {
			return fmt.Sprintf("📦 %s已下载完成，等待上传，未重复入队%s", label, suffix)
		}
		return fmt.Sprintf("⏳ %s正在排队中，未重复入队%s", label, suffix)
	case tasks.StatusFailed:
		if successCount > 0 {
			return fmt.Sprintf("⚠️ %s部分目标已成功、部分失败，未重复入队%s", label, suffix)
		}
		return fmt.Sprintf("❌ %s已失败，未重复入队%s", label, suffix)
	case tasks.StatusCanceled:
		if successCount > 0 {
			return fmt.Sprintf("⚠️ %s已取消（部分目标已成功），未重复入队%s", label, suffix)
		}
		return fmt.Sprintf("🚫 %s已取消，未重复入队%s", label, suffix)
	case tasks.StatusDone, tasks.StatusCleanupPending, tasks.StatusCleaned:
		if failedCount > 0 {
			if successCount > 0 {
				return fmt.Sprintf("⚠️ %s部分目标已成功、部分失败，未重复入队%s", label, suffix)
			}
			return fmt.Sprintf("❌ %s已失败，未重复入队%s", label, suffix)
		}
		if pendingCount > 0 {
			if hasReadyDownloadArtifacts(record) {
				return fmt.Sprintf("📦 %s已下载完成，等待上传，未重复入队%s", label, suffix)
			}
			return fmt.Sprintf("⏳ %s还有待投递目标，未重复入队%s", label, suffix)
		}
		return fmt.Sprintf("✅ %s已完成，未重复入队%s", label, suffix)
	default:
		return fmt.Sprintf("ℹ️ %s已存在，未重复入队%s", label, suffix)
	}
}

func hasUploadingDelivery(record tasks.Record) bool {
	for _, delivery := range record.Deliveries {
		if delivery.Status == tasks.DeliveryUploading {
			return true
		}
	}
	return false
}

func hasReadyDownloadArtifacts(record tasks.Record) bool {
	if len(record.Artifacts) == 0 {
		return false
	}
	for _, artifact := range record.Artifacts {
		if artifact.State != tasks.ArtifactReady && artifact.State != tasks.ArtifactRetained {
			return false
		}
	}
	return true
}

func (h *Handler) planTask(task tasks.Task) (tasks.Task, error) {
	if h.planner == nil {
		return task.FreezeDeliveries(), nil
	}
	return h.planner.Plan(task)
}

func (h *Handler) markLedgerFailed(id, message string) {
	if h.ledger == nil {
		return
	}
	if _, err := h.ledger.Update(id, func(record *tasks.Record) {
		record.Status = tasks.StatusFailed
		record.Error = message
	}); err != nil {
		log.Printf("update task ledger %s failed: %v", id, err)
	}
}

func (h *Handler) allowUser(ctx context.Context, args []string, reply *tasks.Target) (string, error) {
	target, err := h.parseTarget(ctx, args, reply)
	if err != nil {
		return "", err
	}
	if target.ID == 0 {
		return "", errors.New("当前还无法仅凭 @username 直接加白。请回复对方消息执行 /allow，或提供 user_id")
	}
	if err := h.whitelist.Upsert(state.WhitelistEntry{
		UserID:   target.ID,
		Username: target.Username,
	}); err != nil {
		return "", err
	}
	return "已加入白名单: " + describeUser(target), nil
}

func (h *Handler) denyUser(ctx context.Context, args []string, reply *tasks.Target) (string, error) {
	target, err := h.parseTarget(ctx, args, reply)
	if err != nil {
		return "", err
	}
	if target.ID == 0 {
		return "", errors.New("当前还无法仅凭 @username 直接移除。请回复对方消息执行 /deny，或提供 user_id")
	}
	if err := h.whitelist.Remove(target.ID); err != nil {
		if errors.Is(err, state.ErrLastAdmin) {
			return "不能移除最后一个管理员", nil
		}
		return "", err
	}
	return "已移除白名单: " + describeUser(target), nil
}

func (h *Handler) listUsers() string {
	var lines []string
	for _, entry := range h.whitelist.List() {
		role := "user"
		if entry.IsAdmin {
			role = "admin"
		}
		name := fmt.Sprintf("%d", entry.UserID)
		if entry.Username != "" {
			name = fmt.Sprintf("@%s (%d)", entry.Username, entry.UserID)
		}
		lines = append(lines, fmt.Sprintf("%s [%s]", name, role))
	}
	if len(lines) == 0 {
		return "白名单为空"
	}
	return strings.Join(lines, "\n")
}

func (h *Handler) showConfig() string {
	cfg := h.runtimeCfg.Get()
	archiveState := "off"
	if h.cfg.ArchiveEnabled() {
		archiveState = "on"
	}
	return fmt.Sprintf("engine=auto\nquality=best\nconcurrency=1\narchive=%s\nmax_tag_count=%d\ndefault_tag_count=%d\nprotect_content=%t", archiveState, cfg.MaxTagCount, cfg.DefaultTagCount, cfg.ProtectContent)
}

func (h *Handler) showRecent() string {
	items := h.recent.List()
	if len(items) == 0 {
		return "最近没有任务"
	}
	if len(items) > 10 {
		items = items[:10]
	}

	lines := make([]string, 0, len(items))
	for _, item := range items {
		target := item.URL
		if item.Kind == tasks.KindTag {
			target = fmt.Sprintf("%s %s x%d", item.Site, item.Tag, item.Count)
		}
		lines = append(lines, fmt.Sprintf("%s | %s | %s", item.Status, item.Kind, target))
	}
	return strings.Join(lines, "\n")
}

func (h *Handler) parseTarget(ctx context.Context, args []string, reply *tasks.Target) (tasks.Target, error) {
	if len(args) == 0 {
		if reply != nil && reply.ID != 0 {
			return *reply, nil
		}
		return tasks.Target{}, errors.New("用法: 回复对方消息后 /allow 或 /deny，或使用 /allow @username /allow <user_id>")
	}

	raw := strings.TrimSpace(args[0])
	if strings.HasPrefix(raw, "@") {
		username := strings.TrimPrefix(raw, "@")
		if username == "" {
			return tasks.Target{}, errors.New("用户名不能为空")
		}
		if reply != nil && strings.EqualFold(reply.Username, username) && reply.ID != 0 {
			return *reply, nil
		}
		for _, entry := range h.whitelist.List() {
			if strings.EqualFold(entry.Username, username) {
				return tasks.Target{Kind: tasks.PeerUser, ID: entry.UserID, Username: entry.Username}, nil
			}
		}
		if h.resolver != nil {
			return h.resolver.ResolveUsername(ctx, username)
		}
		return tasks.Target{Kind: tasks.PeerUser, Username: username}, nil
	}

	userID, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return tasks.Target{}, errors.New("仅支持 @username、数字 user_id，或回复消息方式")
	}
	return tasks.Target{Kind: tasks.PeerUser, ID: userID}, nil
}

func describeUser(user tasks.Target) string {
	switch {
	case user.Username != "" && user.ID != 0:
		return fmt.Sprintf("@%s (%d)", user.Username, user.ID)
	case user.Username != "":
		return "@" + user.Username
	default:
		return fmt.Sprintf("%d", user.ID)
	}
}

func (h *Handler) SetResolver(resolver UsernameResolver) {
	h.resolver = resolver
}
