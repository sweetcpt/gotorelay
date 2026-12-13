package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gotobot/internal/collector"
	"gotobot/internal/collector/migration"
	"gotobot/internal/server/ops"
	"gotobot/internal/scheduler/tasks"
)

func TestRunFilesModeDerivesAccountsHistoryAndYouTubeLive(t *testing.T) {
	paths := writePreflightFixture(t)
	args := []string{
		"-go-config", paths.goConfig,
		"-monitor-config", paths.monitorConfig,
		"-source-registry", paths.sourceRegistry,
		"-ops-accounts", paths.opsAccounts,
		"-legacy-seen", paths.legacySeen,
		"-collector-state", paths.collectorState,
		"-archive", paths.archive,
		"-task-ledger", paths.taskLedger,
		"-drain-snapshot", paths.drainSnapshot,
		"-rollback-dir", paths.rollbackDir,
		"-dry-run",
	}
	var stdout, stderr bytes.Buffer
	if code := run(args, &stdout, &stderr); code != 3 {
		t.Fatalf("history gap should block file-based preflight with exit 3, got %d; stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("valid private inputs should not print diagnostics: %s", stderr.String())
	}
	var report struct {
		ReadyForCutover        bool `json:"ready_for_cutover"`
		MonitorRetirementReady bool `json:"monitor_retirement_ready"`
		Accounts               []struct {
			Platform        string   `json:"platform"`
			Stream          string   `json:"stream"`
			AccountRef      string   `json:"account_ref"`
			ReadyForCutover bool     `json:"ready_for_cutover"`
			Blockers        []string `json:"blockers"`
		} `json:"accounts"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.ReadyForCutover || report.MonitorRetirementReady {
		t.Fatalf("legacy X owner/history gap must keep both readiness gates closed: %+v", report)
	}
	var sawX, sawYouTubeVideos, sawYouTubeLive bool
	for _, account := range report.Accounts {
		if account.AccountRef == "alice" || account.AccountRef == "UCabcdefghijklmnopqrstuv" {
			t.Fatalf("raw account identifier leaked in coverage: %+v", account)
		}
		switch account.Platform + "/" + account.Stream {
		case "x/timeline":
			sawX = true
			if account.ReadyForCutover || !hasCode(account.Blockers, "history_gap") {
				t.Fatalf("unmatched X history should identify this source: %+v", account)
			}
		case "youtube/videos":
			sawYouTubeVideos = true
		case "youtube/live":
			sawYouTubeLive = true
		}
	}
	if !sawX || !sawYouTubeVideos || !sawYouTubeLive {
		t.Fatalf("automatic source enumeration omitted configured scopes: %+v", report.Accounts)
	}
	if strings.Contains(stdout.String(), "synthetic-private") || strings.Contains(stdout.String(), "secret-token-value") {
		t.Fatal("file-based report leaked private config data")
	}
	var repeatedStdout, repeatedStderr bytes.Buffer
	if code := run(args, &repeatedStdout, &repeatedStderr); code != 3 || !bytes.Equal(stdout.Bytes(), repeatedStdout.Bytes()) {
		t.Fatalf("the same read-only copies must produce a byte-identical report; code=%d stderr=%s", code, repeatedStderr.String())
	}
}

func TestRunFilesModeDiscoversConfiguredCopiesAndExportsTikTokSQLite(t *testing.T) {
	paths := writePreflightFixture(t)
	copyDir := filepath.Join(filepath.Dir(paths.goConfig), "state-copies")
	if err := os.Mkdir(copyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for source, name := range map[string]string{
		paths.sourceRegistry: "source-registry.json", paths.opsAccounts: "ops-accounts.json",
		paths.legacySeen: "seen.json", paths.collectorState: "collector-state.json",
		paths.archive: "collector-archive.json", paths.taskLedger: "task-ledger.json",
	} {
		copyTestFile(t, source, filepath.Join(copyDir, name))
	}
	databaseName := "sync_videos.db"
	databaseCopy := filepath.Join(copyDir, databaseName)
	createTikTokSQLiteFixture(t, databaseCopy)
	rollbackCopy := filepath.Join(paths.rollbackDir, databaseName)
	copyTestFile(t, databaseCopy, rollbackCopy)

	goConfig, err := os.ReadFile(paths.goConfig)
	if err != nil {
		t.Fatal(err)
	}
	goConfig = append(goConfig, []byte("  - platform: tiktok\n    account_id: creator\n    target_url: https://www.tiktok.com/@creator\n    legacy_tiktok_state_file: C:/legacy/sync_videos.db\n    enabled: true\n")...)
	if err := os.WriteFile(paths.goConfig, goConfig, 0o600); err != nil {
		t.Fatal(err)
	}
	registryData, err := os.ReadFile(filepath.Join(copyDir, "source-registry.json"))
	if err != nil {
		t.Fatal(err)
	}
	var registry []ops.Source
	if err := json.Unmarshal(registryData, &registry); err != nil {
		t.Fatal(err)
	}
	registry = append(registry, ops.Source{ID: "registry-tiktok", Platform: "tiktok", AccountID: "creator", TargetURL: "https://www.tiktok.com/@creator", Enabled: true, State: ops.SourceStateApplied})
	writeJSON(t, filepath.Join(copyDir, "source-registry.json"), registry)

	args := []string{
		"-go-config", paths.goConfig, "-monitor-config", paths.monitorConfig,
		"-state-copy-dir", copyDir, "-drain-snapshot", paths.drainSnapshot,
		"-rollback-dir", paths.rollbackDir, "-dry-run",
	}
	var stdout, stderr bytes.Buffer
	if code := run(args, &stdout, &stderr); code != 3 {
		t.Fatalf("the derived snapshot should report readiness blockers, got exit %d; stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	var report struct {
		Accounts []struct {
			Platform        string   `json:"platform"`
			Stream          string   `json:"stream"`
			AccountRef      string   `json:"account_ref"`
			ReadyForCutover bool     `json:"ready_for_cutover"`
			Blockers        []string `json:"blockers"`
		} `json:"accounts"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	foundTikTok := false
	for _, account := range report.Accounts {
		if account.Platform == "tiktok" && account.Stream == "videos" {
			foundTikTok = true
			if account.AccountRef == "creator" || account.AccountRef == "" {
				t.Fatalf("unsafe or missing account ref: %+v", account)
			}
			if !hasCode(account.Blockers, "collector_state_missing") {
				t.Fatalf("missing Go cursor must be a per-account blocker: %+v", account)
			}
		}
	}
	if !foundTikTok {
		t.Fatalf("TikTok account from SQLite copy was not enumerated: %+v", report.Accounts)
	}
	if strings.Contains(stdout.String(), "creator") || strings.Contains(stdout.String(), "sync_videos.db") {
		t.Fatal("report leaked an account ID or private copy filename")
	}
}

func TestRunFilesModeIncludesRecorderSourcesAndUnscopedTaskRisks(t *testing.T) {
	paths := writePreflightFixture(t)
	registryData, err := os.ReadFile(paths.sourceRegistry)
	if err != nil {
		t.Fatal(err)
	}
	var registry []ops.Source
	if err := json.Unmarshal(registryData, &registry); err != nil {
		t.Fatal(err)
	}
	registry = append(registry, ops.Source{ID: "registry-showroom", Platform: "showroom", AccountID: "room-1", Enabled: true, State: ops.SourceStateApplied})
	writeJSON(t, paths.sourceRegistry, registry)
	writeJSON(t, paths.taskLedger, []tasks.Record{
		{ID: "showroom-uncertain", Status: tasks.StatusPending, Task: tasks.Task{Source: tasks.RouteSource{Site: "showroom", Account: "room-1", ContentID: "live-1"}}, Deliveries: []tasks.Delivery{{TargetID: "tg-main", Required: true, Status: tasks.DeliveryUncertain}}},
		{ID: "unscoped-failed", Status: tasks.StatusFailed, Task: tasks.Task{Source: tasks.RouteSource{Site: "showroom", Account: "room-1"}}, Deliveries: []tasks.Delivery{{TargetID: "tg-main", Required: true, Status: tasks.DeliveryUncertain}}},
	})
	archiveData, err := os.ReadFile(paths.archive)
	if err != nil {
		t.Fatal(err)
	}
	var archive map[string]collectors.ArchiveRecord
	if err := json.Unmarshal(archiveData, &archive); err != nil {
		t.Fatal(err)
	}
	archive["streamlink:orphan:live-9"] = collectors.ArchiveRecord{
		ID: "orphan-archive", ExternalKey: "streamlink:orphan:live-9",
		Source: collectors.SourceIdentity{Platform: "streamlink", Account: "orphan", ContentID: "live-9"},
		Kind:   "streamlink_recording", Status: collectors.ArchiveLegacySeen,
	}
	writeJSON(t, paths.archive, archive)

	args := []string{
		"-go-config", paths.goConfig, "-monitor-config", paths.monitorConfig,
		"-source-registry", paths.sourceRegistry, "-ops-accounts", paths.opsAccounts,
		"-legacy-seen", paths.legacySeen, "-collector-state", paths.collectorState,
		"-archive", paths.archive, "-task-ledger", paths.taskLedger,
		"-drain-snapshot", paths.drainSnapshot, "-rollback-dir", paths.rollbackDir, "-dry-run",
	}
	var stdout, stderr bytes.Buffer
	if code := run(args, &stdout, &stderr); code != 3 {
		t.Fatalf("recorder and unscoped risks must block cutover, got %d; stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	var report struct {
		InventoryComplete bool `json:"inventory_complete"`
		UnscopedTasks     int  `json:"unscoped_tasks"`
		UncertainReceipts int  `json:"uncertain_receipts"`
		FailedFiles       int  `json:"failed_files_preserved"`
		Accounts          []struct {
			Platform   string   `json:"platform"`
			Stream     string   `json:"stream"`
			AccountRef string   `json:"account_ref"`
			Blockers   []string `json:"blockers"`
		} `json:"accounts"`
		Blockers []string `json:"blockers"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.InventoryComplete || report.UnscopedTasks != 1 || report.UncertainReceipts != 2 || report.FailedFiles != 1 {
		t.Fatalf("file inventory dropped task or archive risk: %+v", report)
	}
	for _, code := range []string{"task_source_identity_missing", "archive_source_identity_unmapped"} {
		if !hasCode(report.Blockers, code) {
			t.Errorf("report blockers %v missing %q", report.Blockers, code)
		}
	}
	foundShowroom := false
	for _, account := range report.Accounts {
		if account.Platform == "showroom" && account.Stream == "live" {
			foundShowroom = true
			if account.AccountRef == "room-1" || !hasCode(account.Blockers, "legacy_recorder_owner_unverified") {
				t.Fatalf("SHOWROOM coverage is unsafe or unverifiable: %+v", account)
			}
		}
	}
	if !foundShowroom {
		t.Fatalf("SHOWROOM registry source was omitted: %+v", report.Accounts)
	}
}

func TestPreflightAcceptsDurableTelegramRPCReceiptWithoutMessageID(t *testing.T) {
	delivery := tasks.Delivery{
		Platform: tasks.PlatformTelegram, Status: tasks.DeliveryDone, Attempts: 1,
		UpdatedAt: time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC),
	}
	if !reliableReceipt(delivery) {
		t.Fatal("persisted Telegram success must be accepted even when the sender has no stable message ID")
	}
	delivery.Status = tasks.DeliveryUncertain
	if reliableReceipt(delivery) {
		t.Fatal("uncertain Telegram outcome must not be accepted as a receipt")
	}
}

type preflightFixturePaths struct {
	goConfig, monitorConfig, sourceRegistry, opsAccounts string
	legacySeen, collectorState, archive, taskLedger      string
	drainSnapshot, rollbackDir                           string
}

func writePreflightFixture(t *testing.T) preflightFixturePaths {
	t.Helper()
	root := t.TempDir()
	paths := preflightFixturePaths{
		goConfig: filepath.Join(root, "go.yaml"), monitorConfig: filepath.Join(root, "monitor.yaml"),
		sourceRegistry: filepath.Join(root, "source-registry.json"), opsAccounts: filepath.Join(root, "ops-accounts.json"),
		legacySeen: filepath.Join(root, "seen.json"), collectorState: filepath.Join(root, "collector-state.json"),
		archive: filepath.Join(root, "archive.json"), taskLedger: filepath.Join(root, "task-ledger.json"),
		drainSnapshot: filepath.Join(root, "drain.json"), rollbackDir: filepath.Join(root, "rollback"),
	}
	write := func(path, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	write(paths.goConfig, `work_dir: C:/private/go
state_dir: C:/private/go/state
collector_sources:
  - platform: x
    account_id: acct-x
    target_url: https://x.com/alice
    enabled: false
  - platform: youtube
    account_id: UCabcdefghijklmnopqrstuv
    target_url: https://www.youtube.com/channel/UCabcdefghijklmnopqrstuv
    monitor_live: true
    enabled: true
`)
	write(paths.monitorConfig, `seen_urls_file: C:/private/monitor/seen.json
tgbot:
  chat_id: 12345
x:
  enabled: true
  native_owner_account_ids: []
youtube:
  enabled: true
  native_owner_account_ids: [UCabcdefghijklmnopqrstuv]
instagram:
  enabled: false
people:
  - id: person-x
    display_name: Alice
    enabled: true
    bindings:
      - id: binding-x
        source_id: registry-x
        platform: x
        account_id: acct-x
        handle: alice
        enabled: true
  - id: person-youtube
    display_name: Channel
    enabled: true
    bindings:
      - id: binding-youtube
        source_id: registry-youtube
        platform: youtube
        account_id: UCabcdefghijklmnopqrstuv
        handle: https://www.youtube.com/channel/UCabcdefghijklmnopqrstuv
        enabled: true
`)
	registry := []ops.Source{
		{ID: "registry-x", Platform: "x", AccountID: "acct-x", TargetURL: "https://x.com/alice", Enabled: false, State: ops.SourceStateDisabled},
		{ID: "registry-youtube", Platform: "youtube", AccountID: "UCabcdefghijklmnopqrstuv", TargetURL: "https://www.youtube.com/channel/UCabcdefghijklmnopqrstuv", Enabled: true, State: ops.SourceStateApplied},
	}
	writeJSON(t, paths.sourceRegistry, registry)
	accounts := map[string]any{
		"schema_version":   4,
		"accounts":         map[string]any{},
		"telegram_targets": map[string]any{"tg-main": map[string]any{"id": "tg-main", "platform": "telegram", "chat_id": 12345, "display_name": "Main", "enabled": true, "verification": "verified"}},
		"room_rules": map[string]any{
			"x:acct-x":                         map[string]any{"room_key": "acct-x", "source_platform": "x", "telegram_enabled": true, "telegram_target_ids": []string{"tg-main"}},
			"youtube:UCabcdefghijklmnopqrstuv": map[string]any{"room_key": "UCabcdefghijklmnopqrstuv", "source_platform": "youtube", "telegram_enabled": true, "telegram_target_ids": []string{"tg-main"}},
		},
	}
	writeJSON(t, paths.opsAccounts, accounts)
	writeJSON(t, paths.legacySeen, []string{"https://x.com/alice/status/123456789", "youtube:UCabcdefghijklmnopqrstuv:video-1"})
	writeJSON(t, paths.collectorState, map[string]collectors.CollectorState{
		"x:acct-x":                         {SourceKey: "x:acct-x", BaselineReady: true, Cursor: "{\"seen_ids\":[\"123456789\"]}"},
		"youtube:UCabcdefghijklmnopqrstuv": {SourceKey: "youtube:UCabcdefghijklmnopqrstuv", BaselineReady: true, Cursor: "{\"channel_id\":\"UCabcdefghijklmnopqrstuv\",\"seen_ids\":[\"video-1\"],\"live_baseline_ready\":true,\"live_seen_ids\":[\"video-1\"]}"},
	})
	archive := map[string]collectors.ArchiveRecord{
		"youtube:UCabcdefghijklmnopqrstuv:live:video-1": {
			ID: "archive-1", ExternalKey: "youtube:UCabcdefghijklmnopqrstuv:live:video-1",
			Source: collectors.SourceIdentity{Platform: "youtube", Account: "UCabcdefghijklmnopqrstuv", ContentID: "live:video-1"},
			Kind:   "youtube_live", Status: collectors.ArchiveLegacySeen,
		},
		"youtube:UCabcdefghijklmnopqrstuv:live:video-2": {
			ID: "archive-2", ExternalKey: "youtube:UCabcdefghijklmnopqrstuv:live:video-2",
			Source: collectors.SourceIdentity{Platform: "youtube", Account: "UCabcdefghijklmnopqrstuv", ContentID: "live:video-2"},
			Kind:   "youtube_live", Status: collectors.ArchiveLegacySeen,
		},
	}
	writeJSON(t, paths.archive, archive)
	writeJSON(t, paths.taskLedger, []tasks.Record{})
	writeJSON(t, paths.drainSnapshot, fileDrainSnapshot{ProducersPaused: true, Samples: []migration.DrainSample{
		{CapturedAt: time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)},
		{CapturedAt: time.Date(2026, 11, 25, 10, 6, 0, 0, time.UTC)},
	}})
	if err := os.Mkdir(paths.rollbackDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"previous-code.txt", "go-config.yaml", "monitor-config.yaml", "source-registry.json", "ops-accounts.json", "seen_urls.json", "collector-state.json", "collector-archive.json", "task-ledger.json"} {
		write(filepath.Join(paths.rollbackDir, name), "synthetic-private-backup:"+name)
	}
	return paths
}

func writeJSON(t *testing.T, path string, value any) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func hasCode(codes []string, expected string) bool {
	for _, code := range codes {
		if code == expected {
			return true
		}
	}
	return false
}

func copyTestFile(t *testing.T, source, target string) {
	t.Helper()
	data, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func createTikTokSQLiteFixture(t *testing.T, path string) {
	t.Helper()
	python := "python"
	if _, err := exec.LookPath(python); err != nil {
		python = "python3"
		if _, err := exec.LookPath(python); err != nil {
			t.Fatal("Python with sqlite3 is required for the migration preflight integration test")
		}
	}
	script := "import sqlite3,sys; d=sqlite3.connect(sys.argv[1]); d.executescript('''CREATE TABLE processed(account_id TEXT,video_id TEXT,date TEXT,status TEXT,created_at TEXT,aid TEXT,bvid TEXT); CREATE TABLE config(account_id TEXT,key TEXT,value TEXT); CREATE TABLE collection_tasks(account_id TEXT,video_id TEXT,season_id TEXT,aid TEXT,bvid TEXT,status TEXT,attempts INTEGER,next_retry_at INTEGER,error_summary TEXT,created_at TEXT); INSERT INTO processed VALUES('https://www.tiktok.com/@creator','video-1','20261124','ok','2026-11-24 12:00:00',NULL,'');'''); d.commit(); d.close()"
	command := exec.Command(python, "-B", "-c", script, path)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("create sqlite fixture failed: %v: %s", err, output)
	}
}
