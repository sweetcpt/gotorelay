package gotobotclient

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"gotorelay/mcp/internal/config"
)

func TestDiagnosticClientFixedRoutesAndScopeDiscovery(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-MCP-Token") != "fixture-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case routeDiagnosticSources:
			_, _ = w.Write([]byte(`{"api_version":"mcp-v1","data":[{"name":"ops_events","kind":"structured_event_store","available":true,"freshness":"runtime"}],"observed_at":"2026-11-24T00:00:00Z","freshness":"current"}`))
		case routeReleaseComponents:
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"api_version":"mcp-v1","error":{"code":"FORBIDDEN","message":"SECRET","retriable":false}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	cfg, err := config.NewForTest(srv.URL, "fixture-token")
	if err != nil {
		t.Fatal(err)
	}
	c := New(cfg)
	caps := c.DiscoverOptionalReads(context.Background())
	if !caps.Diagnostics || caps.Release {
		t.Fatalf("unexpected optional read capabilities: %+v", caps)
	}
	if _, _, e := c.diagnosticGet(context.Background(), "/api/mcp/v1/diagnostics/../../private", nil); e != ErrInvalidArgument {
		t.Fatalf("arbitrary path error=%v", e)
	}
}

func TestDiagnosticQueryRejectsUnboundedOrHeaderLikeValues(t *testing.T) {
	for _, q := range []DiagnosticQuery{{Limit: 101}, {Cursor: "x\r\nX-Evil: yes"}, {Module: "x\nheader"}} {
		if _, e := q.values(); e != ErrInvalidArgument {
			t.Fatalf("query %+v error=%v", q, e)
		}
	}
}
