package ops

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

type countingOpenListRefresher struct{ calls int }

func (c *countingOpenListRefresher) RefreshOpenListTargets() { c.calls++ }

func TestDashboardOpenListTargetLifecycle(t *testing.T) {
	dashboard, _, _, _, mux := newAdminDashboard(t)
	accounts, err := NewAccountStore(filepath.Join(t.TempDir(), "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	dashboard.SetAccountStore(accounts)
	refresher := &countingOpenListRefresher{}
	dashboard.SetOpenListTargetRefresher(refresher)
	cookie := csrfCookie(t, mux)

	res := httptest.NewRecorder()
	body := []byte(`{"id":"ol-main","display_name":"主存储","base_url":"https://cloud.example.test/","mount_path":"/tgdrive","account_id":"ol-cred","verify_mode":"auto","max_concurrency":3,"enabled":true}`)
	mux.ServeHTTP(res, adminRequest(http.MethodPost, "/api/accounts/openlist-targets", body, cookie))
	if res.Code != http.StatusCreated {
		t.Fatalf("create status=%d body=%s", res.Code, res.Body.String())
	}
	if strings.Contains(strings.ToLower(res.Body.String()), "token") {
		t.Fatal("OpenList target API must never return credential material")
	}
	if refresher.calls != 1 {
		t.Fatalf("refresh calls after create = %d", refresher.calls)
	}

	res = httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodGet, "/api/accounts/openlist-targets", nil, cookie))
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "ol-main") {
		t.Fatalf("list status=%d body=%s", res.Code, res.Body.String())
	}
	var targets []OpenListTarget
	if err := json.Unmarshal(res.Body.Bytes(), &targets); err != nil || len(targets) != 1 {
		t.Fatalf("invalid target list: %v %s", err, res.Body.String())
	}
	if targets[0].BaseURL != "https://cloud.example.test" || targets[0].MaxConcurrency != 3 {
		t.Fatalf("normalized target = %#v", targets[0])
	}

	res = httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPut, "/api/accounts/openlist-targets/ol-main/enabled", []byte(`{"enabled":false}`), cookie))
	if res.Code != http.StatusOK {
		t.Fatalf("disable status=%d body=%s", res.Code, res.Body.String())
	}
	if refresher.calls != 2 {
		t.Fatalf("disable did not refresh running uploader: calls=%d", refresher.calls)
	}
	if len(accounts.OpenListTargets()) != 1 || accounts.OpenListTargets()[0].Enabled {
		t.Fatal("target was not persisted as disabled")
	}

	res = httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodDelete, "/api/accounts/openlist-targets/ol-main", nil, cookie))
	if res.Code != http.StatusNoContent || refresher.calls != 3 {
		t.Fatalf("delete status=%d refresh=%d body=%s", res.Code, refresher.calls, res.Body.String())
	}
	if len(accounts.OpenListTargets()) != 0 {
		t.Fatal("target was not deleted")
	}
}
