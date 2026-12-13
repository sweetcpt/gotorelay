package ops

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gotobot/internal/collector"
	"gotobot/internal/scheduler/tasks"
)

func TestCollectorPipelineNeverPromotesAcceptanceCacheOrWeakCompletion(t *testing.T) {
	source := collectors.SourceIdentity{Platform: "x", Account: "creator", ContentID: "123"}
	archive := collectors.ArchivePublicRecord{Source: source, TaskID: "task-123"}
	success := tasks.Delivery{Platform: "telegram", Required: true, Status: tasks.DeliveryDone, Attempts: 1, UpdatedAt: time.Now().UTC()}
	cases := []struct {
		name       string
		status     tasks.Status
		queue      tasks.QueueState
		deliveries []tasks.Delivery
		want       string
	}{
		{"accepted", tasks.StatusPending, tasks.QueuePending, []tasks.Delivery{{Status: tasks.DeliveryPending, Required: true}}, "pending"},
		{"done_without_receipts", tasks.StatusDone, tasks.QueueCompleted, nil, "unconfirmed"},
		{"done_with_skipped", tasks.StatusDone, tasks.QueueCompleted, []tasks.Delivery{{Status: tasks.DeliverySkipped, Required: true}}, "unconfirmed"},
		{"partial_failure", tasks.StatusFailed, tasks.QueueCompleted, []tasks.Delivery{success, {Status: tasks.DeliveryFailed, Required: true}}, "partial"},
		{"partial_unknown", tasks.StatusFailed, tasks.QueueCompleted, []tasks.Delivery{success, {Status: tasks.DeliveryUncertain, Required: true}}, "uncertain"},
		{"still_active", tasks.StatusDone, tasks.QueueRunning, []tasks.Delivery{success}, "pending"},
		{"confirmed", tasks.StatusDone, tasks.QueueCompleted, []tasks.Delivery{success}, "required_complete"},
		{"cleaned", tasks.StatusCleaned, tasks.QueueCompleted, []tasks.Delivery{success}, "required_complete"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			record := tasks.Record{ID: archive.TaskID, Status: tc.status,
				Task:       tasks.Task{Source: tasks.RouteSource{Site: "x", Account: "creator", ContentID: "123"}},
				Deliveries: tc.deliveries, Queue: tasks.QueueMetadata{State: tc.queue},
			}
			got := collectorTaskEvidence(archive, record, CollectorPipelineEvidence{})
			if got.DeliveryState != tc.want {
				t.Fatalf("delivery state=%q want %q", got.DeliveryState, tc.want)
			}
		})
	}
}

func TestCollectorPipelineRejectsWrongReceiptSource(t *testing.T) {
	archive := collectors.ArchivePublicRecord{TaskID: "task-one",
		Source: collectors.SourceIdentity{Platform: "instagram", Account: "first", ContentID: "123"}}
	record := tasks.Record{ID: "task-one", Status: tasks.StatusDone,
		Task:       tasks.Task{Source: tasks.RouteSource{Site: "instagram", Account: "other", ContentID: "123"}},
		Deliveries: []tasks.Delivery{{Platform: "telegram", Required: true, Status: tasks.DeliveryDone, Attempts: 1, UpdatedAt: time.Now().UTC()}},
	}
	got := collectorTaskEvidence(archive, record, CollectorPipelineEvidence{})
	if got.DeliveryState != "receipt_identity_mismatch" || got.SuccessfulDeliveries != 0 {
		t.Fatalf("unrelated receipt was used: %#v", got)
	}
}

func TestCollectorPipelineRejectsEmptySourceIdentity(t *testing.T) {
	archive := collectors.ArchivePublicRecord{TaskID: "task-one"}
	record := tasks.Record{ID: "task-one", Status: tasks.StatusDone,
		Deliveries: []tasks.Delivery{{Platform: "telegram", Required: true, Status: tasks.DeliveryDone, Attempts: 1, UpdatedAt: time.Now().UTC()}}}
	got := collectorTaskEvidence(archive, record, CollectorPipelineEvidence{})
	if got.DeliveryState != "receipt_identity_mismatch" || got.SuccessfulDeliveries != 0 {
		t.Fatalf("empty identity was promoted: %#v", got)
	}
}

