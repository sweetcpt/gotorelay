package ops

import (
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type cookieRoundTripFunc func(*http.Request) (*http.Response, error)

func (f cookieRoundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func TestInstagramLoginClassificationKeepsBlocksDistinctFromRevocation(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{name: "authenticated user", status: http.StatusOK, body: `{"data":{"user":{"username":"private-name"}}}`, want: "valid"},
		{name: "missing user", status: http.StatusOK, body: `{"data":{"user":null}}`, want: "invalid"},
		{name: "challenge", status: http.StatusForbidden, body: `{"message":"challenge_required"}`, want: "challenge_required"},
		{name: "generic forbidden", status: http.StatusUnauthorized, body: `{"message":"blocked"}`, want: "unknown"},
		{name: "rate limited", status: http.StatusTooManyRequests, body: `{}`, want: "rate_limited"},
		{name: "unrecognized payload", status: http.StatusOK, body: `{}`, want: "unknown"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := classifyInstagramSession(test.status, []byte(test.body)); got != test.want {
				t.Fatalf("classifyInstagramSession(%d, %s) = %q, want %q", test.status, test.body, got, test.want)
			}
		})
	}
}

func TestInstagramLoginCheckUsesScopedCookiesAndDoesNotFollowRedirects(t *testing.T) {
	manager, err := NewCookieManager(CookieManagerConfig{
		InstagramCookiesDir: t.TempDir(),
		HealthStatePath:     t.TempDir() + "/health.json",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Upload("instagram", "main", []byte(testInstagramNetscapeCookie)); err != nil {
		t.Fatal(err)
	}
	calls := 0
	manager.loginHTTP = &http.Client{
		Transport: cookieRoundTripFunc(func(request *http.Request) (*http.Response, error) {
			calls++
			if request.URL.Host != "www.instagram.com" || !strings.HasPrefix(request.URL.Path, "/graphql/query") {
				t.Fatalf("unexpected login probe URL: %s", request.URL)
			}
			if cookie, err := request.Cookie("sessionid"); err != nil || cookie.Value != "test-secret-session" {
				t.Fatalf("Instagram session cookie missing: cookie=%v err=%v", cookie, err)
			}
			if cookie, err := request.Cookie("SID"); err == nil || cookie != nil {
				t.Fatalf("non-Instagram cookie crossed the request boundary: %v", cookie)
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(`{"data":{"user":{"username":"private-name"}}}`)),
				Request:    request,
			}, nil
		}),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	result, err := manager.CheckLogin(t.Context(), "instagram", "main")
	if err != nil || result.Status != "valid" || calls != 1 {
		t.Fatalf("Instagram login check = %#v, calls=%d, err=%v", result, calls, err)
	}
}

func TestBilibiliLoginCheckUsesAuditedNavIsLoginEndpoint(t *testing.T) {
	root := t.TempDir()
	manager, err := NewCookieManager(CookieManagerConfig{
		GeneralCookies:  root + "/general.txt",
		HealthStatePath: root + "/health.json",
	})
	if err != nil {
		t.Fatal(err)
	}
	raw := "# Netscape HTTP Cookie File\n.bilibili.com\tTRUE\t/\tTRUE\t4102444800\tSESSDATA\tfixture-session\n.bilibili.com\tTRUE\t/\tTRUE\t4102444800\tbili_jct\tfixture-csrf\n.bilibili.com\tTRUE\t/\tTRUE\t4102444800\tDedeUserID\t101\n"
	if _, err := manager.Upload("bilibili", "main", []byte(raw)); err != nil {
		t.Fatal(err)
	}
	manager.loginHTTP = &http.Client{
		Transport: cookieRoundTripFunc(func(request *http.Request) (*http.Response, error) {
			if request.URL.Host != "api.bilibili.com" || request.URL.Path != "/x/web-interface/nav" {
				t.Fatalf("unexpected Bilibili login probe URL: %s", request.URL)
			}
			if cookie, err := request.Cookie("SESSDATA"); err != nil || cookie.Value != "fixture-session" {
				t.Fatalf("SESSDATA missing from nav request: cookie=%v err=%v", cookie, err)
			}
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"code":0,"data":{"isLogin":true}}`)), Request: request}, nil
		}),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	result, err := manager.CheckLogin(t.Context(), "bilibili", "main")
	if err != nil || result.Status != "valid" {
		t.Fatalf("Bilibili nav login check = %#v, err=%v", result, err)
	}
}

func TestXLoginCheckUsesAuthenticatedHomeWithoutBearerAndClassifiesUnknownResponses(t *testing.T) {
	root := t.TempDir()
	manager, err := NewCookieManager(CookieManagerConfig{GeneralCookies: root + "/general.txt", HealthStatePath: root + "/health.json"})
	if err != nil {
		t.Fatal(err)
	}
	raw := "# Netscape HTTP Cookie File\n.x.com\tTRUE\t/\tTRUE\t4102444800\tauth_token\tfixture-auth\n.x.com\tTRUE\t/\tTRUE\t4102444800\tct0\tfixture-csrf\n"
	if _, err := manager.Upload("x", "main", []byte(raw)); err != nil {
		t.Fatal(err)
	}
	manager.loginHTTP = &http.Client{
		Transport: cookieRoundTripFunc(func(request *http.Request) (*http.Response, error) {
			if request.URL.Host != "x.com" || request.URL.Path != "/home" {
				t.Fatalf("unexpected X login probe URL: %s", request.URL)
			}
			if request.Header.Get("Authorization") != "" || request.Header.Get("X-Csrf-Token") != "fixture-csrf" {
				t.Fatalf("X probe auth headers are not the audited cookie-only flow: %#v", request.Header)
			}
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"screen_name":"private-name"}`)), Request: request}, nil
		}),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	result, err := manager.CheckLogin(t.Context(), "x", "main")
	if err != nil || result.Status != "valid" || strings.Contains(result.Message, "private-name") {
		t.Fatalf("X login check = %#v, err=%v", result, err)
	}

	manager.loginHTTP = &http.Client{Transport: cookieRoundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("fixture network timeout")
	})}
	result, err = manager.CheckLogin(t.Context(), "x", "main")
	if err != nil || result.Status != "unknown" || strings.Contains(result.Message, "timeout") {
		t.Fatalf("X network failure = %#v, err=%v", result, err)
	}
}

