package tasks

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"gotobot/internal/delivery/receipts"
)

// PayloadClass separates different payloads that belong to the same source
// content. A producer may legitimately submit a caption and media for one
// external content ID; they must not deduplicate each other.
type PayloadClass string

const (
	PayloadURL   PayloadClass = "url"
	PayloadText  PayloadClass = "text"
	PayloadMedia PayloadClass = "media"
)

// SourceOwnership identifies who owns the source artifact lifecycle.
type SourceOwnership string

const (
	SourceOwnedByTGBot  SourceOwnership = "tgbot"
	SourceOwnedExternal SourceOwnership = "external"
)

// SourceDisposition is advice returned to an external producer. The control
// plane never deletes producer-owned files itself.
type SourceDisposition string

const (
	DispositionRetain          SourceDisposition = "retain"
	DispositionRetryLater      SourceDisposition = "retry_later"
	DispositionCallerMayDelete SourceDisposition = "caller_may_delete"
	DispositionQuarantine      SourceDisposition = "quarantine"
)

// InferPayloadClass derives the durable payload identity from task content.
func InferPayloadClass(task Task) PayloadClass {
	if strings.TrimSpace(task.URL) != "" {
		return PayloadURL
	}
	if len(task.MediaPaths) > 0 {
		return PayloadMedia
	}
	if strings.TrimSpace(task.Text) != "" {
		return PayloadText
	}
	return ""
}

func normalizeTaskContract(task Task, managedByTGBot bool) Task {
	task.ProducerID = strings.TrimSpace(task.ProducerID)
	task.ExternalKey = strings.TrimSpace(task.ExternalKey)
	if task.PayloadClass == "" {
		task.PayloadClass = InferPayloadClass(task)
	}
	if task.SourceOwnership == "" {
		if managedByTGBot || task.Kind == KindGet {
			task.SourceOwnership = SourceOwnedByTGBot
		} else {
			task.SourceOwnership = SourceOwnedExternal
		}
	}
	return task
}

func normalizeProducerID(value string) string {
	return strings.ToLower(strings.TrimSpace(value))
}

func producerDedupeKey(producerID, externalKey string, payloadClass PayloadClass) string {
	data, _ := json.Marshal([]string{normalizeProducerID(producerID), strings.TrimSpace(externalKey), string(payloadClass)})
	sum := sha256.Sum256(data)
	return "producer:" + hex.EncodeToString(sum[:])
}

// legacyForwardIdentity bridges source-identifiable forwards created before stable
// request IDs existed. Versioned producer contracts keep their separate payload
// classes and namespaces; they must not be conflated with this compatibility key.
func legacyForwardIdentity(task Task) string {
	if task.Kind != KindForward || (strings.TrimSpace(task.ProducerID) != "" && strings.TrimSpace(task.ExternalKey) != "") {
		return ""
	}
	site := strings.ToLower(strings.TrimSpace(task.Source.Site))
	account := strings.ToLower(strings.TrimSpace(task.Source.Account))
	contentID := strings.TrimSpace(task.Source.ContentID)
	if site == "" || account == "" || contentID == "" {
		return ""
	}
	encoded, _ := json.Marshal([]string{site, account, contentID})
	return string(encoded)
}

