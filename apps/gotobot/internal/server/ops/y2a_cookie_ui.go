package ops

import (
	"gotobot/internal/media"

	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"gotobot/internal/security/cookiepool"
	"gotobot/internal/media/processrun"
)

const y2aQRDuration = 160 * time.Second
const y2aMaxCookieBytes = 1024 * 1024
const y2aMaxQRBytes = 512 * 1024

var y2aAccountPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,95}$`)

// Y2ACookieUI is the control plane for the separate, opt-in Y2A uploader.
// No secret content is returned in API responses. There is no extra web server.
type Y2ACookieUI struct {
	PythonPath string
	BridgePath string
	Root       string
	mu         sync.Mutex
	sessions   map[string]*y2aQRSession
}

type y2aQRSession struct {
	owner    string
	platform string
	account  string
	expires  time.Time
	status   string
	image    string
	cancel   context.CancelFunc
}

type y2aAccountView struct {
	Platform    string `json:"platform"`
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
	Present     bool   `json:"present"`
	FormatOK    bool   `json:"format_ok"`
}

type y2aQRView struct {
	ID            string `json:"id"`
	Platform      string `json:"platform"`
	Account       string `json:"account"`
	Status        string `json:"status"`
	QRImageBase64 string `json:"qr_image_base64,omitempty"`
}

func NewY2ACookieUI(python, bridge, root string) *Y2ACookieUI {
	return &Y2ACookieUI{
		PythonPath: python, BridgePath: bridge, Root: root,
		sessions: make(map[string]*y2aQRSession),
	}
}

func (d *Dashboard) SetY2ACookieUI(ui *Y2ACookieUI) { d.y2a = ui }

func (d *Dashboard) requireY2AAdmin(w http.ResponseWriter, r *http.Request) bool {
	// Unlike legacy read-only dashboard routes, QR secrets and Cookie imports
	// MUST have an actual authenticated session; reverse-proxy-only mode is
	// not sufficient for this new secret-management feature.
	if d.y2a == nil || d.accounts == nil {
		http.Error(w, "Y2A management is not configured", http.StatusServiceUnavailable)
		return false
	}
	if !d.loginEnabled() {
		http.Error(w, "Configure administrator login to enable Y2A credentials", http.StatusServiceUnavailable)
		return false
	}
	if !d.hasValidSession(r) {
		http.Error(w, "Administrator login is required", http.StatusUnauthorized)
		return false
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	return true
}

func (d *Dashboard) y2aAccount(platform, id string) (Account, bool) {
	if platform != string(PlatformBilibili) && platform != string(PlatformAcfun) {
		return Account{}, false
	}
	if !y2aAccountPattern.MatchString(id) {
		return Account{}, false
	}
	for _, account := range d.accounts.Accounts() {
		if account.ID == id && string(account.Platform) == platform &&
			(account.Purpose == AccountPurposeUpload || account.Purpose == AccountPurposeBoth) {
			return account, true
		}
	}
	return Account{}, false
}

func (ui *Y2ACookieUI) cookiePath(platform, id string) (string, error) {
	if !y2aAccountPattern.MatchString(id) || (platform != "bilibili" && platform != "acfun") {
		return "", errors.New("invalid platform or account")
	}
	root, err := filepath.Abs(ui.Root)
	if err != nil || root == "" {
		return "", errors.New("invalid cookie root")
	}
	if info, err := os.Lstat(root); err == nil && (!info.IsDir() || info.Mode()&os.ModeSymlink != 0) {
		return "", errors.New("unsafe cookie root")
	} else if err != nil && !os.IsNotExist(err) {
		return "", errors.New("cookie root unavailable")
	}
	parent := filepath.Join(root, platform)
	if info, err := os.Lstat(parent); err == nil && (!info.IsDir() || info.Mode()&os.ModeSymlink != 0) {
		return "", errors.New("unsafe cookie platform directory")
	} else if err != nil && !os.IsNotExist(err) {
		return "", errors.New("cookie platform directory unavailable")
	}
	path := filepath.Join(parent, id+".json")
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return "", errors.New("unsafe credential file")
	} else if err != nil && !os.IsNotExist(err) {
		return "", errors.New("credential path unavailable")
	}
	return path, nil
}

func y2aCookieFormat(raw []byte, platform string) bool {
	return validateY2ACookieJSON(raw, platform) == nil
}

func validateY2ACookieJSON(raw []byte, platform string) error {
	if platform != "bilibili" && platform != "acfun" {
		return errors.New("unsupported Y2A cookie platform")
	}
	var payload any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return errors.New("cookie file must be valid JSON or Netscape cookies.txt")
	}
	names := make(map[string]bool)
	var items []any
	switch p := payload.(type) {
	case []any:
		items = p
	case map[string]any:
		if v, ok := p["cookies"].([]any); ok {
			items = v
		} else if platform == "bilibili" {
			for name, v := range p {
				if str, ok := v.(string); ok && str != "" {
					names[name] = true
				}
			}
		} else {
			return errors.New("AcFun cookie JSON must contain a cookies list")
		}
	default:
		return errors.New("cookie JSON must be a list or object")
	}
	if items != nil {
		if len(items) == 0 || len(items) > 500 {
			return errors.New("cookie JSON contains no cookies or too many entries")
		}
		for _, rawItem := range items {
			item, ok := rawItem.(map[string]any)
			if !ok {
				return errors.New("cookie JSON contains an invalid entry")
			}
			name, okName := item["name"].(string)
			value, okValue := item["value"].(string)
			if !okName || !okValue || name == "" || value == "" {
				return errors.New("cookie JSON entry is missing a name or value")
			}
			domain, hasDomain := item["domain"]
			if platform == "acfun" && !hasDomain {
				return errors.New("AcFun cookie entry is missing its domain")
			}
			if hasDomain {
				domainValue, ok := domain.(string)
				if !ok || (platform == "acfun" && !cookieDomainAllowed(domainValue, []string{"acfun.cn"})) || (platform == "bilibili" && !cookieDomainAllowed(domainValue, []string{"bilibili.com"})) {
					return errors.New("cookie JSON contains a domain outside the selected site")
				}
			}
			names[name] = true
		}
	}
	if platform == "bilibili" {
		missing := make([]string, 0, 3)
		if !names["SESSDATA"] && !names["sessdata"] {
			missing = append(missing, "SESSDATA")
		}
		if !names["bili_jct"] && !names["biliJct"] {
			missing = append(missing, "bili_jct")
		}
		if !names["DedeUserID"] && !names["dedeuserid"] {
			missing = append(missing, "DedeUserID")
		}
		if len(missing) > 0 {
			return fmt.Errorf("Bilibili cookie is missing required fields: %s", strings.Join(missing, ", "))
		}
		return nil
	}
	if len(names) == 0 {
		return errors.New("AcFun cookie has no usable entries")
	}
	return nil
}

func cookieDomainAllowed(raw string, allowedDomains []string) bool {
	domain := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(raw), "."))
	if domain == "" {
		return false
	}
	for _, allowed := range allowedDomains {
		if domain == allowed || strings.HasSuffix(domain, "."+allowed) {
			return true
		}
	}
	return false
}

func prepareY2ACookie(platform string, raw []byte) ([]byte, error) {
	if len(raw) == 0 || len(raw) > y2aMaxCookieBytes {
		return nil, errors.New("cookie file is empty or exceeds 1 MB")
	}
	if looksLikeNetscapeCookieFile(raw) {
		cookies, err := cookiepool.ParseNetscapeCookieFile(raw)
		if err != nil {
			return nil, fmt.Errorf("Netscape cookies.txt format error: %w", err)
		}
		allowed := []string{"bilibili.com"}
		if platform == "acfun" {
			allowed = []string{"acfun.cn"}
		}
		if err := cookiepool.ValidateNetscapeCookieForDomains(raw, allowed); err != nil {
			return nil, err
		}
		items := make([]map[string]any, 0, len(cookies))
		for _, cookie := range cookies {
			items = append(items, map[string]any{
				"name": cookie.Name, "value": cookie.Value, "domain": cookie.Domain,
				"path": cookie.Path, "secure": cookie.Secure, "httpOnly": cookie.HTTPOnly,
				"expirationDate": cookie.Expires,
			})
		}
		converted, err := json.Marshal(items)
		if err != nil {
			return nil, errors.New("could not convert Netscape cookie file")
		}
		if err := validateY2ACookieJSON(converted, platform); err != nil {
			return nil, err
		}
		return converted, nil
	}
	if err := validateY2ACookieJSON(raw, platform); err != nil {
		return nil, err
	}
	return raw, nil
}

func looksLikeNetscapeCookieFile(raw []byte) bool {
	trimmed := strings.TrimSpace(string(raw))
	if strings.HasPrefix(strings.ToLower(trimmed), "# netscape http cookie file") {
		return true
	}
	for _, line := range strings.Split(trimmed, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		return len(strings.Split(line, "\t")) == 7
	}
	return false
}

func (ui *Y2ACookieUI) localCookieStatus(platform, id string) (bool, bool) {
	path, err := ui.cookiePath(platform, id)
	if err != nil {
		return false, false
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > y2aMaxCookieBytes {
		return false, false
	}
	raw, err := media.ReadBoundedFile(path, media.MaxMetadataFileBytes)
	return true, err == nil && y2aCookieFormat(raw, platform)
}

func (ui *Y2ACookieUI) importCookie(platform, id string, raw []byte) error {
	prepared, err := prepareY2ACookie(platform, raw)
	if err != nil {
		return err
	}
	path, err := ui.cookiePath(platform, id)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return errors.New("cookie folder unavailable")
	}
	path, err = ui.cookiePath(platform, id) // revalidate after mkdir
	if err != nil {
		return err
	}
	backupPath := ""
	if existing, readErr := media.ReadBoundedFile(path, media.MaxMetadataFileBytes); readErr == nil {
		backupPath, err = backupY2ACookie(path, existing)
		if err != nil {
			return errors.New("could not create recoverable backup; existing cookie preserved")
		}
	} else if !os.IsNotExist(readErr) {
		return errors.New("existing cookie could not be checked; import cancelled")
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".y2a-cookie-*.tmp")
	if err != nil {
		return errors.New("cannot prepare cookie file")
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if err := file.Chmod(0600); err != nil {
		return err
	}
	if _, err := file.Write(prepared); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if _, err := ui.cookiePath(platform, id); err != nil {
		return err
	}
	if err := replaceCookieFile(file.Name(), path); err != nil {
		if backupPath != "" {
			if restoreErr := restoreY2ACookie(backupPath, path); restoreErr != nil {
				return errors.New("cookie replacement failed; original could not be restored, but the backup was preserved")
			}
		}
		return errors.New("cookie replacement failed; original preserved")
	}
	return nil
}

func backupY2ACookie(path string, original []byte) (string, error) {
	prefix := filepath.Base(path) + ".bak." + time.Now().UTC().Format("20060102_150405") + "_cookie_import"
	for suffix := 0; suffix < 100; suffix++ {
		name := prefix
		if suffix > 0 {
			name += fmt.Sprintf("_%02d", suffix)
		}
		backup := filepath.Join(filepath.Dir(path), name)
		file, err := os.OpenFile(backup, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if os.IsExist(err) {
			continue
		}
		if err != nil {
			return "", err
		}
		if _, err := file.Write(original); err == nil {
			err = file.Sync()
		}
		if closeErr := file.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			_ = os.Remove(backup)
			return "", err
		}
		return backup, nil
	}
	return "", errors.New("could not allocate a unique backup name")
}

func restoreY2ACookie(backupPath, targetPath string) error {
	original, err := media.ReadBoundedFile(backupPath, media.MaxMetadataFileBytes)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(targetPath), ".y2a-cookie-restore-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(original); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return replaceCookieFile(tmpPath, targetPath)
}

func (ui *Y2ACookieUI) deleteCookie(platform, id string) (bool, error) {
	path, err := ui.cookiePath(platform, id)
	if err != nil {
		return false, err
	}
	if err := os.Remove(path); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, errors.New("credential could not be deleted")
	}
	return true, nil
}
func (ui *Y2ACookieUI) checkRemote(parent context.Context, platform, id string) (string, error) {
	present, valid := ui.localCookieStatus(platform, id)
	if !present || !valid {
		return "invalid", nil
	}
	ctx, cancel := context.WithTimeout(parent, 25*time.Second)
	defer cancel()
	result, err := processrun.RunWithOptions(ctx, processrun.Options{
		MaxStdoutBytes: 1024, MaxStderrBytes: 256,
	}, ui.PythonPath, ui.BridgePath, "check", "--platform", platform,
		"--account", id, "--cookie-root", ui.Root)
	if err != nil {
		return "", errors.New("remote credential check unavailable")
	}
	lines := strings.Split(strings.TrimSpace(result.Stdout), "\n")
	if len(lines) == 0 {
		return "", errors.New("remote credential check unavailable")
	}
	var body struct {
		Status string `json:"status"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(lines[len(lines)-1])), &body) != nil {
		return "", errors.New("remote credential check unavailable")
	}
	if body.Status != "valid" && body.Status != "invalid" {
		return "", errors.New("remote credential check unavailable")
	}
	return body.Status, nil
}

