package mcpapi

import (
	"context"
	"errors"
	"gotobot/internal/server/mcpquery/taskread"
	"gotobot/internal/server/ops"
	"net/http"
	"strings"
	"time"
)

const (
	routeHealth   = "/api/mcp/v1/health"
	routeOverview = "/api/mcp/v1/overview"
	routeTasks    = "/api/mcp/v1/tasks"
)

func (s *Server) respond(w http.ResponseWriter, data any, fresh Freshness) {
	s.writeCappedJSON(w, successEnvelope{APIVersion: APIVersion, Data: data, ObservedAt: time.Now().UTC().Format(time.RFC3339), Freshness: fresh})
}

func queryError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, taskread.ErrInvalidCursor), errors.Is(err, taskread.ErrExpiredCursor), errors.Is(err, taskread.ErrInvalidID), errors.Is(err, errInvalidQuery), errors.Is(err, ops.ErrMCPInvalidArgument):
		writeError(w, 400, ErrInvalidArgument)
	case errors.Is(err, context.DeadlineExceeded):
		writeError(w, 504, ErrTimeout)
	case errors.Is(err, errMissingTask), errors.Is(err, ops.ErrMCPMissing):
		writeError(w, 404, ErrNotFound)
	default:
		writeError(w, 503, ErrUpstreamUnavailable)
	}
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if _, bad := parsePage(r, s.cfg.MaxPage, nil); bad != "" {
		writeError(w, 400, bad)
		return
	}
	if !requireProvider(s, w) {
		return
	}
	data, err := s.cfg.Provider.HealthSnapshot(r.Context())
	if err != nil {
		queryError(w, err)
		return
	}
	data.APIName = APIVersion
	data.Scope = "api_probe_only"
	data.APIReachable = true
	data.HealthOK = data.OK
	data.ObservedAt = time.Now().UTC().Format(time.RFC3339)
	s.respond(w, data, FreshnessCurrent)
}
func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	if _, bad := parsePage(r, s.cfg.MaxPage, nil); bad != "" {
		writeError(w, 400, bad)
		return
	}
	if !requireProvider(s, w) {
		return
	}
	data, err := s.cfg.Provider.Overview(r.Context())
	if err != nil {
		queryError(w, err)
		return
	}
	s.respond(w, data, FreshnessCurrent)
}
func (s *Server) handleTasksCollection(w http.ResponseWriter, r *http.Request) {
	allowed := map[string]struct{}{}
	for _, k := range []string{"limit", "cursor", "kind", "status", "site", "target_alias", "source_alias", "q", "time_range", "failure_kind", "origin", "retryable_only", "uncertain_only", "failed_only", "active_only", "failed_first"} {
		allowed[k] = struct{}{}
	}
	page, bad := parsePage(r, s.cfg.MaxPage, allowed)
	if bad != "" {
		writeError(w, 400, bad)
		return
	}
	q := r.URL.Query()
	filter := TaskFilter{Kind: q.Get("kind"), Status: q.Get("status"), Site: q.Get("site"), TargetAlias: q.Get("target_alias"), SourceAlias: q.Get("source_alias"), Search: q.Get("q"), TimeRange: q.Get("time_range"), FailureKind: q.Get("failure_kind"), Origin: q.Get("origin")}
	for k, p := range map[string]*bool{"retryable_only": &filter.RetryableOnly, "uncertain_only": &filter.UncertainOnly, "failed_only": &filter.FailedOnly, "active_only": &filter.ActiveOnly, "failed_first": &filter.FailedFirst} {
		if q.Has(k) {
			switch q.Get(k) {
			case "true":
				*p = true
			case "false":
			default:
				writeError(w, 400, ErrInvalidArgument)
				return
			}
		}
	}
	if err := readerFilter(filter, page).Validate(); err != nil {
		writeError(w, 400, ErrInvalidArgument)
		return
	}
	if !requireProvider(s, w) {
		return
	}
	result, err := s.cfg.Provider.ListTasks(r.Context(), filter, page)
	if err != nil {
		queryError(w, err)
		return
	}
	s.respond(w, result, FreshnessCurrent)
}
func (s *Server) handleTaskSubresource(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, routeTasks+"/"), "/")
	if len(parts) > 2 {
		writeError(w, 404, ErrNotFound)
		return
	}
	id, ok := parseSingleID(parts[0])
	if !ok {
		writeError(w, 400, ErrInvalidArgument)
		return
	}
	allowed := map[string]struct{}{}
	if len(parts) == 2 {
		if parts[1] != "media" && parts[1] != "receipts" {
			writeError(w, 404, ErrNotFound)
			return
		}
		allowed["limit"] = struct{}{}
		allowed["cursor"] = struct{}{}
	}
	page, bad := parsePage(r, s.cfg.MaxPage, allowed)
	if bad != "" {
		writeError(w, 400, bad)
		return
	}
	if !requireProvider(s, w) {
		return
	}
	if len(parts) == 1 {
		data, err := s.cfg.Provider.GetTask(r.Context(), id)
		if err != nil {
			queryError(w, err)
			return
		}
		if data == nil {
			writeError(w, 404, ErrNotFound)
			return
		}
		s.respond(w, data, FreshnessCurrent)
		return
	}
	if parts[1] == "receipts" {
		data, err := s.cfg.Provider.ListReceipts(r.Context(), id, page)
		if err != nil {
			queryError(w, err)
			return
		}
		s.respond(w, data, FreshnessCurrent)
		return
	}
	data, err := s.cfg.Provider.ListMedia(r.Context(), id, page)
	if err != nil {
		queryError(w, err)
		return
	}
	s.respond(w, data, FreshnessCurrent)
}
