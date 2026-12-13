package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"

	"gotobot/internal/server/mcpaction"
	"gotobot/internal/config/site"
	"gotobot/internal/scheduler/tasks"
)

// This boundary is used only by the single configured Python owner. Its
// signing key is never the MCP client, approval, or legacy API credential.
func (s *Server) SetMCPPythonForwardValidator(key string, validate func(context.Context, string, tasks.Task) error) {
	s.pythonForwardKey = key
	s.pythonForwardValidator = validate
}

func (s *Server) decodePythonForward(r *http.Request) (tasks.Task, string, error) {
	denied := errors.New("Python owner request denied")
	operation := r.Header.Get("X-MCP-Python-Operation")
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		host = strings.Trim(r.Host, "[]")
	}
	ip := net.ParseIP(host)
	if len(s.pythonForwardKey) < 32 || s.pythonForwardValidator == nil || s.planner == nil || s.submitter == nil ||
		!requestIsLoopback(r) || (host != "localhost" && (ip == nil || !ip.IsLoopback())) ||
		r.URL.RawQuery != "" || r.Header.Get("Origin") != "" || r.Header.Get("Cookie") != "" ||
		!mcpaction.SafeID(operation) || len(r.Header.Values("X-MCP-Python-Operation")) != 1 ||
		len(r.Header.Values("X-MCP-Python-Signature")) != 1 {
		return tasks.Task{}, "", denied
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 64*1024+1))
	if err != nil || len(body) > 64*1024 {
		return tasks.Task{}, "", denied
	}
	mac := hmac.New(sha256.New, []byte(s.pythonForwardKey))
	mac.Write([]byte(operation + "\n"))
	mac.Write(body)
	supplied, err := hex.DecodeString(r.Header.Get("X-MCP-Python-Signature"))
	if err != nil || !hmac.Equal(supplied, mac.Sum(nil)) {
		return tasks.Task{}, "", denied
	}
	var raw tasks.Task
	if json.Unmarshal(body, &raw) != nil || len(raw.MediaPaths) != 0 ||
		!mcpaction.SafeID(raw.Source.Site) || !mcpaction.SafeID(raw.Source.Account) ||
		!mcpaction.SafeID(raw.Source.ContentID) || len(raw.Text) > 16*1024 {
		return tasks.Task{}, "", denied
	}
	// Ignore all client-supplied delivery state, destination, kind, producer,
	// receipt, timestamps and filesystem paths. The actual planner must resolve.
	task := tasks.Task{Text: raw.Text, Source: raw.Source, MCPScoped: true}
	stable := legacyForwardSourceTaskID(raw.Source)
	if stable == "" {
		return tasks.Task{}, "", denied
	}
	if raw.URL != "" {
		media, e := site.ParseMCPMedia(raw.URL)
		// Content IDs are case-sensitive on some platforms. The durable source
		// identity must identify the exact canonical media URL, not just its account.
		if e != nil || media.Platform != strings.ToLower(raw.Source.Site) || media.ContentID != raw.Source.ContentID ||
			(media.Account != "" && !strings.EqualFold(media.Account, raw.Source.Account)) {
			return tasks.Task{}, "", denied
		}
		allowed := false
		for _, v := range s.MCPMediaPlatforms() {
			if v == media.Platform {
				allowed = true
			}
		}
		if !allowed {
			return tasks.Task{}, "", denied
		}
		// Preserve the established producer stable ID so scheduled and immediate
		// scans reconcile through the same durable ledger, not separate identities.
		task.ID = "legacy-social-get-" + strings.TrimPrefix(stable, "source-forward-")
		if raw.ID != task.ID {
			return tasks.Task{}, "", denied
		}
		task.URL = media.URL
	} else {
		if strings.TrimSpace(raw.Text) == "" || (raw.ID != "" && raw.ID != stable) {
			return tasks.Task{}, "", denied
		}
		task.ID = stable
	}
	return task, operation, nil
}
