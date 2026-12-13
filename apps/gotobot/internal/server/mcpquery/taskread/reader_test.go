package taskread

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"gotobot/internal/scheduler/tasks"
)

type fixtureSource map[string]tasks.Record

func (f fixtureSource) Get(id string) (tasks.Record, bool) {
	r, ok := f[id]
	return r, ok
}
func (f fixtureSource) Records() []tasks.Record {
	out := make([]tasks.Record, 0, len(f))
	for _, r := range f {
		out = append(out, r)
	}
	return out
}

var fixedNow = time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)

func newTestReader(t *testing.T, records ...tasks.Record) *Reader {
	t.Helper()
	src := fixtureSource{}
	for _, record := range records {
		src[record.ID] = record
	}
	r := NewReader(src)
	if err := r.Configure(SecurityConfig{
		Secret: []byte("0123456789abcdef-test-secret"), ServiceID: "mcp-svc", NodeID: "node-1", TTL: 10 * time.Minute,
	}); err != nil {
		t.Fatalf("configure: %v", err)
	}
	r.SetNow(func() time.Time { return fixedNow })
	return r
}

func baseTask(id string, created time.Time) tasks.Task {
	return tasks.Task{
		ID: id, Kind: tasks.KindGet, URL: "https://example.invalid/media/123",
		Status: tasks.StatusDone, CreatedAt: created, UpdatedAt: created,
		ProducerID: "producer-secret", ExternalKey: "external-secret-" + id,
		PayloadClass: tasks.PayloadURL, SourceOwnership: tasks.SourceOwnedByTGBot,
		Source: tasks.RouteSource{Site: "instagram", Account: "account-secret-123", ContentID: "content-secret-456"},
	}
}

func makeRecord(task tasks.Task, status tasks.Status, deliveries []tasks.Delivery, paths []string, artifacts []tasks.ArtifactRef) tasks.Record {
	return tasks.Record{
		ID: task.ID, Task: task, Status: status, Deliveries: deliveries,
		ArtifactPaths: paths, Artifacts: artifacts, ManagedByTGBot: true,
		CreatedAt: task.CreatedAt, UpdatedAt: task.UpdatedAt,
	}
}

func TestConfigureRejectsWeakSecret(t *testing.T) {
	r := NewReader(fixtureSource{})
	if err := r.Configure(SecurityConfig{Secret: []byte("short"), ServiceID: "s", NodeID: "n"}); err == nil {
		t.Fatal("weak secret accepted")
	}
	if err := r.Configure(SecurityConfig{Secret: []byte("0123456789abcdef"), ServiceID: "", NodeID: "n"}); err == nil {
		t.Fatal("missing service id accepted")
	}
}