func TestCollectorPipelineReadsDurableDownloadAndDeliveryEvidenceWithoutPaths(t *testing.T) {
	dir := t.TempDir()
	mediaRoot := filepath.Join(dir, "private-media")
	archivePath := filepath.Join(dir, "archive.json")
	archive, err := collectors.NewArchiveStore(collectors.ArchiveConfig{Path: archivePath, MediaRoot: mediaRoot})
	if err != nil {
		t.Fatal(err)
	}
	post := collectors.CollectedPost{
		Source: collectors.SourceIdentity{Platform: "x", Account: "creator", ContentID: "123"},
		Text:   "safe text", DiscoveredAt: time.Now().UTC(),
		Media: []collectors.MediaCandidate{{ID: "one", Type: "photo", URL: "https://cdn.invalid/a?token=PRIVATE_MEDIA_SENTINEL"}},
	}
	if _, err := archive.SaveDiscovered(post, []string{filepath.Join(mediaRoot, "private-file.jpg")}); err != nil {
		t.Fatal(err)
	}
	if err := archive.MarkTaskCreated(post.ExternalKey(), "task-123"); err != nil {
		t.Fatal(err)
	}
	record := tasks.Record{ID: "task-123", Status: tasks.StatusDone, UpdatedAt: time.Now().UTC(),
		Task:       tasks.Task{ID: "task-123", Kind: tasks.KindForward, Text: "safe text", Status: tasks.StatusDone, Source: tasks.RouteSource{Site: "x", Account: "creator", ContentID: "123"}},
		Deliveries: []tasks.Delivery{{Platform: "telegram", Required: true, Status: tasks.DeliveryDone, Attempts: 1, UpdatedAt: time.Now().UTC()}},
		Queue:      tasks.QueueMetadata{State: tasks.QueueCompleted},
		Error:      "PRIVATE_REMOTE_BODY_SENTINEL",
		Artifacts:  []tasks.ArtifactRef{{Path: filepath.Join(mediaRoot, "private-file.jpg")}},
	}
	ledgerPath := filepath.Join(dir, "ledger.json")
	data, err := json.Marshal([]tasks.Record{record})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ledgerPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	// Re-open both stores to prove the view is based on durable evidence.
	archive, err = collectors.NewArchiveStore(collectors.ArchiveConfig{Path: archivePath, MediaRoot: mediaRoot})
	if err != nil {
		t.Fatal(err)
	}
	ledger, err := tasks.NewLedger(ledgerPath)
	if err != nil {
		t.Fatal(err)
	}
	dashboard := NewDashboard(nil, "")
	dashboard.SetCollectorStores(nil, archive)
	dashboard.SetAdmin(nil, ledger, nil)
	res := httptest.NewRecorder()
	dashboard.collectorArchiveAPI(res, httptest.NewRequest(http.MethodGet, "/api/collectors/archive", nil))
	if res.Code != http.StatusOK {
		t.Fatalf("status=%d", res.Code)
	}
	var views []CollectorArchiveView
	if err := json.Unmarshal(res.Body.Bytes(), &views); err != nil {
		t.Fatal(err)
	}
	if len(views) != 1 || views[0].Pipeline.DownloadState != "recorded" ||
		views[0].Pipeline.DownloadedMediaCount != 1 || views[0].Pipeline.DeliveryState != "required_complete" {
		t.Fatalf("persisted pipeline evidence missing: %#v", views)
	}
	for _, forbidden := range []string{mediaRoot, "private-file.jpg", "PRIVATE_MEDIA_SENTINEL", "PRIVATE_REMOTE_BODY_SENTINEL", "local_path"} {
		if strings.Contains(res.Body.String(), forbidden) {
			t.Fatalf("evidence exposed private data: %q", forbidden)
		}
	}
	// A persisted outer/inner ID contradiction cannot borrow a successful receipt.
	record.Task.ID = "different-task"
	data, err = json.Marshal([]tasks.Record{record})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ledgerPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	ledger, err = tasks.NewLedger(ledgerPath)
	if err == nil || ledger != nil {
		t.Fatalf("ledger accepted contradictory persisted identity: %v", err)
	}
	// The view also rejects contradictions supplied directly in memory.
	got := collectorTaskEvidence(collectors.ArchivePublicRecord{TaskID: record.ID, Source: post.Source}, record, CollectorPipelineEvidence{})
	if got.DeliveryState != "receipt_identity_mismatch" || got.SuccessfulDeliveries != 0 {
		t.Fatalf("contradictory identity was promoted: %#v", got)
	}
}

