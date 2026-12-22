package mcpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"gotobot/internal/server/vpsops"
)

type stubVPSRunner struct{}

func (stubVPSRunner) Run(_ context.Context, name string, args ...string) (string, string, int, error) {
	switch name {
	case "df":
		return "/dev/vda1 40G 10G 30G 25% /", "", 0, nil
	case "du":
		return "500M\t/opt/gotobot", "", 0, nil
	case "systemctl":
		return "active (running)", "", 0, nil
	case "journalctl":
		return "line1 " + "token=" + "sample" + "val0000", "", 0, nil
	default:
		return "ok", "", 0, nil
	}
}

func TestVPSRoutesAuthAndOperations(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte("token: \"12345678:secret\"\nqueue_capacity: 32\n"), 0600); err != nil {
		t.Fatal(err)
	}
	readToken := "read-token-aaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	writeToken := "write-token-bbbbbbbbbbbbbbbbbbbbbbbbbbb"
	vpsSvc := vpsops.New(vpsops.Config{
		ConfigPath:      cfgPath,
		ExecSafeEnabled: true,
		Runner:          stubVPSRunner{},
	})
	srv, err := New(Config{
		Token:           readToken,
		AllowedScopes:   []string{ScopeStatus},
		Owner:           "owner",
		Node:            "node",
		WriteToken:      writeToken,
		OwnerDirectMode: true,
		VPS:             vpsSvc,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	h := srv.Handler()

	// 1. GET /api/mcp/v1/vps/monitor with read token succeeds.
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8767/api/mcp/v1/vps/monitor", nil)
	req.RemoteAddr = "127.0.0.1:50000"
	req.Header.Set("X-MCP-Token", readToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("monitor status = %d body=%s", rec.Code, rec.Body.String())
	}

	// 2. POST /api/mcp/v1/vps/config rejects sensitive field with 403 FORBIDDEN_FIELD.
	body, _ := json.Marshal(map[string]any{
		"action":  "patch",
		"updates": map[string]any{"token": "hacked"},
	})
	req2 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8767/api/mcp/v1/vps/config", bytes.NewReader(body))
	req2.RemoteAddr = "127.0.0.1:50001"
	req2.Header.Set("X-MCP-Write-Token", writeToken)
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusForbidden || codeOf(t, rec2) != ErrForbiddenField {
		t.Fatalf("expected 403 FORBIDDEN_FIELD, got %d %s", rec2.Code, rec2.Body.String())
	}

	// 3. POST /api/mcp/v1/vps/service rejects non-allowlisted service with 403 FORBIDDEN.
	svcBody, _ := json.Marshal(map[string]any{"service": "nginx", "action": "restart"})
	req3 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8767/api/mcp/v1/vps/service", bytes.NewReader(svcBody))
	req3.RemoteAddr = "127.0.0.1:50002"
	req3.Header.Set("X-MCP-Write-Token", writeToken)
	rec3 := httptest.NewRecorder()
	h.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusForbidden || codeOf(t, rec3) != ErrForbidden {
		t.Fatalf("expected 403 FORBIDDEN, got %d %s", rec3.Code, rec3.Body.String())
	}

	// 4. POST /api/mcp/v1/vps/exec allows uptime and rejects shell injection.
	execOK, _ := json.Marshal(map[string]any{"program": "uptime"})
	req4 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8767/api/mcp/v1/vps/exec", bytes.NewReader(execOK))
	req4.RemoteAddr = "127.0.0.1:50003"
	req4.Header.Set("X-MCP-Write-Token", writeToken)
	rec4 := httptest.NewRecorder()
	h.ServeHTTP(rec4, req4)
	if rec4.Code != http.StatusOK {
		t.Fatalf("exec uptime status = %d body=%s", rec4.Code, rec4.Body.String())
	}

	execBad, _ := json.Marshal(map[string]any{"program": "ls", "args": []string{"/opt;id"}})
	req5 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8767/api/mcp/v1/vps/exec", bytes.NewReader(execBad))
	req5.RemoteAddr = "127.0.0.1:50004"
	req5.Header.Set("X-MCP-Write-Token", writeToken)
	rec5 := httptest.NewRecorder()
	h.ServeHTTP(rec5, req5)
	if rec5.Code != http.StatusForbidden || codeOf(t, rec5) != ErrForbidden {
		t.Fatalf("expected 403 FORBIDDEN for injection, got %d %s", rec5.Code, rec5.Body.String())
	}
}
