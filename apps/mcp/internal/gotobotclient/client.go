// Package gotobotclient is a fixed-origin, allowlisted HTTP client for the six
// frozen GotoBot machine-API routes (/api/mcp/v1/*). It never accepts a URL,
// method, header, or body from a tool input: the origin and X-MCP-Token come
// from startup config, routes are a fixed set, and only GET is issued.
//
// The legacy /health and /api/v1/tasks/{id} endpoints (and X-Auth-Token) are
// deliberately NOT contacted: there is no fallback to the old API.
package gotobotclient

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"gotorelay/mcp/internal/config"
	"gotorelay/mcp/internal/mcpapi"
)

// Re-export the safe error type so existing tool code can keep importing it
// from this package while the single definition lives in mcpapi.
type SafeError = mcpapi.SafeError

var (
	ErrInvalidArgument = mcpapi.ErrInvalidArgument
	ErrNotFound        = mcpapi.ErrNotFound
	ErrUnauthenticated = mcpapi.ErrUnauthenticated
	ErrForbidden       = mcpapi.ErrForbidden
	ErrTimeout         = mcpapi.ErrTimeout
	ErrUnavailable     = mcpapi.ErrUnavailable
	ErrMalformed       = mcpapi.ErrMalformed
	ErrTooLarge        = mcpapi.ErrTooLarge
	ErrRedirect        = mcpapi.ErrRedirect
)

const (
	routeHealth   = "/api/mcp/v1/health"
	routeTasks    = "/api/mcp/v1/tasks"
	routeOverview = "/api/mcp/v1/overview"
)

// Client talks only to the configured upstream origin.
type Client struct {
	origin string
	token  string
	cfg    *config.Config
	http   *http.Client
}

// New builds a client with redirect disabled, bounded connect timeout, and a
// Transport that cannot be steered by callers or the environment.
func New(cfg *config.Config) *Client {
	dialer := &net.Dialer{Timeout: cfg.ConnectTimeout, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		DialContext:         dialer.DialContext,
		MaxIdleConns:        8,
		IdleConnTimeout:     30 * time.Second,
		TLSHandshakeTimeout: cfg.ConnectTimeout,
		DisableKeepAlives:   false,
		Proxy:               nil, // no environment proxy can reroute the pinned origin
	}
	return &Client{
		origin: cfg.UpstreamOrigin,
		token:  cfg.MCPToken,
		cfg:    cfg,
		http: &http.Client{
			Transport: transport,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse // never follow a redirect (SSRF pivot)
			},
		},
	}
}

// --- Result types -----------------------------------------------------------

// Status is get_system_status output. Ok is *bool: nil means the upstream
// omitted the field and is surfaced as unknown, never silently false.
type Status struct {
	APIReachable bool   `json:"api_reachable" jsonschema:"true when the machine API answered the probe"`
	HealthOK     *bool  `json:"health_ok" jsonschema:"explicit upstream ok value; null means unknown"`
	ObservedAt   string `json:"observed_at" jsonschema:"upstream observation timestamp (RFC3339 UTC)"`
	Freshness    string `json:"freshness" jsonschema:"current | stale | unknown"`
	Scope        string `json:"scope" jsonschema:"fixed value: api_probe_only"`
}

// The remaining tool results are the frozen typed DTOs themselves.
type (
	TaskDetail      = mcpapi.TaskDetail
	TaskListData    = mcpapi.TaskListData
	ReceiptListData = mcpapi.ReceiptListData
	MediaListData   = mcpapi.MediaListData
	TaskOverview    = mcpapi.TaskOverview
)

// --- Query inputs (bounded, explicit) ---------------------------------------

// ListTasksQuery maps to taskread.Filter but is re-validated here so a tool
// caller cannot smuggle unbounded or unknown values.
type ListTasksQuery struct {
	SourceAlias   string
	Search        string
	Kind          string
	Site          string
	TargetAlias   string
	Status        string
	TimeRange     string
	FailureKind   string
	Origin        string
	RetryableOnly bool
	UncertainOnly bool
	FailedOnly    bool
	ActiveOnly    bool
	FailedFirst   bool
	Limit         int
	Cursor        string
}

