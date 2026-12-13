package ops

import (
	"context"
	"errors"
	"os"
	"time"

	"gotobot/internal/server/mcpaction"
	"gotobot/internal/scheduler/tasks"
)

type conditionalTaskCanceler interface {
	CancelTaskIf(context.Context, string, func(tasks.Record) bool) (tasks.Record, error)
}

func (s *MCPReadService) TaskActionSupported(action string) bool {
	if s == nil || s.d == nil || s.d.ledger == nil {
		return false
	}
	switch action {
	case "resolve_task":
		return true
	case "retry_task", "redeliver_target":
		return s.d.retryer != nil
	case "cancel_task":
		_, ok := s.d.canceler.(conditionalTaskCanceler)
		return ok
	default:
		return false
	}
}
func (s *MCPReadService) taskPlan(r mcpaction.Request, record tasks.Record) (mcpaction.Plan, error) {
	p := mcpaction.Plan{Action: r.Action, Object: r.Object, Revision: s.configRevision(r.Action, record), Changes: []mcpaction.Change{}, Targets: []mcpaction.Target{}}
	if !s.TaskActionSupported(r.Action) {
		return p, mcpaction.ErrUnsupported
	}
	if r.Object != record.ID || (r.Action != "resolve_task" && (r.Action == "redeliver_target") != (r.Related != "")) {
		return p, mcpaction.ErrInvalid
	}
	now := time.Now().UTC()
	if r.Action != "cancel_task" {
		if record.P3 != nil || record.AlertAcknowledged || (record.Status != tasks.StatusFailed && record.Status != tasks.StatusDone) || record.Queue.State != tasks.QueueCompleted || record.Queue.LeaseUntil.After(now) || record.PendingDeliveryCount() > 0 {
			return p, mcpaction.ErrBlocked
		}
		for _, d := range record.Deliveries {
			if d.LeaseUntil.After(now) {
				return p, mcpaction.ErrBlocked
			}
		}
	}
	if r.Action == "resolve_task" {
		return s.resolutionPlan(r, record, p)
	}
	if r.Action == "retry_task" || r.Action == "redeliver_target" {
		if record.Task.Kind == tasks.KindTag || record.Queue.NextDispatchAt.After(now) || record.Queue.ScheduledAt.After(now) {
			return p, mcpaction.ErrBlocked
		}
		if len(record.ArtifactPaths)+len(record.Task.MediaPaths) == 0 {
			return p, mcpaction.ErrSourceMissing
		}
		if !record.Retryable(now) || record.FailedBeforeDelivery() {
			return p, mcpaction.ErrBlocked
		}
		// This operation cannot start an arbitrary old downloader URL. A GET
		// can only be retried using its existing retained regular artifacts.
		if record.Task.Kind == tasks.KindGet && len(record.ArtifactPaths) == 0 {
			return p, mcpaction.ErrUnsupported
		}
		for _, f := range append(append([]string{}, record.ArtifactPaths...), record.Task.MediaPaths...) {
			v, e := os.Lstat(f)
			if e != nil || !v.Mode().IsRegular() || v.Size() == 0 {
				return p, mcpaction.ErrSourceMissing
			}
		}
		for _, d := range record.Deliveries {
			if d.Status == tasks.DeliveryFailed {
				if r.Related != "" && s.alias("tgt_", d.TargetID) != r.Related {
					continue
				}
				if d.TargetID == "" || d.CollectionNextRetryAt.After(now) || s.taskTarget(record, s.alias("tgt_", d.TargetID)) == "" {
					return p, mcpaction.ErrBlocked
				}
				a := s.alias("tgt_", d.TargetID)
				p.Targets = append(p.Targets, cfgTarget(a, string(d.Platform), d.DisplayName, d.Required))
				p.Changes = append(p.Changes, cfgChange("delivery:"+a, "failed", "pending"))
			}
		}
		if len(p.Targets) == 0 || (r.Related != "" && len(p.Targets) != 1) {
			return p, mcpaction.ErrBlocked
		}
		p.Effect = "Retry only listed failed targets with retained files; completed and uncertain targets stay frozen; may publish"
	} else {
		if record.Terminal() {
			return p, mcpaction.ErrBlocked
		}
		for _, d := range record.Deliveries {
			if d.Status == tasks.DeliveryUploading || d.Status == tasks.DeliveryUncertain {
				return p, mcpaction.ErrBlocked
			}
			if d.Status == tasks.DeliveryPending {
				a := s.alias("tgt_", d.TargetID)
				p.Targets = append(p.Targets, cfgTarget(a, string(d.Platform), d.DisplayName, d.Required))
			}
		}
		p.Effect = "persist cancellation before signaling the existing worker; no media cleanup or delivery receipt rewrite"
	}
	p.Changes = append(p.Changes, cfgChange("task_status", string(record.Status), map[bool]string{true: "pending", false: "canceled"}[r.Action != "cancel_task"]))
	p.Targets = cfgUniqueTargets(p.Targets)
	return p, nil
}
func (s *MCPReadService) PreviewTaskAction(ctx context.Context, r mcpaction.Request) (mcpaction.Plan, error) {
	if ctx.Err() != nil {
		return mcpaction.Plan{}, ctx.Err()
	}
	if !s.TaskActionSupported(r.Action) {
		return mcpaction.Plan{}, mcpaction.ErrUnsupported
	}
	if e := mcpaction.ValidateRequest(r); e != nil {
		return mcpaction.Plan{}, e
	}
	record, ok := s.d.ledger.Get(r.Object)
	if !ok {
		return mcpaction.Plan{}, mcpaction.ErrMissing
	}
	return s.taskPlan(r, record)
}
func (s *MCPReadService) ApplyTaskAction(ctx context.Context, r mcpaction.Request, p mcpaction.Plan, _ string) (mcpaction.Outcome, error) {
	if e := ctx.Err(); e != nil {
		return mcpaction.Outcome{}, e
	}
	check := func(v tasks.Record) bool {
		actual, e := s.taskPlan(r, v)
		return e == nil && actual.Revision == p.Revision
	}
	if r.Action == "cancel_task" {
		c, ok := s.d.canceler.(conditionalTaskCanceler)
		if !ok {
			return mcpaction.Outcome{}, mcpaction.ErrUnsupported
		}
		v, e := c.CancelTaskIf(ctx, r.Object, check)
		if e != nil {
			if errors.Is(e, tasks.ErrActionRevision) {
				return mcpaction.Outcome{}, mcpaction.ErrConflict
			}
			return mcpaction.Outcome{}, mcpaction.ErrUncertain
		}
		read, ok := s.d.ledger.Get(v.ID)
		if !ok || read.Status != tasks.StatusCanceled {
			return mcpaction.Outcome{}, mcpaction.ErrUncertain
		}
		if s.d.manager != nil {
			_ = s.d.manager.AddAudit("task.cancel", v.ID, "MCP approved task cancellation")
		}
		return mcpaction.Outcome{State: "succeeded", TaskID: v.ID, TaskStatus: string(read.Status), QueueState: string(read.Queue.State), Evidence: "ledger_cancellation_verified", BusinessUpdatedAt: read.UpdatedAt}, nil
	}
	if r.Action == "resolve_task" {
		original, ok := s.d.ledger.Get(r.Object)
		if !ok {
			return mcpaction.Outcome{}, mcpaction.ErrMissing
		}
		v, e := s.d.ledger.ResolveIf(r.Object, s.taskTarget(original, r.Related), r.Name, check)
		if errors.Is(e, tasks.ErrActionRevision) {
			return mcpaction.Outcome{}, mcpaction.ErrConflict
		}
		if e != nil {
			return mcpaction.Outcome{}, mcpaction.ErrUncertain
		}
		return mcpaction.Outcome{State: "succeeded", TaskID: v.ID, TaskStatus: string(v.Status), Evidence: "ledger_" + r.Name, BusinessUpdatedAt: v.UpdatedAt}, nil
	}
	if (r.Action != "retry_task" && r.Action != "redeliver_target") || s.d.retryer == nil {
		return mcpaction.Outcome{}, mcpaction.ErrUnsupported
	}
	original, ok := s.d.ledger.Get(r.Object)
	if !ok {
		return mcpaction.Outcome{}, mcpaction.ErrMissing
	}
	target := s.taskTarget(original, r.Related)
	if r.Action == "redeliver_target" && target == "" {
		return mcpaction.Outcome{}, mcpaction.ErrConflict
	}
	updated, e := s.d.ledger.PrepareTargetRetryIf(r.Object, target, time.Now().UTC(), check)
	if e != nil {
		if errors.Is(e, tasks.ErrActionRevision) {
			return mcpaction.Outcome{}, mcpaction.ErrConflict
		}
		return mcpaction.Outcome{}, mcpaction.ErrUncertain
	}
	if e = s.d.retryer.Retry(ctx, updated.Task); e != nil {
		if rollback := s.d.ledger.RollbackPreparedRetry(r.Object, updated, original); rollback != nil {
			return mcpaction.Outcome{}, mcpaction.ErrUncertain
		}
		return mcpaction.Outcome{State: "failed", TaskID: r.Object, ErrorCode: "retry_schedule_failed", Evidence: "retry_reservation_rolled_back"}, nil
	}
	read, ok := s.d.ledger.Get(r.Object)
	if !ok || read.RetryCount != updated.RetryCount {
		return mcpaction.Outcome{}, mcpaction.ErrUncertain
	}
	if s.d.manager != nil {
		_ = s.d.manager.AddAudit("task.retry", r.Object, "MCP approved retained-artifact retry")
	}
	return mcpaction.Outcome{State: "queued", TaskID: r.Object, TaskStatus: string(read.Status), QueueState: string(read.Queue.State), Evidence: "existing_task_retry_scheduled", BusinessUpdatedAt: read.UpdatedAt}, nil
}

