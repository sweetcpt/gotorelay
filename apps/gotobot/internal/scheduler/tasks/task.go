package tasks

import (
	"fmt"
	"net/url"
	"strings"
	"time"
)

type Kind string

const (
	KindGet       Kind = "get"
	KindTag       Kind = "tag"
	KindForward   Kind = "forward" // 从外部系统（idol-monitor等）接收的本地文件转发任务
	KindRecording Kind = "recording"
)

type Status string

const (
	StatusPending     Status = "pending"
	StatusDownloading Status = "downloading"
	// StatusRunning remains a source-compatible alias for old callers.
	StatusRunning        Status = StatusDownloading
	StatusUploading      Status = "uploading"
	StatusDone           Status = "done"
	StatusFailed         Status = "failed"
	StatusCleanupPending Status = "cleanup_pending"
	StatusCleaned        Status = "cleaned"
	// StatusCanceled is an explicit operator decision. It is terminal, so the
	// dispatcher never revives it, and it is not a delivery outcome: no target
	// may be marked delivered or failed on its behalf.
	StatusCanceled Status = "canceled"
)

// RouteSource contains generic source attributes that route rules can match.
// Empty fields are wildcards in a route rule. It deliberately does not encode
// a source site's role, so a site can be both an input and an output context.
type RouteSource struct {
	Site      string `json:"site,omitempty"`
	Account   string `json:"account,omitempty"`
	ContentID string `json:"content_id,omitempty"`
}

func (s RouteSource) Normalized() RouteSource {
	s.Site = normalizeRouteValue(s.Site)
	s.Account = normalizeRouteValue(s.Account)
	s.ContentID = normalizeRouteValue(s.ContentID)
	return s
}

// DeliveryStatus is the independent state of one frozen Telegram target.
type DeliveryStatus string

const (
	DeliveryPending      DeliveryStatus = "pending"
	DeliveryUploading    DeliveryStatus = "uploading"
	DeliveryDone         DeliveryStatus = "done"
	DeliveryFailed       DeliveryStatus = "failed"
	DeliveryUnselected   DeliveryStatus = "unselected"
	DeliveryUnconfigured DeliveryStatus = "unconfigured"
	DeliveryWaiting      DeliveryStatus = "waiting"
	DeliverySuccess      DeliveryStatus = "success"
	DeliveryUncertain    DeliveryStatus = "uncertain"
	DeliverySkipped      DeliveryStatus = "skipped"
)

// DeliveryAbandon is the durable audit record of an explicit operator decision
// to give up on one delivery target. Its presence is what distinguishes a
// manual, auditable release of a delivery dependency from any other reason a
// delivery may end up "skipped" (cancellation, retention expiry): only a
// persisted abandon may stand in for a success when the janitor decides
// whether media can be reclaimed. It never claims the delivery happened.
type DeliveryAbandon struct {
	At     time.Time `json:"at"`
	By     string    `json:"by,omitempty"`
	Reason string    `json:"reason,omitempty"`
}

// OpenListFileLink carries one archived file's public links for the Telegram
// completion card. DirectURL is the signed /d/ deep link that 302-redirects
// to the Worker without traversing the VPS.
type OpenListFileLink struct {
	RemotePath string `json:"remote_path"`
	DirectURL  string `json:"direct_url"`
}