func y2aNewToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func (ui *Y2ACookieUI) expiredSessionsLocked() {
	now := time.Now()
	for id, session := range ui.sessions {
		if now.After(session.expires) {
			session.cancel()
			delete(ui.sessions, id)
		}
	}
}

func (ui *Y2ACookieUI) startLogin(owner, platform, account string) (string, error) {
	token, err := y2aNewToken()
	if err != nil {
		return "", err
	}
	ui.mu.Lock()
	ui.expiredSessionsLocked()
	activeCount := 0
	for _, active := range ui.sessions {
		if active.status != "starting" && active.status != "waiting" {
			continue
		}
		activeCount++
		if active.platform == platform && active.account == account {
			ui.mu.Unlock()
			return "", errors.New("login already active for account")
		}
	}
	// Protect a 2 GB VPS from concurrent QR pollers and abandoned requests.
	if activeCount >= 3 {
		ui.mu.Unlock()
		return "", errors.New("too many login sessions")
	}
	ctx, cancel := context.WithTimeout(context.Background(), y2aQRDuration)
	session := &y2aQRSession{
		owner: owner, platform: platform, account: account,
		status: "starting", expires: time.Now().Add(y2aQRDuration + 20*time.Second),
		cancel: cancel,
	}
	ui.sessions[token] = session
	ui.mu.Unlock()
	go ui.runLogin(ctx, token, session)
	return token, nil
}