// A session imported before the twitter.com to x.com rename stores its
// auth_token and ct0 for .twitter.com. The existing x.com/home probe must
// still send those cookies, but only inside this authorized login probe.
func TestXLoginCheckSendsLegacyTwitterCookiesToXHomeProbe(t *testing.T) {
	const future, past = "4102444800", "1000000000"
	row := func(domain, expires, name, value string) string {
		return domain + "\tTRUE\t/\tTRUE\t" + expires + "\t" + name + "\t" + value + "\n"
	}
	tests := []struct {
		name         string
		raw          string
		wantStatus   string
		wantCookies  map[string]string
		wantAbsent   []string
		wantRequests int
	}{
		{
			name: "legacy twitter.com domain",
			raw: "# Netscape HTTP Cookie File\n" +
				row(".twitter.com", future, "auth_token", "legacy-auth") +
				row(".twitter.com", future, "ct0", "legacy-csrf") +
				row(".twitter.com", future, "guest_id", "legacy-guest"),
			wantStatus:   "valid",
			wantCookies:  map[string]string{"auth_token": "legacy-auth", "ct0": "legacy-csrf"},
			wantAbsent:   []string{"guest_id"},
			wantRequests: 1,
		},
		{
			name: "current x.com domain",
			raw: "# Netscape HTTP Cookie File\n" +
				row(".x.com", future, "auth_token", "current-auth") +
				row(".x.com", future, "ct0", "current-csrf"),
			wantStatus:   "valid",
			wantCookies:  map[string]string{"auth_token": "current-auth", "ct0": "current-csrf"},
			wantRequests: 1,
		},
		{
			name: "legacy and current domains mixed",
			raw: "# Netscape HTTP Cookie File\n" +
				row(".twitter.com", future, "auth_token", "legacy-auth") +
				row(".x.com", future, "ct0", "current-csrf"),
			wantStatus:   "valid",
			wantCookies:  map[string]string{"auth_token": "legacy-auth", "ct0": "current-csrf"},
			wantRequests: 1,
		},
		{
			name: "expired legacy twitter.com domain",
			raw: "# Netscape HTTP Cookie File\n" +
				row(".twitter.com", past, "auth_token", "legacy-auth") +
				row(".twitter.com", past, "ct0", "legacy-csrf"),
			wantStatus:   "invalid",
			wantRequests: 0,
		},
		{
			name:         "incomplete legacy twitter.com domain",
			raw:          "# Netscape HTTP Cookie File\n" + row(".twitter.com", future, "auth_token", "legacy-auth"),
			wantStatus:   "missing_fields",
			wantRequests: 0,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			manager, err := NewCookieManager(CookieManagerConfig{GeneralCookies: root + "/general.txt", HealthStatePath: root + "/health.json"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := manager.Upload("x", "main", []byte(test.raw)); err != nil {
				t.Fatal(err)
			}
			requests := 0
			manager.loginHTTP = &http.Client{
				Transport: cookieRoundTripFunc(func(request *http.Request) (*http.Response, error) {
					requests++
					if request.URL.Scheme != "https" || request.URL.Host != "x.com" || request.URL.Path != "/home" {
						t.Fatalf("unexpected X login probe URL: %s", request.URL)
					}
					if request.Header.Get("Authorization") != "" {
						t.Fatalf("X probe must stay cookie-only: %#v", request.Header)
					}
					for name, want := range test.wantCookies {
						cookie, err := request.Cookie(name)
						if err != nil || cookie.Value != want {
							t.Fatalf("%s missing from X probe: cookie=%v err=%v", name, cookie, err)
						}
					}
					for _, name := range test.wantAbsent {
						if cookie, err := request.Cookie(name); err == nil || cookie != nil {
							t.Fatalf("%s from a non-auth legacy cookie crossed the probe boundary: %v", name, cookie)
						}
					}
					if csrf := request.Header.Get("X-Csrf-Token"); csrf != test.wantCookies["ct0"] {
						t.Fatalf("X-Csrf-Token = %q, want %q", csrf, test.wantCookies["ct0"])
					}
					return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"screen_name":"private-name"}`)), Request: request}, nil
				}),
				CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			}
			result, err := manager.CheckLogin(t.Context(), "x", "main")
			if err != nil || result.Status != test.wantStatus {
				t.Fatalf("X login check = %#v, err=%v, want status %q", result, err, test.wantStatus)
			}
			if requests != test.wantRequests {
				t.Fatalf("X login probe requests = %d, want %d", requests, test.wantRequests)
			}
		})
	}
}

// Cookies outside the accepted x.com/twitter.com domains must never reach the
// probe, even if such a file bypasses the upload validation.
func TestXLoginCheckDoesNotSendUnrelatedDomainCookies(t *testing.T) {
	root := t.TempDir()
	manager, err := NewCookieManager(CookieManagerConfig{GeneralCookies: root + "/general.txt", HealthStatePath: root + "/health.json"})
	if err != nil {
		t.Fatal(err)
	}
	raw := "# Netscape HTTP Cookie File\n" +
		".x.com\tTRUE\t/\tTRUE\t4102444800\tauth_token\tcurrent-auth\n" +
		".x.com\tTRUE\t/\tTRUE\t4102444800\tct0\tcurrent-csrf\n" +
		".example.com\tTRUE\t/\tTRUE\t4102444800\tauth_token\tforeign-auth\n" +
		".example.com\tTRUE\t/\tTRUE\t4102444800\tct0\tforeign-csrf\n"
	if _, err := manager.Upload("x", "main", []byte(raw)); err == nil {
		t.Fatal("upload accepted a cookie file with an unrelated domain")
	}
	path, err := manager.cookiePathForEntry(manager.targets["x"], CookieEntry{TargetID: "x", SlotID: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	requests := 0
	manager.loginHTTP = &http.Client{
		Transport: cookieRoundTripFunc(func(request *http.Request) (*http.Response, error) {
			requests++
			t.Fatalf("invalid cookie file must not reach the network")
			return nil, nil
		}),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	result, err := manager.CheckLogin(t.Context(), "x", "main")
	if err != nil || result.Status != "invalid_format" {
		t.Fatalf("X login check = %#v, err=%v, want invalid_format", result, err)
	}
	if requests != 0 {
		t.Fatalf("X login probe requests = %d, want 0", requests)
	}

	// Even if validation were bypassed, the private probe jar must not forward
	// cookies belonging to an unrelated domain.
	manager.loginHTTP = &http.Client{
		Transport: cookieRoundTripFunc(func(request *http.Request) (*http.Response, error) {
			if request.URL.Host != "x.com" || request.URL.Path != "/home" {
				t.Fatalf("unexpected X login probe URL: %s", request.URL)
			}
			for _, cookie := range request.Cookies() {
				if strings.Contains(cookie.Value, "foreign") {
					t.Fatalf("unrelated-domain cookie crossed the probe boundary: %v", cookie)
				}
			}
			if cookie, err := request.Cookie("auth_token"); err != nil || cookie.Value != "current-auth" {
				t.Fatalf("x.com auth_token missing from probe: cookie=%v err=%v", cookie, err)
			}
			if csrf := request.Header.Get("X-Csrf-Token"); csrf != "current-csrf" {
				t.Fatal("X-Csrf-Token did not match the trusted x.com cookie")
			}
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"screen_name":"private-name"}`)), Request: request}, nil
		}),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	if status, _ := manager.checkHTTPCookieLogin(t.Context(), "x", []byte(raw)); status != "valid" {
		t.Fatalf("X probe with unrelated-domain rows = %q, want valid", status)
	}
}

func TestYouTubeLoginCheckDoesNotAcceptAPlaylistDocumentOnCommandFailure(t *testing.T) {
	root := t.TempDir()
	runner := &fakeCookieCommandRunner{exitCode: 1, stdout: `{"_type":"playlist","id":"LL","entries":[]}`}
	manager, err := NewCookieManager(CookieManagerConfig{YouTubeCookies: root + "/youtube.txt", HealthStatePath: root + "/health.json", YTDLPPath: "yt-dlp", Runner: runner})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Upload("youtube", "", []byte(testYouTubeNetscapeCookie)); err != nil {
		t.Fatal(err)
	}
	result, err := manager.CheckLogin(t.Context(), "youtube", "")
	if err != nil || result.Status != "unknown" {
		t.Fatalf("failed yt-dlp request was treated as a valid login: %#v err=%v", result, err)
	}
}
