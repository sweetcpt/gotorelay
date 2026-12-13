package ops

import (
	"gotobot/internal/server/mcpquery/taskread"
	"gotobot/internal/scheduler/tasks"
	"time"
)

// These inspectors reuse the panel's local Lstat evidence. No caller-supplied
// path, media bytes, raw filesystem error, or arbitrary text leaves the store.
func (s *MCPReadService) InspectTask(record tasks.Record, now time.Time) taskread.StorageEvidence {
	paths := taskArtifactPaths(record)
	v := taskread.StorageEvidence{CleanupPolicy: taskCleanupPolicy(record, paths), CleanupCompletedAt: latestArtifactEvent(record, "cleanup_completed"), CheckedAt: now.UTC()}
	if len(paths) > 100 {
		v.Presence = "unknown"
		v.Evidence = "path_bound_exceeded"
		return v
	}
	v.Presence, v.Evidence = inspectTaskArtifacts(paths)
	if record.P3 != nil && record.CleanupAfter.IsZero() {
		v.CleanupAfter = record.P3.RetentionUntil.UTC()
	}
	if s.d.streamlink != nil && record.Task.RoutingSource().Site == "streamlink" {
		if receipt, ok := s.d.streamlink.CleanupReceipts()[record.ID]; ok {
			v.ExternalCleanupState = mcpEnum(receipt.CleanupState, "deleted", "cleanup_pending", "deleting", "retained_manual", "missing_unconfirmed")
			v.CleanupEvidenceSource = "streamlink_recorder_status"
			v.CleanupPolicy = string(tasks.DeleteByExternalOwner)
			v.CleanupAttempts = &receipt.CleanupAttempts
			v.CleanupCompletedAt, _ = time.Parse(time.RFC3339Nano, receipt.CleanupAt)
			v.NextCleanupAt, _ = time.Parse(time.RFC3339Nano, receipt.NextCleanupAt)
		}
	}
	return v
}
func (s *MCPReadService) InspectArtifact(a tasks.ArtifactRef, now time.Time) taskread.StorageEvidence {
	state, evidence := inspectArtifactPath(a.Path)
	return taskread.StorageEvidence{Presence: state, Evidence: evidence, CheckedAt: now.UTC(), CleanupCompletedAt: latestArtifactEventFor(a, "cleanup_completed")}
}