func (ui *Y2ACookieUI) runLogin(ctx context.Context, token string, session *y2aQRSession) {
	defer session.cancel()
	directory, err := os.MkdirTemp("", "tgbot-y2a-qr-")
	if err != nil {
		ui.finishLogin(token, session, false)
		return
	}
	defer os.RemoveAll(directory)
	_ = os.Chmod(directory, 0700)
	qrPath := filepath.Join(directory, "login.png")
	// Only parse small, allowlisted event messages. Uploaded secrets and SDK
	// errors must never be logged or reflected in the admin HTTP response.
	var buffer bytes.Buffer
	var parseMu sync.Mutex
	response, runErr := processrun.RunWithOptions(ctx, processrun.Options{
		MaxStdoutBytes: 2048, MaxStderrBytes: 512,
		OnOutput: func(chunk []byte) {
			parseMu.Lock()
			defer parseMu.Unlock()
			if buffer.Len()+len(chunk) > 16384 {
				buffer.Reset()
				return
			}
			buffer.Write(chunk)
			for {
				at := bytes.IndexByte(buffer.Bytes(), '\n')
				if at < 0 {
					break
				}
				line := buffer.Next(at + 1)
				var event struct {
					Event string `json:"event"`
				}
				if json.Unmarshal(bytes.TrimSpace(line), &event) != nil {
					continue
				}
				if event.Event != "qr_ready" {
					continue
				}
				info, err := os.Stat(qrPath)
				if err != nil || info.Size() <= 0 || info.Size() > y2aMaxQRBytes {
					continue
				}
				raw, err := media.ReadBoundedFile(qrPath, media.MaxMetadataFileBytes)
				if err != nil {
					continue
				}
				ui.mu.Lock()
				if current, exists := ui.sessions[token]; exists && current == session && current.status == "starting" {
					current.image = base64.StdEncoding.EncodeToString(raw)
					current.status = "waiting"
				}
				ui.mu.Unlock()
			}
		},
	}, ui.PythonPath, ui.BridgePath, "login", "--platform", session.platform,
		"--account", session.account, "--cookie-root", ui.Root,
		"--qr-file", qrPath, "--timeout", "120")
	_ = response
	ui.finishLogin(token, session, runErr == nil)
}