func TestListPaginationSignedKeysetAndSnapshot(t *testing.T) {
	var records []tasks.Record
	for i := 0; i < 25; i++ {
		id := "task-pad-" + string(rune('A'+i))
		records = append(records, makeRecord(baseTask(id, fixedNow.Add(-time.Duration(i)*time.Hour)), tasks.StatusDone, nil, nil, nil))
	}
	reader := newTestReader(t, records...)
	first, err := reader.List(context.Background(), Filter{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Items) != 10 || first.NextCursor == "" || first.Total != 25 {
		t.Fatalf("first page len=%d next=%q total=%d", len(first.Items), first.NextCursor, first.Total)
	}
	tampered := first.NextCursor[:len(first.NextCursor)-1] + "X"
	if _, err := reader.List(context.Background(), Filter{Limit: 10, Cursor: tampered}); err != ErrInvalidCursor {
		t.Fatalf("tampered cursor accepted: %v", err)
	}
	if _, err := reader.List(context.Background(), Filter{Limit: 10, Cursor: strings.Repeat("x", maxCursorTokenLen+1)}); err != ErrInvalidCursor {
		t.Fatalf("oversized cursor not rejected: %v", err)
	}
	second, err := reader.List(context.Background(), Filter{Limit: 10, Cursor: first.NextCursor})
	if err != nil {
		t.Fatalf("second page: %v", err)
	}
	if len(second.Items) != 10 || second.NextCursor == "" {
		t.Fatalf("second page len=%d next=%q", len(second.Items), second.NextCursor)
	}
	seen := map[string]bool{}
	for _, item := range append(first.Items, second.Items...) {
		if seen[item.TaskID] {
			t.Fatalf("duplicate across pages: %s", item.TaskID)
		}
		seen[item.TaskID] = true
	}
	// Record added after first page with an old timestamp must not leak into
	// a later page: the signed watermark fixes the snapshot.
	newer := makeRecord(baseTask("task-new", fixedNow.Add(-200*time.Hour)), tasks.StatusDone, nil, nil, nil)
	src := reader.source.(fixtureSource)
	src["task-new"] = newer
	third, err := reader.List(context.Background(), Filter{Limit: 10, Cursor: second.NextCursor})
	if err != nil {
		t.Fatalf("third page after mutation: %v", err)
	}
	for _, item := range third.Items {
		if item.TaskID == "task-new" {
			t.Fatal("record added after first page leaked into a later page")
		}
	}
}

func TestCursorBindsIdentityAndFilter(t *testing.T) {
	records := []tasks.Record{
		makeRecord(baseTask("task-a", fixedNow.Add(-time.Hour)), tasks.StatusDone, nil, nil, nil),
		makeRecord(baseTask("task-b", fixedNow.Add(-2*time.Hour)), tasks.StatusDone, nil, nil, nil),
	}
	reader := newTestReader(t, records...)
	page, err := reader.List(context.Background(), Filter{Limit: 1, Status: "done"})
	if err != nil || page.NextCursor == "" {
		t.Fatalf("first page: err=%v next=%q", err, page.NextCursor)
	}
	if _, err := reader.List(context.Background(), Filter{Limit: 1, Status: "failed", Cursor: page.NextCursor}); err != ErrInvalidCursor {
		t.Fatalf("filter change accepted: %v", err)
	}
	other := newTestReader(t, records...)
	_ = other.Configure(SecurityConfig{Secret: []byte("0123456789abcdef-test-secret"), ServiceID: "other-svc", NodeID: "node-1"})
	if _, err := other.List(context.Background(), Filter{Limit: 1, Status: "done", Cursor: page.NextCursor}); err != ErrInvalidCursor {
		t.Fatalf("identity change accepted: %v", err)
	}
}

func TestCursorExpiry(t *testing.T) {
	records := []tasks.Record{
		makeRecord(baseTask("task-a", fixedNow.Add(-time.Hour)), tasks.StatusDone, nil, nil, nil),
		makeRecord(baseTask("task-b", fixedNow.Add(-2*time.Hour)), tasks.StatusDone, nil, nil, nil),
	}
	reader := newTestReader(t, records...)
	page, err := reader.List(context.Background(), Filter{Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	reader.SetNow(func() time.Time { return fixedNow.Add(24 * time.Hour) })
	if _, err := reader.List(context.Background(), Filter{Limit: 1, Cursor: page.NextCursor}); err != ErrExpiredCursor {
		t.Fatalf("expired cursor accepted: %v", err)
	}
}

func TestNoRawErrorOrWarningEchoed(t *testing.T) {
	task := baseTask("task-secure", fixedNow.Add(-time.Hour))
	record := makeRecord(task, tasks.StatusFailed, []tasks.Delivery{
		{TargetID: "legacy:channel:111", Platform: tasks.PlatformTelegram, Required: true, Status: tasks.DeliveryFailed, Attempts: 2, UpdatedAt: fixedNow,
			Error: "Bearer abc123 token=xyz /private/path/secret.mp4 https://sig.example/signed?key=abc"},
	}, []string{"/private/path/secret.mp4"}, nil)
	record.Error = "Authorization: Bearer supersecret /private/path/secret.mp4"
	record.Warning = "warning with Cookie: session=deadbeef"
	reader := newTestReader(t, record)

	detail, ok, err := reader.Get(context.Background(), "task-secure")
	if err != nil || !ok {
		t.Fatalf("get: ok=%v err=%v", ok, err)
	}
	receipts, _ := reader.ListReceipts(context.Background(), "task-secure", 20, "")
	blob, _ := json.Marshal(struct {
		D any `json:"d"`
		R any `json:"r"`
	}{detail, receipts.Items})
	for _, forbidden := range []string{
		"abc123", "supersecret", "deadbeef", "secret.mp4", "sig.example",
		"/private/path", "channel:111", "account-secret-123", "content-secret-456",
		"producer-secret", "external-secret",
	} {
		if strings.Contains(string(blob), forbidden) {
			t.Fatalf("sensitive value %q leaked: %s", forbidden, string(blob))
		}
	}
	if detail.SafetyCode == "" || detail.SafetyDetail == "" {
		t.Fatal("safety classification missing")
	}
	if receipts.Items[0].SafetyCode == SafetyNone {
		t.Fatal("failed receipt should have non-none safety code")
	}
}

func TestUnknownEnumIsNotSkippedOrSuccess(t *testing.T) {
	task := baseTask("task-unknown-enum", fixedNow.Add(-time.Hour))
	record := makeRecord(task, tasks.StatusDone, []tasks.Delivery{
		{TargetID: "legacy:t:1", Status: tasks.DeliveryStatus("mystery"), Required: true},
		{TargetID: "legacy:t:2", Status: tasks.DeliveryDone, Required: true},
	}, []string{"/p/a.mp4"}, nil)
	reader := newTestReader(t, record)
	page, err := reader.List(context.Background(), Filter{})
	if err != nil {
		t.Fatal(err)
	}
	counts := page.Items[0].Deliveries
	if counts.Unknown != 1 || counts.Skipped != 0 || counts.Done != 0 || counts.Uncertain != 1 {
		t.Fatalf("unknown/uncertain counts wrong: %+v", counts)
	}
	receipts, _ := reader.ListReceipts(context.Background(), "task-unknown-enum", 20, "")
	if receipts.Items[0].Status != "unknown" || receipts.Items[1].Status != "uncertain" {
		t.Fatalf("receipt normalization wrong: %+v", receipts.Items)
	}
}

func TestHistoricalDoneWithErrorDowngraded(t *testing.T) {
	task := baseTask("task-historical", fixedNow.Add(-time.Hour))
	record := makeRecord(task, tasks.StatusDone, []tasks.Delivery{
		{TargetID: "legacy:t:1", Status: tasks.DeliveryDone, Attempts: 1, UpdatedAt: fixedNow, Error: "some upstream failure"},
		{TargetID: "legacy:t:2", Status: tasks.DeliveryDone, Attempts: 1, UpdatedAt: fixedNow},
	}, []string{"/p/a.mp4"}, nil)
	reader := newTestReader(t, record)
	receipts, _ := reader.ListReceipts(context.Background(), "task-historical", 20, "")
	if receipts.Items[0].Status != "uncertain" || receipts.Items[0].StatusEvidence != "uncertain_with_attempt" {
		t.Fatalf("done with error not downgraded: %+v", receipts.Items[0])
	}
	if receipts.Items[1].Status != "done" || receipts.Items[1].StatusEvidence != "attempt" {
		t.Fatalf("valid attempt-evidence done not preserved: %+v", receipts.Items[1])
	}
}

func TestFailureKindsAreIndependent(t *testing.T) {
	now := fixedNow
	both := makeRecord(baseTask("task-both", now.Add(-time.Hour)), tasks.StatusFailed, []tasks.Delivery{
		{TargetID: "legacy:t:1", Platform: tasks.PlatformTelegram, Status: tasks.DeliveryFailed, Attempts: 1, UpdatedAt: now},
	}, nil, nil)
	reader := newTestReader(t, both)
	page, err := reader.List(context.Background(), Filter{})
	if err != nil {
		t.Fatal(err)
	}
	kinds := page.Items[0].FailureKinds
	hasTelegram, hasFileMissing := false, false
	for _, k := range kinds {
		if k == "telegram" {
			hasTelegram = true
		}
		if k == "file_missing" {
			hasFileMissing = true
		}
	}
	if !hasTelegram || !hasFileMissing {
		t.Fatalf("independent kinds not both present: %v", kinds)
	}
	tg, _ := reader.List(context.Background(), Filter{FailureKind: "telegram"})
	fm, _ := reader.List(context.Background(), Filter{FailureKind: "file_missing"})
	if len(tg.Items) != 1 || len(fm.Items) != 1 {
		t.Fatalf("independent filters failed: tg=%d fm=%d", len(tg.Items), len(fm.Items))
	}
	unknown := makeRecord(baseTask("task-unk", now.Add(-time.Hour)), tasks.StatusFailed, []tasks.Delivery{
		{TargetID: "legacy:t:2", Status: tasks.DeliveryStatus("mystery")},
	}, nil, nil)
	reader2 := newTestReader(t, unknown)
	p2, _ := reader2.List(context.Background(), Filter{})
	for _, k := range p2.Items[0].FailureKinds {
		if k == "download" {
			t.Fatal("download failure inferred from unknown evidence")
		}
	}
}

func TestRetentionIsNotDiskPresence(t *testing.T) {
	task := baseTask("task-retention", fixedNow.Add(-time.Hour))
	record := makeRecord(task, tasks.StatusDone, nil, []string{"/p/a.mp4"}, nil)
	record.CleanupAfter = fixedNow.Add(48 * time.Hour)
	record.NextCleanupAt = fixedNow.Add(time.Hour)
	reader := newTestReader(t, record)
	page, _ := reader.List(context.Background(), Filter{})
	ret := page.Items[0].Retention
	if !ret.MediaRetained || ret.Presence != "not_observed" {
		t.Fatalf("retention/presence wrong: %+v", ret)
	}
	if ret.CleanupState != "none" || ret.NextCleanupAt.IsZero() || ret.CleanupAfter.IsZero() {
		t.Fatalf("cleanup plan missing: %+v", ret)
	}
}

func TestShallowDetailAndSeparatePaging(t *testing.T) {
	task := baseTask("task-detail", fixedNow.Add(-time.Hour))
	deliveries := []tasks.Delivery{
		{TargetID: "legacy:t:1", Status: tasks.DeliveryDone, Attempts: 1, UpdatedAt: fixedNow},
		{TargetID: "legacy:t:2", Status: tasks.DeliveryDone, Attempts: 1, UpdatedAt: fixedNow},
		{TargetID: "legacy:t:3", Status: tasks.DeliveryDone, Attempts: 1, UpdatedAt: fixedNow},
	}
	arts := []tasks.ArtifactRef{
		{ID: "a1", Path: "/p/1", State: tasks.ArtifactReady},
		{ID: "a2", Path: "/p/2", State: tasks.ArtifactReady},
	}
	record := makeRecord(task, tasks.StatusDone, deliveries, []string{"/p/1", "/p/2"}, arts)
	reader := newTestReader(t, record)

	detail, ok, err := reader.Get(context.Background(), "task-detail")
	if err != nil || !ok {
		t.Fatalf("get: %v %v", ok, err)
	}
	if detail.DoneDeliveries != 3 || detail.FailedDeliveries != 0 || detail.UncertainDeliveries != 0 || detail.PendingDeliveries != 0 {
		t.Fatalf("detail counts inconsistent: %+v", detail)
	}
	if detail.ProgressPercent != nil {
		t.Fatal("progress must be null when unobserved")
	}
	blob, _ := json.Marshal(detail)
	var top map[string]json.RawMessage
	_ = json.Unmarshal(blob, &top)
	for _, forbiddenKey := range []string{"receipts", "media", "deliveries_detail"} {
		if _, exists := top[forbiddenKey]; exists {
			t.Fatalf("detail embeds unbounded field %q: %s", forbiddenKey, string(blob))
		}
	}

	r1, _ := reader.ListReceipts(context.Background(), "task-detail", 2, "")
	if len(r1.Items) != 2 || r1.NextCursor == "" {
		t.Fatalf("receipts page 1: len=%d next=%q", len(r1.Items), r1.NextCursor)
	}
	r2, _ := reader.ListReceipts(context.Background(), "task-detail", 2, r1.NextCursor)
	if len(r2.Items) != 1 || r2.NextCursor != "" {
		t.Fatalf("receipts page 2: len=%d next=%q", len(r2.Items), r2.NextCursor)
	}
	m1, _ := reader.ListMedia(context.Background(), "task-detail", 1, "")
	if len(m1.Items) != 1 || m1.NextCursor == "" {
		t.Fatalf("media page 1: len=%d next=%q", len(m1.Items), m1.NextCursor)
	}
	m2, _ := reader.ListMedia(context.Background(), "task-detail", 1, m1.NextCursor)
	if len(m2.Items) != 1 || m2.NextCursor != "" {
		t.Fatalf("media page 2: len=%d next=%q", len(m2.Items), m2.NextCursor)
	}
}

func TestInvalidTaskIDRejected(t *testing.T) {
	reader := newTestReader(t)
	for _, id := range []string{"", "../etc/passwd", "a/b", "https://evil", strings.Repeat("x", 200)} {
		if _, _, err := reader.Get(context.Background(), id); err != ErrInvalidID {
			t.Fatalf("invalid id %q accepted: %v", id, err)
		}
	}
	if _, err := reader.ListReceipts(context.Background(), "a/b", 20, ""); err != ErrInvalidID {
		t.Fatalf("invalid id accepted in receipts: %v", err)
	}
}

func TestOverviewMirrorsWebUI(t *testing.T) {
	now := fixedNow
	today := makeRecord(baseTask("task-today", now.Add(-time.Hour)), tasks.StatusDone, nil, []string{"/p/a.mp4"}, nil)
	yesterday := makeRecord(baseTask("task-old", now.Add(-48*time.Hour)), tasks.StatusFailed, []tasks.Delivery{
		{TargetID: "legacy:t:1", Status: tasks.DeliveryUncertain, Required: true},
	}, nil, nil)
	cleanup := makeRecord(baseTask("task-cleanup", now.Add(-time.Hour)), tasks.StatusCleanupPending, nil, []string{"/p/c.mp4"}, nil)
	reader := newTestReader(t, today, yesterday, cleanup)
	ov, err := reader.Overview(context.Background(), time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	if ov.Tasks["done"] != 1 || ov.Tasks["failed"] != 1 || ov.Tasks["cleanup_pending"] != 1 {
		t.Fatalf("task counts wrong: %+v", ov.Tasks)
	}
	if ov.TodayDone != 1 || ov.TodayFailed != 0 || ov.TodayBasis != "created_at_local" {
		t.Fatalf("today stats wrong: done=%d failed=%d basis=%s", ov.TodayDone, ov.TodayFailed, ov.TodayBasis)
	}
	// today's done task has no receipt rows, so ledger normalization yields one
	// uncertain target; yesterday contributes another => 2 total.
	if ov.MediaRetained != 2 || ov.CleanupPending != 1 || ov.UncertainTargets != 2 {
		t.Fatalf("aggregate wrong: %+v", ov)
	}
	if ov.ProgressPercent != nil {
		t.Fatal("overview progress must be null")
	}
}

func TestContextCancellation(t *testing.T) {
	reader := newTestReader(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := reader.List(ctx, Filter{}); err != context.Canceled {
		t.Fatalf("List: %v", err)
	}
	if _, err := reader.Overview(ctx, time.UTC); err != context.Canceled {
		t.Fatalf("Overview: %v", err)
	}
}

func TestLimitBoundsAndEnumValidation(t *testing.T) {
	reader := newTestReader(t)
	if _, err := reader.List(context.Background(), Filter{Limit: MaxLimit + 1}); err == nil {
		t.Fatal("limit above max accepted")
	}
	for _, f := range []Filter{{Status: "bogus"}, {Kind: "bogus"}, {TimeRange: "1y"}, {FailureKind: "bogus"}, {Site: "evil.invalid"}} {
		if _, err := reader.List(context.Background(), f); err == nil {
			t.Fatalf("invalid filter accepted: %+v", f)
		}
	}
}

func TestKeyedAliasNotBareSHA(t *testing.T) {
	a := keyedAlias([]byte("secret-one-0123456789"), "tgt_", "12345")
	b := keyedAlias([]byte("secret-two-0123456789"), "tgt_", "12345")
	if a == b {
		t.Fatal("alias not keyed by secret")
	}
	if strings.Contains(a, "12345") {
		t.Fatal("raw low-entropy id leaked into alias")
	}
}

func TestMCPReceiptProof(t *testing.T) {
	for _, p := range []string{"bilibili", "openlist"} {
		d := tasks.Delivery{Required: true, Status: tasks.DeliveryDone, ExternalID: "unverified"}
		if p == "bilibili" {
			d.Platform = tasks.PlatformBilibili
		} else {
			d.Platform = tasks.PlatformOpenList
		}
		ds := normalizedDeliveries(tasks.Record{Deliveries: []tasks.Delivery{d}})
		if countDeliveries(ds).Uncertain != 1 || requiredDeliveriesComplete(ds) {
			t.Errorf("%s unverified success", p)
		}
	}
	if requiredDeliveriesComplete([]tasks.Delivery{{Status: tasks.DeliveryFailed}}) {
		t.Error("optional failure reported complete")
	}
	var r tasks.Record
	r.Queue.State = tasks.QueueBlocked
	if safetyOf(r, nil, DeliveryCounts{Pending: 1}) != SafetyAttention {
		t.Error("blocked queue misclassified")
	}
}

func TestMCPVerifiedReceipts(t *testing.T) {
	for _, d := range []tasks.Delivery{
		{Platform: tasks.PlatformBilibili, ExternalID: "BV1xx411c7mD", ExternalURL: "https://www.bilibili.com/video/BV1xx411c7mD", RemoteState: "0"},
		{Platform: tasks.PlatformOpenList, ExternalID: "fixture", RemoteState: "verified:range_sample"},
	} {
		d.Status = tasks.DeliverySuccess
		d.Required = true
		d.ReceiptVerifiedAt = fixedNow
		ds := normalizedDeliveries(tasks.Record{Deliveries: []tasks.Delivery{d}})
		if countDeliveries(ds).Done != 1 || !requiredDeliveriesComplete(ds) {
			t.Errorf("verified %s receipt lost", d.Platform)
		}
	}
}

type largeWalkingSource struct {
	fixtureSource
}

func (largeWalkingSource) Records() []tasks.Record {
	panic("full task snapshot requested")
}

func (largeWalkingSource) WalkRecords(ctx context.Context, visit func(tasks.Record) bool) error {
	for i := 0; i < MaxScanBounds+1; i++ {
		record := tasks.Record{
			ID: fmt.Sprintf("task-%05d", i), Status: tasks.StatusPending,
			CreatedAt: fixedNow.Add(time.Duration(i-MaxScanBounds-1) * time.Second),
		}
		if ctx.Err() != nil || !visit(record) {
			break
		}
	}
	return ctx.Err()
}

func TestListAndOverviewWalkBeyondSnapshotBound(t *testing.T) {
	r := newTestReader(t)
	r.source = largeWalkingSource{}
	ctx := context.Background()
	page, err := r.List(ctx, Filter{Limit: 1})
	if err != nil || page.Total != MaxScanBounds+1 || len(page.Items) != 1 ||
		page.Items[0].TaskID != fmt.Sprintf("task-%05d", MaxScanBounds) || page.NextCursor == "" {
		t.Fatalf("first page %+v, error %v", page, err)
	}
	next, err := r.List(ctx, Filter{Limit: 1, Cursor: page.NextCursor})
	if err != nil || next.Total != page.Total || len(next.Items) != 1 ||
		next.Items[0].TaskID != fmt.Sprintf("task-%05d", MaxScanBounds-1) {
		t.Fatalf("next page %+v, error %v", next, err)
	}
	overview, err := r.Overview(ctx, time.UTC)
	if err != nil || overview.Tasks["pending"] != MaxScanBounds+1 {
		t.Fatalf("overview %+v, error %v", overview, err)
	}
}
