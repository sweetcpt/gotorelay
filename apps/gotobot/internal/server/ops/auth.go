package ops

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	sessionCookieName = "ops_session"
	sessionLifetime   = 7 * 24 * time.Hour
	loginMaxFailures  = 8
	loginFailWindow   = 10 * time.Minute
	maxSessions       = 256
	maxLoginFailIPs   = 1024
)

// SetLoginCredentials enables the built-in session login. passwordHash is an
// Argon2id PHC string (preferred), a bcrypt hash, or the deprecated bare
// SHA-256 hex digest of the password; the password itself is never stored.
// username is compared verbatim, and an empty username disables the username
// check. With an empty hash the dashboard keeps its legacy behavior and relies
// on an external boundary (Nginx/localhost), which the tools/ demo servers use.
//
// A value in the deprecated format is accepted but reported once here, with no
// hash value in the message, so the operator can migrate. Nothing is written
// back to the configuration file: the runtime never rewrites the credential
// store, and a one-shot generator (HashPassword) is the supported migration
// path.
func (d *Dashboard) SetLoginCredentials(username, passwordHash string) {
	d.loginUser = strings.TrimSpace(username)
	d.loginHash = strings.TrimSpace(passwordHash)

	switch ClassifyPasswordHash(d.loginHash) {
	case PasswordHashNone:
	case PasswordHashLegacySHA256:
		log.Printf("[ops] ops_password_sha256 uses an unsalted SHA-256 digest; migrate to ops_password_hash with an argon2id value")
	case PasswordHashUnknown:
		log.Printf("[ops] configured ops password hash format is not recognised; login will always fail")
	default:
		if err := ValidatePasswordHash(d.loginHash); err != nil {
			log.Printf("[ops] configured ops password hash cannot be used: %v", err)
		}
	}
}

