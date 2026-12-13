package tiktok

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"gotobot/internal/collector"
	"gotobot/internal/scheduler/tasks"
)

func TestImportLegacyStatePreservesSQLiteHistoryAndSeedsGoBaseline(t *testing.T) {
	dir := t.TempDir()
	stateStore, err := collectors.NewStateStore(filepath.Join(dir, "collector-state.json"))
	if err != nil {
		t.Fatalf("NewStateStore: %v", err)
	}
	archive, err := collectors.NewArchiveStore(collectors.ArchiveConfig{Path: filepath.Join(dir, "archive.json"), MediaRoot: filepath.Join(dir, "media")})
	if err != nil {
		t.Fatalf("NewArchiveStore: %v", err)
	}
	ledger, err := tasks.NewLedger(filepath.Join(dir, "ledger.json"))
	if err != nil {
		t.Fatalf("NewLedger: %v", err)
	}
	manifest := LegacyStateManifest{SchemaVersion: 1, Accounts: []LegacyAccount{{
		AccountID:     "creator",
		ProfileURL:    "https://www.tiktok.com/@creator",
		DisplayName:   "Creator",
		LastVideoDate: "20260712",
		Bilibili: LegacyBilibili{
			TitlePrefix: "Creator",
			Tags:        []string{"Creator", "TikTok"},
			SeasonID:    "12345",
		},
		ProcessedVideos: []LegacyVideoRecord{
			{VideoID: "100", Date: "20260710", Status: "ok_series_added", CreatedAt: "2026-07-10 12:00:00"},
			{VideoID: "101", Date: "20260711", Status: "exists_series_failed", CreatedAt: "2026-07-11 12:00:00"},
			{VideoID: "102", Date: "20260712", Status: "downloaded", CreatedAt: "2026-07-12 12:00:00"},
			{VideoID: "103", Date: "20260712", Status: "fail_series_failed", CreatedAt: "2026-07-12 13:00:00"},
		},
	}}}

	report, err := ImportLegacyState(manifest, "@creator", "https://www.tiktok.com/@creator", stateStore, archive, ledger)
	if err != nil {
		t.Fatalf("ImportLegacyState: %v", err)
	}
	if report.ArchiveImported != 4 || report.LedgerImported != 3 || report.SeenImported != 3 || report.Retryable != 1 {
		t.Fatalf("report = %#v", report)
	}
	completed, found, err := archive.Get("tiktok:creator:100")
	if err != nil || !found {
		t.Fatalf("archive 100: found=%v err=%v", found, err)
	}
	if completed.Status != collectors.ArchiveLegacyCompleted || completed.Metadata["legacy_bilibili_state"] != "uploaded" || completed.Metadata["legacy_bilibili_series_state"] != "added" || completed.Metadata["legacy_bilibili_season_id"] != "12345" {
		t.Fatalf("archive 100 = %#v", completed)
	}
	retryable, found, err := archive.Get("tiktok:creator:103")
	if err != nil || !found || retryable.Status != collectors.ArchiveLegacyRetryable {
		t.Fatalf("archive 103 = %#v found=%v err=%v", retryable, found, err)
	}

	state, found, err := stateStore.Load("tiktok:creator")
	if err != nil || !found || !state.BaselineReady {
		t.Fatalf("state = %#v found=%v err=%v", state, found, err)
	}
	var cursor struct {
		SeenIDs             []string `json:"seen_ids"`
		LegacyLastVideoDate string   `json:"legacy_last_video_date"`
	}
	if err := json.Unmarshal([]byte(state.Cursor), &cursor); err != nil {
		t.Fatalf("decode cursor: %v", err)
	}
	if cursor.LegacyLastVideoDate != "20260712" || len(cursor.SeenIDs) != 3 {
		t.Fatalf("cursor = %#v", cursor)
	}
	for _, id := range cursor.SeenIDs {
		if id == "103" {
			t.Fatal("retryable failed legacy upload was incorrectly marked seen")
		}
	}

	var sawSeriesWarning bool
	for _, record := range ledger.Records() {
		if record.Task.Source.ContentID == "101" && record.Status == tasks.StatusDone &&
			record.Warning == "legacy_bilibili_series_failed" && len(record.Deliveries) == 1 &&
			record.Deliveries[0].Platform == tasks.PlatformBilibili &&
			record.Deliveries[0].Status == tasks.DeliveryUncertain &&
			record.Deliveries[0].Error == "legacy_delivery_receipt_unverified" &&
			record.Deliveries[0].Required && record.SuccessfulDeliveryCount() == 0 &&
			record.UncertainDeliveryCount() == 1 && !record.RequiredDeliveriesComplete() {
			sawSeriesWarning = true
		}
	}
	if !sawSeriesWarning {
		t.Fatal("legacy Bilibili publish/series warning or unverified per-target receipt was lost")
	}

	second, err := ImportLegacyState(manifest, "creator", "", stateStore, archive, ledger)
	if err != nil {
		t.Fatalf("second ImportLegacyState: %v", err)
	}
	if second.ArchiveImported != 0 || second.LedgerImported != 0 {
		t.Fatalf("second import was not idempotent: %#v", second)
	}
}