func requestFingerprint(task Task) string {
	hasProducerContract := strings.TrimSpace(task.ProducerID) != "" && strings.TrimSpace(task.ExternalKey) != ""
	if !hasProducerContract && task.Kind != KindForward && task.Kind != KindGet {
		return ""
	}
	// Preserve existing v1 fingerprint encoding for persisted contracts. Legacy
	// forward/GET requests must preserve content-ID case when binding a stable
	// task identity to its original payload.
	source := task.Source.Normalized()
	if !hasProducerContract {
		source.ContentID = strings.TrimSpace(task.Source.ContentID)
	}
	type payload struct {
		Kind            Kind            `json:"kind"`
		Target          Target          `json:"target"`
		URL             string          `json:"url,omitempty"`
		MediaPaths      []string        `json:"media_paths,omitempty"`
		Text            string          `json:"text,omitempty"`
		Source          RouteSource     `json:"source,omitempty"`
		ProducerID      string          `json:"producer_id"`
		ExternalKey     string          `json:"external_key"`
		PayloadClass    PayloadClass    `json:"payload_class"`
		SourceOwnership SourceOwnership `json:"source_ownership"`
	}
	canonical := payload{
		Kind:            task.Kind,
		Target:          task.Target,
		URL:             NormalizeURL(task.URL),
		MediaPaths:      append([]string(nil), task.MediaPaths...),
		Text:            task.Text,
		Source:          source,
		ProducerID:      normalizeProducerID(task.ProducerID),
		ExternalKey:     strings.TrimSpace(task.ExternalKey),
		PayloadClass:    task.PayloadClass,
		SourceOwnership: task.SourceOwnership,
	}
	data, _ := json.Marshal(canonical)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func deliveryComplete(status DeliveryStatus) bool {
	return status == DeliveryDone || status == DeliverySuccess
}

func deliveryVerifiedSuccess(d Delivery) bool {
	if d.ManualDecision == "sent" {
		return false
	}
	if !deliveryComplete(d.Status) {
		return false
	}
	if d.Platform == PlatformBilibili {
		return d.VerifiedBilibiliReceipt()
	}
	if d.Platform == PlatformOpenList {
		return d.VerifiedOpenListReceipt()
	}
	return true
}

// BilibiliPublicationState returns a derived publication state for Bilibili
// deliveries without mutating the persisted RemoteState or Status.
func (d Delivery) BilibiliPublicationState() string {
	if d.Platform != PlatformBilibili {
		return ""
	}
	if !d.VerifiedBilibiliReceipt() {
		return "unverified"
	}
	if strings.TrimSpace(d.RemoteState) == "0" {
		return "published"
	}
	return "reviewing"
}

// HasPendingCollection reports whether any verified Bilibili delivery still has
// an unfinished collection/season add operation.
func (record Record) HasPendingCollection() bool {
	for _, d := range record.Deliveries {
		if d.Platform != PlatformBilibili || !deliveryComplete(d.Status) {
			continue
		}
		if strings.TrimSpace(d.SeasonID) == "" || !d.VerifiedBilibiliReceipt() {
			continue
		}
		status := strings.ToUpper(strings.TrimSpace(d.CollectionStatus))
		if status == "" || status == "PENDING" || status == "RETRY" {
			return true
		}
	}
	return false
}

var sourceSHA256Pattern = regexp.MustCompile(`^[a-f0-9]{64}$`)

const ShowroomBilibiliProducer = "showroom-bilibili"
const ShowroomOpenListProducer = "showroom-openlist"

func ValidSourceSHA256(value string) bool { return sourceSHA256Pattern.MatchString(value) }

// The source hash is carried separately in ContentID. Reusing a recording
// filename with changed bytes must conflict with the original task, not
// create another publication under a fresh idempotency key.
func ShowroomBilibiliKey(room, filename string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(room)) + "\x00" + strings.ToLower(filename)))
	return "showroom-bili-v1:" + hex.EncodeToString(sum[:])
}

// ShowroomOpenListKey is stable for one room and filename. The source SHA256
// is validated separately so changed bytes conflict with the original intent.
func ShowroomOpenListKey(room, filename string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(room)) + "\x00" + strings.ToLower(filename)))
	return "showroom-openlist-v1:" + hex.EncodeToString(sum[:])
}

func ValidBVID(id string) bool { return receipts.ValidBVID(id) }

// Only known submitted/review/processing/published states release the source.
// Unknown, draft, rejected, deleted or failed states require reconciliation.
func AcceptedBilibiliArchiveState(state string) bool {
	return receipts.AcceptedBilibiliState(state)
}

func (d Delivery) VerifiedBilibiliReceipt() bool {
	return ValidBVID(d.ExternalID) &&
		d.ExternalURL == "https://www.bilibili.com/video/"+d.ExternalID &&
		!d.ReceiptVerifiedAt.IsZero() && AcceptedBilibiliArchiveState(d.RemoteState)
}