// Delivery is a target snapshot captured when a task is accepted. Later route
// edits must never mutate this snapshot.
type Delivery struct {
	ManualDecision        string             `json:"manual_decision,omitempty"`
	TargetID              string             `json:"target_id,omitempty"`
	DisplayName           string             `json:"display_name,omitempty"`
	Target                Target             `json:"target"`
	Platform              Platform           `json:"platform,omitempty"`
	AccountID             string             `json:"account_id,omitempty"`
	Required              bool               `json:"required"`
	Status                DeliveryStatus     `json:"status"`
	DependsOn             []string           `json:"depends_on,omitempty"`
	Error                 string             `json:"error,omitempty"`
	Attempts              int                `json:"attempts,omitempty"`
	ExternalID            string             `json:"external_id,omitempty"`
	ExternalURL           string             `json:"external_url,omitempty"`
	RemotePaths           []string           `json:"remote_paths,omitempty"`
	RemoteState           string             `json:"remote_state,omitempty"`
	OpenListWebURL        string             `json:"openlist_web_url,omitempty"`
	OpenListFiles         []OpenListFileLink `json:"openlist_files,omitempty"`
	ArchiveNotify         bool               `json:"archive_notify,omitempty"`
	ArchiveNotified       bool               `json:"archive_notified,omitempty"`
	ReceiptVerifiedAt     time.Time          `json:"receipt_verified_at,omitempty"`
	Partition             int                `json:"partition,omitempty"`
	Copyright             int                `json:"copyright,omitempty"`
	BilibiliDTime         int                `json:"bilibili_dtime,omitempty"`
	BilibiliLine          string             `json:"bilibili_line,omitempty"`
	BilibiliSubmit        string             `json:"bilibili_submit,omitempty"`
	BilibiliDynamic       string             `json:"bilibili_dynamic,omitempty"`
	BilibiliNoReprint     bool               `json:"bilibili_no_reprint,omitempty"`
	TitleTemplate         string             `json:"title_template,omitempty"`
	Description           string             `json:"description,omitempty"`
	Tags                  []string           `json:"tags,omitempty"`
	SourceURL             string             `json:"source_url,omitempty"`
	SourceDisplayName     string             `json:"source_display_name,omitempty"`
	RemoteDir             string             `json:"remote_dir,omitempty"`
	SeasonID              string             `json:"season_id,omitempty"`
	CollectionStatus      string             `json:"collection_status,omitempty"`
	CollectionError       string             `json:"collection_error,omitempty"`
	CollectionAttempts    int                `json:"collection_attempts,omitempty"`
	CollectionNextRetryAt time.Time          `json:"collection_next_retry_at,omitempty"`
	LeaseID               string             `json:"lease_id,omitempty"`
	LeaseUntil            time.Time          `json:"lease_until,omitempty"`
	UpdatedAt             time.Time          `json:"updated_at,omitempty"`
	// Abandon is set only by an explicit operator action. A bare "skipped"
	// status never proves the dependency was intentionally released, so
	// release and cleanup gates require this record before treating a
	// skipped target as settled.
	Abandon *DeliveryAbandon `json:"abandon,omitempty"`
}

// Planner freezes routing choices before a task reaches its durable ledger.
// It is kept in tasks so HTTP and Telegram ingress can depend on the same
// minimal interface without importing the operations package.
type Planner interface {
	Plan(Task) (Task, error)
}

type Task struct {
	MCPScoped bool   `json:"mcp_scoped,omitempty"`
	ID        string `json:"id"`
	Kind      Kind   `json:"kind"`
	ChatID    int64  `json:"chat_id"`
	Target    Target `json:"target"`
	UserID    int64  `json:"user_id"`
	URL       string `json:"url,omitempty"`
	Site      string `json:"site,omitempty"`
	Tag       string `json:"tag,omitempty"`
	Count     int    `json:"count,omitempty"`
	// TagNextIndex is the durable per-item cursor for KindTag tasks: the
	// 1-based index of the first item whose delivery has not completed yet.
	// A /tag request is one Task covering Count items, so without a persisted
	// cursor a retry restarts at item 1 and re-sends items that already
	// reached every target. It is monotonically advanced by the worker and is
	// never settable from an external payload.
	TagNextIndex            int         `json:"tag_next_index,omitempty"`
	MediaPaths              []string    `json:"media_paths,omitempty"`               // KindForward 专用：已下载的本地文件路径
	Text                    string      `json:"text,omitempty"`                      // KindForward 专用：附带文本消息
	Source                  RouteSource `json:"source,omitempty"`                    // 通用来源站点、账号和内容 ID（路由规则使用）
	TelegramPublicInstagram bool        `json:"telegram_public_instagram,omitempty"` // Set only by the authenticated Telegram /get public handler.
	// OriginReactionTarget/ID let the worker update the 👀 receipt on the exact
	// manual Telegram message that submitted this task (👍 on success, 😢 on
	// failure). They are cosmetic and never block delivery. Empty/zero means the
	// task was not submitted from a manual chat message.
	OriginReactionTarget Target          `json:"origin_reaction_target,omitempty"`
	OriginReactionMsgID  int             `json:"origin_reaction_msg_id,omitempty"`
	ProducerID           string          `json:"producer_id,omitempty"`      // 提交任务的外部生产者标识
	ExternalKey          string          `json:"external_key,omitempty"`     // 生产者侧稳定幂等键
	PayloadClass         PayloadClass    `json:"payload_class,omitempty"`    // url/text/media，参与幂等隔离
	SourceOwnership      SourceOwnership `json:"source_ownership,omitempty"` // tgbot/external，决定源文件处置语义
	Deliveries           []Delivery      `json:"deliveries,omitempty"`       // 入队时冻结的交付目标快照
	Status               Status          `json:"status"`
	Error                string          `json:"error,omitempty"`
	Warning              string          `json:"warning,omitempty"`
	RetryCount           int             `json:"retry_count,omitempty"` // 已重试次数
	CreatedAt            time.Time       `json:"created_at"`
	UpdatedAt            time.Time       `json:"updated_at"`
}

