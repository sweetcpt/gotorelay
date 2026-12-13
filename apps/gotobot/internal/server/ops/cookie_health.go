package ops

import (
	"gotobot/internal/media"

	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"gotobot/internal/security/cookiepool"
	"gotobot/internal/store/state"
)

const cookieHealthStateVersion = 1

type cookieHealthRecord struct {
	CredentialVersion string    `json:"credential_version"`
	Status            string    `json:"status"`
	Message           string    `json:"message"`
	CheckedAt         time.Time `json:"checked_at"`
}

type cookieHealthState struct {
	Version int                           `json:"version"`
	Results map[string]cookieHealthRecord `json:"results"`
}

type cookieHealthStore struct {
	mu      sync.Mutex
	path    string
	results map[string]cookieHealthRecord
}

func openCookieHealthStore(path string) (*cookieHealthStore, error) {
	store := &cookieHealthStore{path: strings.TrimSpace(path), results: map[string]cookieHealthRecord{}}
	if store.path == "" {
		return store, nil
	}
	raw, err := media.ReadBoundedFile(store.path, media.MaxMetadataFileBytes)
	if err != nil {
		if os.IsNotExist(err) {
			return store, nil
		}
		return nil, fmt.Errorf("cookie login state could not be read")
	}
	if len(raw) == 0 {
		return store, nil
	}
	var persisted cookieHealthState
	if err := json.Unmarshal(raw, &persisted); err != nil || persisted.Version != cookieHealthStateVersion || persisted.Results == nil {
		return nil, fmt.Errorf("cookie login state is invalid")
	}
	store.results = persisted.Results
	return store, nil
}

