package ops

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func registryTestDashboard(t *testing.T) (*Dashboard, *http.ServeMux, *SourceRegistry, *http.Cookie, *http.Cookie) {
	t.Helper()
	d, _, _, _, mux := newAdminDashboard(t)
	d.SetLoginCredentials("", hex.EncodeToString(func() []byte { s := sha256.Sum256([]byte("pw")); return s[:] }()))
	session, err := d.issueSession()
	if err != nil {
		t.Fatal(err)
	}
	page := httptest.NewRequest(http.MethodGet, "https://ops.example.test/", nil)
	page.Host = "ops.example.test"
	page.AddCookie(&http.Cookie{Name: sessionCookieName, Value: session})
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, page)
	var csrf *http.Cookie
	for _, c := range res.Result().Cookies() {
		if c.Name == csrfCookieName {
			csrf = c
		}
	}
	if csrf == nil {
		t.Fatal("missing csrf cookie")
	}
	return d, mux, NewSourceRegistry(RegistryOptions{IDGenerator: func() string { return "src-1" }}), &http.Cookie{Name: sessionCookieName, Value: session}, csrf
}

func TestSourceRegistryAPIArchivesAndAuth(t *testing.T) {
	d, mux, reg, session, csrf := registryTestDashboard(t)
	src, err := reg.Create(Source{Platform: "x", AccountID: "alice", TargetURL: "https://x.example/alice", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	d.SetSourceRegistry(reg)
	unauth := httptest.NewRequest(http.MethodGet, "https://ops.example.test/api/sources/registry", nil)
	unauth.Host = "ops.example.test"
	got := httptest.NewRecorder()
	mux.ServeHTTP(got, unauth)
	if got.Code != http.StatusUnauthorized {
		t.Fatalf("unauth status=%d", got.Code)
	}
	req := httptest.NewRequest(http.MethodGet, "https://ops.example.test/api/sources/registry", nil)
	req.Host = "ops.example.test"
	req.AddCookie(session)
	got = httptest.NewRecorder()
	mux.ServeHTTP(got, req)
	if got.Code != http.StatusOK {
		t.Fatalf("list status=%d", got.Code)
	}
	del := adminRequest(http.MethodDelete, "/api/sources/registry/"+src.ID, nil, csrf)
	del.AddCookie(session)
	got = httptest.NewRecorder()
	mux.ServeHTTP(got, del)
	if got.Code != http.StatusOK {
		t.Fatalf("delete status=%d body=%s", got.Code, got.Body.String())
	}
	var archived Source
	if err := json.Unmarshal(got.Body.Bytes(), &archived); err != nil {
		t.Fatal(err)
	}
	if archived.State != SourceStateArchived || archived.Enabled {
		t.Fatalf("archive=%+v", archived)
	}
	get := httptest.NewRequest(http.MethodGet, "https://ops.example.test/api/sources/registry/"+src.ID, nil)
	get.Host = "ops.example.test"
	get.AddCookie(session)
	got = httptest.NewRecorder()
	mux.ServeHTTP(got, get)
	if got.Code != http.StatusOK {
		t.Fatalf("get archived status=%d", got.Code)
	}
	list := httptest.NewRequest(http.MethodGet, "https://ops.example.test/api/sources/registry", nil)
	list.Host = "ops.example.test"
	list.AddCookie(session)
	got = httptest.NewRecorder()
	mux.ServeHTTP(got, list)
	if bytes.Contains(got.Body.Bytes(), []byte(src.ID)) {
		t.Fatal("archived source leaked from list")
	}
}

func TestSourceRegistryAPIRejectsUnknownAndStaleAndSetsPending(t *testing.T) {
	d, mux, reg, session, csrf := registryTestDashboard(t)
	d.SetSourceRegistry(reg)
	create := adminRequest(http.MethodPost, "/api/sources/registry", []byte(`{"platform":"x","account_id":"bob","target_url":"https://x.example/bob","enabled":true,"token":"secret"}`), csrf)
	create.AddCookie(session)
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, create)
	if res.Code != http.StatusBadRequest {
		t.Fatalf("unknown field status=%d", res.Code)
	}
	create = adminRequest(http.MethodPost, "/api/sources/registry", []byte(`{"platform":"x","account_id":"bob","target_url":"https://x.example/bob","enabled":true}`), csrf)
	create.AddCookie(session)
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, create)
	if res.Code != http.StatusCreated {
		t.Fatalf("create status=%d", res.Code)
	}
	var src Source
	_ = json.Unmarshal(res.Body.Bytes(), &src)
	if src.State != SourceStatePendingApply {
		t.Fatalf("state=%s", src.State)
	}
	putBody := []byte(`{"platform":"x","account_id":"bobby","target_url":"https://x.example/bobby","enabled":true,"revision":1}`)
	put := adminRequest(http.MethodPut, "/api/sources/registry/"+src.ID, putBody, csrf)
	put.AddCookie(session)
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, put)
	if res.Code != http.StatusOK {
		t.Fatalf("put status=%d body=%s", res.Code, res.Body.String())
	}
	put = adminRequest(http.MethodPut, "/api/sources/registry/"+src.ID, putBody, csrf)
	put.AddCookie(session)
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, put)
	if res.Code != http.StatusConflict {
		t.Fatalf("stale status=%d", res.Code)
	}
}

