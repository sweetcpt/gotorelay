package ops

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"gotobot/internal/scheduler/tasks"
	"gotobot/internal/server/mcpdiag"
)

type MCPDiagnosticQuery struct {
	Source        string
	Module        string
	Level         string
	TimeRange     string
	Platform      string
	TaskID        string
	SourceAlias   string
	CorrelationID string
	EventID       string
	ErrorCode     string
	OperationID   string
	// These entries are supplied only by the authorized in-process operation
	// service, never decoded from a model request.
	OperationEntries         []mcpdiag.LogEntry
	OperationSourceAvailable bool
	OperationsTruncated      bool
}

type DiagnosticPage[T any] struct {
	MCPPage[T]
	Truncated      bool     `json:"truncated"`
	MissingSources []string `json:"missing_sources"`
}

// diagnosticRecordErrorCode classifies a task or delivery error. Historical
// imports deliberately use their own codes so an old sender's "upload failed"
// never appears as a live retryable delivery.
func diagnosticRecordErrorCode(record tasks.Record, raw string) string {
	if record.IsLegacyImport() {
		lower := strings.ToLower(strings.TrimSpace(raw))
		if strings.Contains(lower, "pending_verification") || strings.Contains(lower, "unverified") ||
			strings.Contains(lower, "receipt") || record.Status != tasks.StatusFailed {
			return "legacy_import_unverified"
		}
		return "legacy_import_failed"
	}
	return mcpdiag.ClassifyError(raw)
}

func diagnosticQueueErrorCode(record tasks.Record) string {
	if record.Queue.DispatchAttempts > 0 {
		return "queue_dispatch_failed"
	}
	return mcpdiag.ClassifyError(record.Queue.LastError)
}

func diagnosticCleanupState(record tasks.Record) string {
	switch record.Status {
	case tasks.StatusCleanupPending:
		return "approved_awaiting_cleanup"
	case tasks.StatusCleaned:
		return "deleted"
	}
	for _, artifact := range record.Artifacts {
		if artifact.State == tasks.ArtifactQuarantined {
			return "quarantined"
		}
	}
	return "none"
}

func diagnosticCodeOrNone(code string) string {
	if strings.TrimSpace(code) == "" {
		return "none"
	}
	return code
}

func (q MCPDiagnosticQuery) validate(now time.Time) (time.Time, error) {
	if q.Source != "" {
		switch q.Source {
		case "ops_events", "task_ledger", "collector_state", "collector_archive", "python_monitor_status", "operation_ledger":
		default:
			return time.Time{}, ErrMCPInvalidArgument
		}
	}
	if q.Module != "" {
		switch q.Module {
		case "gotobot", "worker", "queue", "collector", "monitor", "showroom", "streamlink", "qqlink", "telegram", "y2a", "delivery", "download", "system", "x", "instagram", "youtube", "melink", "joylink", "tiktok", "tiktoklive", "ops", "bilibili", "acfun", "openlist", "p3", "api", "task", "recording", "cleanup", "archive", "operation", "unknown":
		default:
			return time.Time{}, ErrMCPInvalidArgument
		}
	}
	if q.Level != "" && q.Level != "info" && q.Level != "warning" && q.Level != "error" {
		return time.Time{}, ErrMCPInvalidArgument
	}
	if q.Platform != "" && mcpPlatform(q.Platform) != q.Platform {
		return time.Time{}, ErrMCPInvalidArgument
	}
	if len(q.TaskID) > 160 || len(q.SourceAlias) > 160 || len(q.CorrelationID) > 160 || len(q.EventID) > 160 || len(q.OperationID) > 160 || len(q.ErrorCode) > 80 {
		return time.Time{}, ErrMCPInvalidArgument
	}
	switch q.TimeRange {
	case "", "1h":
		return now.Add(-time.Hour), nil
	case "15m":
		return now.Add(-15 * time.Minute), nil
	case "6h":
		return now.Add(-6 * time.Hour), nil
	case "24h":
		return now.Add(-24 * time.Hour), nil
	case "7d":
		return now.Add(-7 * 24 * time.Hour), nil
	default:
		return time.Time{}, ErrMCPInvalidArgument
	}
}

