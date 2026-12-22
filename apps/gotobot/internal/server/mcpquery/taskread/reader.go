package taskread

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"gotobot/internal/scheduler/tasks"
)

// RecordSource is the narrow read-only contract. *tasks.Ledger satisfies it.
// Identity/authorization is NOT part of this interface; the MCP-004 entry
// point owns authentication, scope and object ownership.
type RecordSource interface {
	Get(id string) (tasks.Record, bool)
	Records() []tasks.Record
}

// Filter holds bounded explicit query parameters. Search only touches fields
// that are authorized-visible: task id, kind/status enums, public site, and
// keyed/target display aliases. Raw account/content IDs are never searched.
type Filter struct {
	Kind          string
	Status        string
	Site          string // validated public site only
	TargetAlias   string // exact keyed alias
	SourceAlias   string // exact source account alias
	Search        string // authorized-visible fields only
	TimeRange     string // 24h | 7d | 30d | ""
	FailureKind   string // download | telegram | file_missing | uncertain | legacy_import_failed | legacy_import_unverified | ""
	RetryableOnly bool
	UncertainOnly bool
	Origin        string // live | legacy_import | ""
	FailedOnly    bool
	ActiveOnly    bool
	FailedFirst   bool
	Limit         int
	Cursor        string
}

func (f Filter) Validate() error {
	if f.Kind != "" && !inSet(map[string]struct{}{"get": {}, "tag": {}, "forward": {}, "recording": {}}, f.Kind) {
		return fmt.Errorf("unknown kind %q", f.Kind)
	}
	if f.Status != "" && (!CanonicalTaskStatus(f.Status) || f.Status == "running") {
		return fmt.Errorf("unknown status %q", f.Status)
	}
	if f.Site != "" && !inSet(knownSites, strings.ToLower(strings.TrimSpace(f.Site))) {
		return fmt.Errorf("unknown site %q", f.Site)
	}
	if f.TimeRange != "" && f.TimeRange != "24h" && f.TimeRange != "7d" && f.TimeRange != "30d" {
		return fmt.Errorf("unknown time_range %q", f.TimeRange)
	}
	if f.FailureKind != "" && !inSet(map[string]struct{}{
		"download": {}, "telegram": {}, "file_missing": {},
		"uncertain": {}, "legacy_import_failed": {}, "legacy_import_unverified": {},
	}, f.FailureKind) {
		return fmt.Errorf("unknown failure_kind %q", f.FailureKind)
	}
	if f.Origin != "" && f.Origin != "live" && f.Origin != "legacy_import" {
		return fmt.Errorf("unknown origin %q", f.Origin)
	}
	if f.Limit < 0 || f.Limit > MaxLimit {
		return fmt.Errorf("limit must be between 1 and %d", MaxLimit)
	}
	if len(f.Site) > 64 || len(f.TargetAlias) > 64 || len(f.SourceAlias) > 64 || len(f.Search) > 160 || strings.ContainsAny(f.Search, "\r\n\x00") {
		return errors.New("filter input too long")
	}
	if len(f.Cursor) > maxCursorTokenLen {
		return ErrInvalidCursor
	}
	return nil
}

// canonicalFilterHash binds a cursor to the full query, including limit. The
// time boundary is fixed by asOf, which is carried in the signed cursor.
func (f Filter) canonicalFilterHash(asOf time.Time) string {
	f.Cursor = ""
	f.Site = strings.ToLower(strings.TrimSpace(f.Site))
	f.Search = strings.ToLower(strings.TrimSpace(f.Search))
	raw, _ := json.Marshal(struct {
		Filter Filter
		AsOf   int64
	}{f, asOf.UnixNano()})
	sum := sha256sum(string(raw))
	return sum[:24]
}

// Page is a keyset page. NextCursor is empty at the end.
type Page struct {
	Items      []TaskSummary `json:"items"`
	NextCursor string        `json:"next_cursor,omitempty"`
	Total      int           `json:"total,omitempty"`
	Limit      int           `json:"limit"`
	AsOf       time.Time     `json:"as_of"`
}

// ReceiptPage / MediaPage paginate the detail sub-resources independently.
type ReceiptPage struct {
	Items      []DeliveryReceipt `json:"items"`
	NextCursor string            `json:"next_cursor,omitempty"`
	Limit      int               `json:"limit"`
}