func (ui *Y2ACookieUI) finishLogin(token string, session *y2aQRSession, completed bool) {
	ui.mu.Lock()
	defer ui.mu.Unlock()
	if current := ui.sessions[token]; current == session && current.status != "canceled" {
		current.image = ""
		if completed {
			present, ok := ui.localCookieStatus(session.platform, session.account)
			if present && ok {
				current.status = "done"
			} else {
				current.status = "failed"
			}
		} else {
			current.status = "failed"
		}
	}
}

func (ui *Y2ACookieUI) loginView(token, owner string) (y2aQRView, bool) {
	ui.mu.Lock()
	defer ui.mu.Unlock()
	ui.expiredSessionsLocked()
	session, exists := ui.sessions[token]
	if !exists || session.owner != owner {
		return y2aQRView{}, false
	}
	return y2aQRView{
		ID: token, Platform: session.platform, Account: session.account,
		Status: session.status, QRImageBase64: session.image,
	}, true
}

func (ui *Y2ACookieUI) cancelLogin(token, owner string) bool {
	ui.mu.Lock()
	defer ui.mu.Unlock()
	session, exists := ui.sessions[token]
	if !exists || session.owner != owner {
		return false
	}
	session.cancel()
	session.status = "canceled"
	session.image = ""
	return true
}