func (s *MCPReadService) DiagnosticSources(ctx context.Context) ([]mcpdiag.LogSource, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	_, pythonErr := s.PythonMonitorStatus(ctx)
	pythonConfigured := pythonMonitorControlFor(s.d).configured()
	pythonFreshness := "heartbeat_unavailable"
	pythonDetail := "Configured, but no valid signed heartbeat is available. Check the Python monitor heartbeat writer and signature configuration."
	if !pythonConfigured {
		pythonFreshness = "not_configured"
		pythonDetail = "Signed Python monitor heartbeat is not configured. Configure the heartbeat endpoint and HMAC key to enable this source."
	}
	if pythonErr == nil {
		pythonFreshness = "signed_heartbeat"
		pythonDetail = "Recent HMAC-verified Python monitor heartbeat aggregate without account identifiers."
	}
	return []mcpdiag.LogSource{
		{Name: "ops_events", Kind: "structured_event_store", Available: s.d.store != nil, Freshness: "runtime", Detail: "bounded structured operations events"},
		{Name: "task_ledger", Kind: "durable_task_ledger", Available: s.d.ledger != nil, Freshness: "runtime", Detail: "task, queue, delivery and artifact evidence"},
		{Name: "collector_state", Kind: "durable_collector_state", Available: s.d.collectorState != nil, Freshness: "runtime", Detail: "per-source collector success, failure and cooldown evidence"},
		{Name: "collector_archive", Kind: "durable_collector_archive", Available: s.d.collectorArchive != nil, Freshness: "runtime", Detail: "content acceptance/task linkage and safe error codes"},
		{Name: "python_monitor_status", Kind: "signed_python_heartbeat", Available: pythonErr == nil, Freshness: pythonFreshness, Detail: pythonDetail},
	}, nil
}

func (s *MCPReadService) pythonMonitorLogEntries(ctx context.Context, cutoff time.Time) []mcpdiag.LogEntry {
	status, err := s.PythonMonitorStatus(ctx)
	if err != nil {
		return nil
	}
	at := time.UnixMilli(int64(status.HeartbeatAt * 1000)).UTC()
	if at.Before(cutoff) {
		return nil
	}
	running := 0
	for _, source := range status.Sources {
		if source.Running {
			running++
		}
	}
	state := "idle"
	if running > 0 {
		state = "running"
	}
	summary := fmt.Sprintf("signed Python monitor heartbeat: sources=%d running=%d", len(status.Sources), running)
	identity := status.ConfigRevision + "|" + at.Format(time.RFC3339Nano)
	return []mcpdiag.LogEntry{{
		At: at, EventID: s.alias("diag_evt_", "python|"+identity), CorrelationID: s.alias("corr_", status.ConfigRevision),
		Source: "python_monitor_status", Module: "monitor", Stage: "heartbeat", Level: "info", Status: state,
		Summary: summary,
	}}
}

func (s *MCPReadService) eventLogEntries(cutoff time.Time) []mcpdiag.LogEntry {
	if s.d.store == nil {
		return nil
	}
	out := []mcpdiag.LogEntry{}
	for i, a := range s.d.store.Events(0) {
		if a.At.Before(cutoff) {
			continue
		}
		module := mcpEventSource(a.Source)
		status := mcpEventStatus(a.Status)
		code := ""
		if a.Message != "" && (status == "failed" || status == "error" || status == "warning" || status == "warn" || status == "blocked" || status == "uncertain" || status == "timeout" || status == "retrying") {
			code = mcpdiag.ClassifyError(a.Message)
		}
		taskID := ""
		if s.d.ledger != nil {
			if _, ok := s.d.ledger.Get(a.Subject); ok {
				taskID = a.Subject
			}
		}
		rawIdentity := fmt.Sprintf("%d|%s|%s|%s|%s|%s", i, a.At.UTC().Format(time.RFC3339Nano), a.Source, a.Subject, a.Stage, a.Status)
		out = append(out, mcpdiag.LogEntry{
			At: a.At.UTC(), EventID: s.alias("diag_evt_", rawIdentity), CorrelationID: s.alias("corr_", a.Subject),
			Source: "ops_events", Module: module, Stage: mcpEnum(a.Stage, "download", "upload", "delivery", "cleanup", "task", "queue", "poll", "polling", "fetch", "recording", "notify", "notification", "start", "finish", "error", "replay", "heartbeat", "login", "verify", "collect", "dispatch"),
			Level: mcpdiag.Level(status, code), Status: status, Platform: mcpPlatform(a.Platform), TaskID: taskID,
			ErrorCode: code, ErrorCategory: mcpdiag.ErrorCategory(code), Summary: mcpdiag.SafeSummary(a.Message), Retryable: mcpdiag.Retryable(code),
		})
	}
	return out
}