func TestSourceRegistryAPIPreservesRuntimeStateForDisplayOnlyEdit(t *testing.T) {
	d, mux, reg, session, csrf := registryTestDashboard(t)
	d.SetSourceRegistry(reg)
	src, err := reg.Create(Source{Platform: "x", AccountID: "display", TargetURL: "https://x.example/display", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.SetState(src.ID, SourceStateApplied); err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"platform":"x","account_id":"display","display_name":"renamed","target_url":"https://x.example/display","enabled":true,"revision":2}`)
	req := adminRequest(http.MethodPut, "/api/sources/registry/"+src.ID, body, csrf)
	req.AddCookie(session)
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("put status=%d body=%s", res.Code, res.Body.String())
	}
	var got Source
	if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.State != SourceStateApplied {
		t.Fatalf("display edit reset state: %+v", got)
	}
}

func TestPeopleRegistryBindingValidation(t *testing.T) {
	d, mux, reg, session, csrf := registryTestDashboard(t)
	reg = NewSourceRegistry(RegistryOptions{IDGenerator: func() string { return "src-1" }})
	src, _ := reg.Create(Source{Platform: "x", AccountID: "alice", TargetURL: "https://x.example/alice", Enabled: true})
	d.SetSourceRegistry(reg)
	path := filepath.Join(t.TempDir(), "targets.yaml")
	if err := os.WriteFile(path, []byte("people: []\ntargets: []\n"), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := NewSourcesTargetsStore(path)
	if err != nil {
		t.Fatal(err)
	}
	d.SetSourcesTargetsStore(store)
	body := []byte(`{"id":"p1","display_name":"Alice","enabled":true,"bindings":[{"id":"b1","source_id":"` + src.ID + `","enabled":true}]}`)
	req := adminRequest(http.MethodPost, "/api/people", body, csrf)
	req.AddCookie(session)
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, req)
	if res.Code != http.StatusCreated {
		t.Fatalf("people status=%d body=%s", res.Code, res.Body.String())
	}
	duplicate := adminRequest(http.MethodPost, "/api/people", []byte(`{"id":"p2","display_name":"Other","enabled":true,"bindings":[{"id":"b2","source_id":"`+src.ID+`","enabled":true}]}`), csrf)
	duplicate.AddCookie(session)
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, duplicate)
	if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), "already bound") {
		t.Fatalf("duplicate source binding status=%d body=%s", res.Code, res.Body.String())
	}
	bad := adminRequest(http.MethodPost, "/api/people", []byte(`{"id":"p2","display_name":"X","enabled":true,"bindings":[{"id":"b2","enabled":true}]}`), csrf)
	bad.AddCookie(session)
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, bad)
	if res.Code != http.StatusBadRequest {
		t.Fatalf("missing source status=%d", res.Code)
	}
}

func TestSourceRegistryApplyRejectsDisabledAndArchived(t *testing.T) {
	d, mux, reg, session, csrf := registryTestDashboard(t)
	planner, err := NewSourceApplyPlanner(filepath.Join(t.TempDir(), "plans.json"))
	if err != nil {
		t.Fatal(err)
	}
	d.SetSourceRegistry(reg)
	d.SetSourceApplyPlanner(planner)
	src, err := reg.Create(Source{Platform: "x", AccountID: "apply", TargetURL: "https://x.example/apply", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.SetEnabled(src.ID, false); err != nil {
		t.Fatal(err)
	}
	req := adminRequest(http.MethodPost, "/api/sources/registry/"+src.ID+"/apply", []byte(`{"revision":2}`), csrf)
	req.AddCookie(session)
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, req)
	if res.Code != http.StatusConflict {
		t.Fatalf("disabled status=%d body=%s", res.Code, res.Body.String())
	}
	if _, err := reg.SetEnabled(src.ID, true); err != nil {
		t.Fatal(err)
	}
	src, _ = reg.Get(src.ID)
	if err := reg.Delete(src.ID); err != nil {
		t.Fatal(err)
	}
	req = adminRequest(http.MethodPost, "/api/sources/registry/"+src.ID+"/apply", []byte(fmt.Sprintf(`{"revision":%d}`, src.Revision+1)), csrf)
	req.AddCookie(session)
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, req)
	if res.Code != http.StatusConflict {
		t.Fatalf("archived status=%d body=%s", res.Code, res.Body.String())
	}
	if len(planner.List()) != 0 {
		t.Fatal("disabled/archived apply persisted a plan")
	}
}