type MediaPage struct {
	Items      []MediaArtifact `json:"items"`
	NextCursor string          `json:"next_cursor,omitempty"`
	Limit      int             `json:"limit"`
}

// Reader performs read-only projections. It never authenticates callers.
type Reader struct {
	source          RecordSource
	now             func() time.Time
	cfg             SecurityConfig
	inspectTask     func(tasks.Record, time.Time) StorageEvidence
	inspectArtifact func(tasks.ArtifactRef, time.Time) StorageEvidence
}

// NewReader builds a reader with an ephemeral signing secret. Production
// callers MUST call Configure with a stable secret and authenticated identity
// via the MCP-004 entry point before issuing cursors across restarts/nodes.
func NewReader(source RecordSource) *Reader {
	return &Reader{
		source: source,
		now:    time.Now,
		cfg: SecurityConfig{
			Secret:    newSecret(),
			ServiceID: "local-unconfigured",
			NodeID:    "local",
			TTL:       defaultCursorTTL,
		},
	}
}

// Configure injects stable cursor/alias signing and the authenticated service
// and node identity. It rejects weak or missing configuration.
func (r *Reader) Configure(cfg SecurityConfig) error {
	if len(cfg.Secret) < minSecretLen {
		return fmt.Errorf("cursor secret must be at least %d bytes", minSecretLen)
	}
	if strings.TrimSpace(cfg.ServiceID) == "" || strings.TrimSpace(cfg.NodeID) == "" {
		return errors.New("service id and node id are required")
	}
	ttl := cfg.TTL
	if ttl <= 0 {
		ttl = defaultCursorTTL
	}
	if ttl > 30*time.Minute {
		ttl = 30 * time.Minute
	}
	r.cfg = SecurityConfig{
		Secret:          append([]byte(nil), cfg.Secret...),
		ServiceID:       strings.TrimSpace(cfg.ServiceID),
		NodeID:          strings.TrimSpace(cfg.NodeID),
		TTL:             ttl,
		OwnerDirectMode: cfg.OwnerDirectMode,
	}
	return nil
}

// SetOwnerDirectMode toggles owner-direct relaxed non-credential readability.
func (r *Reader) SetOwnerDirectMode(enabled bool) {
	r.cfg.OwnerDirectMode = enabled
}

// ConfigureStorage installs trusted local inspectors at startup only.
func (r *Reader) ConfigureStorage(task func(tasks.Record, time.Time) StorageEvidence, artifact func(tasks.ArtifactRef, time.Time) StorageEvidence) {
	r.inspectTask = task
	r.inspectArtifact = artifact
}

// SetNow injects a clock for deterministic tests.
func (r *Reader) SetNow(now func() time.Time) {
	if now != nil {
		r.now = now
	}
}

func (r *Reader) walkRecords(ctx context.Context, visit func(tasks.Record) bool) error {
	if r.source == nil {
		return errors.New("task record source is not configured")
	}
	if source, ok := r.source.(interface {
		WalkRecords(context.Context, func(tasks.Record) bool) error
	}); ok {
		return source.WalkRecords(ctx, visit)
	}
	records := r.source.Records()
	if len(records) > MaxScanBounds {
		return fmt.Errorf("record set exceeds scan bound %d", MaxScanBounds)
	}
	for _, record := range records {
		if ctx.Err() != nil || !visit(record) {
			break
		}
	}
	return ctx.Err()
}

type candidate struct {
	record  tasks.Record
	summary TaskSummary
	key     sortKey
}

