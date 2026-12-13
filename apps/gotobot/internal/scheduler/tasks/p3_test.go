package tasks

import (
	"path/filepath"
	"testing"
	"time"
)

func TestRecordingLifecycleIsIdempotentAndFreezesDeliveryDependencies(t *testing.T) {
	now := time.Date(2026, 7, 19, 3, 0, 0, 0, time.UTC)
	record := NewRecordingRecord(RecordingInput{
		ID:         "rec-1",
		RoomKey:    "room_demo_28",
		RoomName:   "Demo",
		GroupName:  "group-a",
		FileName:   "room_demo_28_20260719_110000.mp4",
		RecordedAt: now,
		Route: RouteSnapshot{
			Mode: RouteSerial,
			Deliveries: []DeliverySpec{
				{ID: "telegram:main", Platform: PlatformTelegram, AccountID: "main", Required: true, Configured: true},
				{ID: "bilibili:default", Platform: PlatformBilibili, AccountID: "default", Required: false, DependsOn: []string{"telegram:main"}, Configured: true},
			},
		},
	})
	if record.P3 == nil || record.P3.SchemaVersion != P3SchemaVersion {
		t.Fatalf("record p3 = %#v", record.P3)
	}
	if record.Task.Kind != KindRecording || record.P3.SourceState != SourceDetected {
		t.Fatalf("record source = %#v task=%#v", record.P3, record.Task)
	}

	ledger, err := NewLedger(filepath.Join(t.TempDir(), "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, existing, err := ledger.CreateOrGet(record); err != nil || existing {
		t.Fatalf("create recording: existing=%t err=%v", existing, err)
	}

	event := RecordingEvent{ID: "event-recording", State: SourceRecording, At: now.Add(time.Minute)}
	updated, applied, err := ledger.ApplyRecordingEvent("rec-1", event)
	if err != nil || !applied || updated.P3.SourceState != SourceRecording {
		t.Fatalf("apply event: applied=%t err=%v record=%#v", applied, err, updated.P3)
	}
	updated, applied, err = ledger.ApplyRecordingEvent("rec-1", event)
	if err != nil || applied || updated.P3.SourceState != SourceRecording {
		t.Fatalf("duplicate event: applied=%t err=%v record=%#v", applied, err, updated.P3)
	}

	// The artifact must exist before the retention window can start, so the
	// realistic flow sends file_ready before any delivery is completed.
	if _, applied, err := ledger.ApplyRecordingEvent("rec-1", RecordingEvent{
		ID: "event-ready", State: SourceFileReady, At: now.Add(2 * time.Minute),
	}); err != nil || !applied {
		t.Fatalf("apply file_ready: applied=%t err=%v", applied, err)
	}

	if _, _, err := ledger.ClaimRecordingDelivery("rec-1", "bilibili:default", "worker-1", now, time.Hour); err == nil {
		t.Fatal("bilibili claimed before required Telegram delivery")
	}
	if _, _, err := ledger.ClaimRecordingDelivery("rec-1", "telegram:main", "worker-1", now, time.Hour); err != nil {
		t.Fatalf("claim telegram: %v", err)
	}
	updated, err = ledger.CompleteRecordingDelivery("rec-1", "telegram:main", "worker-1", DeliverySuccess, "tg-msg-1", "https://t.me/c/1", "", now.Add(2*time.Minute))
	if err != nil || updated.P3.Deliveries[0].Status != DeliverySuccess || updated.P3.RetentionUntil.IsZero() {
		t.Fatalf("complete telegram: err=%v p3=%#v", err, updated.P3)
	}
	if _, _, err := ledger.ClaimRecordingDelivery("rec-1", "bilibili:default", "worker-1", now.Add(3*time.Minute), time.Hour); err != nil {
		t.Fatalf("claim bilibili after telegram: %v", err)
	}
}

func TestRecordingTitleTemplateAndRetentionExpiry(t *testing.T) {
	now := time.Date(2026, 7, 19, 3, 0, 0, 0, time.UTC)
	title := RenderRecordingTitle("{group_name} {room_name} {recorded_at} {room_key} {title}", RecordingInput{
		RoomKey: "room_demo_28", RoomName: "Demo", GroupName: "Group", RecordedAt: now,
	}, 20)
	if len([]rune(title)) > 20 || title == "" {
		t.Fatalf("title=%q", title)
	}

	record := NewRecordingRecord(RecordingInput{
		ID: "rec-2", RoomKey: "room_demo_28", FileName: "video.mp4", RecordedAt: now,
		Route: RouteSnapshot{Deliveries: []DeliverySpec{
			{ID: "telegram:main", Platform: PlatformTelegram, Required: true, Configured: true},
			{ID: "bilibili:default", Platform: PlatformBilibili, Required: false, DependsOn: []string{"telegram:main"}, Configured: true},
		}},
	})
	ledger, err := NewLedger(filepath.Join(t.TempDir(), "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := ledger.CreateOrGet(record); err != nil {
		t.Fatal(err)
	}
	// The retention window is anchored to the artifact, so the source must
	// actually reach file_ready before any delivery can start its clock.
	for _, event := range []RecordingEvent{
		{ID: "event-recording", State: SourceRecording, At: now},
		{ID: "event-ready", State: SourceFileReady, At: now},
	} {
		if _, applied, err := ledger.ApplyRecordingEvent("rec-2", event); err != nil || !applied {
			t.Fatalf("apply %s: applied=%t err=%v", event.State, applied, err)
		}
	}
	if _, _, err := ledger.ClaimRecordingDelivery("rec-2", "telegram:main", "worker-1", now, time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.CompleteRecordingDelivery("rec-2", "telegram:main", "worker-1", DeliverySuccess, "tg-msg-2", "", "", now); err != nil {
		t.Fatal(err)
	}
	updated, err := ledger.ExpireRecordingDeliveries("rec-2", now.Add(2*time.Hour+time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	for _, delivery := range updated.P3.Deliveries {
		if delivery.Platform == PlatformBilibili && delivery.Status != DeliverySkipped {
			t.Fatalf("optional delivery after retention = %#v", delivery)
		}
	}
	if updated.P3.State != P3Cleaned || updated.Status != StatusCleaned {
		t.Fatalf("retention state = %s status=%s", updated.P3.State, updated.Status)
	}
}

func TestRecordingLeaseExpiryAllowsTakeoverButUncertainCannotAutoRetry(t *testing.T) {
	now := time.Date(2026, 7, 19, 3, 0, 0, 0, time.UTC)
	record := NewRecordingRecord(RecordingInput{ID: "rec-lease", Route: RouteSnapshot{Deliveries: []DeliverySpec{{ID: "telegram:main", Platform: PlatformTelegram, Required: true, Configured: true}}}})
	ledger, err := NewLedger(filepath.Join(t.TempDir(), "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := ledger.CreateOrGet(record); err != nil {
		t.Fatal(err)
	}
	// A claim requires an artifact to upload, so the source must reach
	// file_ready before the lease behaviour below can be exercised at all.
	for _, event := range []RecordingEvent{
		{ID: "event-recording", State: SourceRecording, At: now},
		{ID: "event-ready", State: SourceFileReady, At: now},
	} {
		if _, applied, err := ledger.ApplyRecordingEvent("rec-lease", event); err != nil || !applied {
			t.Fatalf("apply %s: applied=%t err=%v", event.State, applied, err)
		}
	}
	if _, _, err := ledger.ClaimRecordingDelivery("rec-lease", "telegram:main", "worker-a", now, time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ledger.ClaimRecordingDelivery("rec-lease", "telegram:main", "worker-b", now.Add(30*time.Minute), time.Hour); err == nil {
		t.Fatal("active lease was taken over")
	}
	if _, _, err := ledger.ClaimRecordingDelivery("rec-lease", "telegram:main", "worker-b", now.Add(2*time.Hour), time.Hour); err != nil {
		t.Fatalf("expired lease takeover: %v", err)
	}
	if _, err := ledger.CompleteRecordingDelivery("rec-lease", "telegram:main", "worker-b", DeliveryUncertain, "", "", "connection lost after submit", now.Add(2*time.Hour+time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ledger.ClaimRecordingDelivery("rec-lease", "telegram:main", "worker-c", now.Add(4*time.Hour), time.Hour); err == nil {
		t.Fatal("uncertain delivery was auto-retried")
	}
}

func TestP3RejectsInvalidWorkersTransitionsAndMissingDependencies(t *testing.T) {
	now := time.Date(2026, 7, 19, 3, 0, 0, 0, time.UTC)
	record := NewRecordingRecord(RecordingInput{ID: "rec-invalid", Route: RouteSnapshot{Deliveries: []DeliverySpec{{ID: "bilibili:main", Platform: PlatformBilibili, DependsOn: []string{"missing"}, Configured: true}}}})
	ledger, err := NewLedger(filepath.Join(t.TempDir(), "ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := ledger.CreateOrGet(record); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ledger.ClaimRecordingDelivery("rec-invalid", "bilibili:main", "", now, time.Hour); err == nil {
		t.Fatal("empty worker accepted")
	}
	if _, applied, err := ledger.ApplyRecordingEvent("rec-invalid", RecordingEvent{ID: "e1", State: SourceFileReady, At: now}); err == nil || applied {
		t.Fatal("invalid source transition accepted")
	}
	// The dependency check is only reachable once the artifact exists, so the
	// source has to be driven to file_ready before the claim below can prove
	// that a missing dependency is what rejects it.
	for _, event := range []RecordingEvent{
		{ID: "e2", State: SourceRecording, At: now},
		{ID: "e3", State: SourceFileReady, At: now},
	} {
		if _, applied, err := ledger.ApplyRecordingEvent("rec-invalid", event); err != nil || !applied {
			t.Fatalf("apply %s: applied=%t err=%v", event.State, applied, err)
		}
	}
	if _, _, err := ledger.ClaimRecordingDelivery("rec-invalid", "bilibili:main", "worker", now, time.Hour); err == nil {
		t.Fatal("missing dependency accepted")
	}
}

func TestRecordingKeepsCustomDeliveriesWhenRouteVersionIsOmitted(t *testing.T) {
	record := NewRecordingRecord(RecordingInput{ID: "rec-custom", Route: RouteSnapshot{Deliveries: []DeliverySpec{{ID: "telegram:custom", Platform: PlatformTelegram, AccountID: "custom", Required: true, Configured: true}}}})
	if len(record.P3.Route.Deliveries) != 1 || record.P3.Route.Deliveries[0].ID != "telegram:custom" {
		t.Fatalf("custom route overwritten: %#v", record.P3.Route)
	}
}

// newRecordingFixture creates a recording with exactly the supplied route and
// drives it to file_ready, the state every delivery test starts from. The route
// version is set explicitly so an intentionally empty route is preserved
// instead of being replaced by the default snapshot.
func newRecordingFixture(t *testing.T, id string, specs []DeliverySpec) (*Ledger, time.Time) {
	t.Helper()
	now := time.Date(2026, 7, 19, 3, 0, 0, 0, time.UTC)
	record := NewRecordingRecord(RecordingInput{
		ID:         id,
		RoomKey:    "rt_test",
		RoomName:   "Test",
		FileName:   "video.mp4",
		RecordedAt: now,
		Route:      RouteSnapshot{Version: P3SchemaVersion, Mode: RouteSerial, Deliveries: specs},
	})
	ledger, err := NewLedger(filepath.Join(t.TempDir(), "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := ledger.CreateOrGet(record); err != nil {
		t.Fatal(err)
	}
	for _, event := range []RecordingEvent{
		{ID: "e-recording", State: SourceRecording, At: now.Add(time.Minute)},
		{ID: "e-ready", State: SourceFileReady, At: now.Add(2 * time.Minute)},
	} {
		if _, applied, err := ledger.ApplyRecordingEvent(id, event); err != nil || !applied {
			t.Fatalf("apply %s: applied=%t err=%v", event.State, applied, err)
		}
	}
	return ledger, now
}

// completeDelivery claims and finishes one frozen delivery target.
func completeDelivery(t *testing.T, ledger *Ledger, recordID, deliveryID string, outcome DeliveryStatus, at time.Time) Record {
	t.Helper()
	if _, _, err := ledger.ClaimRecordingDelivery(recordID, deliveryID, "worker-1", at, time.Hour); err != nil {
		t.Fatalf("claim %s: %v", deliveryID, err)
	}
	updated, err := ledger.CompleteRecordingDelivery(recordID, deliveryID, "worker-1", outcome, "", "", "", at.Add(time.Minute))
	if err != nil {
		t.Fatalf("complete %s: %v", deliveryID, err)
	}
	return updated
}

func assertP3Finished(t *testing.T, record Record, context string) {
	t.Helper()
	if record.P3 == nil {
		t.Fatalf("%s: p3 record is nil", context)
	}
	if record.P3.State != P3Retention || record.Status != StatusDone {
		t.Fatalf("%s: state=%s status=%s, want retention/done", context, record.P3.State, record.Status)
	}
	if record.P3.RetentionUntil.IsZero() {
		t.Fatalf("%s: retention clock never started", context)
	}
}

// TestP3SinglePlatformRoutesAllFinish covers the platform matrix: completion must
// be decided by the route, not by Telegram. A Bilibili-only or AcFun-only route
// previously stayed file_ready/pending forever because only a Telegram success
// could start retention.
func TestP3SinglePlatformRoutesAllFinish(t *testing.T) {
	cases := []struct {
		name       string
		deliveryID string
		spec       DeliverySpec
	}{
		{"telegram-only", "telegram:main", DeliverySpec{ID: "telegram:main", Platform: PlatformTelegram, AccountID: "main", Required: true, Configured: true}},
		{"bilibili-only", "bilibili:default", DeliverySpec{ID: "bilibili:default", Platform: PlatformBilibili, AccountID: "default", Required: true, Configured: true}},
		{"acfun-only", "acfun:default", DeliverySpec{ID: "acfun:default", Platform: PlatformAcfun, AccountID: "default", Required: true, Configured: true}},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			ledger, now := newRecordingFixture(t, "rec-"+testCase.name, []DeliverySpec{testCase.spec})
			updated := completeDelivery(t, ledger, "rec-"+testCase.name, testCase.deliveryID, DeliverySuccess, now.Add(5*time.Minute))
			assertP3Finished(t, updated, testCase.name)
			if updated.Warning != "" {
				t.Fatalf("%s: warning = %q, want empty", testCase.name, updated.Warning)
			}
		})
	}
}

// TestP3RouteWithTelegramDisabledFinishesOnBilibili covers an explicitly
// disabled Telegram target that must not be treated as a pending obligation.
func TestP3RouteWithTelegramDisabledFinishesOnBilibili(t *testing.T) {
	ledger, now := newRecordingFixture(t, "rec-tg-off", []DeliverySpec{
		{ID: "telegram:main", Platform: PlatformTelegram, AccountID: "main", Configured: false},
		{ID: "bilibili:default", Platform: PlatformBilibili, AccountID: "default", Required: true, Configured: true},
	})
	updated := completeDelivery(t, ledger, "rec-tg-off", "bilibili:default", DeliverySuccess, now.Add(5*time.Minute))
	assertP3Finished(t, updated, "telegram disabled")
	for _, delivery := range updated.P3.Deliveries {
		if delivery.ID() == "telegram:main" && delivery.Status != DeliveryUnconfigured {
			t.Fatalf("disabled telegram target = %#v", delivery)
		}
	}
}

// TestP3OptionalOnlyRouteWaitsForItsUpload is the guard against the opposite
// bug: a route whose only target is optional must not be reported as finished
// just because no target is marked required.
func TestP3OptionalOnlyRouteWaitsForItsUpload(t *testing.T) {
	ledger, now := newRecordingFixture(t, "rec-opt", []DeliverySpec{
		{ID: "bilibili:default", Platform: PlatformBilibili, AccountID: "default", Configured: true},
	})
	record, found := ledger.Get("rec-opt")
	if !found {
		t.Fatal("record missing")
	}
	if record.P3.State == P3Retention || record.Status == StatusDone {
		t.Fatalf("optional-only route finished before its upload ran: state=%s status=%s", record.P3.State, record.Status)
	}
	if record.P3.State != P3Waiting || record.Status != StatusPending {
		t.Fatalf("optional-only state = %s status=%s, want waiting/pending", record.P3.State, record.Status)
	}
	// It must still be claimable, otherwise the route could never settle.
	if _, _, err := ledger.ClaimRecordingDelivery("rec-opt", "bilibili:default", "worker-1", now.Add(5*time.Minute), time.Hour); err != nil {
		t.Fatalf("optional target must stay claimable: %v", err)
	}
}

// TestP3OptionalOnlyRouteFinishesAfterItsUpload is the other half of the
// optional-only requirement.
func TestP3OptionalOnlyRouteFinishesAfterItsUpload(t *testing.T) {
	ledger, now := newRecordingFixture(t, "rec-opt-done", []DeliverySpec{
		{ID: "bilibili:default", Platform: PlatformBilibili, AccountID: "default", Configured: true},
	})
	updated := completeDelivery(t, ledger, "rec-opt-done", "bilibili:default", DeliverySuccess, now.Add(5*time.Minute))
	assertP3Finished(t, updated, "optional-only after upload")
	if updated.Warning != "" {
		t.Fatalf("warning = %q, want empty", updated.Warning)
	}
}

// TestP3EmptyRouteReachesExplicitTerminalState pins the chosen semantics for a
// route with no configured target at all: an observable done-with-warning, not
// a permanent pending record and not a fake successful upload.
func TestP3EmptyRouteReachesExplicitTerminalState(t *testing.T) {
	ledger, _ := newRecordingFixture(t, "rec-empty", nil)
	record, found := ledger.Get("rec-empty")
	if !found {
		t.Fatal("record missing")
	}
	if record.P3.State != P3Retention || record.Status != StatusDone {
		t.Fatalf("empty route state = %s status=%s, want retention/done", record.P3.State, record.Status)
	}
	if record.Warning != WarningNoDeliveryTarget {
		t.Fatalf("empty route warning = %q, want %q", record.Warning, WarningNoDeliveryTarget)
	}
	if len(record.P3.Deliveries) != 0 {
		t.Fatalf("empty route deliveries = %#v", record.P3.Deliveries)
	}
}

// TestP3FailureSemanticsAreUnchanged keeps the existing required-failure and
// uncertainty rules intact while optional failures stay warnings.
func TestP3FailureSemanticsAreUnchanged(t *testing.T) {
	required := DeliverySpec{ID: "telegram:main", Platform: PlatformTelegram, Required: true, Configured: true}

	ledger, now := newRecordingFixture(t, "rec-fail", []DeliverySpec{required})
	failed := completeDelivery(t, ledger, "rec-fail", "telegram:main", DeliveryFailure, now.Add(5*time.Minute))
	if failed.P3.State != P3Failed || failed.Status != StatusFailed {
		t.Fatalf("required failure state = %s status=%s", failed.P3.State, failed.Status)
	}

	ledgerUncertain, nowUncertain := newRecordingFixture(t, "rec-uncertain", []DeliverySpec{required})
	uncertain := completeDelivery(t, ledgerUncertain, "rec-uncertain", "telegram:main", DeliveryUncertain, nowUncertain.Add(5*time.Minute))
	if uncertain.P3.State != P3Uncertain || uncertain.Status != StatusFailed {
		t.Fatalf("uncertain state = %s status=%s", uncertain.P3.State, uncertain.Status)
	}

	// An optional failure must not fail an otherwise finished route.
	ledgerOptional, nowOptional := newRecordingFixture(t, "rec-opt-fail", []DeliverySpec{
		required,
		{ID: "bilibili:default", Platform: PlatformBilibili, Configured: true, DependsOn: []string{"telegram:main"}},
	})
	afterTelegram := completeDelivery(t, ledgerOptional, "rec-opt-fail", "telegram:main", DeliverySuccess, nowOptional.Add(5*time.Minute))
	if afterTelegram.Status != StatusPending {
		t.Fatalf("route with a claimable optional target must stay pending, got %s", afterTelegram.Status)
	}
	afterOptionalFailure := completeDelivery(t, ledgerOptional, "rec-opt-fail", "bilibili:default", DeliveryFailure, nowOptional.Add(10*time.Minute))
	assertP3Finished(t, afterOptionalFailure, "optional failure")
}

// TestP3RetentionExpirySettlesAnOptionalTargetThatNeverRan proves the retention
// clock gives a route a way out when an optional target is never picked up. If
// the clock only started on Telegram success this record would sit pending
// forever with nothing able to settle it.
func TestP3RetentionExpirySettlesAnOptionalTargetThatNeverRan(t *testing.T) {
	ledger, now := newRecordingFixture(t, "rec-expire", []DeliverySpec{
		{ID: "telegram:main", Platform: PlatformTelegram, Required: true, Configured: true},
		{ID: "bilibili:default", Platform: PlatformBilibili, Configured: true, DependsOn: []string{"telegram:main"}},
	})
	afterTelegram := completeDelivery(t, ledger, "rec-expire", "telegram:main", DeliverySuccess, now.Add(5*time.Minute))
	if afterTelegram.Status != StatusPending {
		t.Fatalf("route with a claimable optional target must stay pending, got %s", afterTelegram.Status)
	}
	if afterTelegram.P3.RetentionUntil.IsZero() {
		t.Fatal("retention clock must be running before the optional target is picked up")
	}

	cleaned, err := ledger.ExpireRecordingDeliveries("rec-expire", afterTelegram.P3.RetentionUntil.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if cleaned.Status != StatusCleaned || cleaned.P3.State != P3Cleaned {
		t.Fatalf("after retention expiry state = %s status=%s, want cleaned", cleaned.P3.State, cleaned.Status)
	}
	for _, delivery := range cleaned.P3.Deliveries {
		if delivery.ID() == "bilibili:default" && delivery.Status != DeliverySkipped {
			t.Fatalf("optional delivery after expiry = %#v", delivery)
		}
	}
}

// TestP3RetentionClockStartsAtFileReadyNotRecording pins the retention start
// point to the artifact, not to the recording.
//
// A real AccountStore route can legitimately have no required delivery: once
// Telegram is disabled the route becomes Bilibili-only with
// Required == false. Starting the clock while the source is still recording
// would let a 3 hour recording expire a 2 hour retention window before the file
// even exists, so the optional target would be skipped for content that was
// never available to upload.
func TestP3RetentionClockStartsAtFileReadyNotRecording(t *testing.T) {
	t0 := time.Date(2026, 7, 19, 3, 0, 0, 0, time.UTC)
	ledger, err := NewLedger(filepath.Join(t.TempDir(), "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	record := NewRecordingRecord(RecordingInput{
		ID:         "rec-retention-origin",
		RoomKey:    "rt_test",
		RoomName:   "Test",
		FileName:   "video.mp4",
		RecordedAt: t0,
		Route: RouteSnapshot{
			Version: P3SchemaVersion,
			Mode:    RouteSerial,
			Deliveries: []DeliverySpec{{
				ID:         "bilibili:default",
				Platform:   PlatformBilibili,
				AccountID:  "default",
				Required:   false,
				Configured: true,
			}},
		},
	})
	if _, _, err := ledger.CreateOrGet(record); err != nil {
		t.Fatal(err)
	}

	// Only the recording event is delivered first. The file does not exist yet,
	// so the retention window must not be running.
	recording, applied, err := ledger.ApplyRecordingEvent("rec-retention-origin", RecordingEvent{
		ID: "e-recording", State: SourceRecording, At: t0.Add(time.Minute),
	})
	if err != nil || !applied {
		t.Fatalf("apply recording: applied=%t err=%v", applied, err)
	}
	if !recording.P3.RetentionUntil.IsZero() {
		t.Fatalf("retention started while still recording: %s", recording.P3.RetentionUntil)
	}
	if recording.P3.State != P3Recording {
		t.Fatalf("state while recording = %s, want %s", recording.P3.State, P3Recording)
	}

	// A long recording: the file only becomes ready three hours later.
	ready, applied, err := ledger.ApplyRecordingEvent("rec-retention-origin", RecordingEvent{
		ID: "e-ready", State: SourceFileReady, At: t0.Add(3 * time.Hour),
	})
	if err != nil || !applied {
		t.Fatalf("apply file_ready: applied=%t err=%v", applied, err)
	}
	want := t0.Add(3 * time.Hour).Add(p3RetentionWindow)
	if !ready.P3.RetentionUntil.Equal(want) {
		t.Fatalf("retention until = %s, want %s (file_ready + %s)",
			ready.P3.RetentionUntil, want, p3RetentionWindow)
	}
}

// TestRecordingDeliveryCannotBeClaimedBeforeFileReady pins the claim guard to the
// artifact's availability rather than to the delivery's own bookkeeping.
//
// A claim is the start of an upload attempt, and there is nothing to upload until
// the file exists. A route with only optional targets (Telegram disabled) has no
// required obligation holding the record back, so without this guard a worker
// could claim the Bilibili delivery while the source is still recording and begin
// uploading a file that is still being written.
func TestRecordingDeliveryCannotBeClaimedBeforeFileReady(t *testing.T) {
	t0 := time.Date(2026, 7, 19, 3, 0, 0, 0, time.UTC)
	ledger, err := NewLedger(filepath.Join(t.TempDir(), "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	record := NewRecordingRecord(RecordingInput{
		ID:         "rec-claim-guard",
		RoomKey:    "rt_test",
		RoomName:   "Test",
		FileName:   "video.mp4",
		RecordedAt: t0,
		Route: RouteSnapshot{
			Version: P3SchemaVersion,
			Mode:    RouteSerial,
			Deliveries: []DeliverySpec{{
				ID:         "bilibili:default",
				Platform:   PlatformBilibili,
				Configured: true,
			}},
		},
	})
	if _, _, err := ledger.CreateOrGet(record); err != nil {
		t.Fatal(err)
	}

	// detected: nothing has been recorded yet.
	if _, _, err := ledger.ClaimRecordingDelivery(
		"rec-claim-guard", "bilibili:default", "worker-a", t0.Add(time.Minute), 10*time.Minute,
	); err == nil {
		t.Fatal("claim succeeded while the source was still detected")
	}

	// recording: the file is being written right now.
	if _, _, err := ledger.ApplyRecordingEvent("rec-claim-guard", RecordingEvent{
		ID: "e-recording", State: SourceRecording, At: t0.Add(2 * time.Minute),
	}); err != nil {
		t.Fatalf("apply recording: %v", err)
	}
	if _, _, err := ledger.ClaimRecordingDelivery(
		"rec-claim-guard", "bilibili:default", "worker-a", t0.Add(3*time.Minute), 10*time.Minute,
	); err == nil {
		t.Fatal("claim succeeded while the source was still recording")
	}

	// file_ready: the artifact now exists, so the optional target is claimable.
	if _, _, err := ledger.ApplyRecordingEvent("rec-claim-guard", RecordingEvent{
		ID: "e-ready", State: SourceFileReady, At: t0.Add(4 * time.Minute),
	}); err != nil {
		t.Fatalf("apply file_ready: %v", err)
	}
	claimedRecord, delivery, err := ledger.ClaimRecordingDelivery(
		"rec-claim-guard", "bilibili:default", "worker-a", t0.Add(5*time.Minute), 10*time.Minute,
	)
	if err != nil {
		t.Fatalf("claim after file_ready: %v", err)
	}
	if delivery.Status != DeliveryUploading {
		t.Fatalf("claimed delivery status = %s, want %s", delivery.Status, DeliveryUploading)
	}
	if delivery.LeaseID != "worker-a" {
		t.Fatalf("claimed lease id = %q, want worker-a", delivery.LeaseID)
	}
	if claimedRecord.P3.State != P3Uploading {
		t.Fatalf("p3 state after claim = %s, want %s", claimedRecord.P3.State, P3Uploading)
	}
}

// TestRecordingHeartbeatRejectsExpiredLease keeps the two lease operations
// consistent. CompleteRecordingDelivery already refuses a lease that has
// expired, so a heartbeat must not be able to resurrect one: otherwise a worker
// that lost its lease could keep an upload alive indefinitely without ever
// passing through the claim path that a takeover depends on.
func TestRecordingHeartbeatRejectsExpiredLease(t *testing.T) {
	now := time.Date(2026, 7, 19, 3, 0, 0, 0, time.UTC)
	ledger, err := NewLedger(filepath.Join(t.TempDir(), "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	record := NewRecordingRecord(RecordingInput{
		ID:         "rec-heartbeat",
		RoomKey:    "rt_test",
		RoomName:   "Test",
		FileName:   "video.mp4",
		RecordedAt: now,
		Route: RouteSnapshot{
			Version:    P3SchemaVersion,
			Mode:       RouteSerial,
			Deliveries: []DeliverySpec{{ID: "bilibili:default", Platform: PlatformBilibili, Configured: true}},
		},
	})
	if _, _, err := ledger.CreateOrGet(record); err != nil {
		t.Fatal(err)
	}
	for _, event := range []RecordingEvent{
		{ID: "e-recording", State: SourceRecording, At: now},
		{ID: "e-ready", State: SourceFileReady, At: now},
	} {
		if _, applied, err := ledger.ApplyRecordingEvent("rec-heartbeat", event); err != nil || !applied {
			t.Fatalf("apply %s: applied=%t err=%v", event.State, applied, err)
		}
	}

	const lease = 10 * time.Minute
	_, delivery, err := ledger.ClaimRecordingDelivery("rec-heartbeat", "bilibili:default", "worker-a", now, lease)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if delivery.Status != DeliveryUploading {
		t.Fatalf("claimed status = %s, want %s", delivery.Status, DeliveryUploading)
	}
	leaseUntil := delivery.LeaseUntil
	if !leaseUntil.Equal(now.Add(lease)) {
		t.Fatalf("lease until = %s, want %s", leaseUntil, now.Add(lease))
	}

	// One second past the deadline the lease is gone, so a heartbeat must not
	// hand it back.
	if _, err := ledger.HeartbeatRecordingDelivery(
		"rec-heartbeat", "bilibili:default", "worker-a", leaseUntil.Add(time.Second), lease,
	); err == nil {
		t.Fatal("heartbeat renewed an expired lease")
	}

	stale, found := ledger.Get("rec-heartbeat")
	if !found {
		t.Fatal("record disappeared after the rejected heartbeat")
	}
	for _, item := range stale.P3.Deliveries {
		if item.ID() != "bilibili:default" {
			continue
		}
		if !item.LeaseUntil.Equal(leaseUntil) {
			t.Fatalf("rejected heartbeat extended the lease to %s, want it unchanged at %s", item.LeaseUntil, leaseUntil)
		}
		if item.LeaseID != "worker-a" {
			t.Fatalf("lease id after the rejected heartbeat = %q, want worker-a", item.LeaseID)
		}
		if item.Status != DeliveryUploading {
			t.Fatalf("status after the rejected heartbeat = %s, want %s", item.Status, DeliveryUploading)
		}
	}

	// The expired lease is still takeable, which is the point of refusing the
	// heartbeat instead of silently extending it.
	takeoverAt := leaseUntil.Add(2 * time.Second)
	takenOver, _, err := ledger.ClaimRecordingDelivery("rec-heartbeat", "bilibili:default", "worker-b", takeoverAt, lease)
	if err != nil {
		t.Fatalf("takeover after expiry: %v", err)
	}
	for _, item := range takenOver.P3.Deliveries {
		if item.ID() != "bilibili:default" {
			continue
		}
		if item.LeaseID != "worker-b" {
			t.Fatalf("takeover lease id = %q, want worker-b", item.LeaseID)
		}
		if want := takeoverAt.Add(lease); !item.LeaseUntil.Equal(want) {
			t.Fatalf("takeover lease until = %s, want %s", item.LeaseUntil, want)
		}
	}
}
