package ops

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newLoginDashboard(t *testing.T, password string) *http.ServeMux {
	t.Helper()
	store, err := NewStore(filepath.Join(t.TempDir(), "events.json"), 50)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	dashboard := NewDashboard(store, "producer-token")
	if password != "" {
		sum := sha256.Sum256([]byte(password))
		dashboard.SetLoginCredentials("kainan", hex.EncodeToString(sum[:]))
	}
	mux := http.NewServeMux()
	dashboard.Register(mux)
	return mux
}

func TestLoginDisabledKeepsLegacyAccess(t *testing.T) {
	mux := newLoginDashboard(t, "")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 without login configured, got %d", rec.Code)
	}
}

func TestLoginRequiredGuardsPagesAndAPI(t *testing.T) {
	mux := newLoginDashboard(t, "secret-pass-123")

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusFound && rec.Code != http.StatusSeeOther {
		t.Fatalf("expected redirect for unauthenticated page, got %d", rec.Code)
	}
	if location := rec.Header().Get("Location"); !strings.HasPrefix(location, "/login") {
		t.Fatalf("expected redirect to /login, got %q", location)
	}

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/events", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated API, got %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/login", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "登录") {
		t.Fatalf("expected login page with 登录, got %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	badForm := strings.NewReader(url.Values{"username": {"kainan"}, "password": {"wrong"}}.Encode())
	badReq := httptest.NewRequest(http.MethodPost, "/login", badForm)
	badReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	mux.ServeHTTP(rec, badReq)
	if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "err") {
		t.Fatalf("expected wrong password redirect with err flag, got %d %q", rec.Code, rec.Header().Get("Location"))
	}

	rec = httptest.NewRecorder()
	badUser := strings.NewReader(url.Values{"username": {"intruder"}, "password": {"secret-pass-123"}}.Encode())
	badUserReq := httptest.NewRequest(http.MethodPost, "/login", badUser)
	badUserReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	mux.ServeHTTP(rec, badUserReq)
	if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "err") {
		t.Fatalf("expected wrong username rejection, got %d %q", rec.Code, rec.Header().Get("Location"))
	}

	rec = httptest.NewRecorder()
	goodForm := strings.NewReader(url.Values{"username": {"kainan"}, "password": {"secret-pass-123"}}.Encode())
	goodReq := httptest.NewRequest(http.MethodPost, "/login", goodForm)
	goodReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	mux.ServeHTTP(rec, goodReq)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 after successful login, got %d", rec.Code)
	}
	var session *http.Cookie
	for _, cookie := range rec.Result().Cookies() {
		if cookie.Name == sessionCookieName {
			session = cookie
		}
	}
	if session == nil || session.Value == "" || !session.HttpOnly {
		t.Fatalf("expected HttpOnly session cookie, got %+v", session)
	}

	rec = httptest.NewRecorder()
	authed := httptest.NewRequest(http.MethodGet, "/", nil)
	authed.AddCookie(session)
	mux.ServeHTTP(rec, authed)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 with session cookie, got %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	authedAPI := httptest.NewRequest(http.MethodGet, "/api/events", nil)
	authedAPI.AddCookie(session)
	mux.ServeHTTP(rec, authedAPI)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 API with session cookie, got %d", rec.Code)
	}

	// GET /logout must be rejected with 405 and keep the session active.
	rec = httptest.NewRecorder()
	getLogout := httptest.NewRequest(http.MethodGet, "/logout", nil)
	getLogout.AddCookie(session)
	mux.ServeHTTP(rec, getLogout)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for GET /logout, got %d", rec.Code)
	}
	// Cross-origin POST /logout must be rejected with 403 and keep the session active.
	rec = httptest.NewRecorder()
	crossOriginLogout := httptest.NewRequest(http.MethodPost, "/logout", nil)
	crossOriginLogout.AddCookie(session)
	crossOriginLogout.Header.Set("Origin", "https://evil.example")
	mux.ServeHTTP(rec, crossOriginLogout)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin POST /logout, got %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	stillAuthed := httptest.NewRequest(http.MethodGet, "/", nil)
	stillAuthed.AddCookie(session)
	mux.ServeHTTP(rec, stillAuthed)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected session to remain valid after rejected logout, got %d", rec.Code)
	}

	// Same-origin POST /logout invalidates the session server-side.
	rec = httptest.NewRecorder()
	logout := httptest.NewRequest(http.MethodPost, "/logout", nil)
	logout.Header.Set("Origin", "http://example.com")
	logout.AddCookie(session)
	mux.ServeHTTP(rec, logout)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 after logout, got %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	stale := httptest.NewRequest(http.MethodGet, "/", nil)
	stale.AddCookie(session)
	mux.ServeHTTP(rec, stale)
	if rec.Code != http.StatusFound && rec.Code != http.StatusSeeOther {
		t.Fatalf("expected redirect after logout, got %d", rec.Code)
	}
}

