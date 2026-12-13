package mcpapi

import (
	"net/http"
	"testing"
)

func TestDiagnosticAndReleaseScopesAreIndependent(t *testing.T) {
	diagnosticsOnly := newTestServer(t, &fixtureProvider{}, ScopeDiagnostics)
	if rec := serve(diagnosticsOnly, http.MethodGet, "/api/mcp/v1/release/status", authHeaders()); rec.Code != http.StatusForbidden || codeOf(t, rec) != ErrForbidden {
		t.Fatalf("release escaped independent scope: status=%d code=%s", rec.Code, codeOf(t, rec))
	}
	releaseOnly := newTestServer(t, &fixtureProvider{}, ScopeRelease)
	if rec := serve(releaseOnly, http.MethodGet, "/api/mcp/v1/diagnostics/sources", authHeaders()); rec.Code != http.StatusForbidden || codeOf(t, rec) != ErrForbidden {
		t.Fatalf("diagnostics escaped independent scope: status=%d code=%s", rec.Code, codeOf(t, rec))
	}
}

func TestDiagnosticRoutesRejectCallerSelectedPathLikeInputs(t *testing.T) {
	s := newTestServer(t, &fixtureProvider{}, ScopeDiagnostics)
	for _, path := range []string{
		"/api/mcp/v1/diagnostics/logs?path=C:%5Cprivate%5Capp.log",
		"/api/mcp/v1/diagnostics/logs?unit=gotobot.service",
		"/api/mcp/v1/diagnostics/logs?regex=.*",
		"/api/mcp/v1/diagnostics/logs?sql=select+*+from+ledger",
	} {
		rec := serve(s, http.MethodGet, path, authHeaders())
		if rec.Code != http.StatusBadRequest || codeOf(t, rec) != ErrInvalidArgument {
			t.Fatalf("unsafe query accepted %s: status=%d body=%s", path, rec.Code, rec.Body.String())
		}
	}
}