func TestCollectorPipelineDoesNotMixMediaFromDifferentArchiveVersions(t *testing.T) {
	dir := t.TempDir()
	archive, err := collectors.NewArchiveStore(collectors.ArchiveConfig{Path: filepath.Join(dir, "archive.json"), MediaRoot: dir})
	if err != nil {
		t.Fatal(err)
	}
	post := collectors.CollectedPost{Source: collectors.SourceIdentity{Platform: "x", Account: "creator", ContentID: "123"},
		Media: []collectors.MediaCandidate{{ID: "old", Type: "photo", URL: "https://cdn.invalid/old"}}}
	if _, err := archive.SaveDiscovered(post, nil); err != nil {
		t.Fatal(err)
	}
	old, err := archive.ListPublic()
	if err != nil {
		t.Fatal(err)
	}
	post.Media[0].ID = "new"
	post.Media[0].URL = "https://cdn.invalid/new"
	if _, err := archive.SaveDiscovered(post, []string{filepath.Join(dir, "new.jpg")}); err != nil {
		t.Fatal(err)
	}
	dashboard := NewDashboard(nil, "")
	dashboard.SetCollectorStores(nil, archive)
	views := dashboard.collectorArchiveViews(old)
	if len(views) != 1 || views[0].Pipeline.DownloadedMediaCount != 0 || views[0].Pipeline.DownloadState != "unavailable" {
		t.Fatalf("old media borrowed new download evidence: %#v", views)
	}
}

func TestCollectorPipelineKeepsBaselineReplayAndMissingLedgerDistinct(t *testing.T) {
	dashboard := NewDashboard(nil, "")
	ledger, err := tasks.NewLedger(filepath.Join(t.TempDir(), "empty-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	dashboard.SetAdmin(nil, ledger, nil)
	input := []collectors.ArchivePublicRecord{
		{Status: collectors.ArchiveBaseline},
		{Status: collectors.ArchiveReplayCached},
		{Status: collectors.ArchiveLegacySeen},
		{Status: collectors.ArchiveLegacyCompleted},
		{Status: collectors.ArchiveTaskCreated, TaskID: "expired-task"},
		{Status: collectors.ArchiveTaskFailed, ErrorCode: "media_download_failed", Media: []collectors.ArchivePublicMedia{{ID: "photo"}}},
	}
	want := []string{"baseline", "replay_cached", "accepted_unverified", "legacy_history", "receipt_missing", "not_submitted"}
	wantDiscovery := []string{"baseline", "replay_cached", "legacy_history", "legacy_history", "discovered", "discovered"}
	for i, view := range dashboard.collectorArchiveViews(input) {
		if view.Pipeline.DeliveryState != want[i] {
			t.Fatalf("row %d=%q want %q", i, view.Pipeline.DeliveryState, want[i])
		}
		if view.Pipeline.DiscoveryState != wantDiscovery[i] {
			t.Fatalf("row %d discovery=%q want %q", i, view.Pipeline.DiscoveryState, wantDiscovery[i])
		}
		if i == 2 && (view.Pipeline.SuccessfulDeliveries != 0 || view.Pipeline.ReasonCode != "legacy_sender_accepted_no_target_receipt") {
			t.Fatal("legacy acceptance was promoted to a verified delivery")
		}
		if i == 5 && view.Pipeline.DownloadState != "failed" {
			t.Fatal("download failure not exposed independently")
		}
	}
}

func TestSourceRuntimeJavaScriptDoesNotPromoteSavedConfiguration(t *testing.T) {
	functions := dashboardGuidanceSection(t, dashboardJS, "function sourceRuntimeControlText(source)", "function collectorHasSuccessfulCheck")
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("node is required for runtime evidence validation")
	}
	script := functions + `
const assert=require('node:assert/strict');
const view=(runtime)=>({state:"applied",enabled:true,runtime:Object.assign({scope:"go_collector_polling"},runtime)});
assert.match(sourceRuntimeControlText({state:"applied",enabled:true}),/尚未核对/);
assert.match(sourceRuntimeControlText(view({reason:"enabled",enabled_applied:true,polling_enabled:true})),/后续轮询已启用/);
assert.match(sourceRuntimeControlText(view({reason:"enabled",enabled_applied:false,polling_enabled:true})),/尚未核对/);
assert.match(sourceRuntimeControlText(view({reason:"registry_disabled",enabled_applied:true,polling_enabled:false})),/后续轮询已停用/);
assert.match(sourceRuntimeControlText(view({reason:"legacy_owner_conflict"})),/旧监控仍管理/);
assert.match(sourceRuntimeControlText(view({reason:"shared_runtime_requires_configuration"})),/单独启停尚未生效/);
assert.match(sourceRuntimeControlText({runtime:{scope:"go_collector_room_polling",reason:"enabled",enabled_applied:true,polling_enabled:true}}),/共享 Go 房间后续轮询已启用/);
assert.match(sourceRuntimeControlText({runtime:{scope:"go_collector_room_polling",reason:"registry_disabled",enabled_applied:true,polling_enabled:false}}),/共享 Go 房间后续轮询已停用/);
assert(!sourceRuntimeControlText(view({reason:"PRIVATE_REMOTE_ERROR_SENTINEL"})).includes("PRIVATE_REMOTE_ERROR_SENTINEL"));
`
	if out, err := exec.Command(node, "-e", script).CombinedOutput(); err != nil {
		t.Fatalf("runtime UI promoted saved configuration: %v\n%s", err, out)
	}
}

func TestDashboardStatusJavaScriptSeparatesConfigurationRuntimeAndHistory(t *testing.T) {
	functions := dashboardGuidanceSection(t, dashboardJS, "function sourceConfigurationStatus(option)", "function sourceRuntimeControlText(source)")
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("node is required for status presentation validation")
	}
	script := functions + `
const assert=require('node:assert/strict');
const registry=sourceConfigurationStatus({source_id:"source-x",registry_state:"applied",enabled:true});
assert.match(registry.label,/已登记/);
assert(!registry.label.includes("运行"));
const runtimeOnly=sourceConfigurationStatus({enabled:true});
assert.equal(runtimeOnly.label,"运行时来源已配置");
assert(!runtimeOnly.label.includes("已登记"));
assert.equal(deliveryRulePresentation(true,true,false,false).label,"规则已配置 · 目标可用性未确认");
assert.equal(deliveryRulePresentation(true,true,true,false).label,"规则已配置 · 当前无可用目标");
assert.equal(deliveryRulePresentation(true,true,true,true).label,"规则已配置 · 当前有可用目标");
assert(!deliveryRulePresentation(true,true,true,true).label.includes("已启用"));
assert.equal(collectorDiscoveryLabel({pipeline:{discovery_state:"baseline"}}),"历史基线记录");
assert.equal(collectorDiscoveryLabel({pipeline:{discovery_state:"replay_cached"}}),"历史补发缓存");
const current=collectorCurrentStateSet({
  configured_sources:["x:CURRENT"],
  states:[
    {source_key:"x:old",last_success_at:"2026-11-01T00:00:00Z"},
    {source_key:"x:current",last_success_at:"2026-11-08T00:00:00Z"}
  ]
},"x");
assert.deepEqual(current.configured,["x:CURRENT"]);
assert.equal(current.states.length,1);
assert.equal(current.states[0].source_key,"x:current");
assert.equal(current.historical_states.length,1);
assert.equal(current.historical_states[0].source_key,"x:old");
const historicalOnly=collectorCurrentStateSet({configured_sources:[],states:[{source_key:"x:old",last_success_at:"2026-11-01T00:00:00Z"}]},"x");
assert.equal(historicalOnly.states.length,0);
assert.equal(historicalOnly.historical_states.length,1);
`
	if out, err := exec.Command(node, "-e", script).CombinedOutput(); err != nil {
		t.Fatalf("status presentation promoted configuration/history into runtime truth: %v\n%s", err, out)
	}
}

