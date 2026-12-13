package ops

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type stubSourceIdentityResolver struct {
	resolution SourceIdentityResolution
	err        error
	platform   AccountPlatform
	input      string
	calls      int
}

func (s *stubSourceIdentityResolver) Resolve(_ context.Context, platform AccountPlatform, input string) (SourceIdentityResolution, error) {
	s.calls++
	s.platform = platform
	s.input = input
	return s.resolution, s.err
}

func TestSourceIdentityResolveAPIRequiresPOSTAndAdminWrite(t *testing.T) {
	dashboard, _, _, _, mux := newAdminDashboard(t)
	dashboard.SetSourceIdentityResolver(&stubSourceIdentityResolver{})

	res := httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/api/source-identities/resolve", nil))
	if res.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET status = %d", res.Code)
	}

	res = httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/source-identities/resolve", strings.NewReader(`{"platform":"youtube","input":"@channel"}`))
	request.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(res, request)
	if res.Code != http.StatusForbidden {
		t.Fatalf("unauthenticated POST status = %d, body=%s", res.Code, res.Body.String())
	}
}

func TestSourceIdentityResolveAPIReturnsResolutionWithoutWritingPeople(t *testing.T) {
	dashboard, _, _, _, mux := newAdminDashboard(t)
	peopleStore, err := NewSourcesTargetsStore(filepath.Join(t.TempDir(), "idol-monitor.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	// SourcesTargetsStore expects an existing YAML document.
	writeSourcesTargetsFixture(t, peopleStore.path)
	dashboard.SetSourcesTargetsStore(peopleStore)
	resolver := &stubSourceIdentityResolver{resolution: SourceIdentityResolution{
		Platform:      PlatformYouTube,
		PlatformLabel: "YouTube",
		AccountID:     "UC1234567890123456789012",
		Handle:        "@ArtistExample-13",
		DisplayName:   "すずきひとみ",
		CanonicalURL:  "https://www.youtube.com/@ArtistExample-13",
		Verified:      true,
		Provider:      "yt-dlp",
	}}
	dashboard.SetSourceIdentityResolver(resolver)
	cookie := csrfCookie(t, mux)

	before, err := peopleStore.People()
	if err != nil {
		t.Fatal(err)
	}
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPost, "/api/source-identities/resolve", []byte(`{"platform":"youtube","input":"@ArtistExample-13"}`), cookie))
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", res.Code, res.Body.String())
	}
	var got SourceIdentityResolution
	if err := json.NewDecoder(res.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got.AccountID != resolver.resolution.AccountID || resolver.calls != 1 || resolver.platform != PlatformYouTube || resolver.input != "@ArtistExample-13" {
		t.Fatalf("got=%#v resolver=%#v", got, resolver)
	}
	after, err := peopleStore.People()
	if err != nil {
		t.Fatal(err)
	}
	if len(before) != len(after) {
		t.Fatalf("resolve endpoint modified people: before=%#v after=%#v", before, after)
	}
}

func TestSourceIdentityResolveAPIUnavailableAndErrorMapping(t *testing.T) {
	dashboard, _, _, _, mux := newAdminDashboard(t)
	cookie := csrfCookie(t, mux)

	res := httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPost, "/api/source-identities/resolve", []byte(`{"platform":"youtube","input":"@channel"}`), cookie))
	if res.Code != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured status = %d, body=%s", res.Code, res.Body.String())
	}

	cases := []struct {
		kind SourceIdentityErrorKind
		want int
	}{
		{SourceIdentityInvalid, http.StatusBadRequest},
		{SourceIdentityNotFound, http.StatusNotFound},
		{SourceIdentityConflict, http.StatusConflict},
		{SourceIdentityBusy, http.StatusTooManyRequests},
		{SourceIdentityProvider, http.StatusBadGateway},
		{SourceIdentityUnavailable, http.StatusServiceUnavailable},
	}
	for _, test := range cases {
		resolver := &stubSourceIdentityResolver{err: &SourceIdentityError{Kind: test.kind, Message: "stable public message", Cause: errors.New(`secret C:\private\cookies.txt`)}}
		dashboard.SetSourceIdentityResolver(resolver)
		res = httptest.NewRecorder()
		mux.ServeHTTP(res, adminRequest(http.MethodPost, "/api/source-identities/resolve", []byte(`{"platform":"youtube","input":"@channel"}`), cookie))
		if res.Code != test.want {
			t.Fatalf("kind %s status = %d want %d", test.kind, res.Code, test.want)
		}
		body := res.Body.String()
		if !strings.Contains(body, "stable public message") || strings.Contains(body, "secret") || strings.Contains(body, "cookies") || strings.Contains(body, "private") {
			t.Fatalf("kind %s unsafe body: %s", test.kind, body)
		}
	}
}

func TestSourceIdentityResolveAPIRejectsUnknownFields(t *testing.T) {
	dashboard, _, _, _, mux := newAdminDashboard(t)
	dashboard.SetSourceIdentityResolver(&stubSourceIdentityResolver{})
	cookie := csrfCookie(t, mux)
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPost, "/api/source-identities/resolve", []byte(`{"platform":"youtube","input":"@channel","credential":"leak"}`), cookie))
	if res.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body=%s", res.Code, res.Body.String())
	}
}

func writeSourcesTargetsFixture(t *testing.T, path string) {
	t.Helper()
	data := []byte(`{"people":[],"targets":[]}`)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}
