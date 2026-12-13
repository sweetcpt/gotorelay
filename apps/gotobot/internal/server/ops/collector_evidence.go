package ops

import (
	"strings"
	"time"

	"gotobot/internal/collector"
	"gotobot/internal/scheduler/tasks"
)

// CollectorArchiveView adds evidence from the existing durable stores. A cache,
// an accepted task, and a completed delivery remain separate observations.
type CollectorArchiveView struct {
	collectors.ArchivePublicRecord
	Pipeline CollectorPipelineEvidence `json:"pipeline"`
}

type CollectorPipelineEvidence struct {
	DiscoveryState       string    `json:"discovery_state"`
	DownloadState        string    `json:"download_state"`
	MediaCount           int       `json:"media_count"`
	DownloadedMediaCount int       `json:"downloaded_media_count"`
	DeliveryState        string    `json:"delivery_state"`
	SuccessfulDeliveries int       `json:"successful_deliveries"`
	FailedDeliveries     int       `json:"failed_deliveries"`
	UncertainDeliveries  int       `json:"uncertain_deliveries"`
	PendingDeliveries    int       `json:"pending_deliveries"`
	ReasonCode           string    `json:"reason_code,omitempty"`
	DeliveryUpdatedAt    time.Time `json:"delivery_updated_at,omitempty"`
}

func (d *Dashboard) collectorArchiveViews(records []collectors.ArchivePublicRecord) []CollectorArchiveView {
	views := make([]CollectorArchiveView, 0, len(records))
	for _, record := range records {
		evidence := CollectorPipelineEvidence{
			DiscoveryState: "discovered", DownloadState: "not_required",
			MediaCount: len(record.Media), DeliveryState: "not_submitted",
		}
		if len(record.Media) > 0 {
			evidence.DownloadState = "not_recorded"
			if d.collectorArchive != nil {
				if internal, found, err := d.collectorArchive.Get(record.ExternalKey); err == nil && found && internal.ID == record.ID && len(internal.Media) == len(record.Media) {
					for i, media := range internal.Media {
						publicMedia := record.Media[i]
						if media.ID != publicMedia.ID || media.Type != publicMedia.Type || media.Fingerprint != publicMedia.Fingerprint {
							evidence.DownloadedMediaCount = 0
							evidence.DownloadState = "unavailable"
							break
						}
						if strings.TrimSpace(media.LocalPath) != "" {
							evidence.DownloadedMediaCount++
						}
					}
				}
			}
			if evidence.DownloadedMediaCount == evidence.MediaCount {
				evidence.DownloadState = "recorded"
			} else if evidence.DownloadedMediaCount > 0 {
				evidence.DownloadState = "partial_recorded"
			}
			// This describes a persisted download event, never current file
			// existence: janitor may already have cleaned delivered artifacts.
			if record.ErrorCode == "media_download_failed" {
				evidence.DownloadState = "failed"
			}
		}
		switch record.Status {
		case collectors.ArchiveBaseline:
			evidence.DiscoveryState = "baseline"
			evidence.DeliveryState = "baseline"
		case collectors.ArchiveReplayCached:
			evidence.DiscoveryState = "replay_cached"
			evidence.DeliveryState = "replay_cached"
		case collectors.ArchiveLegacySeen:
			evidence.DiscoveryState = "legacy_history"
			evidence.DeliveryState = "accepted_unverified"
			evidence.ReasonCode = "legacy_sender_accepted_no_target_receipt"
		case collectors.ArchiveLegacyCompleted:
			evidence.DiscoveryState = "legacy_history"
			evidence.DeliveryState = "legacy_history"
		case collectors.ArchiveLegacyRetryable:
			evidence.DiscoveryState = "legacy_history"
			evidence.DeliveryState = "legacy_unconfirmed"
		case collectors.ArchiveTaskPending:
			evidence.DeliveryState = "pending_submission"
		case collectors.ArchiveUnrouted:
			evidence.DeliveryState = "unrouted"
		case collectors.ArchiveTaskFailed:
			if record.ErrorCode == "task_submission_failed" {
				evidence.DeliveryState = "submission_failed"
			} else if record.ErrorCode == "replay_delivery_failed" {
				evidence.DeliveryState = "replay_failed"
			}
			evidence.ReasonCode = safeCollectorEvidenceReason(record.ErrorCode)
		}
		if record.TaskID != "" {
			evidence.DeliveryState = "receipt_unavailable"
			if d.ledger != nil {
				if task, found := d.ledger.Get(record.TaskID); found {
					evidence = collectorTaskEvidence(record, task, evidence)
				} else {
					evidence.DeliveryState = "receipt_missing"
					evidence.ReasonCode = "task_receipt_missing"
				}
			}
		}
		views = append(views, CollectorArchiveView{ArchivePublicRecord: record, Pipeline: evidence})
	}
	return views
}

func safeCollectorEvidenceReason(code string) string {
	switch code {
	case "media_download_failed", "replay_cache_failed", "replay_delivery_failed", "task_submission_failed":
		return code
	case "":
		return ""
	default:
		return "archive_operation_failed"
	}
}

func collectorTaskEvidence(archive collectors.ArchivePublicRecord, record tasks.Record, evidence CollectorPipelineEvidence) CollectorPipelineEvidence {
	source := archive.Source.Normalized()
	taskSource := record.Task.Source
	if source.Platform == "" || source.Account == "" || source.ContentID == "" || archive.TaskID == "" ||
		record.ID != archive.TaskID ||
		(strings.TrimSpace(record.Task.ID) != "" && record.Task.ID != record.ID) ||
		!strings.EqualFold(strings.TrimSpace(taskSource.Site), source.Platform) ||
		!strings.EqualFold(strings.TrimSpace(taskSource.Account), source.Account) ||
		strings.TrimSpace(taskSource.ContentID) != source.ContentID {
		evidence.DeliveryState = "receipt_identity_mismatch"
		evidence.ReasonCode = "task_receipt_identity_mismatch"
		return evidence
	}
	evidence.SuccessfulDeliveries = record.SuccessfulDeliveryCount()
	evidence.FailedDeliveries = record.FailedDeliveryCount()
	evidence.UncertainDeliveries = record.UncertainDeliveryCount()
	evidence.PendingDeliveries = record.PendingDeliveryCount()
	evidence.DeliveryUpdatedAt = record.UpdatedAt
	switch {
	case evidence.UncertainDeliveries > 0:
		evidence.DeliveryState = "uncertain"
		evidence.ReasonCode = "delivery_outcome_unconfirmed"
	case evidence.FailedDeliveries > 0:
		evidence.DeliveryState = "failed"
		if evidence.SuccessfulDeliveries > 0 {
			evidence.DeliveryState = "partial"
		}
		evidence.ReasonCode = "delivery_failed"
	case evidence.PendingDeliveries > 0 || !record.Terminal():
		evidence.DeliveryState = "pending"
	case record.Queue.State != "" && record.Queue.State != tasks.QueueCompleted:
		evidence.DeliveryState = "pending"
		evidence.ReasonCode = "queue_not_settled"
	case (record.Status == tasks.StatusDone || record.Status == tasks.StatusCleaned) &&
		evidence.SuccessfulDeliveries > 0 && record.RequiredDeliveriesComplete() &&
		record.AllDeliveriesSettledForCleanup():
		evidence.DeliveryState = "required_complete"
		evidence.ReasonCode = ""
	default:
		evidence.DeliveryState = "unconfirmed"
		evidence.ReasonCode = "delivery_receipt_incomplete"
	}
	return evidence
}
