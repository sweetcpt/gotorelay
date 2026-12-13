package gotobotclient

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"gotorelay/mcp/internal/mcpapi"
)

const (
	routeDiagnosticSources = "/api/mcp/v1/diagnostics/sources"
	routeDiagnosticLogs    = "/api/mcp/v1/diagnostics/logs"
	routeDiagnosticErrors  = "/api/mcp/v1/diagnostics/errors"
	routeDiagnoseTask      = "/api/mcp/v1/diagnostics/task"
	routeDiagnoseSource    = "/api/mcp/v1/diagnostics/source"
	routeDiagnoseOperation = "/api/mcp/v1/diagnostics/operation"
	routeReleaseComponents = "/api/mcp/v1/release/components"
	routeReleaseStatus     = "/api/mcp/v1/release/status"
)

type DiagnosticQuery struct {
	Limit         int
	Cursor        string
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
}

type OptionalReadCapabilities struct {
	Diagnostics bool
	Release     bool
}

var diagnosticRouteKeys = map[string]map[string]bool{
	routeDiagnosticSources: {},
	routeDiagnosticLogs:    {"limit": true, "cursor": true, "source": true, "module": true, "level": true, "time_range": true, "platform": true, "task_id": true, "source_alias": true, "correlation_id": true, "event_id": true, "error_code": true, "operation_id": true},
	routeDiagnosticErrors:  {"limit": true, "cursor": true, "source": true, "module": true, "level": true, "time_range": true, "platform": true, "task_id": true, "source_alias": true, "correlation_id": true, "event_id": true, "error_code": true, "operation_id": true},
	routeDiagnoseTask:      {"task_id": true},
	routeDiagnoseSource:    {"source_alias": true},
	routeDiagnoseOperation: {"operation_id": true},
	routeReleaseComponents: {},
	routeReleaseStatus:     {},
}

func (q DiagnosticQuery) values() (url.Values, *SafeError) {
	if q.Limit < 0 || q.Limit > 100 || len(q.Cursor) > 2048 || strings.ContainsAny(q.Cursor, "\r\n") {
		return nil, ErrInvalidArgument
	}
	v := url.Values{}
	if q.Limit > 0 {
		v.Set("limit", strconv.Itoa(q.Limit))
	}
	set := func(key, value string) *SafeError {
		if value == "" {
			return nil
		}
		if len(value) > 160 || strings.ContainsAny(value, "\r\n") {
			return ErrInvalidArgument
		}
		v.Set(key, value)
		return nil
	}
	if q.Cursor != "" {
		v.Set("cursor", q.Cursor)
	}
	for key, value := range map[string]string{"source": q.Source, "module": q.Module, "level": q.Level, "time_range": q.TimeRange, "platform": q.Platform, "task_id": q.TaskID, "source_alias": q.SourceAlias, "correlation_id": q.CorrelationID, "event_id": q.EventID, "error_code": q.ErrorCode, "operation_id": q.OperationID} {
		if e := set(key, value); e != nil {
			return nil, e
		}
	}
	return v, nil
}

func validateDiagnosticQuery(path string, values url.Values) *SafeError {
	allowed, ok := diagnosticRouteKeys[path]
	if !ok {
		return ErrInvalidArgument
	}
	for key, list := range values {
		if !allowed[key] || len(list) != 1 || list[0] == "" {
			return ErrInvalidArgument
		}
	}
	return nil
}

// diagnosticGet mirrors the hardened normal GET transport but permits only the
// dedicated diagnostic/release route table above. No tool can supply a URL,
// method, header, host or arbitrary query key.
func (c *Client) diagnosticGet(ctx context.Context, path string, values url.Values) ([]byte, envMeta, *SafeError) {
	if e := validateDiagnosticQuery(path, values); e != nil {
		return nil, envMeta{}, e
	}
	u := c.origin + path
	if encoded := values.Encode(); encoded != "" {
		u += "?" + encoded
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, envMeta{}, ErrInvalidArgument
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-MCP-Token", c.token)
	resp, err := c.http.Do(req)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) || isTimeout(err) {
			return nil, envMeta{}, ErrTimeout
		}
		return nil, envMeta{}, ErrUnavailable
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
		_ = resp.Body.Close()
	}()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return nil, envMeta{}, ErrRedirect
	}
	if resp.StatusCode != http.StatusOK {
		statusErr := mcpapi.FromHTTPStatus(resp.StatusCode)
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, c.cfg.MaxResponse+1))
		if readErr != nil {
			return nil, envMeta{}, statusErr
		}
		return nil, envMeta{}, mcpapi.DecodeErrorEnvelope(body, statusErr)
	}
	body, serr := c.readBounded(resp)
	if serr != nil {
		return nil, envMeta{}, serr
	}
	meta := envMeta{}
	var shell struct {
		ObservedAt string `json:"observed_at"`
		Freshness  string `json:"freshness"`
	}
	if json.Unmarshal(body, &shell) == nil {
		meta.ObservedAt, meta.Freshness = shell.ObservedAt, shell.Freshness
	}
	return body, meta, nil
}

