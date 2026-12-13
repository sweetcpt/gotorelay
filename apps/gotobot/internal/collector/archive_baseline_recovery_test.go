package collectors

import (
	"context"
	"path/filepath"
	"testing"
)

func TestArchiveBaselinePreservesExistingDeliveryAndImportEvidence(t *testing.T) {
	cases := []struct {
		name   string
		status ArchiveStatus
		taskID string
		code   string
	}{
		{"task_created", ArchiveTaskCreated, "existing-task", ""},
		{"task_pending", ArchiveTaskPending, "", ""},
		{"task_failed", ArchiveTaskFailed, "", "media_download_failed"},
		{"unrouted", ArchiveUnrouted, "", "no_route"},
		{"replay_cached", ArchiveReplayCached, "", ""},
		{"legacy_seen", ArchiveLegacySeen, "", ""},
		{"legacy_completed", ArchiveLegacyCompleted, "", ""},
		{"legacy_retryable", ArchiveLegacyRetryable, "", "legacy_failed"},
		{"already_baseline", ArchiveBaseline, "", ""},
		{"discovered_with_task", ArchiveDiscovered, "existing-task", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "archive.json")
			store, err := NewArchiveStore(ArchiveConfig{Path: path})
			if err != nil {
				t.Fatal(err)
			}
			post := testCollectedPost()
			if _, err := store.SaveDiscovered(post, nil); err != nil {
				t.Fatal(err)
			}
			if err := store.updateStatus(post.ExternalKey(), tc.status, tc.taskID, tc.code); err != nil {
				t.Fatal(err)
			}
			sink := &recordingPostSubmitter{}
			handler := NewArchivePostHandler(store, nil, sink, ArchiveHandlerConfig{})
			if err := handler.Handle(context.Background(), post, true); err != nil {
				t.Fatalf("baseline Handle: %v", err)
			}
			if sink.calls != 0 {
				t.Fatalf("baseline submitted %d tasks", sink.calls)
			}
			for restart := 0; restart < 2; restart++ {
				got, found, err := store.Get(post.ExternalKey())
				if err != nil || !found || got.Status != tc.status || got.TaskID != tc.taskID || got.ErrorCode != tc.code {
					t.Fatalf("baseline erased archive evidence: status=%s task=%q code=%q found=%v err=%v",
						got.Status, got.TaskID, got.ErrorCode, found, err)
				}
				store, err = NewArchiveStore(ArchiveConfig{Path: path})
				if err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