func (q ListTasksQuery) Encode() string {
	v := url.Values{}
	set := func(k, val string) {
		if val != "" {
			v.Set(k, val)
		}
	}
	set("kind", q.Kind)
	set("site", q.Site)
	set("target_alias", q.TargetAlias)
	set("source_alias", q.SourceAlias)
	set("q", q.Search)
	set("status", q.Status)
	set("time_range", q.TimeRange)
	set("failure_kind", q.FailureKind)
	set("origin", q.Origin)
	if q.RetryableOnly {
		v.Set("retryable_only", "true")
	}
	if q.UncertainOnly {
		v.Set("uncertain_only", "true")
	}
	if q.FailedOnly {
		v.Set("failed_only", "true")
	}
	if q.ActiveOnly {
		v.Set("active_only", "true")
	}
	if q.FailedFirst {
		v.Set("failed_first", "true")
	}
	if q.Limit > 0 {
		v.Set("limit", itoa(q.Limit))
	}
	set("cursor", q.Cursor)
	return v.Encode()
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

// PageQuery is the bounded cursor/limit input for receipts and media.
type PageQuery struct {
	Limit  int
	Cursor string
}

func (q PageQuery) Encode() string {
	v := url.Values{}
	if q.Limit > 0 {
		v.Set("limit", itoa(q.Limit))
	}
	if q.Cursor != "" {
		v.Set("cursor", q.Cursor)
	}
	return v.Encode()
}

// --- Methods ----------------------------------------------------------------

// GetSystemStatus probes GET /api/mcp/v1/health.
func (c *Client) GetSystemStatus(ctx context.Context) (*Status, *SafeError) {
	ctx, cancel := context.WithTimeout(ctx, c.cfg.TotalTimeout)
	defer cancel()

	body, envMeta, serr := c.get(ctx, routeHealth, "")
	if serr != nil {
		return &Status{
			APIReachable: false,
			HealthOK:     nil,
			ObservedAt:   envMeta.ObservedAt,
			Freshness:    mcpapi.FreshnessUnknown,
			Scope:        "api_probe_only",
		}, serr
	}
	var data mcpapi.HealthData
	if serr := mcpapi.DecodeEnvelope(body, &data); serr != nil {
		return &Status{APIReachable: true, HealthOK: nil, ObservedAt: envMeta.ObservedAt,
			Freshness: mcpapi.FreshnessUnknown, Scope: "api_probe_only"}, serr
	}
	return &Status{
		APIReachable: true,
		HealthOK:     data.Ok, // may be nil -> unknown
		ObservedAt:   envMeta.ObservedAt,
		Freshness:    envMeta.Freshness,
		Scope:        "api_probe_only",
	}, nil
}

// GetTask fetches one validated single-segment task id.
func (c *Client) GetTask(ctx context.Context, taskID string) (*TaskDetail, *SafeError) {
	if err := validateTaskID(taskID); err != nil {
		return nil, ErrInvalidArgument
	}
	ctx, cancel := context.WithTimeout(ctx, c.cfg.TotalTimeout)
	defer cancel()

	path := routeTasks + "/" + url.PathEscape(taskID)
	body, meta, serr := c.get(ctx, path, "")
	if serr != nil {
		return nil, serr
	}
	var data TaskDetail
	if serr := mcpapi.DecodeEnvelope(body, &data); serr != nil {
		return nil, serr
	}
	// Response ID must match the requested ID; required fields must be present.
	if data.TaskID != taskID || strings.TrimSpace(data.Status) == "" || strings.TrimSpace(data.UpdatedAt) == "" {
		return nil, mcpapi.ErrContract
	}
	data.ObservedAt = meta.ObservedAt
	data.Freshness = meta.Freshness
	return &data, nil
}

// ListTasks fetches a bounded, filtered page.
func (c *Client) ListTasks(ctx context.Context, q ListTasksQuery) (*TaskListData, *SafeError) {
	if serr := validateListQuery(q); serr != nil {
		return nil, serr
	}
	ctx, cancel := context.WithTimeout(ctx, c.cfg.TotalTimeout)
	defer cancel()

	body, meta, serr := c.get(ctx, routeTasks, q.Encode())
	if serr != nil {
		return nil, serr
	}
	var data TaskListData
	if serr := mcpapi.DecodeEnvelope(body, &data); serr != nil {
		return nil, serr
	}
	if data.Limit < 0 || data.Limit > 100 || data.Items == nil {
		return nil, mcpapi.ErrContract
	}
	data.ObservedAt = meta.ObservedAt
	data.Freshness = meta.Freshness
	return &data, nil
}

// GetDeliveryReceipts fetches one task's per-target receipt page.
func (c *Client) GetDeliveryReceipts(ctx context.Context, taskID string, q PageQuery) (*ReceiptListData, *SafeError) {
	if err := validateTaskID(taskID); err != nil {
		return nil, ErrInvalidArgument
	}
	if serr := validatePageQuery(q); serr != nil {
		return nil, serr
	}
	ctx, cancel := context.WithTimeout(ctx, c.cfg.TotalTimeout)
	defer cancel()

	path := routeTasks + "/" + url.PathEscape(taskID) + "/receipts"
	body, meta, serr := c.get(ctx, path, q.Encode())
	if serr != nil {
		return nil, serr
	}
	var data ReceiptListData
	if serr := mcpapi.DecodeEnvelope(body, &data); serr != nil {
		return nil, serr
	}
	if data.Limit < 0 || data.Limit > 100 || data.Items == nil {
		return nil, mcpapi.ErrContract
	}
	data.ObservedAt = meta.ObservedAt
	data.Freshness = meta.Freshness
	return &data, nil
}

// GetMediaInfo fetches one task's path-free media evidence page.
func (c *Client) GetMediaInfo(ctx context.Context, taskID string, q PageQuery) (*MediaListData, *SafeError) {
	if err := validateTaskID(taskID); err != nil {
		return nil, ErrInvalidArgument
	}
	if serr := validatePageQuery(q); serr != nil {
		return nil, serr
	}
	ctx, cancel := context.WithTimeout(ctx, c.cfg.TotalTimeout)
	defer cancel()

	path := routeTasks + "/" + url.PathEscape(taskID) + "/media"
	body, meta, serr := c.get(ctx, path, q.Encode())
	if serr != nil {
		return nil, serr
	}
	var data MediaListData
	if serr := mcpapi.DecodeEnvelope(body, &data); serr != nil {
		return nil, serr
	}
	if data.Limit < 0 || data.Limit > 100 || data.Items == nil {
		return nil, mcpapi.ErrContract
	}
	data.ObservedAt = meta.ObservedAt
	data.Freshness = meta.Freshness
	return &data, nil
}

// GetTaskOverview fetches the aggregate overview.
func (c *Client) GetTaskOverview(ctx context.Context) (*TaskOverview, *SafeError) {
	ctx, cancel := context.WithTimeout(ctx, c.cfg.TotalTimeout)
	defer cancel()

	body, meta, serr := c.get(ctx, routeOverview, "")
	if serr != nil {
		return nil, serr
	}
	var data TaskOverview
	if serr := mcpapi.DecodeEnvelope(body, &data); serr != nil {
		return nil, serr
	}
	data.ObservedAt = meta.ObservedAt
	data.Freshness = meta.Freshness
	return &data, nil
}

// --- Validation -------------------------------------------------------------

func validateTaskID(id string) error {
	if id == "" || len(id) > 160 || id == "." || strings.Contains(id, "..") {
		return errors.New("bad id")
	}
	for _, r := range id {
		switch {
		case r == '/' || r == '\\' || r == '%':
			return errors.New("forbidden separator")
		case r < 0x20 || r == 0x7f:
			return errors.New("control character")
		case r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z', r >= '0' && r <= '9',
			r == '-', r == '_', r == '.', r == ':':
		default:
			return errors.New("unexpected character")
		}
	}
	return nil
}

func validateListQuery(q ListTasksQuery) *SafeError {
	if q.Limit < 0 || q.Limit > 100 || len(q.Site) > 64 || len(q.TargetAlias) > 64 || len(q.SourceAlias) > 64 || len(q.Search) > 160 {
		return ErrInvalidArgument
	}
	if q.Kind != "" {
		switch q.Kind {
		case "get", "tag", "forward", "recording":
		default:
			return ErrInvalidArgument
		}
	}
	if q.Status != "" {
		switch q.Status {
		case "pending", "downloading", "uploading", "done", "failed", "cleanup_pending", "cleaned", "canceled":
		default:
			return ErrInvalidArgument
		}
	}
	if q.TimeRange != "" {
		switch q.TimeRange {
		case "24h", "7d", "30d":
		default:
			return ErrInvalidArgument
		}
	}
	if q.FailureKind != "" {
		switch q.FailureKind {
		case "download", "telegram", "file_missing", "uncertain", "legacy_import_failed", "legacy_import_unverified":
		default:
			return ErrInvalidArgument
		}
	}
	if q.Origin != "" {
		switch q.Origin {
		case "live", "legacy_import":
		default:
			return ErrInvalidArgument
		}
	}
	// Cursor is opaque and server-issued; bound its size, never decode/trust it.
	if len(q.Cursor) > 2048 || strings.ContainsAny(q.Cursor, "\r\n") {
		return ErrInvalidArgument
	}
	return nil
}

func validatePageQuery(q PageQuery) *SafeError {
	if q.Limit < 0 || q.Limit > 100 || len(q.Cursor) > 2048 || strings.ContainsAny(q.Cursor, "\r\n") {
		return ErrInvalidArgument
	}
	return nil
}

// --- Transport --------------------------------------------------------------

type envMeta struct {
	ObservedAt string
	Freshness  string
}

// get issues exactly one GET to an allowlisted path. It reads and closes the
// body on EVERY path (including all non-200 responses), never follows a
// redirect, and maps errors to fixed safe codes without echoing upstream text.
func (c *Client) get(ctx context.Context, path, rawQuery string) ([]byte, envMeta, *SafeError) {
	if !isAllowedPath(path) {
		return nil, envMeta{}, mcpapi.ErrMalformed // internal misuse; never caller-reachable
	}
	u := c.origin + path
	if rawQuery != "" {
		u += "?" + rawQuery
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, envMeta{}, ErrInvalidArgument
	}
	req.Header.Set("Accept", "application/json")
	// Dedicated machine credential only. No legacy X-Auth-Token, session, or
	// caller-supplied header is ever forwarded.
	req.Header.Set("X-MCP-Token", c.token)

	resp, err := c.http.Do(req)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) || isTimeout(err) {
			return nil, envMeta{}, ErrTimeout
		}
		return nil, envMeta{}, ErrUnavailable
	}

	// Always drain and close the body exactly once, on success and on every
	// non-200 path. This fixes the leaked response.Body on error responses.
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
		_ = resp.Body.Close()
	}()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return nil, envMeta{}, ErrRedirect
	}
	if resp.StatusCode != http.StatusOK {
		statusErr := mcpapi.FromHTTPStatus(resp.StatusCode)
		// Read only the error envelope's CODE (bounded); discard the message.
		errBody, rerr := io.ReadAll(io.LimitReader(resp.Body, c.cfg.MaxResponse+1))
		if rerr != nil {
			return nil, envMeta{}, statusErr
		}
		return nil, envMeta{}, mcpapi.DecodeErrorEnvelope(errBody, statusErr)
	}

	body, serr := c.readBounded(resp)
	if serr != nil {
		return nil, envMeta{}, serr
	}
	// Extract envelope metadata for the health probe; a validation failure here
	// is handled by DecodeEnvelope in each method.
	meta := envMeta{}
	var shell struct {
		ObservedAt string `json:"observed_at"`
		Freshness  string `json:"freshness"`
	}
	if json.Unmarshal(body, &shell) == nil {
		meta.ObservedAt = shell.ObservedAt
		meta.Freshness = shell.Freshness
	}
	return body, meta, nil
}

func isAllowedPath(path string) bool {
	if isDomainPath(path) {
		return true
	}
	switch path {
	case routeHealth, routeTasks, routeOverview:
		return true
	}
	const taskPrefix = routeTasks + "/"
	if strings.HasPrefix(path, taskPrefix) {
		rest := strings.TrimPrefix(path, taskPrefix)
		// Either /tasks/{id} or /tasks/{id}/receipts|/media
		if i := strings.LastIndex(rest, "/"); i >= 0 {
			if rest[i+1:] != "receipts" && rest[i+1:] != "media" {
				return false
			}
			rest = rest[:i]
		}
		return rest != "" && validateTaskID(rest) == nil
	}
	return false
}

func (c *Client) readBounded(resp *http.Response) ([]byte, *SafeError) {
	limit := c.cfg.MaxResponse
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, ErrMalformed
	}
	if int64(len(body)) > limit {
		return nil, ErrTooLarge
	}
	return body, nil
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}
