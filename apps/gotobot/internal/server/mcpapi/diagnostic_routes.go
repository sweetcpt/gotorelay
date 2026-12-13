package mcpapi

import (
	"context"
	"errors"
	"gotobot/internal/server/mcpaction"
	"gotobot/internal/server/mcpdiag"
	"gotobot/internal/server/ops"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

const (
	ScopeDiagnostics = "read:diagnostics"
	ScopeRelease     = "read:release"
)

func diagnosticQuery(q url.Values) ops.MCPDiagnosticQuery {
	return ops.MCPDiagnosticQuery{
		Source: q.Get("source"), Module: q.Get("module"), Level: q.Get("level"), TimeRange: q.Get("time_range"),
		Platform: q.Get("platform"), TaskID: q.Get("task_id"), SourceAlias: q.Get("source_alias"),
		CorrelationID: q.Get("correlation_id"), EventID: q.Get("event_id"), ErrorCode: q.Get("error_code"), OperationID: q.Get("operation_id"),
	}
}

func (s *Server) diagnosticOperations(ctx context.Context, d *ops.MCPReadService, q ops.MCPDiagnosticQuery) (ops.MCPDiagnosticQuery, error) {
	if q.OperationID != "" {
		if _, ok := parseSingleID(q.OperationID); !ok {
			return q, errInvalidQuery
		}
	}
	if q.Source != "" && q.Source != "operation_ledger" {
		return q, nil
	}
	p, ok := s.cfg.Provider.(*LedgerProvider)
	if !ok || p == nil || p.actions == nil {
		return q, nil
	}
	var operations []mcpaction.Operation
	if q.OperationID != "" {
		op, err := p.actions.Peek(ctx, q.OperationID)
		if errors.Is(err, mcpaction.ErrMissing) || errors.Is(err, mcpaction.ErrForbidden) {
			return q, ops.ErrMCPMissing
		}
		if errors.Is(err, mcpaction.ErrInvalid) {
			return q, errInvalidQuery
		}
		if err != nil {
			return q, nil
		}
		operations = []mcpaction.Operation{op}
	} else {
		// One bounded persisted snapshot: List does not refresh outcomes or
		// invoke a business action. Older operations remain addressable by ID.
		page, err := p.actions.List(ctx, 100, "")
		if err != nil {
			return q, nil
		}
		operations, q.OperationsTruncated = page.Items, page.NextCursor != ""
	}
	q.OperationSourceAvailable = true
	for _, op := range operations {
		at := op.UpdatedAt
		if at.IsZero() {
			at = op.AcceptedAt
		}
		code, taskID, retryable := "", "", false
		if op.Outcome != nil {
			code, taskID = mcpdiag.ClassifyError(op.Outcome.ErrorCode), op.Outcome.TaskID
			if op.State == "uncertain" && code == "" {
				code = "execution_outcome_unknown"
			}
			retryable = op.Outcome.Retryable && mcpdiag.Retryable(code) && op.State != "uncertain"
		}
		summary := mcpdiag.SummaryForCode(code)
		if summary == "" {
			summary = "Persisted operation snapshot."
		}
		q.OperationEntries = append(q.OperationEntries, mcpdiag.LogEntry{At: at.UTC(), EventID: d.DiagnosticEventID("operation|" + op.ID + "|" + at.UTC().Format(time.RFC3339Nano)), CorrelationID: d.DiagnosticCorrelation(op.ID), Source: "operation_ledger", Module: "operation", Stage: "operation", Level: mcpdiag.Level(op.State, code), Status: op.State, TaskID: taskID, OperationID: op.ID, ErrorCode: code, Summary: summary, Retryable: retryable})
	}
	return q, nil
}

func (s *Server) registerDiagnosticRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/mcp/v1/diagnostics/sources", s.domain(ScopeDiagnostics, []string{}, func(ctx context.Context, d *ops.MCPReadService, _ Page, _ url.Values) (any, Freshness, error) {
		v, e := d.DiagnosticSources(ctx)
		if e != nil {
			return nil, FreshnessUnknown, e
		}
		p, ok := s.cfg.Provider.(*LedgerProvider)
		available := ok && p != nil && p.actions != nil
		freshness := "unknown"
		if available {
			freshness = "persisted_snapshot"
		}
		v = append(v, mcpdiag.LogSource{Name: "operation_ledger", Kind: "durable_operation_ledger", Available: available, Freshness: freshness, Detail: "authorized persisted operation metadata; newest 100 snapshots or an exact operation ID"})
		return v, FreshnessCurrent, e
	}))
	filters := []string{"limit", "cursor", "source", "module", "level", "time_range", "platform", "task_id", "source_alias", "correlation_id", "event_id", "error_code", "operation_id"}
	mux.HandleFunc("/api/mcp/v1/diagnostics/logs", s.domain(ScopeDiagnostics, filters, func(ctx context.Context, d *ops.MCPReadService, p Page, q url.Values) (any, Freshness, error) {
		query, e := s.diagnosticOperations(ctx, d, diagnosticQuery(q))
		if e != nil {
			return nil, FreshnessUnknown, e
		}
		v, e := d.QueryLogs(ctx, query, p.Limit, p.Cursor)
		return v, FreshnessCurrent, e
	}))
	mux.HandleFunc("/api/mcp/v1/diagnostics/errors", s.domain(ScopeDiagnostics, filters, func(ctx context.Context, d *ops.MCPReadService, p Page, q url.Values) (any, Freshness, error) {
		query, e := s.diagnosticOperations(ctx, d, diagnosticQuery(q))
		if e != nil {
			return nil, FreshnessUnknown, e
		}
		v, e := d.ErrorSummary(ctx, query, p.Limit, p.Cursor)
		return v, FreshnessCurrent, e
	}))
	mux.HandleFunc("/api/mcp/v1/diagnostics/task", s.domain(ScopeDiagnostics, []string{"task_id"}, func(ctx context.Context, d *ops.MCPReadService, _ Page, q url.Values) (any, Freshness, error) {
		id, ok := parseSingleID(q.Get("task_id"))
		if !ok {
			return nil, FreshnessUnknown, errInvalidQuery
		}
		v, e := d.DiagnoseTask(ctx, id)
		return v, FreshnessCurrent, e
	}))
	mux.HandleFunc("/api/mcp/v1/diagnostics/source", s.domain(ScopeDiagnostics, []string{"source_alias"}, func(ctx context.Context, d *ops.MCPReadService, _ Page, q url.Values) (any, Freshness, error) {
		id, ok := parseSingleID(q.Get("source_alias"))
		if !ok {
			return nil, FreshnessUnknown, errInvalidQuery
		}
		v, e := d.DiagnoseSource(ctx, id)
		return v, FreshnessCurrent, e
	}))
	mux.HandleFunc("/api/mcp/v1/diagnostics/operation", s.wrap(ScopeDiagnostics, s.handleDiagnoseOperation))
	mux.HandleFunc("/api/mcp/v1/release/components", s.domain(ScopeRelease, []string{}, func(ctx context.Context, d *ops.MCPReadService, _ Page, _ url.Values) (any, Freshness, error) {
		v, e := d.ComponentVersions(ctx)
		return v, FreshnessCurrent, e
	}))
	mux.HandleFunc("/api/mcp/v1/release/status", s.domain(ScopeRelease, []string{}, func(ctx context.Context, d *ops.MCPReadService, _ Page, _ url.Values) (any, Freshness, error) {
		v, e := d.ReleaseStatus(ctx)
		return v, FreshnessCurrent, e
	}))
}