func (s *MCPReadService) taskLogEntries(ctx context.Context, cutoff time.Time) ([]mcpdiag.LogEntry, error) {
	if s.d.ledger == nil {
		return nil, nil
	}
	out := []mcpdiag.LogEntry{}
	err := s.d.ledger.WalkRecords(ctx, func(r tasks.Record) bool {
		corr := s.alias("corr_", r.ID)
		if !r.UpdatedAt.Before(cutoff) && (r.Error != "" || r.Warning != "" || r.Status == tasks.StatusFailed) {
			raw := r.Error
			level := "error"
			if raw == "" {
				raw = r.Warning
				level = "warning"
			}
			code := diagnosticRecordErrorCode(r, raw)
			out = append(out, mcpdiag.LogEntry{At: r.UpdatedAt.UTC(), EventID: s.alias("diag_evt_", r.ID+"|task|"+r.UpdatedAt.UTC().Format(time.RFC3339Nano)), CorrelationID: corr, Source: "task_ledger", Module: "task", Stage: "task", Level: level, Status: string(r.Status), TaskID: r.ID, ErrorCode: code, Summary: mcpdiag.SafeSummary(raw), Retryable: mcpdiag.Retryable(code)})
		}
		if !r.UpdatedAt.Before(cutoff) && r.Queue.LastError != "" {
			code := diagnosticQueueErrorCode(r)
			out = append(out, mcpdiag.LogEntry{At: r.UpdatedAt.UTC(), EventID: s.alias("diag_evt_", r.ID+"|queue|"+r.UpdatedAt.UTC().Format(time.RFC3339Nano)), CorrelationID: corr, Source: "task_ledger", Module: "queue", Stage: "queue", Level: "error", Status: string(r.Queue.State), TaskID: r.ID, ErrorCode: code, Summary: mcpdiag.SafeSummary(r.Queue.LastError), Retryable: mcpdiag.Retryable(code)})
		}
		for i, d := range r.Deliveries {
			at := d.UpdatedAt
			if at.IsZero() {
				at = r.UpdatedAt
			}
			if at.Before(cutoff) || (d.Error == "" && d.Status != tasks.DeliveryFailed && d.Status != tasks.DeliveryUncertain) {
				continue
			}
			code := diagnosticRecordErrorCode(r, d.Error)
			if d.Status == tasks.DeliveryUncertain {
				code = "uncertain_delivery"
				if r.IsLegacyImport() {
					code = "legacy_import_unverified"
				}
			}
			out = append(out, mcpdiag.LogEntry{At: at.UTC(), EventID: s.alias("diag_evt_", r.ID+"|delivery|"+strconv.Itoa(i)+"|"+at.UTC().Format(time.RFC3339Nano)), CorrelationID: corr, Source: "task_ledger", Module: "delivery", Stage: "delivery", Level: mcpdiag.Level(string(d.Status), code), Status: string(d.Status), Platform: mcpPlatform(string(d.Platform)), TaskID: r.ID, ErrorCode: code, Summary: mcpdiag.SafeSummary(d.Error), Retryable: mcpdiag.Retryable(code)})
		}
		if r.P3 != nil {
			for i, e := range r.P3.Events {
				if e.At.Before(cutoff) || e.Error == "" {
					continue
				}
				code := mcpdiag.ClassifyError(e.Error)
				out = append(out, mcpdiag.LogEntry{At: e.At.UTC(), EventID: s.alias("diag_evt_", r.ID+"|recording|"+strconv.Itoa(i)+"|"+e.ID), CorrelationID: corr, Source: "task_ledger", Module: "recording", Stage: "recording", Level: "error", Status: string(e.State), TaskID: r.ID, ErrorCode: code, Summary: mcpdiag.SafeSummary(e.Error), Retryable: mcpdiag.Retryable(code)})
			}
		}
		for i, a := range r.Artifacts {
			if a.UpdatedAt.Before(cutoff) || a.LastError == "" {
				continue
			}
			code := mcpdiag.ClassifyError(a.LastError)
			out = append(out, mcpdiag.LogEntry{At: a.UpdatedAt.UTC(), EventID: s.alias("diag_evt_", r.ID+"|artifact|"+strconv.Itoa(i)+"|"+a.UpdatedAt.UTC().Format(time.RFC3339Nano)), CorrelationID: corr, Source: "task_ledger", Module: "cleanup", Stage: "cleanup", Level: "error", Status: string(a.State), TaskID: r.ID, ErrorCode: code, Summary: mcpdiag.SafeSummary(a.LastError), Retryable: mcpdiag.Retryable(code)})
		}
		return true
	})
	return out, err
}