// scanCandidates projects matching records without retaining the full result.
func (r *Reader) scanCandidates(ctx context.Context, asOf time.Time, f Filter, visit func(candidate)) error {
	boundary := time.Time{}
	switch f.TimeRange {
	case "24h":
		boundary = asOf.Add(-24 * time.Hour)
	case "7d":
		boundary = asOf.Add(-7 * 24 * time.Hour)
	case "30d":
		boundary = asOf.Add(-30 * 24 * time.Hour)
	}
	var invalid error
	err := r.walkRecords(ctx, func(record tasks.Record) bool {
		if !validTaskID(record.ID) {
			invalid = ErrInvalidID
			return false
		}
		if len(record.Deliveries) > MaxScanBounds {
			invalid = errors.New("delivery set exceeds bound")
			return false
		}
		if !record.CreatedAt.IsZero() && record.CreatedAt.After(asOf) {
			return true
		}
		if !boundary.IsZero() && record.CreatedAt.Before(boundary) {
			return true
		}
		deliveries := normalizedDeliveries(record)
		ret := retentionOf(record)
		summary := summarize(record, asOf, deliveries, r.cfg.Secret, ret)
		if r.cfg.OwnerDirectMode {
			src := record.Task.RoutingSource()
			summary.SourceAccount = sanitizeOwnerText(src.Account, 128)
			summary.RawError = sanitizeOwnerText(record.Error, 512)
			summary.RawWarning = sanitizeOwnerText(record.Warning, 512)
		}
		if f.FailureKind == "file_missing" && r.inspectTask != nil {
			v := r.inspectTask(record, r.now())
			applyStorage(&summary.Retention, v)
			kinds := []string{}
			for _, k := range summary.FailureKinds {
				if k != "file_missing" {
					kinds = append(kinds, k)
				}
			}
			if (v.Presence == "missing" || !summary.Retention.MediaRetained) && summary.Status == "failed" {
				kinds = append(kinds, "file_missing")
			}
			summary.FailureKinds = kinds
		}
		if f.TargetAlias != "" {
			found := false
			for _, d := range deliveries {
				if keyedAlias(r.cfg.Secret, "tgt_", d.TargetID) == f.TargetAlias {
					found = true
					break
				}
			}
			if !found {
				return true
			}
		}
		if !matches(summary, f) {
			return true
		}
		group := 0
		if f.FailedFirst && NormalizeStatus(string(record.Status)) == "failed" {
			group = 0
		} else if f.FailedFirst {
			group = 1
		}
		visit(candidate{
			record: record, summary: summary,
			key: sortKey{G: group, T: record.CreatedAt.UnixNano(), ID: record.ID},
		})
		return true
	})
	return errors.Join(err, invalid)
}

