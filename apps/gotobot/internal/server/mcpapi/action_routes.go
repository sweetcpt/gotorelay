package mcpapi

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"strings"

	"gotobot/internal/server/mcpaction"
)

const actionBodyLimit = 16 * 1024
const actionHeader = "X-MCP-Write-Token"
const approvalHeader = "X-MCP-Owner-Approval-Token"

// All routes below are opt-in and exact. The model credential cannot approve;
// the owner credential cannot execute. Neither is a legacy UI/API credential.
// No ambient cookies or browser authorization are accepted.
func (s *Server) actionGuard(method, header, token string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != method {
			writeError(w, 405, ErrMethodNotAllowed)
			return
		}
		if len(r.Header.Values(header)) != 1 || subtle.ConstantTimeCompare([]byte(r.Header.Get(header)), []byte(token)) != 1 {
			writeError(w, 401, ErrUnauthenticated)
			return
		}
		if !isLoopbackRemote(r) || !literalLoopbackHost(r.Host) || r.Header.Get("Origin") != "" || r.Header.Get("Cookie") != "" {
			writeError(w, 403, ErrForbidden)
			return
		}
		s.serveBounded(w, r, next)
	}
}
func literalLoopbackHost(host string) bool {
	h, _, e := net.SplitHostPort(host)
	if e != nil {
		h = strings.Trim(host, "[]")
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}
func actionError(w http.ResponseWriter, e error) {
	switch {
	case errors.Is(e, mcpaction.ErrInvalid):
		writeError(w, 400, ErrInvalidArgument)
	case errors.Is(e, mcpaction.ErrForbidden):
		writeError(w, 403, ErrForbidden)
	case errors.Is(e, mcpaction.ErrMissing):
		writeError(w, 404, ErrNotFound)
	case errors.Is(e, mcpaction.ErrConflict):
		writeError(w, 409, ErrConflict)
	case errors.Is(e, mcpaction.ErrSourceMissing):
		writeError(w, 409, ErrSourceMissing)
	case errors.Is(e, mcpaction.ErrBlocked):
		writeError(w, 409, ErrActionBlocked)
	case errors.Is(e, mcpaction.ErrUnsupported):
		writeError(w, 422, ErrActionUnsupported)
	case errors.Is(e, mcpaction.ErrUncertain):
		writeError(w, 409, ErrActionUncertain)
	case errors.Is(e, context.DeadlineExceeded):
		writeError(w, 504, ErrTimeout)
	default:
		writeError(w, 503, ErrProviderUnavailable)
	}
}
func (s *Server) registerActionRoutes(mux *http.ServeMux) {
	write := func(path, method string, h http.HandlerFunc) {
		mux.HandleFunc("/api/mcp/v1/"+path, s.actionGuard(method, actionHeader, s.cfg.WriteToken, h))
	}
	owner := func(path, method string, h http.HandlerFunc) {
		mux.HandleFunc("/api/mcp/v1/owner/"+path, s.actionGuard(method, approvalHeader, s.cfg.ApprovalToken, h))
	}
	write("actions/capabilities", "GET", s.actionCapabilities)
	write("actions/preview", "POST", s.actionPreview)
	write("actions/prepare", "POST", s.actionPrepare)
	write("actions/execute", "POST", s.actionExecute)
	write("actions/direct", "POST", s.actionDirect)
	write("operations", "GET", s.actionList)
	write("operation", "GET", s.actionGet)
	if s.cfg.ApprovalToken != "" {
		owner("operation", "GET", s.actionGet)
		owner("approve", "POST", s.ownerApprove)
		owner("reject", "POST", s.ownerReject)
	}
}

type prepareActionInput struct {
	Request        mcpaction.Request `json:"request"`
	IdempotencyKey string            `json:"idempotency_key"`
}
type directActionInput struct {
	Request        mcpaction.Request `json:"request"`
	IdempotencyKey string            `json:"idempotency_key,omitempty"`
	Confirm        bool              `json:"confirm,omitempty"`
}
type operationReference struct {
	ID     string `json:"operation_id"`
	Digest string `json:"plan_digest"`
}

// Strict JSON syntax, duplicate rejection at every object level, exact
// lower-case field names, no unknown fields or trailing payload. Go's default
// decoder alone would accept duplicate and case-insensitive keys.
func validateJSONTree(d *json.Decoder, depth int) error {
	if depth > 8 {
		return mcpaction.ErrInvalid
	}
	tok, e := d.Token()
	if e != nil {
		return e
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := map[string]bool{}
		for d.More() {
			k, e := d.Token()
			if e != nil {
				return e
			}
			name, ok := k.(string)
			if !ok || name == "" || name != strings.ToLower(name) || seen[name] {
				return mcpaction.ErrInvalid
			}
			seen[name] = true
			if len(seen) > 40 {
				return mcpaction.ErrInvalid
			}
			if e = validateJSONTree(d, depth+1); e != nil {
				return e
			}
		}
	case '[':
		count := 0
		for d.More() {
			count++
			if count > 32 {
				return mcpaction.ErrInvalid
			}
			if e = validateJSONTree(d, depth+1); e != nil {
				return e
			}
		}
	default:
		return mcpaction.ErrInvalid
	}
	_, e = d.Token()
	return e
}
func decodeAction(w http.ResponseWriter, r *http.Request, dst any) bool {
	if r.URL.RawQuery != "" || r.Header.Get("Content-Encoding") != "" {
		writeError(w, 400, ErrInvalidArgument)
		return false
	}
	content, _, e := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if e != nil || content != "application/json" {
		writeError(w, 400, ErrInvalidArgument)
		return false
	}
	b, e := io.ReadAll(http.MaxBytesReader(w, r.Body, actionBodyLimit))
	if e != nil || len(bytes.TrimSpace(b)) == 0 || bytes.TrimSpace(b)[0] != '{' {
		writeError(w, 400, ErrInvalidArgument)
		return false
	}
	v := json.NewDecoder(bytes.NewReader(b))
	v.UseNumber()
	if e = validateJSONTree(v, 0); e != nil {
		writeError(w, 400, ErrInvalidArgument)
		return false
	}
	if _, e = v.Token(); e != io.EOF {
		writeError(w, 400, ErrInvalidArgument)
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if e = dec.Decode(dst); e != nil {
		writeError(w, 400, ErrInvalidArgument)
		return false
	}
	return true
}
func (s *Server) actionCapabilities(w http.ResponseWriter, r *http.Request) {
	if _, bad := parsePage(r, s.cfg.MaxPage, nil); bad != "" {
		writeError(w, 400, bad)
		return
	}
	s.respond(w, s.cfg.Actions.Capabilities(), FreshnessCurrent)
}
func (s *Server) actionPreview(w http.ResponseWriter, r *http.Request) {
	var in mcpaction.Request
	if !decodeAction(w, r, &in) {
		return
	}
	p, e := s.cfg.Actions.Preview(r.Context(), in)
	if e != nil {
		actionError(w, e)
		return
	}
	s.respond(w, p, FreshnessCurrent)
}
func (s *Server) actionPrepare(w http.ResponseWriter, r *http.Request) {
	var in prepareActionInput
	if !decodeAction(w, r, &in) {
		return
	}
	o, e := s.cfg.Actions.Prepare(r.Context(), in.Request, in.IdempotencyKey)
	if e != nil {
		actionError(w, e)
		return
	}
	s.respond(w, o, FreshnessCurrent)
}
func (s *Server) actionExecute(w http.ResponseWriter, r *http.Request) {
	var in operationReference
	if !decodeAction(w, r, &in) {
		return
	}
	o, e := s.cfg.Actions.Execute(r.Context(), in.ID, in.Digest)
	if e != nil {
		actionError(w, e)
		return
	}
	s.respond(w, o, FreshnessCurrent)
}
func (s *Server) actionDirect(w http.ResponseWriter, r *http.Request) {
	var in directActionInput
	if !decodeAction(w, r, &in) {
		return
	}
	o, e := s.cfg.Actions.DirectExecute(r.Context(), in.Request, in.IdempotencyKey, in.Confirm)
	if e != nil {
		actionError(w, e)
		return
	}
	s.respond(w, o, FreshnessCurrent)
}
func (s *Server) ownerApprove(w http.ResponseWriter, r *http.Request) {
	var in operationReference
	if !decodeAction(w, r, &in) {
		return
	}
	o, e := s.cfg.Actions.Approve(r.Context(), in.ID, in.Digest)
	if e != nil {
		actionError(w, e)
		return
	}
	s.respond(w, o, FreshnessCurrent)
}
func (s *Server) ownerReject(w http.ResponseWriter, r *http.Request) {
	var in operationReference
	if !decodeAction(w, r, &in) {
		return
	}
	o, e := s.cfg.Actions.Reject(in.ID, in.Digest)
	if e != nil {
		actionError(w, e)
		return
	}
	s.respond(w, o, FreshnessCurrent)
}
func (s *Server) actionGet(w http.ResponseWriter, r *http.Request) {
	if _, bad := parsePage(r, s.cfg.MaxPage, map[string]struct{}{"id": {}}); bad != "" {
		writeError(w, 400, bad)
		return
	}
	id := r.URL.Query().Get("id")
	o, e := s.cfg.Actions.Get(r.Context(), id)
	if e != nil {
		actionError(w, e)
		return
	}
	s.respond(w, o, FreshnessCurrent)
}
func (s *Server) actionList(w http.ResponseWriter, r *http.Request) {
	p, bad := parsePage(r, s.cfg.MaxPage, map[string]struct{}{"limit": {}, "cursor": {}})
	if bad != "" {
		writeError(w, 400, bad)
		return
	}
	o, e := s.cfg.Actions.List(r.Context(), p.Limit, p.Cursor)
	if e != nil {
		actionError(w, e)
		return
	}
	s.respond(w, o, FreshnessCurrent)
}