func (s *MCPReadService) taskTarget(v tasks.Record, alias string) string {
	if alias == "" {
		return ""
	}
	id := ""
	for _, d := range v.Deliveries {
		if s.alias("tgt_", d.TargetID) == alias {
			if id != "" {
				return ""
			}
			id = d.TargetID
		}
	}
	return id
}

func (s *MCPReadService) resolutionPlan(r mcpaction.Request, v tasks.Record, p mcpaction.Plan) (mcpaction.Plan, error) {
	p.Effect = "Record owner reconciliation only; no publishing, automatic retry, platform receipt or cleanup authorization"
	switch r.Name {
	case "acknowledge":
		if r.Related != "" || v.UncertainDeliveryCount() != 0 || (v.Status != tasks.StatusFailed && v.FailedDeliveryCount() == 0) {
			return p, mcpaction.ErrBlocked
		}
		for _, path := range append(append([]string{}, v.ArtifactPaths...), v.Task.MediaPaths...) {
			if _, err := os.Lstat(path); !os.IsNotExist(err) {
				return p, mcpaction.ErrBlocked
			}
		}
		for _, a := range v.Artifacts {
			if _, err := os.Lstat(a.Path); !os.IsNotExist(err) {
				return p, mcpaction.ErrBlocked
			}
		}
		for _, d := range v.Deliveries {
			if d.Status == tasks.DeliveryFailed {
				p.Targets = append(p.Targets, cfgTarget(s.alias("tgt_", d.TargetID), string(d.Platform), d.DisplayName, d.Required))
			}
		}
		p.Changes = append(p.Changes, cfgChange("alert", "active", "acknowledged"))
		return p, nil
	case "sent", "not_sent":
		id := s.taskTarget(v, r.Related)
		for _, d := range v.Deliveries {
			if id != "" && d.TargetID == id && d.Status == tasks.DeliveryUncertain {
				p.Targets = append(p.Targets, cfgTarget(r.Related, string(d.Platform), d.DisplayName, d.Required))
				p.Changes = append(p.Changes, cfgChange("delivery:"+r.Related, "uncertain", r.Name))
				return p, nil
			}
		}
		return p, mcpaction.ErrBlocked
	default:
		return p, mcpaction.ErrInvalid
	}
}