func matches(s TaskSummary, f Filter) bool {
	if f.Kind != "" && s.Kind != f.Kind {
		return false
	}
	if f.Status != "" && s.Status != NormalizeStatus(f.Status) {
		return false
	}
	if f.Site != "" && s.Site != strings.ToLower(strings.TrimSpace(f.Site)) {
		return false
	}
	if f.SourceAlias != "" && s.AccountAlias != f.SourceAlias {
		return false
	}
	if q := strings.ToLower(strings.TrimSpace(f.Search)); q != "" && !strings.Contains(strings.ToLower(strings.Join([]string{s.TaskID, s.Kind, s.Site, s.TargetDisplay, s.AccountAlias, s.Status}, " ")), q) {
		return false
	}
	if f.RetryableOnly && !s.Retryable {
		return false
	}
	if f.UncertainOnly && s.Deliveries.Uncertain == 0 {
		return false
	}
	if f.Origin != "" && s.Origin != f.Origin {
		return false
	}
	if f.FailedOnly && s.Status != "failed" {
		return false
	}
	if f.ActiveOnly && s.Status != "pending" && s.Status != "downloading" && s.Status != "uploading" {
		return false
	}
	if f.FailureKind != "" {
		found := false
		for _, kind := range s.FailureKinds {
			if kind == f.FailureKind {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// List returns a signed-keyset page. The first request (empty cursor) captures
// asOf=now; continuation requests reuse the signed asOf and watermark so that
// records added later cannot duplicate or shift earlier pages.
func (r *Reader) List(ctx context.Context, f Filter) (Page, error) {
	if err := ctx.Err(); err != nil {
		return Page{}, err
	}
	if err := f.Validate(); err != nil {
		return Page{}, err
	}
	limit := f.Limit
	if limit == 0 {
		limit = DefaultLimit
	}
	f.Limit = limit
	now := r.now().UTC()

	var asOf time.Time
	var after, watermark sortKey
	if f.Cursor == "" {
		asOf = now
	} else {
		var payload cursorPayload
		if err := splitToken(r.cfg.Secret, f.Cursor, &payload); err != nil {
			return Page{}, err
		}
		if payload.V != cursorVersion || payload.Svc != r.cfg.ServiceID || payload.Node != r.cfg.NodeID {
			return Page{}, ErrInvalidCursor
		}
		if now.Unix() >= payload.Exp {
			return Page{}, ErrExpiredCursor
		}
		if payload.F != f.canonicalFilterHash(time.Unix(0, payload.AsOf).UTC()) {
			return Page{}, ErrInvalidCursor
		}
		asOf = time.Unix(0, payload.AsOf).UTC()
		after, watermark = payload.Last, payload.WM
	}

	candidates := make([]candidate, 0, limit+1)
	total := 0
	err := r.scanCandidates(ctx, asOf, f, func(c candidate) {
		if f.Cursor != "" && lessSortKey(watermark, c.key) {
			return
		}
		if f.Cursor == "" && (total == 0 || lessSortKey(watermark, c.key)) {
			watermark = c.key
		}
		total++
		if f.Cursor != "" && !lessSortKey(after, c.key) {
			return
		}
		i := sort.Search(len(candidates), func(i int) bool {
			return lessSortKey(c.key, candidates[i].key)
		})
		if i > limit {
			return
		}
		if len(candidates) <= limit {
			candidates = append(candidates, candidate{})
		}
		copy(candidates[i+1:], candidates[i:])
		candidates[i] = c
	})
	if err != nil {
		return Page{}, err
	}
	end := min(limit, len(candidates))
	page := Page{
		Items: []TaskSummary{}, Total: total, Limit: limit, AsOf: asOf,
	}
	for _, c := range candidates[:end] {
		if r.inspectTask != nil {
			applyStorage(&c.summary.Retention, r.inspectTask(c.record, r.now()))
		}
		page.Items = append(page.Items, c.summary)
	}
	if end < len(candidates) && len(candidates) > 0 {
		payload := cursorPayload{
			V: cursorVersion, Svc: r.cfg.ServiceID, Node: r.cfg.NodeID,
			F:    f.canonicalFilterHash(asOf),
			Exp:  now.Add(r.cfg.TTL).Unix(),
			AsOf: asOf.UnixNano(),
			WM:   watermark,
			Last: candidates[end-1].key,
		}
		token, err := signToken(r.cfg.Secret, payload)
		if err != nil {
			return Page{}, err
		}
		page.NextCursor = token
	}
	return page, nil
}

// Get returns shallow frozen detail. No unbounded receipt/media arrays.
func (r *Reader) Get(ctx context.Context, taskID string) (TaskDetail, bool, error) {
	if err := ctx.Err(); err != nil {
		return TaskDetail{}, false, err
	}
	if !validTaskID(taskID) {
		return TaskDetail{}, false, ErrInvalidID
	}
	if r.source == nil {
		return TaskDetail{}, false, nil
	}
	record, ok := r.source.Get(taskID)
	if !ok {
		return TaskDetail{}, false, nil
	}
	d := detail(record, r.now().UTC(), normalizedDeliveries(record), r.cfg.Secret)
	if r.cfg.OwnerDirectMode {
		src := record.Task.RoutingSource()
		d.SourceAccount = sanitizeOwnerText(src.Account, 128)
		d.RawError = sanitizeOwnerText(record.Error, 512)
		d.RawWarning = sanitizeOwnerText(record.Warning, 512)
		d.Source.Account = sanitizeOwnerText(src.Account, 128)
		d.Source.ContentID = sanitizeOwnerText(src.ContentID, 128)
	}
	if r.inspectTask != nil {
		v := r.inspectTask(record, r.now())
		applyStorage(&d.Retention, v)
		if v.CleanupAttempts != nil {
			d.CleanupAttempts = *v.CleanupAttempts
		}
	}
	return d, true, nil
}

// ListReceipts returns a bounded, independently paginated receipt page.
func (r *Reader) ListReceipts(ctx context.Context, taskID string, limit int, cursor string) (ReceiptPage, error) {
	if err := ctx.Err(); err != nil {
		return ReceiptPage{}, err
	}
	if !validTaskID(taskID) {
		return ReceiptPage{}, ErrInvalidID
	}
	if limit < 0 || limit > MaxLimit {
		return ReceiptPage{}, fmt.Errorf("limit must be between 1 and %d", MaxLimit)
	}
	if limit == 0 {
		limit = DefaultLimit
	}
	if len(cursor) > maxCursorTokenLen {
		return ReceiptPage{}, ErrInvalidCursor
	}
	d, ok, err := r.normalizedDetail(ctx, taskID)
	if err != nil || !ok {
		return ReceiptPage{}, err
	}
	if len(d) > MaxScanBounds {
		return ReceiptPage{}, errors.New("delivery set exceeds bound")
	}
	items := make([]DeliveryReceipt, 0, len(d))
	for _, delivery := range d {
		v := receiptProjection(delivery, r.cfg.Secret)
		v.AccountAlias = keyedAlias(r.cfg.Secret, "acct_", delivery.AccountID)
		if r.cfg.OwnerDirectMode {
			v.RawError = sanitizeOwnerText(delivery.Error, 512)
		}
		if len(delivery.DependsOn) > 100 {
			return ReceiptPage{}, errors.New("dependency bound exceeded")
		}
		for _, dep := range delivery.DependsOn {
			v.DependencyAliases = append(v.DependencyAliases, keyedAlias(r.cfg.Secret, "tgt_", dep))
		}
		items = append(items, v)
	}
	ids := []string{}
	for _, v := range items {
		ids = append(ids, v.TargetAlias)
	}
	inv, _ := json.Marshal(ids)
	fingerprint := sha256sum(string(inv))
	start, next, err := r.subPageStart(cursor, "receipts", taskID, limit, fingerprint)
	if err != nil {
		return ReceiptPage{}, err
	}
	if start > len(items) {
		return ReceiptPage{}, ErrInvalidCursor
	}
	end := start + limit
	if end > len(items) {
		end = len(items)
	}
	page := ReceiptPage{Items: []DeliveryReceipt{}, Limit: limit}
	page.Items = append(page.Items, items[start:end]...)
	if end < len(items) {
		page.NextCursor, err = r.signSubCursor("receipts", taskID, end, limit, fingerprint)
		if err != nil {
			return ReceiptPage{}, err
		}
	}
	_ = next
	return page, nil
}

// ListMedia returns a bounded, independently paginated media page.
func (r *Reader) ListMedia(ctx context.Context, taskID string, limit int, cursor string) (MediaPage, error) {
	if err := ctx.Err(); err != nil {
		return MediaPage{}, err
	}
	if !validTaskID(taskID) {
		return MediaPage{}, ErrInvalidID
	}
	if limit < 0 || limit > MaxLimit {
		return MediaPage{}, fmt.Errorf("limit must be between 1 and %d", MaxLimit)
	}
	if limit == 0 {
		limit = DefaultLimit
	}
	if len(cursor) > maxCursorTokenLen {
		return MediaPage{}, ErrInvalidCursor
	}
	record, ok, err := r.getRecord(taskID)
	if err != nil || !ok {
		return MediaPage{}, err
	}
	if len(record.Artifacts) > MaxScanBounds {
		return MediaPage{}, fmt.Errorf("artifact set exceeds scan bound %d", MaxScanBounds)
	}
	items := make([]MediaArtifact, 0, len(record.Artifacts))
	for _, artifact := range record.Artifacts {
		v := mediaProjection(artifact, r.cfg.Secret)
		v.Owner = safeEnum(string(artifact.Owner), map[string]struct{}{"tgbot": {}, "external": {}, "unknown": {}})
		v.HasCleanupError = artifact.LastError != ""
		if r.cfg.OwnerDirectMode {
			v.Path = sanitizeOwnerText(artifact.Path, 512)
		}
		items = append(items, v)
	}
	ids := []string{}
	for _, v := range items {
		ids = append(ids, v.ArtifactID)
	}
	inv, _ := json.Marshal(ids)
	fingerprint := sha256sum(string(inv))
	start, _, err := r.subPageStart(cursor, "media", taskID, limit, fingerprint)
	if err != nil {
		return MediaPage{}, err
	}
	if start > len(items) {
		return MediaPage{}, ErrInvalidCursor
	}
	end := start + limit
	if end > len(items) {
		end = len(items)
	}
	page := MediaPage{Items: []MediaArtifact{}, Limit: limit}
	page.Items = append(page.Items, items[start:end]...)
	if r.inspectArtifact != nil {
		for i := range page.Items {
			v := r.inspectArtifact(record.Artifacts[start+i], r.now())
			page.Items[i].StoragePresence = v.Presence
			page.Items[i].PresenceEvidence = v.Evidence
			page.Items[i].PresenceCheckedAt = v.CheckedAt
			page.Items[i].CleanupCompletedAt = v.CleanupCompletedAt
		}
	}
	if end < len(items) {
		page.NextCursor, err = r.signSubCursor("media", taskID, end, limit, fingerprint)
		if err != nil {
			return MediaPage{}, err
		}
	}
	return page, nil
}

func (r *Reader) getRecord(taskID string) (tasks.Record, bool, error) {
	if r.source == nil {
		return tasks.Record{}, false, nil
	}
	record, ok := r.source.Get(taskID)
	return record, ok, nil
}

func (r *Reader) normalizedDetail(ctx context.Context, taskID string) ([]tasks.Delivery, bool, error) {
	record, ok, err := r.getRecord(taskID)
	if err != nil || !ok {
		return nil, ok, err
	}
	return normalizedDeliveries(record), true, nil
}

func (r *Reader) subPageStart(cursor, kind, taskID string, limit int, fingerprint string) (int, bool, error) {
	if cursor == "" {
		return 0, false, nil
	}
	var payload subCursorPayload
	if err := splitToken(r.cfg.Secret, cursor, &payload); err != nil {
		return 0, false, err
	}
	if payload.V != cursorVersion || payload.Svc != r.cfg.ServiceID || payload.Node != r.cfg.NodeID ||
		payload.Kind != kind || payload.TaskID != taskID || payload.Last < 0 || payload.F != fmt.Sprintf("%s|%s|%d|%s", kind, taskID, limit, fingerprint) {
		return 0, false, ErrInvalidCursor
	}
	if r.now().Unix() >= payload.Exp {
		return 0, false, ErrExpiredCursor
	}
	return payload.Last, false, nil
}

func (r *Reader) signSubCursor(kind, taskID string, last, limit int, fingerprint string) (string, error) {
	payload := subCursorPayload{
		V: cursorVersion, Svc: r.cfg.ServiceID, Node: r.cfg.NodeID,
		Kind: kind, TaskID: taskID,
		F:    fmt.Sprintf("%s|%s|%d|%s", kind, taskID, limit, fingerprint),
		Exp:  r.now().Add(r.cfg.TTL).Unix(),
		Last: last,
	}
	return signToken(r.cfg.Secret, payload)
}

// Overview is a pure-query aggregate. Today's figures use CreatedAt in local
// time, matching ops/dashboard.go:2377-2408; the basis is reported explicitly.
func (r *Reader) Overview(ctx context.Context, loc *time.Location) (TaskOverview, error) {
	if err := ctx.Err(); err != nil {
		return TaskOverview{}, err
	}
	if loc == nil {
		loc = time.Local
	}
	now := r.now().UTC()
	today := now.In(loc)
	start := time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, loc)
	out := TaskOverview{
		Tasks: map[string]int{}, QueueStates: map[string]int{},
		TodayBasis: "created_at_local", ObservedAt: now, ProgressPercent: nil,
	}
	err := r.walkRecords(ctx, func(record tasks.Record) bool {
		status := canonicalTaskStatusOf(string(record.Status))
		out.Tasks[status]++
		queue := strings.ToLower(strings.TrimSpace(string(record.Queue.State)))
		if !inSet(map[string]struct{}{"pending": {}, "dispatching": {}, "enqueued": {}, "running": {}, "scheduled": {}, "completed": {}, "blocked": {}}, queue) {
			queue = "unknown"
		}
		out.QueueStates[queue]++
		if record.Retryable(now) {
			out.Retryable++
		}
		if record.IsLegacyImport() {
			out.LegacyImported++
		}
		if record.Queue.DispatchAttempts > 0 {
			out.DispatchBackoff++
		}
		if len(record.ArtifactPaths) > 0 && status != "cleaned" {
			out.MediaRetained++
		}
		if status == "cleanup_pending" {
			out.CleanupPending++
		}
		for _, d := range normalizedDeliveries(record) {
			if canonicalDeliveryStatusOf(string(d.Status)) == "uncertain" {
				out.UncertainTargets++
			}
		}
		if !record.CreatedAt.IsZero() && !record.CreatedAt.In(loc).Before(start) {
			switch status {
			case "done", "cleaned":
				out.TodayDone++
			case "failed":
				out.TodayFailed++
			}
		}
		return true
	})
	if err != nil {
		return TaskOverview{}, err
	}
	return out, nil
}

// validTaskID accepts only safe internal handle shapes and bounds length.
func validTaskID(id string) bool {
	if id == "" || len(id) > 160 || id == "." || strings.Contains(id, "..") {
		return false
	}
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '-' || r == '_' || r == '.' || r == ':':
		default:
			return false
		}
	}
	return true
}