// OpenListReceiptStrength describes how much a persisted receipt proves. A
// size-only readback proves an upload was accepted but cannot prove which bytes
// the driver stored, so it is never cleanup evidence. Hash and range-sample
// receipts are the only states that settle an OpenList delivery.
func (d Delivery) OpenListReceiptStrength() string {
	if d.Platform != PlatformOpenList || strings.TrimSpace(d.ExternalID) == "" || d.ReceiptVerifiedAt.IsZero() {
		return "unverified"
	}
	return receipts.OpenListStrength(d.ExternalID, d.RemoteState, !d.ReceiptVerifiedAt.IsZero())
}

// VerifiedOpenListReceipt reports whether the receipt is reliable enough to
// settle the delivery and authorize artifact cleanup. Size-only metadata is
// deliberately excluded: it proves path and size, not content identity.
func (d Delivery) VerifiedOpenListReceipt() bool {
	strength := d.OpenListReceiptStrength()
	return strength == "hash" || strength == "range_sample"
}

// DeliveryStatusActive reports whether a delivery is still moving or waiting
// to move. Only active deliveries may be delivered to, and only they (plus
// unknown outcomes) block artifact cleanup.
func DeliveryStatusActive(status DeliveryStatus) bool {
	switch status {
	case DeliveryPending, DeliveryUploading, DeliveryWaiting:
		return true
	default:
		return false
	}
}

func deliveryActive(status DeliveryStatus) bool {
	return DeliveryStatusActive(status)
}

// deliveryManuallyAbandoned reports whether a skipped delivery carries the
// durable operator decision that released its dependency. This is the only
// "skipped" flavor that proves a human took responsibility: cancellations and
// retention expiry also produce skipped targets, but neither is a release.
func deliveryManuallyAbandoned(delivery Delivery) bool {
	return delivery.Status == DeliverySkipped && delivery.Abandon != nil
}

// settledForCleanup reports whether one delivery no longer holds the artifact:
// it either delivered with a verified receipt, was never selected by the route,
// or was explicitly released by an operator. A bare skipped status never qualifies.
func (d Delivery) settledForCleanup() bool {
	if deliveryVerifiedSuccess(d) {
		return true
	}
	if d.Status == DeliveryUnselected || d.Status == DeliveryUnconfigured {
		return true
	}
	return deliveryManuallyAbandoned(d)
}

// RecordOrigin separates live task evidence from historical imports. Imported
// rows preserve an old sender's classification and must never be treated as a
// current per-target receipt or an automatically replayable failure.
type RecordOrigin string

const (
	RecordOriginLive         RecordOrigin = "live"
	RecordOriginLegacyImport RecordOrigin = "legacy_import"
)

// IsLegacyImport reports whether the record came from a historical state
// import. The producer/entry prefix is deliberately explicit rather than a
// heuristic on status or error text.
func (record Record) IsLegacyImport() bool {
	producer := strings.ToLower(strings.TrimSpace(record.Task.ProducerID))
	entry := strings.ToLower(strings.TrimSpace(record.Entry))
	return strings.HasPrefix(producer, "legacy-") || strings.HasPrefix(entry, "legacy-")
}

// Origin classifies the evidence source for read-only projections.
func (record Record) Origin() RecordOrigin {
	if record.IsLegacyImport() {
		return RecordOriginLegacyImport
	}
	return RecordOriginLive
}

// EffectiveSourceOwnership backfills old ledger records that predate the
// versioned ingestion contract.
func (record Record) EffectiveSourceOwnership() SourceOwnership {
	if record.Task.SourceOwnership != "" {
		return record.Task.SourceOwnership
	}
	if record.ManagedByTGBot || record.Task.Kind == KindGet {
		return SourceOwnedByTGBot
	}
	return SourceOwnedExternal
}

// Terminal reports whether processing is currently at rest. A terminal task
// may still have retryable optional delivery failures.
func (record Record) Terminal() bool {
	for _, delivery := range record.Deliveries {
		if deliveryActive(delivery.Status) {
			return false
		}
	}
	switch record.Status {
	case StatusDone, StatusFailed, StatusCleaned, StatusCanceled:
		return true
	default:
		return false
	}
}

