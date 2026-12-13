package ops

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gotobot/internal/collector"
	"gotobot/internal/collector/migration"
	"gotobot/internal/collector/socialfeed"
	collectorx "gotobot/internal/collector/x"
	deliveryruntime "gotobot/internal/delivery"
	"gotobot/internal/media/processrun"
	"gotobot/internal/scheduler/queue"
	"gotobot/internal/scheduler/taskqueue"
	"gotobot/internal/scheduler/tasks"
	taskworker "gotobot/internal/scheduler/worker"
)

func TestNativeXAccountOwnershipUsesCanonicalBindings(t *testing.T) {
	const canonicalPeople = `
people:
  - id: fixture-person
    display_name: Fixture
    bindings:
      - id: fixture-pilot
        source_id: fixture-x-pilot
        platform: x
        account_id: "123456789012"
        handle: alice
      - id: fixture-monitor
        source_id: fixture-x-monitor
        platform: x
        account_id: "234567890123"
        handle: bob
`
	const canonical = canonicalPeople + `
targets:
  - name: Fixture shadow
    x_username: alice
`
	pilot := Source{ID: "fixture-x-pilot", Platform: "x", AccountID: "123456789012", TargetURL: "https://x.com/alice", StartDate: "2026-11-25T12:00:00Z"}
	monitor := Source{ID: "fixture-x-monitor", Platform: "x", AccountID: "234567890123", TargetURL: "https://x.com/bob"}
	for _, tc := range []struct {
		name, body string
		source     Source
		want       string
	}{
		{"canonical legacy owner by default", canonical, pilot, "legacy_owner_conflict"},
		{"one account awarded to Go", "x:\n  native_owner_account_ids: ['123456789012']\n" + canonical, pilot, ""},
		{"claim without handoff cutoff", "x:\n  native_owner_account_ids: ['123456789012']\n" + canonical, Source{ID: pilot.ID, Platform: "x", AccountID: pilot.AccountID, TargetURL: pilot.TargetURL}, "legacy_ownership_unverified"},
		{"explicit claim needs cutoff even with legacy disabled", "x:\n  enabled: false\n  native_owner_account_ids: ['123456789012']\n" + canonical, Source{ID: pilot.ID, Platform: "x", AccountID: pilot.AccountID, TargetURL: pilot.TargetURL}, "legacy_ownership_unverified"},
		{"another account stays with Monitor", "x:\n  native_owner_account_ids: ['123456789012']\n" + canonical, monitor, "legacy_owner_conflict"},
		{"legacy top-level switch takes precedence", "x_enabled: true\nx:\n  enabled: false\n" + canonical, pilot, "legacy_owner_conflict"},
		{"account selector cannot claim legacy fallback", "x:\n  native_owner_account_ids: ['123456789012']\ntargets: [{x_username: alice}]\n", pilot, "legacy_ownership_unverified"},
		{"malformed selector", "x:\n  native_owner_account_ids: [123456789012]\n" + canonical, pilot, "legacy_ownership_unverified"},
		{"profile mismatch", "x:\n  native_owner_account_ids: ['123456789012']\n" + canonical, Source{ID: pilot.ID, Platform: "x", AccountID: pilot.AccountID, TargetURL: "https://x.com/other"}, "legacy_ownership_unverified"},
		{"other binding matches the same handle", "x:\n  native_owner_account_ids: ['123456789012']\n" + canonicalPeople + "      - id: fixture-alias\n        platform: x\n        account_id: '345678901234'\n        handle: alice\n", pilot, "legacy_owner_conflict"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "monitor.yaml")
			if err := os.WriteFile(path, []byte(tc.body), 0600); err != nil {
				t.Fatal(err)
			}
			d := NewDashboard(nil, "")
			targets, err := NewSourcesTargetsStore(path)
			if err != nil {
				t.Fatal(err)
			}
			xSources, err := NewSourcesXStore(path)
			if err != nil {
				t.Fatal(err)
			}
			d.SetSourcesTargetsStore(targets)
			d.SetSourcesXStore(xSources)
			if got := d.nativeLegacyOwnerBlock(tc.source); got != tc.want {
				t.Fatalf("ownership = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestXCutoverPersistsBaselineDiscoveryAndQueuedDeliveryAcrossRestart(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "monitor.yaml")
	registryPath := filepath.Join(dir, "sources.json")
	ledgerPath := filepath.Join(dir, "ledger.json")
	archivePath := filepath.Join(dir, "archive.json")
	statePath := filepath.Join(dir, "collector-state.json")
	mediaPath := filepath.Join(dir, "media")
	const account = "123456789012"
	const profileURL = "https://x.com/alice"
	sourceKey := "x:" + account

	now := time.Now().UTC()
	configuredCutoff := now.Add(-2 * time.Hour).Format(time.RFC3339)
	registry, err := OpenSourceRegistry(registryPath, RegistryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	source, err := registry.Create(Source{Platform: "x", AccountID: account, TargetURL: profileURL, StartDate: configuredCutoff, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	writeMonitor := func(claimed bool) {
		t.Helper()
		body := fmt.Sprintf("people:\n  - id: fixture-person\n    display_name: Fixture\n    bindings:\n      - id: fixture-binding\n        source_id: %s\n        platform: x\n        account_id: %q\n        handle: alice\n", source.ID, account)
		if claimed {
			body += fmt.Sprintf("x:\n  native_owner_account_ids: [%q]\n", account)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeMonitor(false)

	accounts, err := NewAccountStore(filepath.Join(dir, "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := accounts.UpsertTelegramTarget(TelegramTarget{
		ID: "tg-fixture", Platform: PlatformTelegram, DisplayName: "Fixture channel", ChatID: -1001234567890,
		Enabled: true, Verification: TargetVerified,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := accounts.SetPlatformEnabled(PlatformTelegram, true); err != nil {
		t.Fatal(err)
	}
	if err := accounts.UpsertRoomRule(RoomDeliveryRule{
		RoomKey: account, SourcePlatform: PlatformX,
		TelegramEnabled: true, TelegramTargetIDs: []string{"tg-fixture"},
	}); err != nil {
		t.Fatal(err)
	}
	var mediaRequests atomic.Int32
	const mediaBytes = "fixture-bytes"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mediaRequests.Add(1)
		_, _ = w.Write([]byte(mediaBytes))
	}))
	defer server.Close()
	var fetchCalls int
	var batch string
	lister := socialfeed.GalleryDLProcessLister{
		Path: "fixture-gallery-dl", Platform: "x",
		Runner: func(_ context.Context, _ processrun.Options, _ string, _ ...string) (processrun.Result, error) {
			fetchCalls++
			return processrun.Result{Stdout: batch}, nil
		},
	}
	newRuntime := func() (*collectors.Runtime, *collectors.ArchiveStore, *tasks.Ledger) {
		t.Helper()
		registry, err := OpenSourceRegistry(registryPath, RegistryOptions{})
		if err != nil {
			t.Fatal(err)
		}
		state, err := collectors.NewStateStore(statePath)
		if err != nil {
			t.Fatal(err)
		}
		archive, err := collectors.NewArchiveStore(collectors.ArchiveConfig{Path: archivePath, MediaRoot: mediaPath})
		if err != nil {
			t.Fatal(err)
		}
		ledger, err := tasks.NewLedger(ledgerPath)
		if err != nil {
			t.Fatal(err)
		}
		collector, err := collectorx.NewCollectorWithLister(collectorx.Config{
			AccountID: account, TargetURL: profileURL, StartDate: configuredCutoff,
		}, lister)
		if err != nil {
			t.Fatal(err)
		}
		runtime := collectors.NewRuntime(state, collectors.RetryPolicy{}, time.Now, collectors.RuntimeSchedule{Collector: collector})
		planner := &Manager{roomRules: accounts, routeAuthority: RouteAccountOnly}
		dispatcher := taskqueue.NewDispatcher(ledger, taskqueue.NewLocalBackend(4, 1), 0)
		handler := collectors.NewArchivePostHandler(archive, collectors.NewMediaDownloader(server.Client(), 1024),
			collectors.NewPostSubmitter(planner, dispatcher), collectors.ArchiveHandlerConfig{MediaRoot: mediaPath})
		runtime.SetHandler(handler)

		dashboard := NewDashboard(nil, "")
		dashboard.SetSourceRegistry(registry)
		dashboard.SetCollectorRuntime(runtime)
		dashboard.SetNativeSourceSeeds([]Source{source})
		targets, err := NewSourcesTargetsStore(path)
		if err != nil {
			t.Fatal(err)
		}
		xSources, err := NewSourcesXStore(path)
		if err != nil {
			t.Fatal(err)
		}
		dashboard.SetSourcesTargetsStore(targets)
		dashboard.SetSourcesXStore(xSources)
		dashboard.AttachCollectorSourceControl()
		return runtime, archive, ledger
	}

	runtime, archive, ledger := newRuntime()
	poll := func() collectors.RunReport { return runtime.RunOneBySource(ctx, sourceKey) }
	if got := poll(); got.Error == nil || got.Error.Error() != "legacy_owner_conflict" || fetchCalls != 0 {
		t.Fatalf("Monitor-owned source ran Go fetch: report=%#v err=%v calls=%d", got, got.Error, fetchCalls)
	}
	const legacyID = "1891234567890123455"
	plan, err := migration.PrepareDurablePlan(migration.PrivateReview{
		FormatVersion: 1, SourceSnapshotSHA256: strings.Repeat("a", 64),
		Sources: []migration.SourceSeed{{Platform: "x", SourceKey: "x:alice", SeenIDs: []string{legacyID}}},
	}, []migration.VerifiedIdentity{{
		LegacySourceKey: "x:alice", AccountID: account, PlatformUserID: account, PersonID: "fixture-person",
		BindingID: "fixture-binding", SourceID: source.ID, ProfileURL: profileURL, EvidenceRef: "synthetic-only",
	}})
	if err != nil || plan.CutoverReady || plan.DeliveryCompletedByReceipts != 0 {
		t.Fatalf("unexpected history review result: %#v err=%v", plan, err)
	}
	if n, err := archive.ImportLegacySeeds(plan.ProposedArchiveSeeds); err != nil || n != 1 {
		t.Fatalf("isolated history import count=%d err=%v", n, err)
	}
	makePost := func(id string, at time.Time) string {
		return fmt.Sprintf(`[2,{"tweet_id":%q,"content":"fixture post","date":%q}]`, id, at.Format(time.RFC3339))
	}
	const baselineID = "1891234567890123456"
	const lateHistoryID = "1891234567890123457"
	const newID = "1891234567890123458"
	const missingTimeID = "1891234567890123459"
	writeMonitor(true)
	batch = makePost(baselineID, now.Add(-time.Hour))
	if report := poll(); report.Error != nil || report.Baseline != 1 || len(ledger.Records()) != 0 {
		t.Fatalf("initial scan did not become a delivery-free baseline: %#v records=%d", report, len(ledger.Records()))
	}

	runtime, archive, ledger = newRuntime()
	// Fixture dates intentionally separate content publication from the test clock.
	newTime := now.Add(time.Hour)
	batch = strings.Join([]string{
		makePost(baselineID, now.Add(-time.Hour)),
		makePost(lateHistoryID, now.Add(-time.Minute)),
		makePost(legacyID, newTime),
		fmt.Sprintf(`[2,{"tweet_id":%q,"content":"unknown publication time"}]`, missingTimeID),
		makePost(newID, newTime),
		fmt.Sprintf(`[3,%q,{"tweet_id":%q,"media_id":"fixture-media","extension":"jpg"}]`, server.URL+"/fixture.jpg", newID),
	}, "\n")
	if report := poll(); report.Error != nil || report.Handled != 1 {
		t.Fatalf("restart did not deliver exactly the new post: %#v", report)
	}
	records := ledger.Records()
	if len(records) != 1 || records[0].Task.Source.ContentID != newID || records[0].Task.Source.Account != account ||
		len(records[0].Deliveries) != 1 || records[0].Deliveries[0].TargetID != "telegram:tg-fixture" ||
		records[0].Deliveries[0].Status != tasks.DeliveryPending || records[0].Status != tasks.StatusPending || records[0].Queue.State != tasks.QueuePending ||
		len(records[0].Task.MediaPaths) != 1 || mediaRequests.Load() != 1 {
		t.Fatalf("wrong routed durable media handoff: records=%d media requests=%d", len(records), mediaRequests.Load())
	}
	if data, err := os.ReadFile(records[0].Task.MediaPaths[0]); err != nil || string(data) != mediaBytes {
		t.Fatalf("downloaded media did not match fixture: %v", err)
	}
	successNotifier := &xPipelineNotifier{}
	successWorker := taskworker.New((*queue.Queue)(nil), nil, successNotifier, xPipelineRecent{}, ledger, false, "", 0, 0, 0)
	successTask := records[0].Task
	if err := successWorker.ProcessForward(ctx, &successTask); err != nil {
		t.Fatalf("mock X Telegram success delivery: %v", err)
	}
	successRecord, ok := ledger.Get(records[0].ID)
	if !ok || len(successRecord.Deliveries) != 1 || successRecord.Deliveries[0].Status != tasks.DeliveryDone || successNotifier.mediaCalls < 1 {
		t.Fatalf("mock success was not persisted at the X target: record=%#v calls=%d", successRecord, successNotifier.mediaCalls)
	}

	const uncertainID = "1891234567890123460"
	batch = strings.Join([]string{
		makePost(uncertainID, newTime.Add(time.Minute)),
		fmt.Sprintf(`[3,%q,{"tweet_id":%q,"media_id":"uncertain-fixture","extension":"jpg"}]`, server.URL+"/fixture.jpg", uncertainID),
	}, "\n")
	if report := poll(); report.Error != nil || report.Handled != 1 {
		t.Fatalf("new X post before uncertain delivery: %#v", report)
	}
	records = ledger.Records()
	var uncertainRecord tasks.Record
	for _, record := range records {
		if record.Task.Source.ContentID == uncertainID {
			uncertainRecord = record
			break
		}
	}
	if uncertainRecord.ID == "" {
		t.Fatalf("uncertain fixture was not queued: %#v", records)
	}
	uncertainNotifier := &xPipelineNotifier{err: deliveryruntime.NewUncertainError("mock Telegram receipt lost")}
	uncertainWorker := taskworker.New((*queue.Queue)(nil), nil, uncertainNotifier, xPipelineRecent{}, ledger, false, "", 0, 0, 0)
	uncertainTask := uncertainRecord.Task
	if err := uncertainWorker.ProcessForward(ctx, &uncertainTask); err == nil {
		t.Fatal("lost X publication receipt must not report success")
	}
	uncertainSaved, ok := ledger.Get(uncertainRecord.ID)
	if !ok || len(uncertainSaved.Deliveries) != 1 || uncertainSaved.Deliveries[0].Status != tasks.DeliveryUncertain || uncertainNotifier.mediaCalls != 1 {
		t.Fatalf("X target uncertainty was not persisted: record=%#v calls=%d", uncertainSaved, uncertainNotifier.mediaCalls)
	}

	saved, exists, err := archive.Get(sourceKey + ":" + legacyID)
	if err != nil || !exists || saved.Status != collectors.ArchiveLegacySeen || saved.TaskID != "" {
		t.Fatalf("imported historical evidence was changed: %#v exists=%t err=%v", saved, exists, err)
	}

	runtime, _, ledger = newRuntime()
	if report := poll(); report.Error != nil || report.Handled != 0 || mediaRequests.Load() != 2 ||
		len(ledger.Records()) != 2 {
		t.Fatalf("repeat discovery after restart duplicated the task: %#v records=%d media requests=%d", report, len(ledger.Records()), mediaRequests.Load())
	}
	restartedUncertain, ok := ledger.Get(uncertainRecord.ID)
	if !ok || len(restartedUncertain.Deliveries) != 1 || restartedUncertain.Deliveries[0].Status != tasks.DeliveryUncertain {
		t.Fatalf("X uncertain receipt was not preserved across restart: %#v", restartedUncertain)
	}
	restartedNotifier := &xPipelineNotifier{}
	restartedWorker := taskworker.New((*queue.Queue)(nil), nil, restartedNotifier, xPipelineRecent{}, ledger, false, "", 0, 0, 0)
	restartedSuccess, ok := ledger.Get(successRecord.ID)
	if !ok || len(restartedSuccess.Deliveries) != 1 || restartedSuccess.Deliveries[0].Status != tasks.DeliveryDone {
		t.Fatalf("X successful receipt was not preserved across restart: %#v", restartedSuccess)
	}
	replaySuccessTask := restartedSuccess.Task
	_ = restartedWorker.ProcessForward(ctx, &replaySuccessTask)
	replayTask := restartedUncertain.Task
	_ = restartedWorker.ProcessForward(ctx, &replayTask)
	if restartedNotifier.mediaCalls != 0 {
		t.Fatalf("restart replayed uncertain X delivery %d times", restartedNotifier.mediaCalls)
	}
	writeMonitor(false)
	before := fetchCalls
	if report := poll(); report.Error == nil || report.Error.Error() != "legacy_owner_conflict" || fetchCalls != before {
		t.Fatalf("return of legacy ownership did not stop Go fetch: %#v calls=%d", report, fetchCalls)
	}
}