func (s *cookieHealthStore) get(entryID, fingerprint string) (cookieHealthRecord, bool) {
	if s == nil {
		return cookieHealthRecord{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	record, ok := s.results[entryID]
	return record, ok && record.CredentialVersion != "" && record.CredentialVersion == fingerprint
}

func (s *cookieHealthStore) save(entryID, fingerprint, status, message string, checkedAt time.Time) error {
	if s == nil {
		return fmt.Errorf("cookie login state is unavailable")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	previous, hadPrevious := s.results[entryID]
	s.results[entryID] = cookieHealthRecord{CredentialVersion: fingerprint, Status: status, Message: message, CheckedAt: checkedAt.UTC()}
	if err := s.flushLocked(); err != nil {
		if hadPrevious {
			s.results[entryID] = previous
		} else {
			delete(s.results, entryID)
		}
		return err
	}
	return nil
}

func (s *cookieHealthStore) invalidate(entryID string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.results[entryID]; !ok {
		return
	}
	delete(s.results, entryID)
	_ = s.flushLocked()
}

func (s *cookieHealthStore) flushLocked() error {
	if s.path == "" {
		return nil
	}
	raw, err := json.Marshal(cookieHealthState{Version: cookieHealthStateVersion, Results: s.results})
	if err != nil {
		return fmt.Errorf("cookie login state could not be encoded")
	}
	if err := state.AtomicWritePrivateFile(s.path, raw); err != nil {
		return fmt.Errorf("cookie login state could not be saved")
	}
	return nil
}

// CheckLogin performs one explicit, provider-specific probe. Its result is
// stored only with a digest of the exact cookie snapshot that was checked.
func (m *CookieManager) CheckLogin(ctx context.Context, targetID, slotID string) (CookieCheckResult, error) {
	if m == nil {
		return CookieCheckResult{}, fmt.Errorf("cookie manager is unavailable")
	}
	targetID = strings.TrimSpace(targetID)
	slotID = strings.TrimSpace(slotID)
	m.mu.Lock()
	target, ok := m.targets[targetID]
	if !ok {
		m.mu.Unlock()
		return CookieCheckResult{}, fmt.Errorf("cookie target %q not found", targetID)
	}
	path, err := m.cookiePathForEntry(target, CookieEntry{TargetID: targetID, SlotID: slotID})
	poolManaged := target.poolManaged
	m.mu.Unlock()
	if err != nil {
		return CookieCheckResult{}, err
	}
	if poolManaged {
		info, statErr := os.Lstat(path)
		if statErr != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return CookieCheckResult{}, fmt.Errorf("cookie file is not a safe regular file")
		}
	}
	raw, err := media.ReadBoundedFile(path, media.MaxMetadataFileBytes)
	if err != nil {
		if os.IsNotExist(err) {
			return CookieCheckResult{}, fmt.Errorf("cookie file is not configured")
		}
		return CookieCheckResult{}, fmt.Errorf("cookie file could not be read")
	}
	entryID := cookieEntryID(targetID, slotID)
	result := CookieCheckResult{ID: entryID, TargetID: targetID, SlotID: slotID, Platform: target.platform}
	if validateNetscapeCookieForDomains(raw, target.domains) != nil {
		result.Status = "invalid_format"
		result.Message = cookieLoginMessage(result.Status)
	} else if !cookieLoginSupported(target.platform) {
		result.Status = "unsupported"
		result.Message = cookieLoginMessage(result.Status)
	} else if poolManaged {
		cookies, parseErr := cookiepool.ParseNetscapeCookieFile(raw)
		if parseErr != nil {
			result.Status = "invalid_format"
		} else {
			_, present, unexpired := cookieValues(cookies, []string{"sessionid"})
			switch {
			case !present:
				result.Status = "missing_fields"
			case !unexpired["sessionid"]:
				result.Status = "invalid"
			default:
				result.Status, result.Message = m.checkInstagramPoolLogin(ctx, slotID)
			}
		}
		if result.Message == "" {
			result.Message = cookieLoginMessage(result.Status)
		}
	} else if target.platform == "youtube" {
		result.Status, result.Message = m.checkYouTubeLogin(ctx, path, raw)
	} else {
		result.Status, result.Message = m.checkHTTPCookieLogin(ctx, target.platform, raw)
	}
	result.CheckedAt = time.Now().UTC()
	if result.Status != "unsupported" && result.Status != "pool_paused" && result.Status != "pool_busy" {
		if err := m.health.save(entryID, cookieFingerprint(raw), result.Status, result.Message, result.CheckedAt); err != nil {
			return CookieCheckResult{}, err
		}
	}
	return result, nil
}

func (m *CookieManager) checkHTTPCookieLogin(ctx context.Context, platform string, raw []byte) (string, string) {
	cookies, err := cookiepool.ParseNetscapeCookieFile(raw)
	if err != nil {
		return "invalid_format", cookieLoginMessage("invalid_format")
	}
	urlText := ""
	required := []string{}
	switch platform {
	case "instagram":
		urlText = "https://www.instagram.com/graphql/query/?query_hash=d6f4427fbe92d846298cf93df0b937d3&variables=%7B%7D"
		required = []string{"sessionid"}
	case "bilibili":
		urlText = "https://api.bilibili.com/x/web-interface/nav"
		required = []string{"SESSDATA", "bili_jct", "DedeUserID"}
	case "x":
		urlText = "https://x.com/home"
		required = []string{"auth_token", "ct0"}
	default:
		return "unsupported", cookieLoginMessage("unsupported")
	}
	_, present, unexpired := cookieValues(cookies, required)
	if !present {
		return "missing_fields", cookieLoginMessage("missing_fields")
	}
	for _, name := range required {
		if !unexpired[name] {
			return "invalid", cookieLoginMessage("invalid")
		}
	}
	parsedURL, _ := url.Parse(urlText)
	jar, _ := cookiejar.New(nil)
	for _, cookie := range cookies {
		if cookie.Expires != 0 && cookie.Expires <= time.Now().Unix() {
			continue
		}
		domain := cookie.Domain
		if platform == "x" {
			domain = xLoginCookieDomain(cookie.Name, domain)
		}
		jar.SetCookies(parsedURL, []*http.Cookie{{Name: cookie.Name, Value: cookie.Value, Domain: domain, Path: cookie.Path, Secure: cookie.Secure, HttpOnly: cookie.HTTPOnly, Expires: cookieExpiry(cookie.Expires)}})
	}
	if ctx == nil {
		ctx = context.Background()
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, urlText, nil)
	if err != nil {
		return "unknown", cookieLoginMessage("unknown")
	}
	request.Header.Set("Accept", "application/json, text/html;q=0.9, */*;q=0.8")
	request.Header.Set("User-Agent", cookieLoginUserAgent)
	if platform == "x" {
		var csrfToken string
		var hasAuthToken bool
		for _, cookie := range jar.Cookies(parsedURL) {
			switch cookie.Name {
			case "auth_token":
				hasAuthToken = cookie.Value != ""
			case "ct0":
				if csrfToken == "" {
					csrfToken = cookie.Value
				}
			}
		}
		if !hasAuthToken || csrfToken == "" {
			return "invalid", cookieLoginMessage("invalid")
		}
		request.Header.Set("X-Csrf-Token", csrfToken)
	}
	client := *m.loginHTTP
	client.Jar = jar
	response, err := client.Do(request)
	if err != nil {
		return "unknown", cookieLoginMessage("unknown")
	}
	defer response.Body.Close()
	body, readErr := io.ReadAll(io.LimitReader(response.Body, 64*1024+1))
	if readErr != nil || len(body) > 64*1024 {
		return "unknown", cookieLoginMessage("unknown")
	}
	switch platform {
	case "instagram":
		status := classifyInstagramSession(response.StatusCode, body)
		return status, cookieLoginMessage(status)
	case "bilibili":
		status := classifyBilibiliLogin(response.StatusCode, body)
		return status, cookieLoginMessage(status)
	case "x":
		status := classifyXLogin(response.StatusCode, response.Header.Get("Location"), body)
		return status, cookieLoginMessage(status)
	default:
		return "unsupported", cookieLoginMessage("unsupported")
	}
}

const cookieLoginUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

// xLoginCookieDomain maps the legacy Twitter-domain authentication cookies
// (auth_token and ct0) onto x.com for the authorized login probe. The remap
// stays inside the probe's private jar: it changes neither the stored cookie
// file nor any other cookie consumer.
func xLoginCookieDomain(name, domain string) string {
	switch name {
	case "auth_token", "ct0":
	default:
		return domain
	}
	normalized := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(domain), "."))
	if normalized == "twitter.com" || strings.HasSuffix(normalized, ".twitter.com") {
		return ".x.com"
	}
	return domain
}

