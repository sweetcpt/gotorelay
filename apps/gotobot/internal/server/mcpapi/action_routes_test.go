package mcpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestActionGuardLocalCredentialAndMethod(t *testing.T) {
	s := newTestServer(t, &fixtureProvider{}, ScopeStatus)
	const credential = "fixture-action-guard-not-a-real-token"
	for _, v := range []struct {
		name, method, host, remote, token, origin, cookie string
		status                                            int
	}{
		{"valid", "POST", "127.0.0.1:8767", "127.0.0.1:1234", credential, "", "", 200},
		{"wrong method", "GET", "127.0.0.1:8767", "127.0.0.1:1234", credential, "", "", 405},
		{"read token", "POST", "127.0.0.1:8767", "127.0.0.1:1234", testToken, "", "", 401},
		{"remote", "POST", "127.0.0.1:8767", "192.168.1.5:1234", credential, "", "", 403},
		{"host rebinding", "POST", "evil.test:8767", "127.0.0.1:1234", credential, "", "", 403},
		{"browser origin", "POST", "127.0.0.1:8767", "127.0.0.1:1234", credential, "https://evil.test", "", 403},
		{"legacy cookie", "POST", "127.0.0.1:8767", "127.0.0.1:1234", credential, "", "ops_session=fixture", 403},
	} {
		t.Run(v.name, func(t *testing.T) {
			r := httptest.NewRequest(v.method, "http://"+v.host+"/api/mcp/v1/actions/execute", nil)
			r.RemoteAddr = v.remote
			r.Header.Set(actionHeader, v.token)
			r.Header.Set("X-Forwarded-For", "127.0.0.1")
			if v.origin != "" {
				r.Header.Set("Origin", v.origin)
			}
			if v.cookie != "" {
				r.Header.Set("Cookie", v.cookie)
			}
			rec := httptest.NewRecorder()
			s.actionGuard("POST", actionHeader, credential, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })(rec, r)
			if rec.Code != v.status {
				t.Fatal(rec.Code, rec.Body.String())
			}
		})
	}
	rec := serve(s, "POST", "/api/mcp/v1/actions/execute", map[string]string{actionHeader: credential})
	if rec.Code != 404 {
		t.Fatal("default server unexpectedly exposes actions", rec.Code)
	}
}