// SetTrustedProxies configures which peers may set X-Real-IP on behalf of a
// client. Entries are IP addresses or CIDR blocks. Loopback is always trusted
// so a local reverse proxy keeps working without configuration.
func (d *Dashboard) SetTrustedProxies(entries []string) error {
	parsed := make([]*net.IPNet, 0, len(entries))
	for _, entry := range entries {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if strings.Contains(entry, "/") {
			_, block, err := net.ParseCIDR(entry)
			if err != nil {
				return fmt.Errorf("ops_trusted_proxy_ips entry %q is not a valid CIDR block", entry)
			}
			parsed = append(parsed, block)
			continue
		}
		ip := net.ParseIP(entry)
		if ip == nil {
			return fmt.Errorf("ops_trusted_proxy_ips entry %q is not a valid IP address", entry)
		}
		bits := 8 * net.IPv6len
		if ip.To4() != nil {
			ip = ip.To4()
			bits = 8 * net.IPv4len
		}
		parsed = append(parsed, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
	}
	d.trustedProxies = parsed
	return nil
}

func (d *Dashboard) loginEnabled() bool { return d.loginHash != "" }

func (d *Dashboard) hasValidSession(r *http.Request) bool {
	cookie, err := r.Cookie(sessionCookieName)
	if err != nil || cookie.Value == "" {
		return false
	}
	d.sessionMu.Lock()
	defer d.sessionMu.Unlock()
	expiry, ok := d.sessions[cookie.Value]
	if !ok {
		return false
	}
	if time.Now().After(expiry) {
		delete(d.sessions, cookie.Value)
		return false
	}
	return true
}

// requireSession gates dashboard resources once login is enabled. Pages get a
// redirect to the login form; JSON APIs get a plain 401. The independent
// producer token for POST /api/events is handled by its own caller.
func (d *Dashboard) requireSession(w http.ResponseWriter, r *http.Request, api bool) bool {
	if !d.loginEnabled() || d.hasValidSession(r) {
		return true
	}
	if api {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
	} else {
		http.Redirect(w, r, "/login", http.StatusFound)
	}
	return false
}

func (d *Dashboard) loginHandler(w http.ResponseWriter, r *http.Request) {
	if !d.loginEnabled() {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	switch r.Method {
	case http.MethodGet:
		if d.hasValidSession(r) {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, loginPageHTML)
	case http.MethodPost:
		ip := d.clientIP(r)
		if d.tooManyLoginFailures(ip) {
			http.Error(w, "Too many attempts", http.StatusTooManyRequests)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4*1024)
		if err := r.ParseForm(); err != nil {
			http.Redirect(w, r, "/login?err=1", http.StatusSeeOther)
			return
		}
		passwordOK := VerifyPassword(d.loginHash, r.PostFormValue("password"))
		usernameOK := d.loginUser == "" ||
			subtle.ConstantTimeCompare([]byte(strings.TrimSpace(r.PostFormValue("username"))), []byte(d.loginUser)) == 1
		if !passwordOK || !usernameOK {
			d.recordLoginFailure(ip)
			http.Redirect(w, r, "/login?err=1", http.StatusSeeOther)
			return
		}
		d.clearLoginFailures(ip)
		token, err := d.issueSession()
		if err != nil {
			http.Error(w, "Unable to create session", http.StatusInternalServerError)
			return
		}
		http.SetCookie(w, &http.Cookie{
			Name:     sessionCookieName,
			Value:    token,
			Path:     "/",
			Expires:  time.Now().Add(sessionLifetime),
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
			Secure:   requestIsHTTPS(r),
		})
		http.Redirect(w, r, "/", http.StatusSeeOther)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func (d *Dashboard) logoutHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !sameOriginLogout(r) {
		http.Error(w, "Cross-origin logout rejected", http.StatusForbidden)
		return
	}
	if cookie, err := r.Cookie(sessionCookieName); err == nil && cookie.Value != "" {
		d.sessionMu.Lock()
		delete(d.sessions, cookie.Value)
		d.sessionMu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   requestIsHTTPS(r),
	})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func sameOriginLogout(r *http.Request) bool {
	if sfs := strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")); sfs != "" &&
		!strings.EqualFold(sfs, "same-origin") && !strings.EqualFold(sfs, "none") {
		return false
	}
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		parsed, err := url.Parse(origin)
		return err == nil && (parsed.Scheme == "https" || parsed.Scheme == "http") && sameHost(parsed.Host, r.Host)
	}
	if referer := strings.TrimSpace(r.Header.Get("Referer")); referer != "" {
		parsed, err := url.Parse(referer)
		return err == nil && (parsed.Scheme == "https" || parsed.Scheme == "http") && sameHost(parsed.Host, r.Host)
	}
	return true
}

func (d *Dashboard) issueSession() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(buf)
	now := time.Now()
	d.sessionMu.Lock()
	defer d.sessionMu.Unlock()
	for existing, expiry := range d.sessions {
		if !expiry.After(now) {
			delete(d.sessions, existing)
		}
	}
	evictOldestTimeMap(d.sessions, maxSessions)
	d.sessions[token] = now.Add(sessionLifetime)
	return token, nil
}

func (d *Dashboard) tooManyLoginFailures(ip string) bool {
	cutoff := time.Now().Add(-loginFailWindow)
	d.loginFailMu.Lock()
	defer d.loginFailMu.Unlock()
	entries, ok := d.loginFails[ip]
	if !ok {
		return false
	}
	recent := pruneFailureTimestamps(entries, cutoff)
	if len(recent) == 0 {
		delete(d.loginFails, ip)
		return false
	}
	d.loginFails[ip] = recent
	return len(recent) >= loginMaxFailures
}

func (d *Dashboard) recordLoginFailure(ip string) {
	now := time.Now()
	cutoff := now.Add(-loginFailWindow)
	d.loginFailMu.Lock()
	defer d.loginFailMu.Unlock()
	if _, exists := d.loginFails[ip]; !exists && len(d.loginFails) >= maxLoginFailIPs {
		for key, entries := range d.loginFails {
			kept := pruneFailureTimestamps(entries, cutoff)
			if len(kept) == 0 {
				delete(d.loginFails, key)
			} else {
				d.loginFails[key] = kept
			}
		}
		evictOldestLoginFail(d.loginFails, maxLoginFailIPs)
	}
	recent := pruneFailureTimestamps(d.loginFails[ip], cutoff)
	recent = append(recent, now)
	if len(recent) > loginMaxFailures {
		recent = recent[len(recent)-loginMaxFailures:]
	}
	d.loginFails[ip] = recent
}

func pruneFailureTimestamps(entries []time.Time, cutoff time.Time) []time.Time {
	recent := entries[:0]
	for _, at := range entries {
		if at.After(cutoff) {
			recent = append(recent, at)
		}
	}
	return recent
}

// evictOldestTimeMap removes the earliest-expiring entries until len(m) < limit
// so inserting one new entry keeps the map bounded by limit.
func evictOldestTimeMap(m map[string]time.Time, limit int) {
	if limit <= 0 {
		return
	}
	for len(m) >= limit {
		var oldestKey string
		var oldestAt time.Time
		first := true
		for key, at := range m {
			if first || at.Before(oldestAt) {
				oldestKey = key
				oldestAt = at
				first = false
			}
		}
		if first {
			break
		}
		delete(m, oldestKey)
	}
}

// evictOldestLoginFail removes the IP bucket(s) with the oldest most-recent
// failure until len(m) < limit.
func evictOldestLoginFail(m map[string][]time.Time, limit int) {
	if limit <= 0 {
		return
	}
	for len(m) >= limit {
		var oldestKey string
		var oldestAt time.Time
		first := true
		for key, entries := range m {
			var latest time.Time
			if len(entries) > 0 {
				latest = entries[len(entries)-1]
			}
			if first || latest.Before(oldestAt) {
				oldestKey = key
				oldestAt = latest
				first = false
			}
		}
		if first {
			break
		}
		delete(m, oldestKey)
	}
}

func (d *Dashboard) clearLoginFailures(ip string) {
	d.loginFailMu.Lock()
	defer d.loginFailMu.Unlock()
	delete(d.loginFails, ip)
}

// clientIP returns the address used to key login rate limiting.
//
// X-Real-IP is only honoured when the request itself arrived from a trusted
// peer (loopback or a configured trusted proxy). Otherwise any remote client
// could send a different X-Real-IP on every attempt and get a fresh throttle
// bucket each time, which defeats the login rate limit entirely.
func (d *Dashboard) clientIP(r *http.Request) string {
	remote := remoteHost(r.RemoteAddr)
	if real := strings.TrimSpace(r.Header.Get("X-Real-IP")); real != "" && d.trustedProxy(remote) {
		return real
	}
	return remote
}

func remoteHost(addr string) string {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return strings.TrimSpace(addr)
	}
	return host
}

