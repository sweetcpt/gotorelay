package ops

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const testInstagramNetscapeCookie = "# Netscape HTTP Cookie File\n.instagram.com\tTRUE\t/\tTRUE\t4102444800\tsessionid\ttest-secret-session\n"

func TestInstagramCookieStoreReplacesSlotAndPersistsWithoutMetadataLeak(t *testing.T) {
	dir := t.TempDir()
	store, err := NewInstagramCookieStore(dir)
	if err != nil {
		t.Fatal(err)
	}

	slot, err := store.Upload("ins1", []byte(testInstagramNetscapeCookie))
	if err != nil {
		t.Fatal(err)
	}
	if slot.ID != "ins1" || slot.FileName != "ins1.cookies" || slot.SizeBytes != int64(len(testInstagramNetscapeCookie)) || slot.UpdatedAt.IsZero() {
		t.Fatalf("uploaded slot = %#v", slot)
	}
	path := filepath.Join(dir, "ins1.cookies")
	data, err := os.ReadFile(path)
	if err != nil || string(data) != testInstagramNetscapeCookie {
		t.Fatalf("stored cookie = %q, err=%v", data, err)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("cookie mode = %v, err=%v", info.Mode(), err)
		}
	}

	reloaded, err := NewInstagramCookieStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	slots, err := reloaded.List()
	if err != nil || len(slots) != 1 || slots[0].ID != "ins1" {
		t.Fatalf("reloaded slots = %#v, err=%v", slots, err)
	}
	metadata, _ := json.Marshal(slots)
	if strings.Contains(string(metadata), "test-secret-session") {
		t.Fatalf("cookie secret leaked into metadata: %s", metadata)
	}
}

func TestInstagramCookieStoreRejectsCookieForAnotherSite(t *testing.T) {
	store, err := NewInstagramCookieStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Upload("ins1", []byte("# Netscape HTTP Cookie File\n.example.com\tTRUE\t/\tFALSE\t4102444800\tsid\tvalue\n")); err == nil || !strings.Contains(err.Error(), "Instagram") {
		t.Fatalf("expected Instagram domain validation error, got %v", err)
	}
}

func TestDashboardInstagramCookieAPIListsAndReplacesSelectedSlot(t *testing.T) {
	dashboard, _, _, _, mux := newAdminDashboard(t)
	store, err := NewInstagramCookieStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dashboard.SetInstagramCookieStore(store)
	csrf := csrfCookie(t, mux)

	get := httptest.NewRecorder()
	mux.ServeHTTP(get, adminRequest(http.MethodGet, "/api/instagram/cookies", nil, csrf))
	if get.Code != http.StatusOK || strings.TrimSpace(get.Body.String()) != "[]" {
		t.Fatalf("initial cookie slots = %d %s", get.Code, get.Body.String())
	}

	request := adminRequest(http.MethodPost, "/api/instagram/cookies/ins2", []byte(testInstagramNetscapeCookie), csrf)
	request.Header.Set("Content-Type", "text/plain")
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("cookie upload = %d, body=%s", response.Code, response.Body.String())
	}
	if data, err := os.ReadFile(filepath.Join(store.dir, "ins2.cookies")); err != nil || !bytes.Equal(data, []byte(testInstagramNetscapeCookie)) {
		t.Fatalf("uploaded slot data = %q, err=%v", data, err)
	}
}