func cookieExpiry(seconds int64) time.Time {
	if seconds <= 0 {
		return time.Time{}
	}
	return time.Unix(seconds, 0)
}

func cookieValues(cookies []cookiepool.NetscapeCookie, names []string) (map[string]string, bool, map[string]bool) {
	values := make(map[string]string, len(names))
	present, unexpired := make(map[string]bool, len(names)), make(map[string]bool, len(names))
	now := time.Now().Unix()
	for _, cookie := range cookies {
		for _, name := range names {
			if cookie.Name != name {
				continue
			}
			present[name] = true
			if cookie.Expires == 0 || cookie.Expires > now {
				values[name], unexpired[name] = cookie.Value, true
			}
		}
	}
	allPresent := true
	for _, name := range names {
		allPresent = allPresent && present[name]
	}
	return values, allPresent, unexpired
}

// Instagram classification is adapted from TameyAnderson/sdp-downloader's
// MIT-licensed classifier at a26a46fa4d392d0dbd663015da839884810632d3.
func classifyInstagramSession(status int, body []byte) string {
	if status == http.StatusTooManyRequests {
		return "rate_limited"
	}
	var data map[string]any
	if json.Unmarshal(body, &data) == nil {
		message, _ := data["message"].(string)
		if message == "challenge_required" || message == "checkpoint_required" {
			return "challenge_required"
		}
		if message == "login_required" {
			return "invalid"
		}
		payload, _ := data["data"].(map[string]any)
		if user, ok := payload["user"]; ok && status == http.StatusOK {
			if current, ok := user.(map[string]any); ok {
				if name, _ := current["username"].(string); name != "" {
					return "valid"
				}
			}
			if user == nil {
				return "invalid"
			}
		}
	}
	return "unknown"
}