func queryDiagnostic[T any](ctx context.Context, c *Client, path string, values url.Values) (DomainResult[T], *SafeError) {
	var out DomainResult[T]
	ctx, cancel := context.WithTimeout(ctx, c.cfg.TotalTimeout)
	defer cancel()
	body, meta, e := c.diagnosticGet(ctx, path, values)
	if e != nil {
		return out, e
	}
	var data T
	if e := mcpapi.DecodeEnvelope(body, &data); e != nil {
		return out, e
	}
	out.Data, out.ObservedAt, out.Freshness = &data, meta.ObservedAt, meta.Freshness
	return out, nil
}

func (c *Client) DiagnosticSources(ctx context.Context) (DomainResult[[]mcpapi.DiagnosticLogSource], *SafeError) {
	return queryDiagnostic[[]mcpapi.DiagnosticLogSource](ctx, c, routeDiagnosticSources, url.Values{})
}

func (c *Client) QueryLogs(ctx context.Context, q DiagnosticQuery) (DomainResult[mcpapi.DiagnosticPage[mcpapi.DiagnosticLogEntry]], *SafeError) {
	v, e := q.values()
	if e != nil {
		return DomainResult[mcpapi.DiagnosticPage[mcpapi.DiagnosticLogEntry]]{}, e
	}
	return queryDiagnostic[mcpapi.DiagnosticPage[mcpapi.DiagnosticLogEntry]](ctx, c, routeDiagnosticLogs, v)
}

func (c *Client) ErrorSummary(ctx context.Context, q DiagnosticQuery) (DomainResult[mcpapi.DiagnosticPage[mcpapi.DiagnosticErrorBucket]], *SafeError) {
	v, e := q.values()
	if e != nil {
		return DomainResult[mcpapi.DiagnosticPage[mcpapi.DiagnosticErrorBucket]]{}, e
	}
	return queryDiagnostic[mcpapi.DiagnosticPage[mcpapi.DiagnosticErrorBucket]](ctx, c, routeDiagnosticErrors, v)
}

func (c *Client) DiagnoseTask(ctx context.Context, id string) (DomainResult[mcpapi.Diagnosis], *SafeError) {
	if validateTaskID(id) != nil {
		return DomainResult[mcpapi.Diagnosis]{}, ErrInvalidArgument
	}
	return queryDiagnostic[mcpapi.Diagnosis](ctx, c, routeDiagnoseTask, url.Values{"task_id": {id}})
}

func (c *Client) DiagnoseSource(ctx context.Context, alias string) (DomainResult[mcpapi.Diagnosis], *SafeError) {
	if validateTaskID(alias) != nil {
		return DomainResult[mcpapi.Diagnosis]{}, ErrInvalidArgument
	}
	return queryDiagnostic[mcpapi.Diagnosis](ctx, c, routeDiagnoseSource, url.Values{"source_alias": {alias}})
}

func (c *Client) DiagnoseOperation(ctx context.Context, id string) (DomainResult[mcpapi.Diagnosis], *SafeError) {
	if validateTaskID(id) != nil {
		return DomainResult[mcpapi.Diagnosis]{}, ErrInvalidArgument
	}
	return queryDiagnostic[mcpapi.Diagnosis](ctx, c, routeDiagnoseOperation, url.Values{"operation_id": {id}})
}

func (c *Client) ComponentVersions(ctx context.Context) (DomainResult[[]mcpapi.ComponentVersion], *SafeError) {
	return queryDiagnostic[[]mcpapi.ComponentVersion](ctx, c, routeReleaseComponents, url.Values{})
}

func (c *Client) ReleaseStatus(ctx context.Context) (DomainResult[mcpapi.ReleaseStatus], *SafeError) {
	return queryDiagnostic[mcpapi.ReleaseStatus](ctx, c, routeReleaseStatus, url.Values{})
}

// DiscoverOptionalReads probes the two independent scope boundaries. A 403 is
// an expected disabled feature, not a startup error. Other failures are also
// kept non-fatal so the legacy tool registry remains usable during rollout.
func (c *Client) DiscoverOptionalReads(ctx context.Context) OptionalReadCapabilities {
	out := OptionalReadCapabilities{}
	if r, e := c.DiagnosticSources(ctx); e == nil && r.Data != nil {
		out.Diagnostics = true
	}
	if r, e := c.ComponentVersions(ctx); e == nil && r.Data != nil {
		out.Release = true
	}
	return out
}