func TestImportLegacyStateV2LosslessAndVerification(t *testing.T) {
	dir := t.TempDir()
	stateStore, err := collectors.NewStateStore(filepath.Join(dir, "collector-state.json"))
	if err != nil {
		t.Fatalf("NewStateStore: %v", err)
	}
	archive, err := collectors.NewArchiveStore(collectors.ArchiveConfig{Path: filepath.Join(dir, "archive.json"), MediaRoot: filepath.Join(dir, "media")})
	if err != nil {
		t.Fatalf("NewArchiveStore: %v", err)
	}
	ledger, err := tasks.NewLedger(filepath.Join(dir, "ledger.json"))
	if err != nil {
		t.Fatalf("NewLedger: %v", err)
	}

	manifest := LegacyStateManifest{
		SchemaVersion: 2,
		Accounts: []LegacyAccount{{
			AccountID:     "demo_creator_1",
			ProfileURL:    "https://www.tiktok.com/@demo_creator_1",
			DisplayName:   "示例成员13",
			StartDate:     "20260108",
			LastVideoDate: "20261116",
			Bilibili: LegacyBilibili{
				AccountID:   "bili-main",
				TitlePrefix: "示例成员13",
				Tags:        []string{"示例成员13", "TikTok"},
				SeasonID:    "9000011",
			},
			ConfigRows: []LegacyConfigRow{{AccountID: "https://www.tiktok.com/@demo_creator_1", Key: "last_video_date", Value: "20261116"}},
			ProcessedVideos: []LegacyVideoRecord{
				{RawAccountURL: "https://www.tiktok.com/@demo_creator_1", VideoID: "v1", Date: "20261110", Status: "ok_pending_collection", CreatedAt: "2026-11-10 10:00:00", AID: "10001", BVID: "BV1xx411c7mD"},
				{RawAccountURL: "https://www.tiktok.com/@demo_creator_1", VideoID: "v2", Date: "20261111", Status: "ok_series_failed", CreatedAt: "2026-11-11 10:00:00", AID: "10002", BVID: "BV1yy411c7mE"},
				{RawAccountURL: "https://www.tiktok.com/@demo_creator_1", VideoID: "v3", Date: "20261112", Status: "exists", CreatedAt: "2026-11-12 10:00:00"},
				{RawAccountURL: "https://www.tiktok.com/@demo_creator_1", VideoID: "v4", Date: "20261113", Status: "pending_verification", CreatedAt: "2026-11-13 10:00:00"},
				{RawAccountURL: "https://www.tiktok.com/@demo_creator_1", VideoID: "v5", Date: "20261114", Status: "downloaded", CreatedAt: "2026-11-14 10:00:00"},
			},
			CollectionTasks: []LegacyCollectionTask{
				{AccountID: "https://www.tiktok.com/@demo_creator_1", VideoID: "v1", SeasonID: "9000011", AID: "10001", BVID: "BV1xx411c7mD", Status: "ADDED", Attempts: 1, NextRetryAt: 0, CreatedAt: "2026-11-10 10:01:00"},
				{AccountID: "https://www.tiktok.com/@demo_creator_1", VideoID: "v2", SeasonID: "9000011", AID: "10002", BVID: "BV1yy411c7mE", Status: "ADDED", Attempts: 2, NextRetryAt: 0, ErrorSummary: "transient", CreatedAt: "2026-11-11 10:01:00"},
			},
		}},
	}

	report, err := ImportLegacyState(manifest, "demo_creator_1", "", stateStore, archive, ledger)
	if err != nil {
		t.Fatalf("ImportLegacyState v2: %v", err)
	}
	if report.ArchiveImported != 5 || report.LedgerImported != 4 || report.SeenImported != 5 || report.WithBVIDOrAID != 2 || report.WithoutBVIDAndAID != 3 {
		t.Fatalf("unexpected report: %#v", report)
	}
	if err := VerifyLegacyImport(manifest, "demo_creator_1", stateStore, archive, ledger); err != nil {
		t.Fatalf("VerifyLegacyImport: %v", err)
	}

	// ok_pending_collection & ok_series_failed combined with ADDED collection_tasks -> uploaded_collection_added
	for _, vid := range []string{"v1", "v2"} {
		rec, ok, err := archive.Get("tiktok:demo_creator_1:" + vid)
		if err != nil || !ok {
			t.Fatalf("missing %s", vid)
		}
		if rec.Metadata["legacy_display_state"] != "uploaded_collection_added" || rec.Metadata["legacy_bilibili_series_state"] != "added" {
			t.Fatalf("%s display/series state = %s / %s", vid, rec.Metadata["legacy_display_state"], rec.Metadata["legacy_bilibili_series_state"])
		}
	}

	// downloaded -> not in ledger, frozen in seen_ids
	v5, ok, _ := archive.Get("tiktok:demo_creator_1:v5")
	if !ok || v5.Status != collectors.ArchiveLegacySeen || v5.Metadata["legacy_display_state"] != "downloaded_only" {
		t.Fatalf("unexpected v5 archive: %#v", v5)
	}
	// pending_verification -> frozen in seen_ids, ledger DeliveryUncertain
	v4, ok, _ := archive.Get("tiktok:demo_creator_1:v4")
	if !ok || v4.Status != collectors.ArchiveLegacySeen || v4.Metadata["legacy_display_state"] != "pending_verification_frozen" {
		t.Fatalf("unexpected v4 archive: %#v", v4)
	}

	var foundV1BVID, foundV4Pending bool
	for _, rec := range ledger.Records() {
		if rec.Task.Source.ContentID == "v1" && len(rec.Deliveries) == 1 && rec.Deliveries[0].ExternalID == "BV1xx411c7mD" && rec.Deliveries[0].AccountID == "bili-main" {
			foundV1BVID = true
		}
		if rec.Task.Source.ContentID == "v4" && len(rec.Deliveries) == 1 && rec.Deliveries[0].Status == tasks.DeliveryUncertain && rec.Deliveries[0].Error == "legacy_pending_verification" {
			foundV4Pending = true
		}
		if rec.Task.Source.ContentID == "v5" {
			t.Fatal("downloaded-only record must not create a Bilibili upload ledger entry")
		}
	}
	if !foundV1BVID || !foundV4Pending {
		t.Fatalf("missing expected ledger records: v1=%v v4=%v", foundV1BVID, foundV4Pending)
	}
	// An existing collection task blob is insufficient: every field must
	// agree, including counters and errors. Import must reject conflicting
	// histories without replacing existing rows.
	manifest.Accounts[0].CollectionTasks[1].Attempts++
	if err := VerifyLegacyImport(manifest, "demo_creator_1", stateStore, archive, ledger); err == nil {
		t.Fatal("collection attempts mismatch not detected")
	}
	if _, err := ImportLegacyState(manifest, "demo_creator_1", "", stateStore, archive, ledger); err == nil {
		t.Fatal("conflicting reimport accepted")
	}
	manifest.Accounts[0].CollectionTasks[1].Attempts--
	manifest.Accounts[0].ConfigRows[0].Value = "20261115"
	if err := VerifyLegacyImport(manifest, "demo_creator_1", stateStore, archive, ledger); err == nil {
		t.Fatal("config row mismatch not detected")
	}
	manifest.Accounts[0].ConfigRows[0].Value = "20261116"
	manifest.Accounts[0].ProcessedVideos[0].CreatedAt = "2026-11-10 10:00:01"
	if err := VerifyLegacyImport(manifest, "demo_creator_1", stateStore, archive, ledger); err == nil {
		t.Fatal("created_at mismatch not detected")
	}
}