func (d *Dashboard) trustedProxy(host string) bool {
	ip := net.ParseIP(strings.TrimSpace(host))
	if ip == nil {
		// An unparsable RemoteAddr must not be treated as trusted.
		return false
	}
	if ip.IsLoopback() {
		return true
	}
	for _, block := range d.trustedProxies {
		if block.Contains(ip) {
			return true
		}
	}
	return false
}

const loginPageHTML = `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<link rel="icon" href="data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 32 32'%3E%3Crect width='32' height='32' rx='8' fill='%23C96442'/%3E%3Ctext x='16' y='22' font-size='17' font-weight='700' font-family='Georgia' fill='%23FBFAF6' text-anchor='middle'%3EG%3C/text%3E%3C/svg%3E">
<title>登录 · GotoRelay</title>
<style>
:root{font-family:Newsreader,Georgia,'Times New Roman','Songti SC','Noto Serif SC',serif}
*{box-sizing:border-box}
body{margin:0;min-height:100vh;display:grid;place-items:center;background:#F4F3EE;color:#191817;font-size:14px;line-height:1.55}
.card{width:min(400px,calc(100vw - 40px));padding:40px 36px 32px;border:1px solid #E2DDD1;border-radius:16px;background:#FBFAF6;box-shadow:0 1px 2px rgba(25,24,23,.05),0 12px 40px rgba(25,24,23,.08)}
.brand{display:flex;align-items:center;gap:12px;margin-bottom:28px}
.brand-mark{width:40px;height:40px;border-radius:11px;background:linear-gradient(135deg,#B55335,#C96442);color:#FBFAF6;display:grid;place-items:center;font-size:19px;font-weight:600;font-family:Fraunces,Georgia,serif;box-shadow:0 6px 20px rgba(201,100,66,.35)}
.brand-copy{display:grid;line-height:1.2}
.brand-copy strong{font-size:16px;letter-spacing:-.01em;font-family:Fraunces,Georgia,serif}
.brand-copy span{font-size:10.5px;color:#9A968D;text-transform:uppercase;letter-spacing:.13em;margin-top:3px}
h1{font-size:19px;font-weight:600;font-family:Fraunces,Georgia,serif;letter-spacing:-.01em;margin:0 0 6px}
.lead{color:#6B6862;font-size:12.5px;margin:0 0 26px}
label{display:block;color:#6B6862;font-size:11px;font-weight:650;margin-bottom:6px}
label.gap{margin-top:14px}
input[type=text],input[type=password]{width:100%;border:1px solid #E2DDD1;border-radius:10px;background:#FBFAF6;color:#191817;min-height:44px;padding:10px 13px;font-size:14px;transition:.15s ease}
input[type=password]{letter-spacing:.06em}
input[type=text]:hover,input[type=password]:hover{border-color:#BEBAAD}
input[type=text]:focus,input[type=password]:focus{outline:none;border-color:#C96442;box-shadow:0 0 0 3px rgba(201,100,66,.15)}
button{width:100%;margin-top:18px;border:1px solid #C96442;background:linear-gradient(180deg,#D46A46,#B55335);color:#FBFAF6;border-radius:10px;min-height:44px;font-weight:600;font-size:13.5px;cursor:pointer;transition:.15s ease;letter-spacing:.02em;font-family:Fraunces,Georgia,serif}
button:hover{filter:brightness(1.08);box-shadow:0 8px 24px rgba(201,100,66,.3);transform:translateY(-1px)}
button:active{transform:translateY(0)}
.err{margin:0 0 16px;padding:10px 13px;border-radius:10px;border:1px solid rgba(180,68,47,.35);background:rgba(180,68,47,.1);color:#B4442F;font-size:12.5px}
.foot{margin-top:24px;padding-top:18px;border-top:1px solid #EBE7DD;color:#9A968D;font-size:11px;text-align:center}
</style>
</head>
<body>
<main class="card">
  <div class="brand">
    <span class="brand-mark">G</span>
    <span class="brand-copy"><strong>GotoRelay</strong><span>Control plane</span></span>
  </div>
  <h1>登录</h1>
  <p class="lead">媒体收件、转运、记录与监控的统一工作台。</p>
  <p class="err" id="err" hidden></p>
  <form method="post" action="/login">
    <label for="username">账号</label>
    <input id="username" name="username" type="text" autocomplete="username" autofocus required>
    <label for="password" class="gap">密码</label>
    <input id="password" name="password" type="password" autocomplete="current-password" required>
    <button type="submit">进入控制台</button>
  </form>
  <div class="foot">会话有效期 7 天 · 凭据不在页面间传递</div>
</main>
<script>
(function () {
  var params = new URLSearchParams(window.location.search);
  var box = document.getElementById('err');
  if (!box || !params.get('err')) return;
  box.textContent = params.get('err') === 'rate' ? '尝试次数过多，请 10 分钟后再试。' : '密码不正确，请重试。';
  box.hidden = false;
}());
</script>
</body>
</html>`