func (d *Dashboard) y2aAPI(w http.ResponseWriter, r *http.Request, path string) {
	if !d.requireY2AAdmin(w, r) {
		return
	}
	ui := d.y2a
	ownerCookie, err := r.Cookie(sessionCookieName)
	if err != nil {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	owner := ownerCookie.Value

	switch {
	case path == "accounts" && r.Method == http.MethodGet:
		entries := []y2aAccountView{}
		for _, account := range d.accounts.Accounts() {
			platform := string(account.Platform)
			if _, ok := d.y2aAccount(platform, account.ID); !ok {
				continue
			}
			present, valid := ui.localCookieStatus(platform, account.ID)
			entries = append(entries, y2aAccountView{
				ID: account.ID, Platform: platform, DisplayName: account.DisplayName,
				Present: present, FormatOK: valid,
			})
		}
		writeJSON(w, entries, http.StatusOK)
	case strings.HasPrefix(path, "accounts/") && strings.HasSuffix(path, "/import") && r.Method == http.MethodPost:
		if !d.requireAdminWrite(w, r) {
			return
		}
		parts := strings.Split(strings.TrimSuffix(strings.TrimPrefix(path, "accounts/"), "/import"), "/")
		if len(parts) != 2 {
			http.NotFound(w, r)
			return
		}
		if _, ok := d.y2aAccount(parts[0], parts[1]); !ok {
			http.NotFound(w, r)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, y2aMaxCookieBytes)
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "Cookie file could not be read", http.StatusBadRequest)
			return
		}
		if err := ui.importCookie(parts[0], parts[1], raw); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, map[string]bool{"saved": true}, http.StatusOK)
	case strings.HasPrefix(path, "accounts/") && strings.HasSuffix(path, "/delete") && r.Method == http.MethodDelete:
		if !d.requireAdminWrite(w, r) {
			return
		}
		parts := strings.Split(strings.TrimSuffix(strings.TrimPrefix(path, "accounts/"), "/delete"), "/")
		if len(parts) != 2 {
			http.NotFound(w, r)
			return
		}
		if _, ok := d.y2aAccount(parts[0], parts[1]); !ok {
			http.NotFound(w, r)
			return
		}
		deleted, err := ui.deleteCookie(parts[0], parts[1])
		if err != nil {
			http.Error(w, "Credential could not be deleted", http.StatusInternalServerError)
			return
		}
		writeJSON(w, map[string]bool{"deleted": deleted}, http.StatusOK)
	case strings.HasPrefix(path, "accounts/") && strings.HasSuffix(path, "/check") && r.Method == http.MethodPost:
		if !d.requireAdminWrite(w, r) {
			return
		}
		parts := strings.Split(strings.TrimSuffix(strings.TrimPrefix(path, "accounts/"), "/check"), "/")
		if len(parts) != 2 {
			http.NotFound(w, r)
			return
		}
		if _, ok := d.y2aAccount(parts[0], parts[1]); !ok {
			http.NotFound(w, r)
			return
		}
		status, err := ui.checkRemote(r.Context(), parts[0], parts[1])
		if err != nil {
			http.Error(w, "Credential check unavailable", http.StatusBadGateway)
			return
		}
		writeJSON(w, map[string]string{"status": status}, http.StatusOK)
	case path == "login" && r.Method == http.MethodPost:
		if !d.requireAdminWrite(w, r) {
			return
		}
		var request struct {
			Platform string `json:"platform"`
			Account  string `json:"account"`
		}
		if decodeJSON(w, r, &request) != nil {
			http.Error(w, "Invalid login request", http.StatusBadRequest)
			return
		}
		if _, ok := d.y2aAccount(request.Platform, request.Account); !ok {
			http.Error(w, "Account not configured", http.StatusBadRequest)
			return
		}
		token, err := ui.startLogin(owner, request.Platform, request.Account)
		if err != nil {
			http.Error(w, "Y2A login unavailable", http.StatusServiceUnavailable)
			return
		}
		writeJSON(w, map[string]string{"id": token, "status": "starting"}, http.StatusAccepted)
	case strings.HasPrefix(path, "login/"):
		rest := strings.TrimPrefix(path, "login/")
		if strings.HasSuffix(rest, "/cancel") && r.Method == http.MethodPost {
			if !d.requireAdminWrite(w, r) {
				return
			}
			token := strings.TrimSuffix(rest, "/cancel")
			if !ui.cancelLogin(token, owner) {
				http.NotFound(w, r)
				return
			}
			writeJSON(w, map[string]string{"status": "canceled"}, http.StatusOK)
			return
		}
		if r.Method != http.MethodGet || strings.Contains(rest, "/") {
			http.NotFound(w, r)
			return
		}
		view, exists := ui.loginView(rest, owner)
		if !exists {
			http.NotFound(w, r)
			return
		}
		writeJSON(w, view, http.StatusOK)
	default:
		http.NotFound(w, r)
	}
}