func TestRealSnapshotMigrationRehearsal(t *testing.T) {
	snapshotPath := os.Getenv("TIKTOK_LEGACY_SNAPSHOT_JSON")
	if snapshotPath == "" {
		t.Skip("TIKTOK_LEGACY_SNAPSHOT_JSON not set")
	}
	dir := t.TempDir()
	stateStore, err := collectors.NewStateStore(filepath.Join(dir, "collector-state.json"))
	if err != nil {
		t.Fatalf("NewStateStore: %v", err)
	}
	archive, err := collectors.NewArchiveStore(collectors.ArchiveConfig{Path: filepath.Join(dir, "archive.json"), MediaRoot: filepath.Join(dir, "media")})
	if err != nil {
		t.Fatalf("NewArchiveStore: %v", err)
	}
	ledger, err := tasks.NewLedger(filepath.Join(dir, "ledger.json"))
	if err != nil {
		t.Fatalf("NewLedger: %v", err)
	}

	reports, err := ImportAllLegacyStateFile(snapshotPath, stateStore, archive, ledger)
	if err != nil {
		t.Fatalf("ImportAllLegacyStateFile: %v", err)
	}
	manifest, err := loadLegacyManifest(snapshotPath)
	if err != nil {
		t.Fatalf("loadLegacyManifest: %v", err)
	}
	totalArchive, totalLedger, totalWithID, totalWithoutID := 0, 0, 0, 0
	for _, r := range reports {
		totalArchive += r.ArchiveImported
		totalLedger += r.LedgerImported
		totalWithID += r.WithBVIDOrAID
		totalWithoutID += r.WithoutBVIDAndAID
		if err := VerifyLegacyImport(manifest, r.AccountID, stateStore, archive, ledger); err != nil {
			t.Fatalf("VerifyLegacyImport(%s): %v", r.AccountID, err)
		}
	}
	t.Logf("Rehearsal summary: accounts=%d archive=%d ledger=%d with_id=%d without_id=%d",
		len(reports), totalArchive, totalLedger, totalWithID, totalWithoutID)
	if totalArchive == 0 || totalArchive != totalLedger {
		t.Fatalf("unexpected totals: archive=%d ledger=%d", totalArchive, totalLedger)
	}
	// Verify idempotency
	second, err := ImportAllLegacyStateFile(snapshotPath, stateStore, archive, ledger)
	if err != nil {
		t.Fatalf("second ImportAllLegacyStateFile: %v", err)
	}
	for _, r := range second {
		if r.ArchiveImported != 0 || r.LedgerImported != 0 {
			t.Fatalf("second import not idempotent for %s: %#v", r.AccountID, r)
		}
	}
	// Verify zero pending/queued tasks were created for historical records
	for _, rec := range ledger.Records() {
		if rec.Status == tasks.StatusPending || rec.Status == tasks.StatusRunning {
			t.Fatalf("historical record %s should not be pending/running: %s", rec.Task.ID, rec.Status)
		}
	}
}
