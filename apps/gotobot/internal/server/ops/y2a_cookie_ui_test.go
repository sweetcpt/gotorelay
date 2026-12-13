package ops

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func setupY2AUI(t *testing.T) (*Dashboard, *http.ServeMux, string) {
	t.Helper()
	d, _, _, _, mux := newAdminDashboard(t)
	accounts, err := NewAccountStore(filepath.Join(t.TempDir(), "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := accounts.UpsertAccount(Account{
		ID: "bili-main", Platform: PlatformBilibili, DisplayName: "Bili main",
		Purpose: AccountPurposeUpload, Status: AccountReady, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	d.SetAccountStore(accounts)
	root := filepath.Join(t.TempDir(), "y2a-secrets")
	d.SetY2ACookieUI(NewY2ACookieUI("unused", "unused", root))
	return d, mux, root
}

func y2aTestAdmin(t *testing.T, d *Dashboard) (*http.Cookie, *http.Cookie) {
	t.Helper()
	digest := sha256.Sum256([]byte("test-password"))
	d.SetLoginCredentials("admin", hex.EncodeToString(digest[:]))
	d.sessionMu.Lock()
	d.sessions["test-session"] = time.Now().Add(time.Hour)
	d.sessions["other-session"] = time.Now().Add(time.Hour)
	d.sessionMu.Unlock()
	admin := &http.Cookie{Name: sessionCookieName, Value: "test-session"}
	req := httptest.NewRequest(http.MethodGet, "https://ops.example.test/", nil)
	rec := httptest.NewRecorder()
	token, err := d.issueCSRF(rec, req)
	if err != nil {
		t.Fatal(err)
	}
	return admin, &http.Cookie{Name: csrfCookieName, Value: token}
}

func y2aRequest(method, uri, content string, session, csrf *http.Cookie, useCSRF bool) *http.Request {
	req := httptest.NewRequest(method, "https://ops.example.test"+uri, strings.NewReader(content))
	req.Host = "ops.example.test"
	if session != nil {
		req.AddCookie(session)
	}
	if csrf != nil {
		req.AddCookie(csrf)
	}
	if useCSRF {
		req.Header.Set("Origin", "https://ops.example.test")
		if csrf != nil {
			req.Header.Set("X-CSRF-Token", csrf.Value)
		}
	}
	req.Header.Set("Content-Type", "application/json")
	return req
}

func TestY2ACookieUIRequiresAuthenticatedSessionAndCSRF(t *testing.T) {
	d, mux, root := setupY2AUI(t)
	r := httptest.NewRecorder()
	mux.ServeHTTP(r, y2aRequest("GET", "/api/y2a/accounts", "", nil, nil, false))
	if r.Code != http.StatusServiceUnavailable {
		t.Fatalf("no configured login got %d", r.Code)
	}
	admin, csrf := y2aTestAdmin(t, d)
	r = httptest.NewRecorder()
	mux.ServeHTTP(r, y2aRequest("GET", "/api/y2a/accounts", "", nil, nil, false))
	if r.Code != http.StatusUnauthorized {
		t.Fatalf("without session got %d", r.Code)
	}
	r = httptest.NewRecorder()
	mux.ServeHTTP(r, y2aRequest("GET", "/api/y2a/accounts", "", admin, csrf, false))
	if r.Code != http.StatusOK || !strings.Contains(r.Body.String(), "bili-main") ||
		!strings.Contains(r.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("authenticated listing failed: %d %s", r.Code, r.Body.String())
	}
	valid := `[{"name":"SESSDATA","value":"FAKE-SECRET"},{"name":"bili_jct","value":"fake"},{"name":"DedeUserID","value":"1"}]`
	endpoint := "/api/y2a/accounts/bilibili/bili-main/import"
	r = httptest.NewRecorder()
	mux.ServeHTTP(r, y2aRequest("POST", endpoint, valid, admin, csrf, false))
	if r.Code != http.StatusForbidden {
		t.Fatalf("import without CSRF: %d", r.Code)
	}
	r = httptest.NewRecorder()
	req := y2aRequest("POST", endpoint, valid, admin, csrf, true)
	req.Header.Set("Origin", "https://evil.example")
	mux.ServeHTTP(r, req)
	if r.Code != http.StatusForbidden {
		t.Fatalf("cross-origin import: %d", r.Code)
	}
	r = httptest.NewRecorder()
	mux.ServeHTTP(r, y2aRequest("POST", "/api/y2a/accounts/acfun/bili-main/import", valid, admin, csrf, true))
	if r.Code != http.StatusNotFound {
		t.Fatalf("wrong platform import: %d", r.Code)
	}
	r = httptest.NewRecorder()
	mux.ServeHTTP(r, y2aRequest("POST", endpoint, valid, admin, csrf, true))
	if r.Code != http.StatusOK || strings.Contains(r.Body.String(), "FAKE-SECRET") {
		t.Fatalf("import not safe: %d %s", r.Code, r.Body.String())
	}
	raw, err := os.ReadFile(filepath.Join(root, "bilibili", "bili-main.json"))
	if err != nil || !strings.Contains(string(raw), "FAKE-SECRET") {
		t.Fatal("credential not persisted")
	}
	r = httptest.NewRecorder()
	mux.ServeHTTP(r, y2aRequest("GET", "/api/y2a/accounts", "", admin, csrf, false))
	if r.Code != http.StatusOK || strings.Contains(r.Body.String(), "FAKE-SECRET") ||
		!strings.Contains(r.Body.String(), `"format_ok":true`) {
		t.Fatalf("credential exposed or status invalid: %d %s", r.Code, r.Body.String())
	}
	// A malformed import must not destroy existing credentials.
	r = httptest.NewRecorder()
	mux.ServeHTTP(r, y2aRequest("POST", endpoint, `{"SESSDATA":"bad"}`, admin, csrf, true))
	if r.Code != http.StatusBadRequest {
		t.Fatalf("malformed import: %d", r.Code)
	}
	after, _ := os.ReadFile(filepath.Join(root, "bilibili", "bili-main.json"))
	if string(raw) != string(after) {
		t.Fatal("malformed import replaced valid cookies")
	}
	txt := "# Netscape HTTP Cookie File\n.bilibili.com\tTRUE\t/\tTRUE\t4102444800\tSESSDATA\ttxt-session-secret\n.bilibili.com\tTRUE\t/\tTRUE\t4102444800\tbili_jct\ttxt-csrf-secret\n.member.bilibili.com\tTRUE\t/\tTRUE\t4102444800\tDedeUserID\t12345\n"
	r = httptest.NewRecorder()
	req = y2aRequest("POST", endpoint, txt, admin, csrf, true)
	req.Header.Set("Content-Type", "text/plain")
	mux.ServeHTTP(r, req)
	if r.Code != http.StatusOK || strings.Contains(r.Body.String(), "txt-session-secret") {
		t.Fatalf("Netscape import failed or returned credentials: %d %s", r.Code, r.Body.String())
	}
	converted, err := os.ReadFile(filepath.Join(root, "bilibili", "bili-main.json"))
	if err != nil || !y2aCookieFormat(converted, "bilibili") || !strings.Contains(string(converted), "member.bilibili.com") {
		t.Fatalf("Netscape cookie was not converted to compatible Y2A JSON: err=%v", err)
	}
	backups, err := filepath.Glob(filepath.Join(root, "bilibili", "bili-main.json.bak.*_cookie_import*"))
	if err != nil || len(backups) != 1 {
		t.Fatalf("Y2A backup files=%v err=%v", backups, err)
	}
	backup, err := os.ReadFile(backups[0])
	if err != nil || string(backup) != string(raw) {
		t.Fatalf("Y2A update backup did not preserve selected account: err=%v", err)
	}
	r = httptest.NewRecorder()
	mux.ServeHTTP(r, y2aRequest("POST", "/api/y2a/login", `{"platform":"acfun","account":"bili-main"}`, admin, csrf, true))
	if r.Code != http.StatusBadRequest {
		t.Fatalf("unexpected foreign-account QR access: %d", r.Code)
	}
}

func TestY2AQRSessionIsBoundToAdministratorAndUsesTemporaryQR(t *testing.T) {
	d, mux, root := setupY2AUI(t)
	admin, csrf := y2aTestAdmin(t, d)
	pythonName := "python3"
	if runtime.GOOS == "windows" {
		pythonName = "python"
	}
	python, err := exec.LookPath(pythonName)
	if err != nil {
		t.Skip("Python not present")
	}
	script := filepath.Join(t.TempDir(), "fake_qr.py")
	// No real credentials or external network. The fake script exercises
	// the exact QR-ready and login-completed process-output protocol.
	fake := `import sys,os,json,time
args=sys.argv
def option(name):return args[args.index(name)+1]
qr=option('--qr-file')
os.makedirs(os.path.dirname(qr),exist_ok=True)
with open(qr,'wb') as f:f.write(b'\x89PNG\r\n\x1a\n'+b'fake-test-only')
print(json.dumps({'event':'qr_ready','qr_file':qr}),flush=True)
time.sleep(1.0)
path=os.path.join(option('--cookie-root'),option('--platform'),option('--account')+'.json')
os.makedirs(os.path.dirname(path),exist_ok=True)
with open(path,'w') as f:json.dump([{'name':'SESSDATA','value':'fake'},{'name':'bili_jct','value':'fake'},{'name':'DedeUserID','value':'1'}],f)
print(json.dumps({'event':'login_complete'}),flush=True)
`
	if err := os.WriteFile(script, []byte(fake), 0600); err != nil {
		t.Fatal(err)
	}
	d.y2a.PythonPath = python
	d.y2a.BridgePath = script
	r := httptest.NewRecorder()
	mux.ServeHTTP(r, y2aRequest("POST", "/api/y2a/login", `{"platform":"bilibili","account":"bili-main"}`, admin, csrf, true))
	if r.Code != http.StatusAccepted {
		t.Fatalf("start: %d %s", r.Code, r.Body.String())
	}
	var started struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(r.Body.Bytes(), &started); err != nil || started.ID == "" {
		t.Fatal("missing random session token")
	}
	r = httptest.NewRecorder()
	other := &http.Cookie{Name: sessionCookieName, Value: "other-session"}
	mux.ServeHTTP(r, y2aRequest("GET", "/api/y2a/login/"+started.ID, "", other, csrf, false))
	if r.Code != http.StatusNotFound {
		t.Fatalf("other session read QR: %d", r.Code)
	}
	sawQR := false
	completed := false
	for i := 0; i < 70; i++ {
		time.Sleep(60 * time.Millisecond)
		r = httptest.NewRecorder()
		mux.ServeHTTP(r, y2aRequest("GET", "/api/y2a/login/"+started.ID, "", admin, csrf, false))
		if r.Code != http.StatusOK {
			t.Fatalf("poll: %d", r.Code)
		}
		var state y2aQRView
		if json.Unmarshal(r.Body.Bytes(), &state) != nil {
			t.Fatal("invalid QR state")
		}
		if state.QRImageBase64 != "" {
			raw, err := base64.StdEncoding.DecodeString(state.QRImageBase64)
			if err != nil || !strings.HasPrefix(string(raw), "\x89PNG") {
				t.Fatal("invalid QR response")
			}
			sawQR = true
		}
		if state.Status == "done" {
			completed = true
			break
		}
		if state.Status == "failed" {
			t.Fatal("fake QR session failed")
		}
	}
	if !sawQR || !completed {
		t.Fatalf("QR process never completed, qr=%v done=%v", sawQR, completed)
	}
	if present, ok := d.y2a.localCookieStatus("bilibili", "bili-main"); !present || !ok {
		t.Fatalf("expected fake cookie import in %s", root)
	}
}

func TestY2ARejectsPathTraversalAndForeignCookieFormats(t *testing.T) {
	ui := NewY2ACookieUI("python", "bridge", t.TempDir())
	for _, id := range []string{"../escape", "x/y", "..", "a\\b"} {
		if _, err := ui.cookiePath("bilibili", id); err == nil {
			t.Errorf("unsafe account %q accepted", id)
		}
	}
	if y2aCookieFormat([]byte(`[{"name":"SESSDATA","value":"foo"}]`), "bilibili") {
		t.Fatal("missing Bilibili fields accepted")
	}
	if y2aCookieFormat([]byte(`[{"name":"foo","value":"bar","domain":"evil.test"}]`), "acfun") {
		t.Fatal("foreign-domain AcFun credentials accepted")
	}
}

func TestY2ANetscapeImportConvertsOnlySiteCookiesAndRequiresBilibiliAuthFields(t *testing.T) {
	valid := []byte("# Netscape HTTP Cookie File\n.bilibili.com\tTRUE\t/\tTRUE\t4102444800\tSESSDATA\tsecret-session\n.bilibili.com\tTRUE\t/\tTRUE\t4102444800\tbili_jct\tsecret-csrf\n.member.bilibili.com\tTRUE\t/\tTRUE\t4102444800\tDedeUserID\t12345\n")
	converted, err := prepareY2ACookie("bilibili", valid)
	if err != nil {
		t.Fatal(err)
	}
	if !y2aCookieFormat(converted, "bilibili") {
		t.Fatalf("converted Bilibili cookie is not accepted by Y2A format validator: %s", converted)
	}
	var items []map[string]any
	if err := json.Unmarshal(converted, &items); err != nil || len(items) != 3 || items[0]["domain"] != ".bilibili.com" {
		t.Fatalf("converted cookie items=%#v err=%v", items, err)
	}
	missing := []byte("# Netscape HTTP Cookie File\n.bilibili.com\tTRUE\t/\tTRUE\t4102444800\tSESSDATA\tsecret-session\n.bilibili.com\tTRUE\t/\tTRUE\t4102444800\tbili_jct\tsecret-csrf\n")
	if _, err := prepareY2ACookie("bilibili", missing); err == nil || !strings.Contains(err.Error(), "DedeUserID") {
		t.Fatalf("missing authentication field error=%v", err)
	}
	mixed := append(append([]byte(nil), valid...), []byte(".evil.example\tTRUE\t/\tTRUE\t4102444800\tSID\tsecret\n")...)
	if _, err := prepareY2ACookie("bilibili", mixed); err == nil || !strings.Contains(err.Error(), "outside") {
		t.Fatalf("mixed-domain Netscape file accepted: %v", err)
	}
	jsonWithTabs := []byte("[\n\t{\"name\":\"sessdata\",\"value\":\"s\"},\n\t{\"name\":\"biliJct\",\"value\":\"c\"},\n\t{\"name\":\"dedeuserid\",\"value\":\"1\"}\n]")
	if looksLikeNetscapeCookieFile(jsonWithTabs) || !y2aCookieFormat(jsonWithTabs, "bilibili") {
		t.Fatal("valid tab-indented Y2A JSON or supported Bilibili field aliases were rejected")
	}
}

func TestY2ANetscapeAcFunImportKeepsDomainAndAccountBackup(t *testing.T) {
	root := t.TempDir()
	ui := NewY2ACookieUI("python", "bridge", root)
	first := []byte("# Netscape HTTP Cookie File\n.member.acfun.cn\tTRUE\t/\tTRUE\t4102444800\tsid\tfirst-secret\n")
	if err := ui.importCookie("acfun", "account-one", first); err != nil {
		t.Fatal(err)
	}
	firstPath := filepath.Join(root, "acfun", "account-one.json")
	firstRaw, err := os.ReadFile(firstPath)
	if err != nil || !y2aCookieFormat(firstRaw, "acfun") {
		t.Fatalf("converted AcFun cookie invalid: err=%v", err)
	}
	second := []byte("# Netscape HTTP Cookie File\nmember.acfun.cn\tFALSE\t/\tTRUE\t4102444800\tsid\tsecond-secret\n")
	if err := ui.importCookie("acfun", "account-one", second); err != nil {
		t.Fatal(err)
	}
	backups, err := filepath.Glob(firstPath + ".bak.*_cookie_import*")
	if err != nil || len(backups) != 1 {
		t.Fatalf("backup files=%v err=%v", backups, err)
	}
	backup, err := os.ReadFile(backups[0])
	if err != nil || string(backup) != string(firstRaw) {
		t.Fatalf("selected account backup did not preserve the previous credential: err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "acfun", "account-two.json")); !os.IsNotExist(err) {
		t.Fatalf("import touched a different account: stat error=%v", err)
	}
	if _, err := prepareY2ACookie("acfun", []byte("# Netscape HTTP Cookie File\n.evil.example\tTRUE\t/\tTRUE\t4102444800\tsid\tsecret\n")); err == nil {
		t.Fatal("foreign-domain cookie was accepted for AcFun")
	}
}

func TestY2ARemoteCheckAndCancelAreSessionProtected(t *testing.T) {
	d, mux, _ := setupY2AUI(t)
	admin, csrf := y2aTestAdmin(t, d)
	// No real network: the Python bridge here is a local fixture returning
	// one explicit status. It never reads real credentials.
	pythonName := "python3"
	if runtime.GOOS == "windows" {
		pythonName = "python"
	}
	python, err := exec.LookPath(pythonName)
	if err != nil {
		t.Skip("Python not available")
	}
	fixture := filepath.Join(t.TempDir(), "fake_check.py")
	if err := os.WriteFile(fixture, []byte("import json\nprint(json.dumps({'status':'valid'}))\n"), 0600); err != nil {
		t.Fatal(err)
	}
	d.y2a.PythonPath = python
	d.y2a.BridgePath = fixture
	body := `[{"name":"SESSDATA","value":"fake"},{"name":"bili_jct","value":"fake"},{"name":"DedeUserID","value":"1"}]`
	r := httptest.NewRecorder()
	mux.ServeHTTP(r, y2aRequest("POST", "/api/y2a/accounts/bilibili/bili-main/import", body, admin, csrf, true))
	if r.Code != http.StatusOK {
		t.Fatalf("fixture import: %d", r.Code)
	}
	path := "/api/y2a/accounts/bilibili/bili-main/check"
	r = httptest.NewRecorder()
	mux.ServeHTTP(r, y2aRequest("POST", path, "", admin, csrf, false))
	if r.Code != http.StatusForbidden {
		t.Fatalf("remote check omitted CSRF: %d", r.Code)
	}
	r = httptest.NewRecorder()
	mux.ServeHTTP(r, y2aRequest("POST", path, "", admin, csrf, true))
	if r.Code != http.StatusOK || !strings.Contains(r.Body.String(), `"valid"`) {
		t.Fatalf("remote check failed: %d %s", r.Code, r.Body.String())
	}
	// Directly seed a session to verify cancel ownership without spawning
	// a Python worker or calling any upstream service.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	token := "unit-test-session"
	d.y2a.sessions[token] = &y2aQRSession{
		owner: "test-session", platform: "bilibili", account: "bili-main", status: "waiting",
		image: "sensitive-QR", cancel: cancel, expires: time.Now().Add(time.Minute),
	}
	other := &http.Cookie{Name: sessionCookieName, Value: "other-session"}
	r = httptest.NewRecorder()
	mux.ServeHTTP(r, y2aRequest("POST", "/api/y2a/login/"+token+"/cancel", "", other, csrf, true))
	if r.Code != http.StatusNotFound {
		t.Fatalf("other admin canceled QR: %d", r.Code)
	}
	r = httptest.NewRecorder()
	mux.ServeHTTP(r, y2aRequest("POST", "/api/y2a/login/"+token+"/cancel", "", admin, csrf, true))
	if r.Code != http.StatusOK {
		t.Fatalf("owner could not cancel: %d", r.Code)
	}
	select {
	case <-ctx.Done():
	default:
		t.Fatal("QR login context was not canceled")
	}
	state, ok := d.y2a.loginView(token, "test-session")
	if !ok || state.Status != "canceled" || state.QRImageBase64 != "" {
		t.Fatalf("canceled QR still exposed: %#v", state)
	}
}

func TestY2ACookieDeleteRequiresCSRFAndDeletesOnlySelectedAccount(t *testing.T) {
	d, mux, root := setupY2AUI(t)
	admin, csrf := y2aTestAdmin(t, d)
	secret := `[{"name":"SESSDATA","value":"FAKE-SECRET"},{"name":"bili_jct","value":"fake"},{"name":"DedeUserID","value":"1"}]`
	cookiePath := filepath.Join(root, "bilibili", "bili-main.json")
	importReq := y2aRequest(http.MethodPost, "/api/y2a/accounts/bilibili/bili-main/import", secret, admin, csrf, true)
	importRec := httptest.NewRecorder()
	mux.ServeHTTP(importRec, importReq)
	if importRec.Code != http.StatusOK {
		t.Fatalf("fixture import failed: %d %s", importRec.Code, importRec.Body.String())
	}

	deletePath := "/api/y2a/accounts/bilibili/bili-main/delete"
	noCSRF := httptest.NewRecorder()
	mux.ServeHTTP(noCSRF, y2aRequest(http.MethodDelete, deletePath, "", admin, csrf, false))
	if noCSRF.Code != http.StatusForbidden {
		t.Fatalf("delete without CSRF got %d", noCSRF.Code)
	}
	if _, err := os.Stat(cookiePath); err != nil {
		t.Fatalf("unauthorized request removed cookie: %v", err)
	}

	deleted := httptest.NewRecorder()
	mux.ServeHTTP(deleted, y2aRequest(http.MethodDelete, deletePath, "", admin, csrf, true))
	if deleted.Code != http.StatusOK || strings.Contains(deleted.Body.String(), "FAKE-SECRET") {
		t.Fatalf("authorized deletion failed or exposed credential: %d %s", deleted.Code, deleted.Body.String())
	}
	if _, err := os.Stat(cookiePath); !os.IsNotExist(err) {
		t.Fatalf("cookie file still exists after deletion: %v", err)
	}
	listing := httptest.NewRecorder()
	mux.ServeHTTP(listing, y2aRequest(http.MethodGet, "/api/y2a/accounts", "", admin, csrf, false))
	if listing.Code != http.StatusOK || !strings.Contains(listing.Body.String(), `"present":false`) {
		t.Fatalf("listing did not reflect deletion: %d %s", listing.Code, listing.Body.String())
	}
}

func TestY2ACookieImportUsesPrivatePermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX file modes are unavailable on Windows")
	}
	root := filepath.Join(t.TempDir(), "private")
	ui := NewY2ACookieUI("unused", "unused", root)
	raw := []byte(`[{"name":"SESSDATA","value":"fake"},{"name":"bili_jct","value":"fake"},{"name":"DedeUserID","value":"1"}]`)
	if err := ui.importCookie("bilibili", "main", raw); err != nil {
		t.Fatalf("import fake cookie: %v", err)
	}
	for path, want := range map[string]os.FileMode{
		root:                            0700,
		filepath.Join(root, "bilibili"): 0700,
		filepath.Join(root, "bilibili", "main.json"): 0600,
	} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat %s: %v", path, err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("permissions for %s = %#o, want %#o", path, got, want)
		}
	}
}