func (s *MCPReadService) collectorStateLogEntries(cutoff time.Time) ([]mcpdiag.LogEntry, error) {
	if s.d.collectorState == nil {
		return nil, nil
	}
	states, err := s.d.collectorState.List()
	if err != nil {
		return nil, err
	}
	out := []mcpdiag.LogEntry{}
	for _, st := range states {
		if st.UpdatedAt.Before(cutoff) {
			continue
		}
		code := collectorDiagnosticCode(st.LastError, st.ConsecutiveFail)
		status := "ok"
		if code != "" || st.ConsecutiveFail > 0 {
			status = "failed"
		}
		alias := s.alias("runtime_", st.SourceKey)
		out = append(out, mcpdiag.LogEntry{At: st.UpdatedAt.UTC(), EventID: s.alias("diag_evt_", "collector|"+st.SourceKey+"|"+st.UpdatedAt.UTC().Format(time.RFC3339Nano)), CorrelationID: s.alias("corr_", st.SourceKey), Source: "collector_state", Module: "collector", Stage: "poll", Level: mcpdiag.Level(status, code), Status: status, SourceAlias: alias, ErrorCode: code, ErrorCategory: mcpdiag.ErrorCategory(code), Summary: mcpdiag.SafeSummary(code), Retryable: mcpdiag.Retryable(code)})
	}
	return out, nil
}

func collectorDiagnosticCode(lastError string, consecutiveFailures int) string {
	code := mcpdiag.ClassifyError(lastError)
	if code == "" && consecutiveFailures > 0 {
		return "source_failure"
	}
	return code
}

func (s *MCPReadService) collectorArchiveLogEntries(cutoff time.Time) ([]mcpdiag.LogEntry, error) {
	if s.d.collectorArchive == nil {
		return nil, nil
	}
	items, err := s.d.collectorArchive.ListPublic()
	if err != nil {
		return nil, err
	}
	out := []mcpdiag.LogEntry{}
	for _, item := range items {
		if item.UpdatedAt.Before(cutoff) || item.ErrorCode == "" {
			continue
		}
		code := mcpdiag.ClassifyError(item.ErrorCode)
		platform := mcpPlatform(item.Source.Platform)
		identity := item.ID
		if identity == "" {
			identity = item.ExternalKey
		}
		out = append(out, mcpdiag.LogEntry{At: item.UpdatedAt.UTC(), EventID: s.alias("diag_evt_", "archive|"+identity+"|"+item.UpdatedAt.UTC().Format(time.RFC3339Nano)), CorrelationID: s.alias("corr_", identity), Source: "collector_archive", Module: "archive", Stage: "archive", Level: "error", Status: string(item.Status), Platform: platform, TaskID: item.TaskID, ErrorCode: code, ErrorCategory: mcpdiag.ErrorCategory(code), Summary: mcpdiag.SafeSummary(item.ErrorCode), Retryable: mcpdiag.Retryable(code)})
	}
	return out, nil
}

func matchDiagnostic(entry mcpdiag.LogEntry, q MCPDiagnosticQuery) bool {
	if q.Source != "" && entry.Source != q.Source || q.Module != "" && entry.Module != q.Module || q.Level != "" && entry.Level != q.Level || q.Platform != "" && entry.Platform != q.Platform || q.TaskID != "" && entry.TaskID != q.TaskID || q.SourceAlias != "" && entry.SourceAlias != q.SourceAlias || q.CorrelationID != "" && entry.CorrelationID != q.CorrelationID || q.EventID != "" && entry.EventID != q.EventID || q.ErrorCode != "" && entry.ErrorCode != q.ErrorCode || q.OperationID != "" && entry.OperationID != q.OperationID {
		return false
	}
	return true
}

