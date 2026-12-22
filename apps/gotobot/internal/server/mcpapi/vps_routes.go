package mcpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"gotobot/internal/server/vpsops"
)

type vpsConfigRequest struct {
	Action  string         `json:"action"` // get | patch | rollback
	Group   string         `json:"group,omitempty"`
	Updates map[string]any `json:"updates,omitempty"`
	Backup  string         `json:"backup,omitempty"`
}

func (s *Server) registerVPSRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/mcp/v1/vps/monitor", s.wrap(ScopeStatus, s.handleVPSMonitor))
	if s.cfg.WriteToken != "" {
		write := func(path string, h http.HandlerFunc) {
			mux.HandleFunc("/api/mcp/v1/vps/"+path, s.actionGuard(http.MethodPost, actionHeader, s.cfg.WriteToken, h))
		}
		write("config", s.handleVPSConfig)
		write("service", s.handleVPSService)
		write("exec", s.handleVPSExecSafe)
	}
}

func vpsError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, vpsops.ErrForbiddenField):
		writeError(w, http.StatusForbidden, ErrForbiddenField)
	case errors.Is(err, vpsops.ErrForbidden):
		writeError(w, http.StatusForbidden, ErrForbidden)
	case errors.Is(err, vpsops.ErrInvalidArgument):
		writeError(w, http.StatusBadRequest, ErrInvalidArgument)
	case errors.Is(err, vpsops.ErrNotFound):
		writeError(w, http.StatusNotFound, ErrNotFound)
	default:
		writeError(w, http.StatusServiceUnavailable, ErrProviderUnavailable)
	}
}

func decodeVPSJSON(r *http.Request, dst any) error {
	if r.Body == nil {
		return vpsops.ErrInvalidArgument
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 32*1024+1))
	if err != nil || len(raw) == 0 || len(raw) > 32*1024 {
		return vpsops.ErrInvalidArgument
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return vpsops.ErrInvalidArgument
	}
	return nil
}

func (s *Server) handleVPSMonitor(w http.ResponseWriter, r *http.Request) {
	if s.cfg.VPS == nil {
		writeError(w, http.StatusServiceUnavailable, ErrProviderUnavailable)
		return
	}
	res, err := s.cfg.VPS.Monitor(r.Context())
	auditLog("vps_monitor", s.cfg.Owner, s.cfg.Node, err)
	if err != nil {
		vpsError(w, err)
		return
	}
	writeSuccess(w, res, FreshnessCurrent)
}

func (s *Server) handleVPSConfig(w http.ResponseWriter, r *http.Request) {
	if s.cfg.VPS == nil {
		writeError(w, http.StatusServiceUnavailable, ErrProviderUnavailable)
		return
	}
	var in vpsConfigRequest
	if err := decodeVPSJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, ErrInvalidArgument)
		return
	}
	action := strings.ToLower(strings.TrimSpace(in.Action))
	if action == "" {
		action = "get"
	}
	var (
		data any
		err  error
	)
	switch action {
	case "get":
		data, err = s.cfg.VPS.GetConfig(in.Group)
	case "patch":
		data, err = s.cfg.VPS.PatchConfig(in.Updates)
	case "rollback":
		data, err = s.cfg.VPS.RollbackConfig(in.Backup)
	default:
		writeError(w, http.StatusBadRequest, ErrInvalidArgument)
		return
	}
	auditLog("vps_config_"+action, s.cfg.Owner, s.cfg.Node, err)
	if err != nil {
		vpsError(w, err)
		return
	}
	writeSuccess(w, data, FreshnessCurrent)
}

func (s *Server) handleVPSService(w http.ResponseWriter, r *http.Request) {
	if s.cfg.VPS == nil {
		writeError(w, http.StatusServiceUnavailable, ErrProviderUnavailable)
		return
	}
	var in vpsops.ServiceInput
	if err := decodeVPSJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, ErrInvalidArgument)
		return
	}
	res, err := s.cfg.VPS.ManageService(r.Context(), in)
	auditLog("vps_service", s.cfg.Owner, s.cfg.Node, err)
	if err != nil {
		vpsError(w, err)
		return
	}
	writeSuccess(w, res, FreshnessCurrent)
}

func (s *Server) handleVPSExecSafe(w http.ResponseWriter, r *http.Request) {
	if s.cfg.VPS == nil {
		writeError(w, http.StatusServiceUnavailable, ErrProviderUnavailable)
		return
	}
	var in vpsops.ExecSafeInput
	if err := decodeVPSJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, ErrInvalidArgument)
		return
	}
	res, err := s.cfg.VPS.ExecSafe(r.Context(), in)
	auditLog("vps_exec_safe", s.cfg.Owner, s.cfg.Node, err)
	if err != nil {
		vpsError(w, err)
		return
	}
	writeSuccess(w, res, FreshnessCurrent)
}