// FailedBeforeDelivery identifies an exhausted source download with no
// artifact and no target-side publish attempt. Its frozen pending delivery
// is still a retry obligation, but it is NOT an in-flight queue execution
// after the worker returns. This distinction prevents a failed download from
// leaving QueueRunning forever and blocking safe production releases.
func (record Record) FailedBeforeDelivery() bool {
	if record.Status != StatusFailed || record.Task.Kind != KindGet ||
		strings.TrimSpace(record.Task.URL) == "" ||
		len(record.ArtifactPaths) != 0 || len(record.Artifacts) != 0 ||
		len(record.Deliveries) == 0 {
		return false
	}
	for _, delivery := range record.Deliveries {
		if delivery.Attempts != 0 || strings.TrimSpace(delivery.ExternalID) != "" ||
			strings.TrimSpace(delivery.ExternalURL) != "" {
			return false
		}
		switch delivery.Status {
		case DeliveryPending, DeliveryWaiting, DeliveryUnselected, DeliveryUnconfigured:
		default:
			return false
		}
	}
	return true
}

func (record Record) RequiredDeliveriesComplete() bool {
	for _, delivery := range record.Deliveries {
		if delivery.Required && !deliveryVerifiedSuccess(delivery) {
			return false
		}
	}
	return true
}

// SuccessfulDeliveryCount counts deliveries with a persisted, verified success receipt.
// Both operator release and automatic cleanup require at least one: an
// artifact whose every target failed or was skipped has no proof that the
// content was ever published, so the bytes are kept by default.
func (record Record) SuccessfulDeliveryCount() int {
	count := 0
	for _, delivery := range record.Deliveries {
		if deliveryVerifiedSuccess(delivery) {
			count++
		}
	}
	return count
}

// RequiredDeliveriesSettled reports whether every required delivery either
// completed or was explicitly abandoned by an operator. Unlike
// RequiredDeliveriesComplete it accepts a persisted manual abandon as a legal
// release of the dependency — without ever calling that success.
func (record Record) RequiredDeliveriesSettled() bool {
	for _, delivery := range record.Deliveries {
		if delivery.Required && !delivery.settledForCleanup() {
			return false
		}
	}
	return true
}

// AllDeliveriesSettledForCleanup reports whether every delivery is either
// successful, never selected, or carries a persisted operator abandon. A bare
// skipped target (cancellation, retention expiry) blocks cleanup because the
// skip alone does not prove the dependency was intentionally released.
func (record Record) AllDeliveriesSettledForCleanup() bool {
	for _, delivery := range record.Deliveries {
		if !delivery.settledForCleanup() {
			return false
		}
	}
	return true
}

// DeliveriesSettledForManagedCleanup reports whether the persisted receipts are
// strong enough to start a bot-owned retention window. A terminal task status
// is deliberately not part of this check: `done` alone never proves that a
// target published, and a bare skipped target is not an operator release.
func (record Record) DeliveriesSettledForManagedCleanup() bool {
	if record.PendingDeliveryCount() > 0 || record.FailedDeliveryCount() > 0 ||
		record.UncertainDeliveryCount() > 0 {
		return false
	}
	if record.SuccessfulDeliveryCount() == 0 {
		return false
	}
	if !record.RequiredDeliveriesComplete() {
		return false
	}
	return record.AllDeliveriesSettledForCleanup()
}

// DefaultManagedArtifactRetention is the shared retention window for a
// successfully delivered, bot-owned artifact, whether it came from a download,
// a collector forward, an OpenList reconciliation or a crash recovery.
const DefaultManagedArtifactRetention = 5 * time.Minute

// ScheduleManagedCleanup registers the shared retention window once the record
// proves a settled, bot-owned delivery and has no deadline yet. A shared
// artifact is scheduled too: the janitor guards actual deletion against live
// references, so a released share is reclaimed after the window. Every
// completion path (forward completion, OpenList reconciliation, crash recovery)
// calls this so they obey one rule, and an existing deadline is never moved
// forward by a duplicate receipt or a restart.
func (record *Record) ScheduleManagedCleanup(now time.Time) {
	if record == nil || !record.CleanupAfter.IsZero() {
		return
	}
	if !record.ManagedByTGBot || record.EffectiveSourceOwnership() != SourceOwnedByTGBot {
		return
	}
	if len(record.ArtifactPaths) == 0 {
		return
	}
	if !record.DeliveriesSettledForManagedCleanup() {
		return
	}
	record.CleanupAfter = now.Add(DefaultManagedArtifactRetention)
}