// RoutingSource returns explicit source metadata when supplied, then fills a
// generic site value from legacy get/tag fields. This preserves old producer
// payloads while giving new producers a site-agnostic routing contract.
func (t Task) RoutingSource() RouteSource {
	source := t.Source.Normalized()
	if source.Site != "" {
		return source
	}
	if t.Kind == KindTag {
		source.Site = normalizeRouteValue(t.Site)
		return source
	}
	if raw := strings.TrimSpace(t.URL); raw != "" {
		if parsed, err := url.Parse(raw); err == nil {
			source.Site = normalizeRouteValue(strings.TrimPrefix(parsed.Hostname(), "www."))
		}
	}
	return source
}

// TagStartIndex returns the first /tag item that still needs processing. A
// zero cursor means the task never advanced past its first item.
//
// A legacy record written before the cursor existed also reads as zero. That
// is deliberate: starting at item 1 without clearing delivery state can only
// re-download an already-delivered item, never re-send it, so an in-flight
// record from the old format degrades safely and self-heals on the next pass.
func (t Task) TagStartIndex() int {
	if t.TagNextIndex < 1 {
		return 1
	}
	return t.TagNextIndex
}

// FreezeDeliveries creates one required legacy delivery if no route has
// supplied a snapshot. Existing snapshots are copied so callers can safely
// persist or mutate their own task instance.
func (t Task) FreezeDeliveries() Task {
	if len(t.Deliveries) == 0 && !t.Target.Empty() {
		t.Deliveries = []Delivery{{
			TargetID:    "legacy:" + t.Target.Key(),
			DisplayName: displayNameForTarget(t.Target),
			Target:      t.Target,
			Platform:    PlatformTelegram,
			Required:    true,
		}}
	}
	t.Deliveries = cloneDeliveries(t.Deliveries)
	for i := range t.Deliveries {
		delivery := &t.Deliveries[i]
		if delivery.TargetID == "" {
			delivery.TargetID = "legacy:" + delivery.Target.Key()
		}
		if delivery.DisplayName == "" {
			delivery.DisplayName = displayNameForTarget(delivery.Target)
		}
		normalizeDeliveryEvidence(delivery, t.Status)
		if delivery.Platform == "" && !delivery.Target.Empty() {
			delivery.Platform = PlatformTelegram
		}
	}
	return t
}