func TestCollectorPipelineJavaScriptRequiresRealCheckAndDeliveryEvidence(t *testing.T) {
	functions := dashboardGuidanceSection(t, dashboardJS, "function collectorHasSuccessfulCheck(state)", "async function renderCollectorEvidenceSummary")
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("node is required for pipeline evidence validation")
	}
	script := functions + `
const assert=require('node:assert/strict');
assert.equal(collectorHasSuccessfulCheck({cursor:"old",last_success_at:"0001-01-01T00:00:00Z"}),false);
assert.equal(collectorHasSuccessfulCheck({cursor:"old"}),false);
assert.equal(collectorHasSuccessfulCheck({last_success_at:"2026-11-03T00:00:00Z"}),true);
assert.match(collectorPipelineText({status:"done",task_id:"accepted-only"}),/交付证据未加载/);
assert.match(collectorPipelineText({pipeline:{discovery_state:"baseline",download_state:"not_required",delivery_state:"baseline"}}),/^历史基线/);
assert.match(collectorPipelineText({pipeline:{discovery_state:"legacy_history",download_state:"not_required",delivery_state:"legacy_history"}}),/^旧监控历史/);
const cached=collectorPipelineText({status:"replay_cached",pipeline:{download_state:"recorded",delivery_state:"replay_cached"}});
assert.match(cached,/交付见目标回放记录/);
assert(!cached.includes("必要交付已完成"));
assert.match(collectorPipelineText({pipeline:{download_state:"recorded",delivery_state:"partial"}}),/部分交付成功/);
assert.match(collectorPipelineText({pipeline:{download_state:"recorded",delivery_state:"uncertain"}}),/交付结果不确定/);
assert.match(collectorPipelineText({pipeline:{download_state:"not_required",delivery_state:"required_complete"}}),/必要交付已完成/);
assert(!collectorPipelineText({pipeline:{download_state:"not_required",delivery_state:"unconfirmed",reason_code:"PRIVATE_BODY_SENTINEL"}}).includes("PRIVATE_BODY_SENTINEL"));
`
	if out, err := exec.Command(node, "-e", script).CombinedOutput(); err != nil {
		t.Fatalf("pipeline UI promoted missing evidence: %v\n%s", err, out)
	}
}
