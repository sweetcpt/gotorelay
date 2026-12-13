package ops

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestDashboardP3AccountQRAndEffectivePreviewStayCredentialFree(t *testing.T) {
	dashboard, manager, _, _, mux := newAdminDashboard(t)
	p3, err := NewP3ConfigStore(filepath.Join(t.TempDir(), "p3-config.json"))
	if err != nil {
		t.Fatal(err)
	}
	dashboard.SetP3Config(p3)
	cookie := csrfCookie(t, mux)

	create := adminRequest(http.MethodPost, "/api/p3/accounts", []byte(`{"id":"bili-main","display_name":"主账号","enabled":true,"status":"unconfigured"}`), cookie)
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, create)
	if res.Code != http.StatusCreated || strings.Contains(res.Body.String(), "secret") {
		t.Fatalf("create account status=%d body=%s", res.Code, res.Body.String())
	}
	qr := adminRequest(http.MethodPost, "/api/p3/accounts/bili-main/qr", nil, cookie)
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, qr)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "SIMULATED_QR") {
		t.Fatalf("qr status=%d body=%s", res.Code, res.Body.String())
	}

	global := adminRequest(http.MethodPost, "/api/p3/config/global", []byte(`{"mode":"serial","title_template":"{room_name}","bilibili_accounts":["bili-main"]}`), cookie)
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, global)
	if res.Code != http.StatusOK {
		t.Fatalf("global status=%d body=%s", res.Code, res.Body.String())
	}

	get := httptest.NewRequest(http.MethodGet, "/api/p3?group=&room=room_demo_28", nil)
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, get)
	if res.Code != http.StatusOK {
		t.Fatalf("preview status=%d body=%s", res.Code, res.Body.String())
	}
	var payload map[string]any
	if err := json.NewDecoder(bytes.NewReader(res.Body.Bytes())).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	if payload["effective"] == nil || len(manager.Audit()) < 2 {
		t.Fatalf("preview=%#v audit=%#v", payload, manager.Audit())
	}
}