func (s *MCPReadService) diagnosticEntries(ctx context.Context, q MCPDiagnosticQuery) ([]mcpdiag.LogEntry, []string, bool, error) {
	cutoff, err := q.validate(time.Now().UTC())
	if err != nil {
		return nil, nil, false, err
	}
	items := []mcpdiag.LogEntry{}
	missing := []string{}
	sources, err := s.DiagnosticSources(ctx)
	if err != nil {
		return nil, nil, false, err
	}
	for _, source := range sources {
		if (q.Source == "" || q.Source == source.Name) && q.OperationID == "" && !source.Available {
			missing = append(missing, source.Name)
		}
	}
	if q.Source == "" || q.Source == "operation_ledger" {
		if !q.OperationSourceAvailable && (q.OperationID != "" || q.Source == "operation_ledger") {
			missing = append(missing, "operation_ledger")
		}
		for _, entry := range q.OperationEntries {
			if !entry.At.Before(cutoff) {
				items = append(items, entry)
			}
		}
	}
	if q.Source == "" || q.Source == "ops_events" {
		items = append(items, s.eventLogEntries(cutoff)...)
	}
	if q.Source == "" || q.Source == "task_ledger" {
		v, e := s.taskLogEntries(ctx, cutoff)
		if e != nil {
			return nil, nil, false, e
		}
		items = append(items, v...)
	}
	if q.Source == "" || q.Source == "collector_state" {
		v, e := s.collectorStateLogEntries(cutoff)
		if e != nil {
			return nil, nil, false, e
		}
		items = append(items, v...)
	}
	if q.Source == "" || q.Source == "collector_archive" {
		v, e := s.collectorArchiveLogEntries(cutoff)
		if e != nil {
			return nil, nil, false, e
		}
		items = append(items, v...)
	}
	if q.Source == "" || q.Source == "python_monitor_status" {
		items = append(items, s.pythonMonitorLogEntries(ctx, cutoff)...)
	}
	filtered := items[:0]
	for _, item := range items {
		// Legacy durable records have no originating-build identity. Never
		// stamp historical evidence with the currently running release.
		item.RuntimeCommit, item.ReleaseID, item.ArtifactSHA256 = "unknown", "unknown", "unknown"
		if matchDiagnostic(item, q) {
			filtered = append(filtered, item)
		}
	}
	sort.Slice(filtered, func(i, j int) bool {
		if filtered[i].At.Equal(filtered[j].At) {
			return filtered[i].EventID < filtered[j].EventID
		}
		return filtered[i].At.After(filtered[j].At)
	})
	truncated := len(filtered) > 5000 || q.OperationsTruncated
	if len(filtered) > 5000 {
		filtered = filtered[:5000]
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, false, err
	}
	sort.Strings(missing)
	return filtered, missing, truncated, nil
}

func diagnosticRoute(kind string, q MCPDiagnosticQuery, missing []string, truncated bool) string {
	// JSON framing avoids delimiter collisions, and binds every filter for both
	// log pages and error-summary pages (including correlation/event/operation).
	b, _ := json.Marshal([]any{q.Source, q.Module, q.Level, q.TimeRange, q.Platform, q.TaskID, q.SourceAlias, q.CorrelationID, q.EventID, q.ErrorCode, q.OperationID, missing, truncated})
	return kind + ":" + string(b)
}

func (s *MCPReadService) QueryLogs(ctx context.Context, q MCPDiagnosticQuery, limit int, cursor string) (DiagnosticPage[mcpdiag.LogEntry], error) {
	items, missing, truncated, err := s.diagnosticEntries(ctx, q)
	if err != nil {
		return DiagnosticPage[mcpdiag.LogEntry]{}, err
	}
	keys := make([]string, len(items))
	for i := range items {
		keys[i] = items[i].EventID
	}
	page, err := domainPage(s, diagnosticRoute("diagnostic_logs", q, missing, truncated), items, keys, limit, cursor)
	return DiagnosticPage[mcpdiag.LogEntry]{MCPPage: page, Truncated: truncated, MissingSources: missing}, err
}

