package ops

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gotobot/internal/scheduler/tasks"
)

func taskViewMap(t *testing.T, record tasks.Record, now time.Time) map[string]any {
	t.Helper()
	view := makeTaskView(record, now)
	data, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	var result map[string]any
	if err := json.Unmarshal(data, &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestTaskViewReportsFilesystemPresenceSeparatelyFromLedgerReference(t *testing.T) {
	media := filepath.Join(t.TempDir(), "external-recording.mp4")
	if err := os.WriteFile(media, []byte("synthetic media"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	record := tasks.Record{
		ID: "external-recording", Status: tasks.StatusDone,
		ArtifactPaths: []string{media},
		Artifacts:     []tasks.ArtifactRef{{Path: media, Owner: tasks.SourceOwnedExternal, State: tasks.ArtifactRetained, DeletePolicy: tasks.DeleteByExternalOwner}},
		UpdatedAt:     now,
	}

	present := taskViewMap(t, record, now)
	if got := present["media_presence"]; got != "present" {
		t.Fatalf("media_presence = %v, want present", got)
	}
	if got := present["presence_evidence"]; got != "filesystem_lstat" {
		t.Fatalf("presence_evidence = %v, want filesystem_lstat", got)
	}
	if got := present["cleanup_policy"]; got != string(tasks.DeleteByExternalOwner) {
		t.Fatalf("cleanup_policy = %v, want %s", got, tasks.DeleteByExternalOwner)
	}
	if got, _ := present["cleanup_reason"].(string); !strings.Contains(got, "外部") {
		t.Fatalf("cleanup_reason = %v, want an external-owner explanation", got)
	}

	if err := os.Remove(media); err != nil {
		t.Fatal(err)
	}
	missing := taskViewMap(t, record, now.Add(time.Second))
	if got := missing["media_presence"]; got != "missing" {
		t.Fatalf("media_presence after removal = %v, want missing despite retained ledger reference", got)
	}
}

func TestTaskViewExposesCleanupRetryAndActualCleanupEvidence(t *testing.T) {
	media := filepath.Join(t.TempDir(), "managed-recording.mp4")
	if err := os.WriteFile(media, []byte("synthetic media"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	retryAt := now.Add(15 * time.Minute)
	record := tasks.Record{
		ID: "managed-recording", Status: tasks.StatusCleanupPending, ManagedByTGBot: true,
		CleanupAfter: now.Add(-time.Minute), CleanupAttempts: 2, NextCleanupAt: retryAt,
		Error: "cleanup failed: permission denied", ArtifactPaths: []string{media},
		Artifacts: []tasks.ArtifactRef{{Path: media, Owner: tasks.SourceOwnedByTGBot, State: tasks.ArtifactRetained, DeletePolicy: tasks.DeleteAfterRetention, LastError: "permission denied"}},
		UpdatedAt: now,
	}
	retry := taskViewMap(t, record, now)
	if got := retry["cleanup_attempts"]; got != float64(2) {
		t.Fatalf("cleanup_attempts = %v, want 2", got)
	}
	if got := retry["next_cleanup_at"]; got != retryAt.Format(time.RFC3339Nano) {
		t.Fatalf("next_cleanup_at = %v, want %s", got, retryAt.Format(time.RFC3339Nano))
	}
	if got, _ := retry["cleanup_reason"].(string); !strings.Contains(got, "permission denied") {
		t.Fatalf("cleanup_reason = %v, want the recorded failure", got)
	}

	cleanedAt := now.Add(2 * time.Hour)
	record.Status = tasks.StatusCleaned
	record.Artifacts[0].State = tasks.ArtifactDeleted
	record.Artifacts[0].Events = []tasks.ArtifactEvent{{At: cleanedAt, To: tasks.ArtifactDeleted, Action: "cleanup_completed"}}
	record.NextCleanupAt = time.Time{}
	cleaned := taskViewMap(t, record, cleanedAt)
	if got := cleaned["cleanup_completed_at"]; got != cleanedAt.Format(time.RFC3339Nano) {
		t.Fatalf("cleanup_completed_at = %v, want %s", got, cleanedAt.Format(time.RFC3339Nano))
	}
	if got := cleaned["media_presence"]; got != "present" {
		t.Fatalf("media_presence for a synthetic leftover = %v, want present", got)
	}
	if got, _ := cleaned["cleanup_reason"].(string); !strings.Contains(got, "核对") {
		t.Fatalf("cleanup_reason = %v, want a state mismatch explanation", got)
	}
}

func TestTaskViewShowsStreamlinkCleanupReceiptForExternalArtifact(t *testing.T) {
	now := time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC)
	cleanedAt := now.Add(-time.Minute)
	media := filepath.Join(t.TempDir(), "streamlink-recording.mp4")
	record := tasks.Record{
		ID: "stream-task-1", Status: tasks.StatusDone,
		Task:          tasks.Task{Source: tasks.RouteSource{Site: "streamlink"}},
		ArtifactPaths: []string{media},
		Artifacts:     []tasks.ArtifactRef{{Path: media, Owner: tasks.SourceOwnedExternal, State: tasks.ArtifactRetained, DeletePolicy: tasks.DeleteByExternalOwner}},
		UpdatedAt:     now,
	}
	receipts := map[string]StreamlinkCleanupReceipt{
		"stream-task-1": {TaskID: "stream-task-1", CleanupState: "deleted", CleanupAt: cleanedAt.Format(time.RFC3339Nano), CleanupAttempts: 1},
	}
	view := taskViewWithStreamlinkReceipts(record, now, receipts)
	if view.MediaPresence != "missing" || view.CleanupEvidenceSource != "streamlink_recorder_status" || view.ExternalCleanupState != "deleted" {
		t.Fatalf("streamlink media evidence = %#v", view)
	}
	if !view.CleanupCompletedAt.Equal(cleanedAt) || !strings.Contains(view.CleanupReason, "Streamlink") {
		t.Fatalf("cleanup completion evidence = %#v", view)
	}
}