// DeliveryOutcome derives the visible task status from the individual
// deliveries. Optional failures are warnings; required failures fail the task.
// An uncertain outcome is never reported as pending or done: it fails the
// task visibly and demands human confirmation, because the platform may or
// may not hold the media.
func DeliveryOutcome(deliveries []Delivery) (Status, string) {
	var warnings []string
	uncertain := false
	for _, delivery := range deliveries {
		if delivery.Status == DeliveryUncertain {
			uncertain = true
			label := strings.TrimSpace(delivery.DisplayName)
			if label == "" {
				label = delivery.ID()
			}
			warnings = append(warnings, fmt.Sprintf("目标 %s 交付结果不确定，需要人工确认", label))
		}
	}
	for _, delivery := range deliveries {
		if delivery.Status == DeliveryFailed {
			label := strings.TrimSpace(delivery.DisplayName)
			if label == "" {
				label = delivery.TargetID
			}
			message := strings.TrimSpace(delivery.Error)
			if message == "" {
				message = "投递失败"
			}
			if delivery.Required {
				return StatusFailed, fmt.Sprintf("必达目标 %s 投递失败: %s", label, message)
			}
			warnings = append(warnings, fmt.Sprintf("可选目标 %s 投递失败: %s", label, message))
		}
	}
	// Uncertainty always fails the task visibly, even when only an optional
	// target is affected: the remote may already hold the media.
	if uncertain {
		return StatusFailed, strings.Join(warnings, "; ")
	}
	for _, delivery := range deliveries {
		if delivery.Required && !deliveryComplete(delivery.Status) {
			if delivery.Status == DeliveryUploading {
				return StatusUploading, strings.Join(warnings, "; ")
			}
			return StatusPending, strings.Join(warnings, "; ")
		}
	}
	return StatusDone, strings.Join(warnings, "; ")
}

// normalizeDeliveryEvidence never turns a task-level completion flag into a
// target receipt. Old normalization also persisted synthetic Done deliveries:
// without an observed attempt/time or a platform receipt, those remain unknown.
func normalizeDeliveryEvidence(delivery *Delivery, fallback Status) {
	if delivery.Status == "" {
		delivery.Status = deliveryStatusForTask(fallback)
		if delivery.Status == DeliveryUncertain && delivery.Error == "" {
			delivery.Error = "task completion has no persisted target receipt; reconciliation required"
		}
	}
	if delivery.Status != DeliveryDone && delivery.Status != DeliverySuccess {
		return
	}
	hasReceipt := strings.TrimSpace(delivery.ExternalID) != "" || strings.TrimSpace(delivery.ExternalURL) != ""
	hasAttempt := delivery.Attempts > 0 && !delivery.UpdatedAt.IsZero()
	if strings.TrimSpace(delivery.Error) == "" && (hasReceipt || hasAttempt || delivery.ManualDecision == "sent") {
		return
	}
	delivery.Status = DeliveryUncertain
	if delivery.Error == "" {
		delivery.Error = "delivery completion lacks persisted receipt evidence; reconciliation required"
	}
}

// deliveryStatusForTask is a compatibility fallback, not a completion writer.
// Actual upload success persists its own per-target status and receipt metadata.
func deliveryStatusForTask(status Status) DeliveryStatus {
	switch status {
	case StatusDone, StatusCleaned:
		return DeliveryUncertain
	case StatusFailed:
		return DeliveryFailed
	case StatusCanceled:
		// A canceled task never delivered anything by itself; skipped keeps the
		// per-target record honest without claiming success or failure.
		return DeliverySkipped
	case StatusUploading:
		return DeliveryUploading
	default:
		return DeliveryPending
	}
}

func displayNameForTarget(target Target) string {
	if value := strings.TrimSpace(target.Title); value != "" {
		return value
	}
	if value := strings.TrimSpace(target.Username); value != "" {
		return "@" + strings.TrimPrefix(value, "@")
	}
	return fmt.Sprintf("%s:%d", target.Kind, target.ID)
}

func normalizeRouteValue(value string) string {
	return strings.ToLower(strings.TrimSpace(value))
}

func cloneDeliveries(deliveries []Delivery) []Delivery {
	cloned := append([]Delivery(nil), deliveries...)
	for i := range cloned {
		cloned[i].DependsOn = append([]string(nil), cloned[i].DependsOn...)
		cloned[i].Tags = append([]string(nil), cloned[i].Tags...)
		cloned[i].RemotePaths = append([]string(nil), cloned[i].RemotePaths...)
		cloned[i].OpenListFiles = append([]OpenListFileLink(nil), cloned[i].OpenListFiles...)
		if cloned[i].Abandon != nil {
			abandon := *cloned[i].Abandon
			cloned[i].Abandon = &abandon
		}
	}
	return cloned
}