func (s *MCPReadService) ErrorSummary(ctx context.Context, q MCPDiagnosticQuery, limit int, cursor string) (DiagnosticPage[mcpdiag.ErrorBucket], error) {
	items, missing, truncated, err := s.diagnosticEntries(ctx, q)
	if err != nil {
		return DiagnosticPage[mcpdiag.ErrorBucket]{}, err
	}
	byKey := map[string]mcpdiag.ErrorBucket{}
	for _, item := range items {
		if item.ErrorCode == "" {
			continue
		}
		key := item.ErrorCode + "|" + item.Module + "|" + item.Stage
		b := byKey[key]
		if b.Count == 0 {
			b = mcpdiag.ErrorBucket{ErrorCode: item.ErrorCode, Module: item.Module, Stage: item.Stage, FirstAt: item.At, LastAt: item.At}
		}
		b.Count++
		if item.At.Before(b.FirstAt) {
			b.FirstAt = item.At
		}
		if item.At.After(b.LastAt) {
			b.LastAt = item.At
		}
		byKey[key] = b
	}
	keys := make([]string, 0, len(byKey))
	for key := range byKey {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	itemsOut := make([]mcpdiag.ErrorBucket, 0, len(keys))
	for _, key := range keys {
		itemsOut = append(itemsOut, byKey[key])
	}
	page, err := domainPage(s, diagnosticRoute("diagnostic_errors", q, missing, truncated), itemsOut, keys, limit, cursor)
	return DiagnosticPage[mcpdiag.ErrorBucket]{MCPPage: page, Truncated: truncated, MissingSources: missing}, err
}

func (s *MCPReadService) DiagnoseTask(ctx context.Context, taskID string) (mcpdiag.Diagnosis, error) {
	if s.d.ledger == nil {
		return mcpdiag.Diagnosis{}, errMCPUnavailable
	}
	r, ok := s.d.ledger.Get(taskID)
	if !ok {
		return mcpdiag.Diagnosis{}, ErrMCPMissing
	}
	now := time.Now().UTC()
	result := mcpdiag.Diagnosis{Kind: "task", Subject: taskID, Status: string(r.Status), CorrelationID: s.alias("corr_", taskID), ObservedAt: now, EvidenceComplete: true, Facts: []mcpdiag.Fact{}, PossibleCauses: []string{}, SuggestedChecks: []string{}, Related: []mcpdiag.LogEntry{}}
	retained := len(r.ArtifactPaths) > 0 && r.Status != tasks.StatusCleaned
	result.Facts = append(result.Facts,
		mcpdiag.Fact{Key: "task_status", Value: string(r.Status)},
		mcpdiag.Fact{Key: "queue_state", Value: string(r.Queue.State)},
		mcpdiag.Fact{Key: "queue_backend", Value: string(r.Queue.Backend)},
		mcpdiag.Fact{Key: "queue_generation", Value: strconv.FormatUint(r.Queue.Generation, 10)},
		mcpdiag.Fact{Key: "queue_dispatch_attempts", Value: strconv.Itoa(r.Queue.DispatchAttempts)},
		mcpdiag.Fact{Key: "queue_next_dispatch_at", Value: timeString(r.Queue.NextDispatchAt)},
		mcpdiag.Fact{Key: "queue_lease_until", Value: timeString(r.Queue.LeaseUntil)},
		mcpdiag.Fact{Key: "queue_scheduled_at", Value: timeString(r.Queue.ScheduledAt)},
		mcpdiag.Fact{Key: "queue_started_at", Value: timeString(r.Queue.StartedAt)},
		mcpdiag.Fact{Key: "queue_finished_at", Value: timeString(r.Queue.FinishedAt)},
		mcpdiag.Fact{Key: "queue_last_error_code", Value: diagnosticCodeOrNone(diagnosticQueueErrorCode(r))},
		mcpdiag.Fact{Key: "retry_count", Value: strconv.Itoa(r.RetryCount)},
		mcpdiag.Fact{Key: "delivery_count", Value: strconv.Itoa(len(r.Deliveries))},
		mcpdiag.Fact{Key: "failed_deliveries", Value: strconv.Itoa(r.FailedDeliveryCount())},
		mcpdiag.Fact{Key: "uncertain_deliveries", Value: strconv.Itoa(r.UncertainDeliveryCount())},
		mcpdiag.Fact{Key: "pending_deliveries", Value: strconv.Itoa(r.PendingDeliveryCount())},
		mcpdiag.Fact{Key: "successful_deliveries", Value: strconv.Itoa(r.SuccessfulDeliveryCount())},
		mcpdiag.Fact{Key: "required_deliveries_complete", Value: strconv.FormatBool(r.RequiredDeliveriesComplete())},
		mcpdiag.Fact{Key: "retryable", Value: strconv.FormatBool(r.Retryable(now))},
		mcpdiag.Fact{Key: "retryable_deliveries_remaining", Value: strconv.FormatBool(r.RetryableDeliveriesRemaining(now))},
		mcpdiag.Fact{Key: "terminal", Value: strconv.FormatBool(r.Terminal())},
		mcpdiag.Fact{Key: "record_origin", Value: string(r.Origin())},
		mcpdiag.Fact{Key: "legacy_import", Value: strconv.FormatBool(r.IsLegacyImport())},
		mcpdiag.Fact{Key: "media_retained", Value: strconv.FormatBool(retained)},
		mcpdiag.Fact{Key: "cleanup_state", Value: diagnosticCleanupState(r)},
		mcpdiag.Fact{Key: "cleanup_attempts", Value: strconv.Itoa(r.CleanupAttempts)},
		mcpdiag.Fact{Key: "next_cleanup_at", Value: timeString(r.NextCleanupAt)},
		mcpdiag.Fact{Key: "updated_at", Value: r.UpdatedAt.UTC().Format(time.RFC3339)},
	)
	entries, _, truncated, err := s.diagnosticEntries(ctx, MCPDiagnosticQuery{TaskID: taskID, TimeRange: "7d"})
	if err != nil {
		return mcpdiag.Diagnosis{}, err
	}
	if len(entries) > 20 {
		entries = entries[:20]
		truncated = true
	}
	result.Related = entries
	codes := []string{}
	for _, entry := range entries {
		if entry.ErrorCode != "" {
			codes = append(codes, entry.ErrorCode)
		}
	}
	if r.UncertainDeliveryCount() > 0 {
		codes = append(codes, "uncertain_delivery")
	}
	if r.IsLegacyImport() {
		if r.UncertainDeliveryCount() > 0 || r.Status != tasks.StatusFailed {
			codes = append(codes, "legacy_import_unverified")
		} else {
			codes = append(codes, "legacy_import_failed")
		}
	}
	if r.Queue.DispatchAttempts > 0 {
		codes = append(codes, "queue_dispatch_failed")
	}
	if r.CleanupAttempts > 0 && r.Status != tasks.StatusCleaned {
		codes = append(codes, "cleanup_failed")
	}
	result.PossibleCauses, result.SuggestedChecks = mcpdiag.CauseAndChecks(codes)
	if s.d.store == nil {
		result.EvidenceComplete = false
		result.Missing = append(result.Missing, "ops_events")
	}
	if r.IsLegacyImport() && (r.Status == tasks.StatusFailed || r.UncertainDeliveryCount() > 0) {
		result.EvidenceComplete = false
		result.Missing = append(result.Missing, "live_delivery_receipt")
	}
	if truncated {
		result.EvidenceComplete = false
		result.Missing = append(result.Missing, "related_events_truncated")
	}
	return result, nil
}

func (s *MCPReadService) DiagnoseSource(ctx context.Context, sourceAlias string) (mcpdiag.Diagnosis, error) {
	if s.d.sourceRegistry == nil && s.d.collectorState == nil {
		return mcpdiag.Diagnosis{}, errMCPUnavailable
	}
	result := mcpdiag.Diagnosis{Kind: "source", Subject: sourceAlias, Status: "unknown", CorrelationID: s.alias("corr_", sourceAlias), ObservedAt: time.Now().UTC(), EvidenceComplete: true, Facts: []mcpdiag.Fact{}, PossibleCauses: []string{}, SuggestedChecks: []string{}, Related: []mcpdiag.LogEntry{}}
	matched := false
	runtimeAliases := []string{sourceAlias}
	if s.d.sourceRegistry != nil {
		for _, src := range s.d.sourceRegistry.ListAll(true) {
			if s.alias("src_", src.ID) != sourceAlias && s.alias("runtime_", nativeSourceKey(src)) != sourceAlias {
				continue
			}
			matched = true
			result.Status = string(src.State)
			result.CorrelationID = s.alias("corr_", src.ID)
			runtimeAlias := s.alias("runtime_", nativeSourceKey(src))
			runtimeAliases = append(runtimeAliases, runtimeAlias)
			result.Facts = append(result.Facts,
				mcpdiag.Fact{Key: "platform", Value: mcpPlatform(src.Platform)},
				mcpdiag.Fact{Key: "enabled", Value: strconv.FormatBool(src.Enabled)},
				mcpdiag.Fact{Key: "registry_state", Value: string(src.State)},
				mcpdiag.Fact{Key: "revision", Value: strconv.FormatUint(src.Revision, 10)},
				mcpdiag.Fact{Key: "runtime_alias", Value: runtimeAlias},
			)
			break
		}
	}
	if s.d.collectorState != nil {
		states, err := s.d.collectorState.List()
		if err != nil {
			return mcpdiag.Diagnosis{}, err
		}
		for _, st := range states {
			alias := s.alias("runtime_", st.SourceKey)
			if alias != sourceAlias && !diagnosticContains(runtimeAliases, alias) {
				continue
			}
			matched = true
			code := collectorDiagnosticCode(st.LastError, st.ConsecutiveFail)
			result.Facts = append(result.Facts,
				mcpdiag.Fact{Key: "collector_failures", Value: strconv.Itoa(st.ConsecutiveFail)},
				mcpdiag.Fact{Key: "source_type", Value: "collector"},
				mcpdiag.Fact{Key: "stage", Value: "poll"},
				mcpdiag.Fact{Key: "last_success_at", Value: timeString(st.LastSuccessAt)},
				mcpdiag.Fact{Key: "next_allowed_at", Value: timeString(st.NextAllowedAt)},
				mcpdiag.Fact{Key: "safe_error_code", Value: code},
				mcpdiag.Fact{Key: "error_category", Value: mcpdiag.ErrorCategory(code)},
				mcpdiag.Fact{Key: "retryable", Value: strconv.FormatBool(mcpdiag.Retryable(code))},
			)
			if code != "" {
				result.PossibleCauses, result.SuggestedChecks = mcpdiag.CauseAndChecks([]string{code})
			}
		}
	}
	if !matched {
		return mcpdiag.Diagnosis{}, ErrMCPMissing
	}
	for _, alias := range runtimeAliases {
		entries, _, truncated, err := s.diagnosticEntries(ctx, MCPDiagnosticQuery{SourceAlias: alias, TimeRange: "7d"})
		if err != nil {
			return mcpdiag.Diagnosis{}, err
		}
		result.Related = append(result.Related, entries...)
		if truncated {
			result.EvidenceComplete = false
			result.Missing = append(result.Missing, "related_events_truncated")
		}
	}
	if len(result.Related) > 20 {
		result.Related = result.Related[:20]
		result.EvidenceComplete = false
		result.Missing = append(result.Missing, "related_events_truncated")
	}
	return result, nil
}

func diagnosticContains(values []string, value string) bool {
	for _, item := range values {
		if item == value {
			return true
		}
	}
	return false
}

func timeString(v time.Time) string {
	if v.IsZero() {
		return "unknown"
	}
	return v.UTC().Format(time.RFC3339)
}

func (s *MCPReadService) ComponentVersions(ctx context.Context) ([]mcpdiag.ComponentVersion, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	base := mcpdiag.RuntimeComponentVersion("gotobot")
	now := base.ObservedAt
	items := []mcpdiag.ComponentVersion{
		base,
		mcpdiag.RuntimeComponentVersion("gotorelay-mcp"),
		mcpdiag.RuntimeComponentVersion("gotorelay-data"),
		mcpdiag.RuntimeComponentVersion("monitor"),
	}
	for _, item := range []struct {
		name       string
		configured bool
	}{
		{"showroom", s.d.showroom != nil || s.d.showroomDelivery != nil},
		{"streamlink", s.d.streamlink != nil},
		{"qqlink", s.d.qqLink != nil},
	} {
		if !item.configured {
			continue
		}
		if item.name == "showroom" || item.name == "qqlink" {
			items = append(items, mcpdiag.EmbeddedComponentVersion(item.name, base))
			continue
		}
		state := "configured_version_unknown"
		items = append(items, mcpdiag.ComponentVersion{Component: item.name, State: state, Version: "unknown", Commit: "unknown", ReleaseID: "unknown", ArtifactSHA256: "unknown", Source: "no_independent_release_metadata", ObservedAt: now})
	}
	return items, nil
}

func (s *MCPReadService) ReleaseStatus(ctx context.Context) (mcpdiag.ReleaseStatus, error) {
	if err := ctx.Err(); err != nil {
		return mcpdiag.ReleaseStatus{}, err
	}
	status := mcpdiag.RuntimeReleaseStatus("gotobot")
	versions, err := s.ComponentVersions(ctx)
	if err != nil {
		return mcpdiag.ReleaseStatus{}, err
	}
	return reconcileComponentVersions(status, versions), nil
}

func reconcileComponentVersions(status mcpdiag.ReleaseStatus, versions []mcpdiag.ComponentVersion) mcpdiag.ReleaseStatus {
	status.Components = versions
	for _, component := range versions {
		if component.State == "verified" || component.State == "embedded" {
			continue
		}
		status.Missing = append(status.Missing, "components."+component.Component+".release_identity")
		if component.State == "mismatch" {
			status.State = "mismatch"
		} else if status.State == "verified" {
			status.State = "partial"
		}
	}
	return status
}

// DiagnosticCorrelation returns a stable opaque correlation alias for a
// trusted local identifier. It is used by the HTTP diagnostic adapter so raw
// owner/node/private identities never need to cross the boundary.
func (s *MCPReadService) DiagnosticCorrelation(raw string) string {
	return s.alias("corr_", raw)
}

func (s *MCPReadService) DiagnosticEventID(raw string) string {
	return s.alias("diag_evt_", raw)
}