func TestEventsProducerTokenBypassesSessionLogin(t *testing.T) {
	mux := newLoginDashboard(t, "secret-pass-123")
	body := strings.NewReader(`{"source":"showroom","subject":"room","stage":"download","status":"ok"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/events", body)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Ops-Token", "producer-token")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 for producer event post without session, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestLoginRateLimitLocksOut(t *testing.T) {
	mux := newLoginDashboard(t, "secret-pass-123")
	var last int
	for i := 0; i < loginMaxFailures+2; i++ {
		form := strings.NewReader(url.Values{"username": {"kainan"}, "password": {"wrong"}}.Encode())
		req := httptest.NewRequest(http.MethodPost, "/login", form)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.RemoteAddr = "203.0.113.9:1234"
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		last = rec.Code
	}
	if last != http.StatusTooManyRequests {
		t.Fatalf("expected 429 after repeated failures, got %d", last)
	}
}

// TestLoginRateLimitIsNotBypassedByASpoofedXRealIP is the regression test for
// the unconditional X-Real-IP trust: a remote client that changes the header on
// every attempt used to get a fresh throttle bucket each time, so the login
// rate limit never triggered.
func TestLoginRateLimitIsNotBypassedByASpoofedXRealIP(t *testing.T) {
	mux := newLoginDashboard(t, "secret-pass-123")
	var last int
	for i := 0; i < loginMaxFailures+2; i++ {
		form := strings.NewReader(url.Values{"username": {"kainan"}, "password": {"wrong"}}.Encode())
		req := httptest.NewRequest(http.MethodPost, "/login", form)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		// Untrusted remote peer: the header must be ignored.
		req.RemoteAddr = "203.0.113.9:1234"
		req.Header.Set("X-Real-IP", fmt.Sprintf("198.51.100.%d", i+1))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		last = rec.Code
	}
	if last != http.StatusTooManyRequests {
		t.Fatalf("a rotating X-Real-IP bypassed the login rate limit, got %d", last)
	}
}

func TestClientIPOnlyTrustsXRealIPFromATrustedPeer(t *testing.T) {
	dashboard := NewDashboard(nil, "token")
	if err := dashboard.SetTrustedProxies([]string{"10.0.0.0/8", "192.0.2.7"}); err != nil {
		t.Fatalf("SetTrustedProxies: %v", err)
	}

	cases := []struct {
		name       string
		remoteAddr string
		header     string
		want       string
	}{
		{"loopback peer is trusted", "127.0.0.1:5555", "198.51.100.7", "198.51.100.7"},
		{"ipv6 loopback peer is trusted", "[::1]:5555", "198.51.100.7", "198.51.100.7"},
		{"configured cidr peer is trusted", "10.1.2.3:4444", "198.51.100.7", "198.51.100.7"},
		{"configured bare ip peer is trusted", "192.0.2.7:4444", "198.51.100.7", "198.51.100.7"},
		{"untrusted peer is ignored", "203.0.113.9:1234", "198.51.100.7", "203.0.113.9"},
		{"untrusted peer without header", "203.0.113.9:1234", "", "203.0.113.9"},
		{"blank header falls back to the peer", "203.0.113.9:1234", "   ", "203.0.113.9"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/login", nil)
			req.RemoteAddr = tc.remoteAddr
			if tc.header != "" {
				req.Header.Set("X-Real-IP", tc.header)
			}
			if got := dashboard.clientIP(req); got != tc.want {
				t.Fatalf("clientIP = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSetTrustedProxiesRejectsMalformedEntries(t *testing.T) {
	dashboard := NewDashboard(nil, "token")
	for _, entry := range []string{"not-an-ip", "10.0.0.0/99", "10.0.0.0/not-a-mask"} {
		if err := dashboard.SetTrustedProxies([]string{entry}); err == nil {
			t.Fatalf("SetTrustedProxies accepted %q", entry)
		}
	}
	// A blank entry is ignored rather than fatal, so an empty YAML list item
	// does not stop startup.
	if err := dashboard.SetTrustedProxies([]string{"", "  "}); err != nil {
		t.Fatalf("SetTrustedProxies rejected blank entries: %v", err)
	}
}

// TestLoginAcceptsArgon2idCredential covers the migrated credential end to end.
func TestLoginAcceptsArgon2idCredential(t *testing.T) {
	store, err := NewStore(filepath.Join(t.TempDir(), "events.json"), 50)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	dashboard := NewDashboard(store, "producer-token")
	encoded, err := HashPassword("argon2id-secret")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	dashboard.SetLoginCredentials("kainan", encoded)
	mux := http.NewServeMux()
	dashboard.Register(mux)

	form := strings.NewReader(url.Values{"username": {"kainan"}, "password": {"argon2id-secret"}}.Encode())
	req := httptest.NewRequest(http.MethodPost, "/login", form)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 for a correct argon2id password, got %d", rec.Code)
	}
	var session *http.Cookie
	for _, cookie := range rec.Result().Cookies() {
		if cookie.Name == sessionCookieName {
			session = cookie
		}
	}
	if session == nil || session.Value == "" {
		t.Fatal("no session cookie was issued for the argon2id login")
	}

	// A wrong password must still be rejected.
	bad := strings.NewReader(url.Values{"username": {"kainan"}, "password": {"argon2id-secre"}}.Encode())
	badReq := httptest.NewRequest(http.MethodPost, "/login", bad)
	badReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	badRec := httptest.NewRecorder()
	mux.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusSeeOther || !strings.Contains(badRec.Header().Get("Location"), "err") {
		t.Fatalf("expected rejection for a wrong argon2id password, got %d %q", badRec.Code, badRec.Header().Get("Location"))
	}
}

// TestUnrecognisedHashKeepsThePanelGatedButUnreachable is the fail-closed
// behaviour: a hash format this build cannot verify must not disable login
// (which would open the panel) and must not accept any password.
func TestUnrecognisedHashKeepsThePanelGatedButUnreachable(t *testing.T) {
	store, err := NewStore(filepath.Join(t.TempDir(), "events.json"), 50)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	dashboard := NewDashboard(store, "producer-token")
	// An operator pasted the plaintext password instead of a hash.
	dashboard.SetLoginCredentials("kainan", "plaintext-password")
	mux := http.NewServeMux()
	dashboard.Register(mux)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusFound && rec.Code != http.StatusSeeOther {
		t.Fatalf("an unrecognised hash must keep the panel gated, got %d", rec.Code)
	}

	form := strings.NewReader(url.Values{"username": {"kainan"}, "password": {"plaintext-password"}}.Encode())
	req := httptest.NewRequest(http.MethodPost, "/login", form)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "err") {
		t.Fatalf("an unrecognised hash accepted a password: %d %q", rec.Code, rec.Header().Get("Location"))
	}
}


func TestSessionMapEnforcesCapAndEvictsExpiredAndOldest(t *testing.T) {
	dashboard := NewDashboard(nil, "token")
	now := time.Now()
	dashboard.sessionMu.Lock()
	dashboard.sessions["expired-session"] = now.Add(-time.Minute)
	dashboard.sessions["oldest-live"] = now.Add(time.Minute)
	for i := 0; i < maxSessions-1; i++ {
		dashboard.sessions[fmt.Sprintf("live-%d", i)] = now.Add(time.Hour + time.Duration(i)*time.Second)
	}
	dashboard.sessionMu.Unlock()

	token, err := dashboard.issueSession()
	if err != nil {
		t.Fatalf("issueSession: %v", err)
	}
	dashboard.sessionMu.Lock()
	defer dashboard.sessionMu.Unlock()
	if len(dashboard.sessions) != maxSessions {
		t.Fatalf("sessions len = %d, want %d", len(dashboard.sessions), maxSessions)
	}
	if _, ok := dashboard.sessions["expired-session"]; ok {
		t.Fatal("expired session was not purged")
	}
	if _, ok := dashboard.sessions["oldest-live"]; ok {
		t.Fatal("oldest live session was not evicted when at cap")
	}
	if _, ok := dashboard.sessions[token]; !ok {
		t.Fatal("newly issued session missing from map")
	}
}

func TestLoginFailMapEnforcesCapPrunesExpiredAndDeletesEmptyBuckets(t *testing.T) {
	dashboard := NewDashboard(nil, "token")
	now := time.Now()

	// Checking an unknown IP must not allocate a bucket in d.loginFails.
	if dashboard.tooManyLoginFailures("198.51.100.1") {
		t.Fatal("unknown IP should not be rate limited")
	}
	dashboard.loginFailMu.Lock()
	if len(dashboard.loginFails) != 0 {
		dashboard.loginFailMu.Unlock()
		t.Fatalf("loginFails len = %d after unknown IP check, want 0", len(dashboard.loginFails))
	}
	// Seed an expired bucket, an oldest live bucket, and fill up to cap.
	dashboard.loginFails["expired-ip"] = []time.Time{now.Add(-loginFailWindow - time.Minute)}
	dashboard.loginFails["oldest-ip"] = []time.Time{now.Add(-loginFailWindow + time.Second)}
	for i := 0; i < maxLoginFailIPs-1; i++ {
		dashboard.loginFails[fmt.Sprintf("198.51.%d.%d", i/250, i%250)] = []time.Time{now.Add(-time.Minute + time.Duration(i)*time.Millisecond)}
	}
	dashboard.loginFailMu.Unlock()

	// An expired IP checked via tooManyLoginFailures is deleted immediately.
	if dashboard.tooManyLoginFailures("expired-ip") {
		t.Fatal("expired IP should not be rate limited")
	}

	// Recording failures for brand-new IPs must keep len(d.loginFails) <= maxLoginFailIPs
	// and evict the oldest bucket when full.
	dashboard.recordLoginFailure("203.0.113.200")
	dashboard.recordLoginFailure("203.0.113.201")

	dashboard.loginFailMu.Lock()
	defer dashboard.loginFailMu.Unlock()
	if len(dashboard.loginFails) > maxLoginFailIPs {
		t.Fatalf("loginFails len = %d, exceeds cap %d", len(dashboard.loginFails), maxLoginFailIPs)
	}
	if _, ok := dashboard.loginFails["expired-ip"]; ok {
		t.Fatal("expired IP bucket was not pruned")
	}
	if _, ok := dashboard.loginFails["oldest-ip"]; ok {
		t.Fatal("oldest IP bucket was not evicted when at cap")
	}
	if _, ok := dashboard.loginFails["203.0.113.201"]; !ok {
		t.Fatal("latest failing IP missing from loginFails")
	}
}

func TestCSRFMapEnforcesCapAndEvictsExpiredAndOldest(t *testing.T) {
	dashboard := NewDashboard(nil, "token")
	now := time.Now().UTC()
	dashboard.csrfMu.Lock()
	dashboard.csrf["expired-csrf"] = now.Add(-time.Minute)
	dashboard.csrf["oldest-csrf"] = now.Add(time.Minute)
	for i := 0; i < maxCSRFTokens-1; i++ {
		dashboard.csrf[fmt.Sprintf("csrf-%d", i)] = now.Add(time.Hour + time.Duration(i)*time.Second)
	}
	dashboard.csrfMu.Unlock()

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	token, err := dashboard.issueCSRF(rec, req)
	if err != nil {
		t.Fatalf("issueCSRF: %v", err)
	}
	dashboard.csrfMu.Lock()
	defer dashboard.csrfMu.Unlock()
	if len(dashboard.csrf) != maxCSRFTokens {
		t.Fatalf("csrf len = %d, want %d", len(dashboard.csrf), maxCSRFTokens)
	}
	if _, ok := dashboard.csrf["expired-csrf"]; ok {
		t.Fatal("expired CSRF token was not purged")
	}
	if _, ok := dashboard.csrf["oldest-csrf"]; ok {
		t.Fatal("oldest CSRF token was not evicted when at cap")
	}
	if _, ok := dashboard.csrf[token]; !ok {
		t.Fatal("newly issued CSRF token missing from map")
	}
}
