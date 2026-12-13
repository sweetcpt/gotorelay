package migration

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestBatchPreflightAcceptsCompleteSyntheticSnapshot(t *testing.T) {
	snapshot := syntheticBatchSnapshot(t)
	before := snapshot

	first, err := BuildBatchPreflight(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	second, err := BuildBatchPreflight(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("same snapshot produced a different report:\nfirst=%+v\nsecond=%+v", first, second)
	}
	if !first.DryRun || !first.ReadyForCutover || !first.RollbackAssetsVerified || first.RollbackExecutable {
		t.Fatalf("complete offline snapshot should pass preflight without executing rollback: %+v", first)
	}
	if first.MonitorRetirementReady || !containsString(first.MonitorRetirementBlockers, "monitor_scheduler_still_owns_sources") {
		t.Fatalf("staged snapshot should distinguish cutover readiness from full Monitor retirement: %+v", first)
	}
	if len(first.Accounts) != len(snapshot.Sources) || first.Accounts[0].AccountRef == "x-account" || len(first.Accounts[0].AccountRef) != 16 {
		t.Fatalf("per-account output must be present and anonymized: %+v", first.Accounts)
	}
	if !first.NeverReplayUncertain || len(first.Blockers) != 0 {
		t.Fatalf("report must preserve the no-replay invariant: %+v", first)
	}
	if !reflect.DeepEqual(before, snapshot) {
		t.Fatal("preflight mutated the caller's snapshot")
	}
	for _, item := range append(append([]EvidenceFile(nil), snapshot.Evidence...), snapshot.RollbackBackups...) {
		data, err := os.ReadFile(item.Path)
		if err != nil {
			t.Fatal(err)
		}
		if got := fileSHA256(data); got != item.SHA256 {
			t.Fatalf("preflight modified evidence %q", item.Kind)
		}
	}
}

func TestBatchPreflightBlocksOwnerConflictHistoryGapDrainAndBadBackup(t *testing.T) {
	snapshot := syntheticBatchSnapshot(t)
	snapshot.Sources[0].GoOwnerEnabled = true
	snapshot.Sources[1].GoArchive = nil
	snapshot.Sources[3].GoArchive = nil
	snapshot.Sources[3].PreparedSeeds = []HistorySnapshot{{ContentID: "video-1", Status: "legacy_completed"}}
	snapshot.DrainSamples = snapshot.DrainSamples[:1]
	if len(snapshot.RollbackBackups) == 0 {
		t.Fatal("fixture must include rollback backups")
	}
	if err := os.WriteFile(snapshot.RollbackBackups[0].Path, []byte("changed after snapshot"), 0o600); err != nil {
		t.Fatal(err)
	}

	report, err := BuildBatchPreflight(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if report.ReadyForCutover {
		t.Fatal("conflicting owner, history gaps, incomplete drain, and bad backup must block cutover")
	}
	for _, code := range []string{"owner_conflict", "history_gap", "seed_not_applied", "drain_incomplete", "rollback_asset_mismatch"} {
		if !containsString(report.Blockers, code) {
			t.Errorf("blockers %v missing %q", report.Blockers, code)
		}
	}
}

func TestBatchPreflightChecksConfigIdentityAndInstagramPoolCompatibility(t *testing.T) {
	snapshot := syntheticBatchSnapshot(t)
	snapshot.Sources[0].GoIdentity.TargetIDs = []string{"telegram:wrong"}
	snapshot.Sources[1].GoIdentity.ProfileURL = "https://www.instagram.com/other/"
	snapshot.Sources[2].GoIdentity.SourceID = "different-source"
	snapshot.Sources[1].GoPoolFingerprint = "different-pool"

	report, err := BuildBatchPreflight(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	for _, code := range []string{"config_mismatch", "instagram_pool_mismatch"} {
		if !containsString(report.Blockers, code) {
			t.Errorf("blockers %v missing %q", report.Blockers, code)
		}
	}
}

func TestBatchPreflightAllowsGoTargetAdditionsWhenLegacyTargetsRemain(t *testing.T) {
	snapshot := syntheticBatchSnapshot(t)
	snapshot.Sources[0].GoIdentity.TargetIDs = append(snapshot.Sources[0].GoIdentity.TargetIDs, "openlist:new-archive")
	report, err := BuildBatchPreflight(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if !report.ReadyForCutover {
		t.Fatalf("adding a new Go target should be compatible when legacy targets are preserved: %+v", report.Blockers)
	}
}

func TestBatchPreflightIncludesPerAccountAndGlobalSnapshotBlockers(t *testing.T) {
	snapshot := syntheticBatchSnapshot(t)
	snapshot.ExternalBlockers = []string{"legacy_history_mapping_required"}
	snapshot.Sources[0].AuditBlockers = []string{"binding_identity_mismatch"}
	report, err := BuildBatchPreflight(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if !containsString(report.GlobalBlockers, "legacy_history_mapping_required") {
		t.Fatalf("global snapshot blocker missing: %+v", report.GlobalBlockers)
	}
	var accountFound bool
	for _, account := range report.Accounts {
		if account.Platform == "x" && account.Stream == "timeline" {
			accountFound = true
			if account.ReadyForCutover || !containsString(account.Blockers, "binding_identity_mismatch") || !containsString(account.Blockers, "legacy_history_mapping_required") {
				t.Fatalf("account blocker missing: %+v", account)
			}
		}
	}
	if !accountFound {
		t.Fatal("per-account output missing X source")
	}
}

func TestBatchPreflightFreezesUnknownReceiptsAndProtectsFailedFiles(t *testing.T) {
	snapshot := syntheticBatchSnapshot(t)
	snapshot.Sources[0].Tasks = append(snapshot.Sources[0].Tasks,
		TaskSnapshot{ContentID: "unknown-outcome", Status: "pending", Deliveries: []DeliverySnapshot{{TargetID: "telegram:primary", Required: true, Status: "uncertain"}}},
		TaskSnapshot{ContentID: "failed-upload", Status: "failed", CleanupAuthorized: false, Deliveries: []DeliverySnapshot{{TargetID: "openlist:archive", Required: true, Status: "failed"}}},
	)

	report, err := BuildBatchPreflight(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if report.ReadyForCutover || !report.NeverReplayUncertain {
		t.Fatalf("unknown receipts must freeze cutover and never be marked replayable: %+v", report)
	}
	if !containsString(report.Blockers, "uncertain_receipt") || report.UncertainReceipts != 1 {
		t.Fatalf("uncertain task not reported: %+v", report)
	}
	if report.CleanupGateViolations != 0 || report.FailedFilesPreserved == 0 {
		t.Fatalf("failed upload must remain protected from cleanup: %+v", report)
	}

	snapshot.Sources[0].Tasks[len(snapshot.Sources[0].Tasks)-2].CleanupAuthorized = true
	report, err = BuildBatchPreflight(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if !containsString(report.Blockers, "cleanup_gate_violation") || report.CleanupGateViolations == 0 {
		t.Fatalf("false cleanup authorization must be rejected: %+v", report)
	}
}

func TestBatchPreflightAcceptsRecorderLiveScope(t *testing.T) {
	snapshot := syntheticBatchSnapshot(t)
	identity := syntheticIdentity("room-1", "showroom")
	snapshot.Sources = append(snapshot.Sources, SourceSnapshot{
		Platform: "showroom", AccountID: "room-1", Stream: "live",
		GoOwnerEnabled: true, GoConfigured: true,
		LegacyIdentity: identity, GoIdentity: identity,
	})

	report, err := BuildBatchPreflight(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, account := range report.Accounts {
		if account.Platform == "showroom" && account.Stream == "live" {
			found = true
		}
	}
	if !found {
		t.Fatalf("SHOWROOM live scope missing from coverage: %+v", report.Accounts)
	}
}

func TestBatchPreflightCountsUnscopedTasksFromSnapshot(t *testing.T) {
	var snapshot BatchSnapshot
	if err := json.Unmarshal([]byte(`{
		"format_version":1,
		"inventory_complete":true,
		"producers_paused":true,
		"drain_samples":[
			{"captured_at":"2026-11-25T10:00:00Z"},
			{"captured_at":"2026-11-25T10:06:00Z"}
		],
		"sources":[],
		"unscoped_tasks":[{
			"platform":"showroom",
			"account_id":"room-1",
			"reason":"identity_missing",
			"task":{"status":"failed","deliveries":[{"target_id":"telegram:private","required":true,"status":"uncertain"}]}
		}]
	}`), &snapshot); err != nil {
		t.Fatal(err)
	}

	report, err := BuildBatchPreflight(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	var observed struct {
		UnscopedTasks     int      `json:"unscoped_tasks"`
		UncertainReceipts int      `json:"uncertain_receipts"`
		FailedFiles       int      `json:"failed_files_preserved"`
		Blockers          []string `json:"blockers"`
	}
	if err := json.Unmarshal(data, &observed); err != nil {
		t.Fatal(err)
	}
	if observed.UnscopedTasks != 1 || observed.UncertainReceipts != 1 || observed.FailedFiles != 1 {
		t.Fatalf("unscoped task risks were dropped: %+v", observed)
	}
	for _, code := range []string{"task_source_identity_missing", "uncertain_receipt"} {
		if !containsString(observed.Blockers, code) {
			t.Errorf("blockers %v missing %q", observed.Blockers, code)
		}
	}
}

func TestBatchPreflightRejectsIncompletePlatformInventory(t *testing.T) {
	snapshot := syntheticBatchSnapshot(t)
	snapshot.InventoryComplete = false
	snapshot.Sources = snapshot.Sources[:len(snapshot.Sources)-1]
	report, err := BuildBatchPreflight(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if report.ReadyForCutover || !containsString(report.Blockers, "inventory_incomplete") {
		t.Fatalf("partial platform inventory must block cutover: %+v", report)
	}
}

func TestBatchPreflightRejectsEmptyConfiguredInventory(t *testing.T) {
	snapshot := syntheticBatchSnapshot(t)
	snapshot.Sources = nil
	report, err := BuildBatchPreflight(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if report.ReadyForCutover || !containsString(report.Blockers, "inventory_empty") {
		t.Fatalf("empty source inventory must not be treated as ready: %+v", report)
	}
}

func TestBatchPreflightReportsYouTubeLiveAndMonitorRetirementSeparately(t *testing.T) {
	snapshot := syntheticBatchSnapshot(t)
	for index := range snapshot.Sources {
		source := &snapshot.Sources[index]
		if source.Platform == "x" || source.Platform == "instagram" || source.Platform == "youtube" {
			source.LegacyOwnerEnabled = false
			source.GoOwnerEnabled = true
		}
	}
	youtube := snapshot.Sources[3]
	live := SourceSnapshot{
		Platform: "youtube", AccountID: youtube.AccountID, Stream: "live",
		GoOwnerEnabled: true, GoConfigured: true,
		LegacyIdentity: youtube.LegacyIdentity, GoIdentity: youtube.GoIdentity,
		GoArchive: []HistorySnapshot{{ContentID: "live:video-9", Status: "task_created"}},
	}
	snapshot.Sources = append(snapshot.Sources, live)

	report, err := BuildBatchPreflight(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if !report.ReadyForCutover || !report.MonitorRetirementReady || len(report.MonitorRetirementBlockers) != 0 {
		t.Fatalf("Go ownership of all Monitor streams should pass retirement gates: %+v", report)
	}
	foundLive := false
	for _, account := range report.Accounts {
		if account.Platform == "youtube" && account.Stream == "live" {
			foundLive = true
			if !account.MonitorScope || !account.MonitorRetirementReady || len(account.MonitorRetirementBlockers) != 0 {
				t.Fatalf("YouTube live account should have an explicit clean retirement result: %+v", account)
			}
		}
	}
	if !foundLive {
		t.Fatal("YouTube live coverage is missing from per-account output")
	}
}

func TestYouTubeProfileIdentityPreservesCaseSensitiveChannelID(t *testing.T) {
	identity := syntheticIdentity("UCAbCdefghijklmnopqrstuv", "youtube")
	identity.ProfileURL = "https://www.youtube.com/channel/UCAbCdefghijklmnopqrstuv"
	other := identity
	other.ProfileURL = "https://www.youtube.com/channel/ucabcdefghijklmnopqrstuv"
	source := SourceSnapshot{
		Platform: "youtube", AccountID: identity.AccountID, Stream: "live",
		LegacyOwnerEnabled: true, GoOwnerEnabled: true, GoConfigured: true,
		LegacyIdentity: identity, GoIdentity: other,
	}
	if compatibleIdentity(source) {
		t.Fatal("case-changed YouTube channel ID must not be treated as the same source")
	}
}

func TestBatchPreflightBlocksObservedOrSubmittedContentMissingFromArchive(t *testing.T) {
	snapshot := syntheticBatchSnapshot(t)
	snapshot.Sources[0].GoObserved = []HistorySnapshot{{ContentID: "unarchived-task", Status: "discovered"}}
	snapshot.Sources[0].Tasks = append(snapshot.Sources[0].Tasks, TaskSnapshot{ContentID: "unarchived-task", Status: "done", Deliveries: []DeliverySnapshot{{TargetID: "telegram:primary", Required: true, Status: "done", ReceiptVerified: true}}})

	report, err := BuildBatchPreflight(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if report.ReadyForCutover || report.NewContentGaps != 1 ||
		!containsString(report.Blockers, "new_content_gap") || !containsString(report.Blockers, "task_archive_gap") {
		t.Fatalf("unarchived new content must block cutover: %+v", report)
	}
}

func TestBatchPreflightBlocksUnknownArchiveState(t *testing.T) {
	snapshot := syntheticBatchSnapshot(t)
	snapshot.Sources[0].GoArchive[0].Status = "new-archive-state"
	report, err := BuildBatchPreflight(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if report.ReadyForCutover || !containsString(report.Blockers, "unknown_archive_state") {
		t.Fatalf("unknown archive states must block cutover: %+v", report)
	}
}

func TestBatchPreflightBlocksUnknownTaskAndDeliveryStates(t *testing.T) {
	snapshot := syntheticBatchSnapshot(t)
	snapshot.Sources[0].Tasks = []TaskSnapshot{{
		ContentID: "unknown-state-content",
		Status:    "new-task-state",
		Deliveries: []DeliverySnapshot{{
			TargetID: "telegram:primary", Required: true, Status: "new-receipt-state",
		}},
	}}
	snapshot.Sources[0].GoArchive = append(snapshot.Sources[0].GoArchive, HistorySnapshot{ContentID: "unknown-state-content", Status: "task_pending"})

	report, err := BuildBatchPreflight(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if report.ReadyForCutover || report.UncertainReceipts != 1 ||
		!containsString(report.Blockers, "unknown_task_state") ||
		!containsString(report.Blockers, "unknown_delivery_state") ||
		!containsString(report.Blockers, "uncertain_receipt") {
		t.Fatalf("unknown status schema must fail closed as an uncertain receipt: %+v", report)
	}
}

func syntheticBatchSnapshot(t *testing.T) BatchSnapshot {
	t.Helper()
	base := t.TempDir()
	makeFiles := func(dir string, kinds []string) []EvidenceFile {
		t.Helper()
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		items := make([]EvidenceFile, 0, len(kinds))
		for index, kind := range kinds {
			path := filepath.Join(dir, strings.ReplaceAll(kind, "/", "_")+"-"+strconv.Itoa(index)+".snapshot")
			data := []byte("synthetic:" + kind)
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			items = append(items, EvidenceFile{Kind: kind, Path: path, SHA256: fileSHA256(data)})
		}
		return items
	}

	sources := []SourceSnapshot{
		{Platform: "x", AccountID: "x-account", Stream: "timeline", LegacyOwnerEnabled: true, GoConfigured: true, LegacyIdentity: syntheticIdentity("x-account", "x"), GoIdentity: syntheticIdentity("x-account", "x"), LegacySeen: []HistorySnapshot{{ContentID: "old-x", Status: "accepted"}}, GoArchive: []HistorySnapshot{{ContentID: "old-x", Status: "legacy_seen"}}},
		{Platform: "instagram", AccountID: "ig-account", Stream: "stories", LegacyOwnerEnabled: true, GoConfigured: true, LegacyIdentity: syntheticIdentity("ig-account", "ig"), GoIdentity: syntheticIdentity("ig-account", "ig"), LegacyPoolFingerprint: "pool-sha256", GoPoolFingerprint: "pool-sha256", LegacySeen: []HistorySnapshot{{ContentID: "story-1", Status: "accepted"}}, GoArchive: []HistorySnapshot{{ContentID: "story-1", Status: "legacy_seen"}}},
		{Platform: "instagram", AccountID: "ig-account", Stream: "feed_reels", LegacyOwnerEnabled: true, GoConfigured: true, LegacyIdentity: syntheticIdentity("ig-account", "ig"), GoIdentity: syntheticIdentity("ig-account", "ig"), LegacyPoolFingerprint: "pool-sha256", GoPoolFingerprint: "pool-sha256", LegacySeen: []HistorySnapshot{{ContentID: "post-1", Status: "accepted"}}, GoArchive: []HistorySnapshot{{ContentID: "post-1", Status: "legacy_seen"}}},
		{Platform: "youtube", AccountID: "youtube-account", Stream: "videos", LegacyOwnerEnabled: true, GoConfigured: true, LegacyIdentity: syntheticIdentity("youtube-account", "youtube"), GoIdentity: syntheticIdentity("youtube-account", "youtube"), LegacySeen: []HistorySnapshot{{ContentID: "video-1", Status: "accepted"}}, GoArchive: []HistorySnapshot{{ContentID: "video-1", Status: "legacy_seen"}}},
		{Platform: "tiktok", AccountID: "tiktok-account", Stream: "videos", LegacyOwnerEnabled: true, GoConfigured: true, LegacyIdentity: syntheticIdentity("tiktok-account", "tiktok"), GoIdentity: syntheticIdentity("tiktok-account", "tiktok"), LegacySeen: []HistorySnapshot{{ContentID: "video-2", Status: "accepted"}}, GoArchive: []HistorySnapshot{{ContentID: "video-2", Status: "legacy_seen"}}},
		{Platform: "melink", AccountID: "me-account", Stream: "chat", GoOwnerEnabled: true, GoConfigured: true, LegacyIdentity: syntheticIdentity("me-account", "melink"), GoIdentity: syntheticIdentity("me-account", "melink"), GoArchive: []HistorySnapshot{{ContentID: "msg-1", Status: "task_created"}}},
		{Platform: "joylink", AccountID: "joy-account", Stream: "chat", GoOwnerEnabled: true, GoConfigured: true, LegacyIdentity: syntheticIdentity("joy-account", "joylink"), GoIdentity: syntheticIdentity("joy-account", "joylink"), GoArchive: []HistorySnapshot{{ContentID: "msg-2", Status: "task_created"}}},
	}
	for index := range sources {
		contentID := "delivered-" + sources[index].Platform
		sources[index].Tasks = []TaskSnapshot{{
			ContentID: contentID,
			Status:    "done",
			Deliveries: []DeliverySnapshot{
				{TargetID: "openlist:archive", Required: true, Status: "done", ReceiptVerified: true},
				{TargetID: "telegram:primary", Required: true, Status: "success", ReceiptVerified: true},
			},
		}}
		sources[index].GoObserved = []HistorySnapshot{{ContentID: contentID, Status: "task_created"}}
		sources[index].GoArchive = append(sources[index].GoArchive, HistorySnapshot{ContentID: contentID, Status: "task_created"})
	}

	evidenceKinds := []string{"go_config", "source_registry", "delivery_rules", "collector_state", "archive", "task_ledger", "drain_snapshot", "monitor_config", "legacy_history", "instagram_pool_manifest", "instagram_pool_state", "tiktok_legacy_state"}
	backupKinds := []string{"previous_code", "monitor_config", "go_config", "source_registry", "delivery_rules", "legacy_history", "collector_state", "archive", "task_ledger", "instagram_pool_manifest", "instagram_pool_state", "tiktok_legacy_database"}
	return BatchSnapshot{
		FormatVersion:     1,
		InventoryComplete: true,
		ProducersPaused:   true,
		DrainSamples: []DrainSample{
			{CapturedAt: time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)},
			{CapturedAt: time.Date(2026, 11, 25, 10, 6, 0, 0, time.UTC)},
		},
		Sources:         sources,
		Evidence:        makeFiles(filepath.Join(base, "evidence"), evidenceKinds),
		RollbackBackups: makeFiles(filepath.Join(base, "backups"), backupKinds),
	}
}

func syntheticIdentity(accountID, platform string) IdentitySnapshot {
	profile := "https://example.invalid/" + platform + "/" + accountID
	if platform == "x" {
		profile = "https://x.com/" + accountID
	} else if platform == "ig" {
		profile = "https://www.instagram.com/" + accountID + "/"
	}
	return IdentitySnapshot{
		AccountID:  accountID,
		PersonID:   "person-" + accountID,
		BindingID:  "binding-" + accountID,
		SourceID:   "source-" + accountID,
		ProfileURL: profile,
		TargetIDs:  []string{"openlist:archive", "telegram:primary"},
	}
}

func fileSHA256(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func containsString(values []string, expected string) bool {
	for _, value := range values {
		if value == expected {
			return true
		}
	}
	return false
}