func (s *Server) handleDiagnoseOperation(w http.ResponseWriter, r *http.Request) {
	page, bad := parsePage(r, s.cfg.MaxPage, map[string]struct{}{"operation_id": {}})
	_ = page
	if bad != "" {
		writeError(w, http.StatusBadRequest, bad)
		return
	}
	id, ok := parseSingleID(r.URL.Query().Get("operation_id"))
	if !ok {
		writeError(w, http.StatusBadRequest, ErrInvalidArgument)
		return
	}
	p, ok := s.cfg.Provider.(*LedgerProvider)
	if !ok || p == nil || p.domain == nil || p.actions == nil {
		writeError(w, http.StatusServiceUnavailable, ErrProviderUnavailable)
		return
	}
	op, err := p.actions.Peek(r.Context(), id)
	if err != nil {
		switch {
		case errors.Is(err, mcpaction.ErrMissing):
			writeError(w, http.StatusNotFound, ErrNotFound)
		case errors.Is(err, mcpaction.ErrInvalid):
			writeError(w, http.StatusBadRequest, ErrInvalidArgument)
		default:
			writeError(w, http.StatusServiceUnavailable, ErrUpstreamUnavailable)
		}
		return
	}
	result := mcpdiag.Diagnosis{
		Kind: "operation", Subject: op.ID, Status: op.State, CorrelationID: p.domain.DiagnosticCorrelation(op.ID), ObservedAt: time.Now().UTC(), EvidenceComplete: true,
		Facts: []mcpdiag.Fact{
			{Key: "action", Value: op.Plan.Action}, {Key: "scope", Value: op.Plan.Scope}, {Key: "risk", Value: op.Plan.Risk},
			{Key: "requires_approval", Value: strconv.FormatBool(op.Plan.RequiresApproval)}, {Key: "accepted_at", Value: op.AcceptedAt.UTC().Format(time.RFC3339)},
			{Key: "updated_at", Value: op.UpdatedAt.UTC().Format(time.RFC3339)},
		}, PossibleCauses: []string{}, SuggestedChecks: []string{}, Related: []mcpdiag.LogEntry{},
	}
	codes := []string{}
	if op.Outcome != nil {
		result.Facts = append(result.Facts,
			mcpdiag.Fact{Key: "outcome_state", Value: op.Outcome.State},
			mcpdiag.Fact{Key: "task_id", Value: op.Outcome.TaskID},
			mcpdiag.Fact{Key: "error_code", Value: mcpdiag.ClassifyError(op.Outcome.ErrorCode)},
			mcpdiag.Fact{Key: "has_outcome_evidence", Value: strconv.FormatBool(op.Outcome.Evidence != "")},
		)
		if op.Outcome.ErrorCode != "" {
			codes = append(codes, mcpdiag.ClassifyError(op.Outcome.ErrorCode))
		}
		if op.Outcome.TaskID != "" {
			if task, e := p.domain.DiagnoseTask(r.Context(), op.Outcome.TaskID); e == nil {
				result.Related = task.Related
				for _, entry := range task.Related {
					if entry.ErrorCode != "" {
						codes = append(codes, entry.ErrorCode)
					}
				}
			}
		}
	}
	result.PossibleCauses, result.SuggestedChecks = mcpdiag.CauseAndChecks(codes)
	s.respond(w, result, FreshnessCurrent)
}