// The nav isLogin check follows the GPL-3.0 Y2A-Auto validator at
// 312fc8dbb4984ca2f57afe7cdc9c361c86728c67.
func classifyBilibiliLogin(status int, body []byte) string {
	if status == http.StatusTooManyRequests {
		return "rate_limited"
	}
	text := strings.ToLower(string(body))
	if status == http.StatusPreconditionFailed || strings.Contains(text, "challenge") || strings.Contains(text, "captcha") || strings.Contains(text, "risk control") || strings.Contains(text, "风险验证") {
		return "challenge_required"
	}
	var response struct {
		Code    *int   `json:"code"`
		Message string `json:"message"`
		Data    *struct {
			IsLogin *bool `json:"isLogin"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &response) != nil {
		return "unknown"
	}
	message := strings.ToLower(response.Message)
	if strings.Contains(message, "challenge") || strings.Contains(message, "captcha") || strings.Contains(message, "risk") {
		return "challenge_required"
	}
	if response.Code != nil && *response.Code == -101 {
		return "invalid"
	}
	if status == http.StatusOK && response.Code != nil && *response.Code == 0 && response.Data != nil && response.Data.IsLogin != nil {
		if *response.Data.IsLogin {
			return "valid"
		}
		return "invalid"
	}
	return "unknown"
}

var tmdScreenNamePattern = regexp.MustCompile(`"screen_name":"(\S+?)"`)
var cookieRateLimitPattern = regexp.MustCompile(`\b429\b|rate.?limit|too many requests`)

// X identity confirmation follows TMD's GPL-3.0 GetSelfScreenName flow at
// b23fd8ab2f3a9f2c5128b62636161f8332ab3c98: authenticated /home, no bearer.
func classifyXLogin(status int, location string, body []byte) string {
	if status == http.StatusTooManyRequests {
		return "rate_limited"
	}
	text := strings.ToLower(string(body))
	if strings.Contains(text, "challenge") || strings.Contains(text, "captcha") || strings.Contains(text, "checkpoint") {
		return "challenge_required"
	}
	if status >= 300 && status < 400 {
		location = strings.ToLower(location)
		if strings.Contains(location, "/login") || strings.Contains(location, "/i/flow/login") {
			return "invalid"
		}
		return "unknown"
	}
	if status == http.StatusUnauthorized && (strings.Contains(text, "login_required") || strings.Contains(text, "unauthorized")) {
		return "invalid"
	}
	if status == http.StatusOK && tmdScreenNamePattern.Match(body) {
		return "valid"
	}
	return "unknown"
}

// YouTube verification follows Tube Archivist's GPL-3.0 private liked-list
// probe at 5a18613136122dd8fe83d43d95ea1b8af00d79eb. It deliberately performs
// a fresh request and validates the playlist identity, including empty lists.
func (m *CookieManager) checkYouTubeLogin(ctx context.Context, path string, raw []byte) (string, string) {
	cookies, err := cookiepool.ParseNetscapeCookieFile(raw)
	if err != nil {
		return "invalid_format", cookieLoginMessage("invalid_format")
	}
	_, present, unexpired := cookieValues(cookies, []string{"SID", "HSID", "SSID", "SAPISID", "__Secure-3PSID"})
	if !present {
		for _, cookie := range cookies {
			switch cookie.Name {
			case "SID", "HSID", "SSID", "SAPISID", "__Secure-3PSID":
				present = true
			}
		}
	}
	if !present {
		return "missing_fields", cookieLoginMessage("missing_fields")
	}
	active := false
	for _, name := range []string{"SID", "HSID", "SSID", "SAPISID", "__Secure-3PSID"} {
		active = active || unexpired[name]
	}
	if !active {
		return "invalid", cookieLoginMessage("invalid")
	}
	if strings.TrimSpace(m.ytdlp) == "" {
		return "unknown", cookieLoginMessage("unknown")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	args := []string{"--ignore-config", "--dump-single-json", "--flat-playlist", "--playlist-end", "1", "--skip-download", "--no-warnings", "--quiet"}
	if m.youtubeJSRuntime != "" {
		args = append(args, "--js-runtimes", m.youtubeJSRuntime)
	}
	args = append(args, "--cookies", path, "--", "https://www.youtube.com/playlist?list=LL")
	exitCode, stdout, stderr, runErr := m.runner.Run(ctx, m.ytdlp, args...)
	if runErr == nil && exitCode == 0 {
		var playlist struct {
			Type string `json:"_type"`
			ID   string `json:"id"`
		}
		if json.Unmarshal([]byte(strings.TrimSpace(stdout)), &playlist) == nil && playlist.ID == "LL" && (playlist.Type == "playlist" || playlist.Type == "multi_video") {
			return "valid", cookieLoginMessage("valid")
		}
		return "unknown", cookieLoginMessage("unknown")
	}
	status := classifyCookieLoginFailure(stdout, stderr)
	return status, cookieLoginMessage(status)
}

func classifyCookieLoginFailure(stdout, stderr string) string {
	text := strings.ToLower(stdout + "\n" + stderr)
	if cookieRateLimitPattern.MatchString(text) {
		return "rate_limited"
	}
	if strings.Contains(text, "challenge_required") || strings.Contains(text, "checkpoint_required") || strings.Contains(text, "sign in to confirm you're not a bot") || strings.Contains(text, "captcha") {
		return "challenge_required"
	}
	if strings.Contains(text, "login_required") || strings.Contains(text, "authentication required") || strings.Contains(text, "please sign in") || strings.Contains(text, "sign in required") || strings.Contains(text, "not logged in") {
		return "invalid"
	}
	return "unknown"
}

func cookieLoginSupported(platform string) bool {
	switch strings.ToLower(strings.TrimSpace(platform)) {
	case "instagram", "youtube", "bilibili", "x":
		return true
	default:
		return false
	}
}

func cookieLoginMessage(status string) string {
	switch status {
	case "valid":
		return "平台已确认当前 Cookie 登录有效"
	case "invalid":
		return "平台确认当前 Cookie 未登录或已失效"
	case "missing_fields":
		return "Cookie 缺少该平台要求的登录字段"
	case "challenge_required":
		return "平台要求完成验证，未将其判为登录失效"
	case "rate_limited":
		return "平台正在限流，请稍后再检查"
	case "unsupported":
		return "此平台暂不支持真实登录态检查"
	case "invalid_format":
		return "Cookie 文件格式或站点不匹配"
	case "pool_paused":
		return "Instagram 共享池已暂停，未发起网络请求"
	case "pool_busy":
		return "Instagram 共享池正在处理请求，请稍后再检查"
	default:
		return "平台未返回可确认的登录结果，请稍后重试"
	}
}

// cookieFingerprint follows the MIT-licensed sdp-downloader fingerprint
// normalization at a26a46fa4d392d0dbd663015da839884810632d3.
func cookieFingerprint(raw []byte) string {
	rows := make([]string, 0)
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if strings.HasPrefix(line, "#HttpOnly_") {
			line = strings.TrimPrefix(line, "#HttpOnly_")
		}
		if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		rows = append(rows, strings.TrimRight(line, " \t"))
	}
	sort.Strings(rows)
	digest := sha256.Sum256([]byte(strings.Join(rows, "\n")))
	return hex.EncodeToString(digest[:])
}

func attachCookieLoginHealth(entry *CookieEntry, path string, health *cookieHealthStore) {
	if entry == nil {
		return
	}
	entry.LoginSupported = cookieLoginSupported(entry.Platform)
	if !entry.LoginSupported {
		entry.LoginStatus = "unsupported"
		entry.LoginMessage = cookieLoginMessage("unsupported")
		return
	}
	entry.LoginStatus = "unverified"
	entry.LoginMessage = "尚未验证"
	raw, err := media.ReadBoundedFile(path, media.MaxMetadataFileBytes)
	if err != nil {
		return
	}
	if record, ok := health.get(entry.ID, cookieFingerprint(raw)); ok {
		entry.LoginStatus = record.Status
		entry.LoginMessage = record.Message
		entry.LoginCheckedAt = record.CheckedAt
	}
}
