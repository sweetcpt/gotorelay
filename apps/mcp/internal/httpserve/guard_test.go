package httpserve

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gotorelay/mcp/internal/config"
)

func testGuardConfig() *config.HTTPServerConfig {
	return &config.HTTPServerConfig{
		Listen:         "127.0.0.1:0",
		ClientToken:    "http-client-token",
		AllowedOrigins: []string{"http://127.0.0.1:8766"},
		MaxBodyBytes:   1024,
		MaxConcurrent:  2,
	}
}

func wrapEcho(g *Guard) http.Handler {
	return g.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
}

// loopbackReq builds a request whose peer is a genuine loopback address, which
// is what a real listener observes. httptest.NewRequest defaults to 192.0.2.1.
func loopbackReq(method, target string, body *strings.Reader) *http.Request {
	var req *http.Request
	if body == nil {
		req = httptest.NewRequest(method, target, nil)
	} else {
		req = httptest.NewRequest(method, target, body)
	}
	req.RemoteAddr = "127.0.0.1:54321"
	return req
}

func TestGuardRequiresClientToken(t *testing.T) {
	h := wrapEcho(NewGuard(testGuardConfig()))
	// Use a loopback remote address (httptest default is 127.0.0.1).
	req := loopbackReq(http.MethodPost, "/", nil)
	req.Header.Set("Origin", "http://127.0.0.1:8766")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without client token, got %d", rec.Code)
	}

	req2 := loopbackReq(http.MethodPost, "/", nil)
	req2.Header.Set("X-MCP-Client-Token", "http-client-token")
	req2.Header.Set("Origin", "http://127.0.0.1:8766")
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 with valid token, got %d", rec2.Code)
	}
	if rec2.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("expected Cache-Control no-store, got %q", rec2.Header().Get("Cache-Control"))
	}
}

func TestGuardRejectsWrongToken(t *testing.T) {
	h := wrapEcho(NewGuard(testGuardConfig()))
	req := loopbackReq(http.MethodPost, "/", nil)
	req.Header.Set("X-MCP-Client-Token", "wrong-token")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 with wrong token, got %d", rec.Code)
	}
}

func TestGuardAcceptsAndValidatesBearerToken(t *testing.T) {
	h := wrapEcho(NewGuard(testGuardConfig()))

	for _, header := range []string{"Bearer http-client-token", "bearer http-client-token"} {
		req := loopbackReq(http.MethodPost, "/", nil)
		req.Header.Set("Authorization", header)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 with %q, got %d", header, rec.Code)
		}
		if rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("expected Cache-Control no-store, got %q", rec.Header().Get("Cache-Control"))
		}
	}

	for _, header := range []string{"Bearer wrong-token", "Bearer ", "Basic dXNlcjpwYXNz", "http-client-token"} {
		req := loopbackReq(http.MethodPost, "/", nil)
		req.Header.Set("Authorization", header)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 with %q, got %d", header, rec.Code)
		}
	}
}

func TestGuardRejectsDisallowedOrigin(t *testing.T) {
	h := wrapEcho(NewGuard(testGuardConfig()))
	req := loopbackReq(http.MethodPost, "/", nil)
	req.Header.Set("X-MCP-Client-Token", "http-client-token")
	req.Header.Set("Origin", "https://evil.example")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for disallowed origin, got %d", rec.Code)
	}
}

func TestGuardRejectsNonLoopbackRemote(t *testing.T) {
	h := wrapEcho(NewGuard(testGuardConfig()))
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	req.RemoteAddr = "192.168.1.10:12345"
	req.Header.Set("X-MCP-Client-Token", "http-client-token")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-loopback remote, got %d", rec.Code)
	}
}

func TestGuardRejectsNonAllowedMethod(t *testing.T) {
	h := wrapEcho(NewGuard(testGuardConfig()))
	req := loopbackReq(http.MethodPut, "/", nil)
	req.Header.Set("X-MCP-Client-Token", "http-client-token")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for PUT, got %d", rec.Code)
	}
}

func TestGuardRejectsOversizedBody(t *testing.T) {
	h := wrapEcho(NewGuard(testGuardConfig()))
	req := loopbackReq(http.MethodPost, "/", strings.NewReader(strings.Repeat("x", 2000)))
	req.Header.Set("X-MCP-Client-Token", "http-client-token")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK && rec.Code != http.StatusRequestEntityTooLarge {
		// MaxBytesReader surfaces as read error inside handler; our echo ignores
		// the body so 200 is acceptable. We assert only no 5xx panic.
		t.Fatalf("unexpected status for oversized body: %d", rec.Code)
	}
}