// allDeliveriesSucceeded reports whether every delivery carries a persisted,
// verified success receipt (and there is at least one).
func allDeliveriesSucceeded(deliveries []Delivery) bool {
	if len(deliveries) == 0 {
		return false
	}
	for _, delivery := range deliveries {
		if !deliveryVerifiedSuccess(delivery) {
			return false
		}
	}
	return true
}

// BareSkippedTargets lists targets whose delivery ended as "skipped" without
// an operator abandon record. They block release and cleanup until the
// operator either abandons them explicitly or the delivery outcome changes.
func (record Record) BareSkippedTargets() []string {
	var out []string
	for _, delivery := range record.Deliveries {
		if delivery.Status == DeliverySkipped && delivery.Abandon == nil {
			label := strings.TrimSpace(delivery.DisplayName)
			if label == "" {
				label = delivery.ID()
			}
			out = append(out, label)
		}
	}
	return out
}

// queueExecutionActive reports whether the queue still holds a valid
// execution lease for this record, i.e. a worker may be operating on the
// artifacts right now. It is a defensive second gate beside the record
// status: media must never be released or cleaned underneath a live worker.
func (record Record) queueExecutionActive(now time.Time) bool {
	switch record.Queue.State {
	case QueueRunning:
		return true
	case QueueDispatching, QueueEnqueued:
		return !record.Queue.LeaseUntil.IsZero() && record.Queue.LeaseUntil.After(now)
	default:
		return false
	}
}

func (record Record) FailedDeliveryCount() int {
	count := 0
	for _, delivery := range record.Deliveries {
		if delivery.Status == DeliveryFailed {
			count++
		}
	}
	return count
}

func (record Record) UncertainDeliveryCount() int {
	count := 0
	for _, delivery := range record.Deliveries {
		if delivery.Status == DeliveryUncertain {
			count++
		}
	}
	return count
}

func (record Record) PendingDeliveryCount() int {
	count := 0
	for _, delivery := range record.Deliveries {
		if deliveryActive(delivery.Status) {
			count++
		}
	}
	return count
}

func (record Record) RetryableDeliveriesRemaining(now time.Time) bool {
	if record.FailedDeliveryCount() == 0 && record.Status != StatusFailed {
		return false
	}
	return record.Retryable(now)
}

func (record Record) hasExternalArtifact() bool {
	if record.EffectiveSourceOwnership() != SourceOwnedExternal {
		return false
	}
	for _, artifact := range normalizeArtifacts(record) {
		if artifact.Owner == SourceOwnedExternal && artifact.State != ArtifactDeleted {
			return true
		}
	}
	return false
}

// SourceDisposition returns conservative file lifecycle advice. It only
// applies to producer-owned files; bot-managed downloads omit the field.
func (record Record) SourceDisposition(now time.Time) SourceDisposition {
	if !record.hasExternalArtifact() {
		return ""
	}
	if record.hasQuarantinedArtifact() {
		return DispositionQuarantine
	}
	if !record.Terminal() || record.PendingDeliveryCount() > 0 || record.queueExecutionActive(now) {
		return DispositionRetryLater
	}
	if record.FailedDeliveryCount() > 0 || record.UncertainDeliveryCount() > 0 || !record.RequiredDeliveriesComplete() {
		return DispositionRetain
	}
	// The producer must honor the same proof-of-delivery gate as the janitor.
	// A bare skipped target or a zero-success route never releases the source.
	if record.SuccessfulDeliveryCount() == 0 || !record.AllDeliveriesSettledForCleanup() {
		return DispositionRetain
	}
	if record.Status == StatusDone || record.Status == StatusCleaned {
		return DispositionCallerMayDelete
	}
	return DispositionRetain
}
