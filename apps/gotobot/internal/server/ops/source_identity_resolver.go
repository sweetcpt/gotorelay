package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"

	"gotobot/internal/media/processrun"
)

const (
	defaultSourceResolveTimeout = 30 * time.Second
	maxSourceIdentityInputRunes = 512
)

var (
	youtubeChannelIDPattern = regexp.MustCompile(`^UC[A-Za-z0-9_-]{22}$`)
	xUsernamePattern        = regexp.MustCompile(`^[A-Za-z0-9_]{1,15}$`)
	instagramUserPattern    = regexp.MustCompile(`^[A-Za-z0-9._]{1,30}$`)
)

// SourceIdentityResolution is the API-safe canonical representation of one
// monitored source identity. It maps directly onto PersonSourceBinding without
// changing that persisted schema.
type SourceIdentityResolution struct {
	Platform      AccountPlatform `json:"platform"`
	PlatformLabel string          `json:"platform_label"`
	AccountID     string          `json:"account_id"`
	// AccountID is the existing routing/Archive key, NOT necessarily a numeric
	// platform user ID. Never replace it during metadata lookup.
	AccountIDKind string `json:"account_id_kind,omitempty"`
	// A separately observed, numeric platform identity; omitted if the
	// provider only confirmed a reachable handle or a display name.
	PlatformUserID string `json:"platform_user_id,omitempty"`
	Handle         string `json:"handle"`
	DisplayName    string `json:"display_name"`
	CanonicalURL   string `json:"canonical_url,omitempty"`
	Verified       bool   `json:"verified"`
	Provider       string `json:"provider"`
	Warning        string `json:"warning,omitempty"`
}

// SourceIdentityResolver resolves a user-friendly handle, account ID, or
// profile URL into the stable fields already stored by PersonSourceBinding.
type SourceIdentityResolver interface {
	Resolve(context.Context, AccountPlatform, string) (SourceIdentityResolution, error)
}

type SourceIdentityErrorKind string

const (
	SourceIdentityInvalid     SourceIdentityErrorKind = "invalid_input"
	SourceIdentityNotFound    SourceIdentityErrorKind = "not_found"
	SourceIdentityConflict    SourceIdentityErrorKind = "conflict"
	SourceIdentityBusy        SourceIdentityErrorKind = "busy"
	SourceIdentityProvider    SourceIdentityErrorKind = "provider_failed"
	SourceIdentityUnavailable SourceIdentityErrorKind = "unavailable"
)

// SourceIdentityError carries a stable public message and an internal cause.
// Callers must never expose Cause directly to the dashboard response.
type SourceIdentityError struct {
	Kind    SourceIdentityErrorKind
	Message string
	Cause   error
}

func (e *SourceIdentityError) Error() string {
	if e == nil {
		return "<nil>"
	}
	if strings.TrimSpace(e.Message) != "" {
		return e.Message
	}
	return string(e.Kind)
}

func (e *SourceIdentityError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

type SourceIdentityRunFunc func(context.Context, processrun.Options, string, ...string) (processrun.Result, error)

type SourceIdentityResolverConfig struct {
	YTDLPPath            string
	GalleryDLPath        string
	YouTubeCookies       string
	GeneralCookies       string
	YouTubeJSRuntime     string
	YouTubeJSRuntimePath string
	Timeout              time.Duration
	MaxConcurrent        int
	Catalog              func() ([]SourceOption, error)
	Run                  SourceIdentityRunFunc
}

// ExecSourceIdentityResolver is a thin adapter around the mature yt-dlp and
// gallery-dl CLIs already used by the project. Showroom and Streamlink are
// resolved only from the existing local source catalog.
type ExecSourceIdentityResolver struct {
	ytdlpPath            string
	galleryDLPath        string
	youtubeCookies       string
	youtubeJSRuntime     string
	youtubeJSRuntimePath string
	timeout              time.Duration
	catalog              func() ([]SourceOption, error)
	run                  SourceIdentityRunFunc
	semaphore            chan struct{}
}

func NewExecSourceIdentityResolver(cfg SourceIdentityResolverConfig) *ExecSourceIdentityResolver {
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = defaultSourceResolveTimeout
	}
	concurrency := cfg.MaxConcurrent
	if concurrency <= 0 {
		concurrency = 2
	}
	runner := cfg.Run
	if runner == nil {
		runner = processrun.RunWithOptions
	}
	return &ExecSourceIdentityResolver{
		ytdlpPath:            strings.TrimSpace(cfg.YTDLPPath),
		galleryDLPath:        strings.TrimSpace(cfg.GalleryDLPath),
		youtubeCookies:       firstNonEmpty(cfg.YouTubeCookies, cfg.GeneralCookies),
		youtubeJSRuntime:     strings.TrimSpace(cfg.YouTubeJSRuntime),
		youtubeJSRuntimePath: strings.TrimSpace(cfg.YouTubeJSRuntimePath),
		timeout:              timeout,
		catalog:              cfg.Catalog,
		run:                  runner,
		semaphore:            make(chan struct{}, concurrency),
	}
}

func (r *ExecSourceIdentityResolver) Resolve(ctx context.Context, platform AccountPlatform, raw string) (SourceIdentityResolution, error) {
	platform = AccountPlatform(strings.ToLower(strings.TrimSpace(string(platform))))
	if !sourceIdentityPlatformSupported(platform) {
		return SourceIdentityResolution{}, sourceIdentityErr(SourceIdentityInvalid, "该平台不支持自动识别", nil)
	}
	input, err := validateSourceIdentityInput(raw)
	if err != nil {
		return SourceIdentityResolution{}, err
	}

	if local, found, err := r.resolveLocal(platform, input); err != nil {
		return SourceIdentityResolution{}, err
	} else if found {
		return local, nil
	}

	switch platform {
	case PlatformYouTube:
		return r.resolveYouTube(ctx, input)
	case PlatformX:
		return r.resolveSocial(ctx, PlatformX, input)
	case PlatformInstagram:
		return r.resolveSocial(ctx, PlatformInstagram, input)
	case PlatformShowroom:
		return SourceIdentityResolution{}, sourceIdentityErr(SourceIdentityNotFound, "该 Showroom 房间尚未配置，请先在 Showroom 来源页面添加房间", nil)
	case PlatformStreamlink:
		return SourceIdentityResolution{}, sourceIdentityErr(SourceIdentityNotFound, "该 Streamlink 目标尚未配置，请先在 Streamlink 来源页面添加录制目标", nil)
	default:
		return SourceIdentityResolution{}, sourceIdentityErr(SourceIdentityInvalid, "该平台不支持自动识别", nil)
	}
}

func sourceIdentityPlatformSupported(platform AccountPlatform) bool {
	switch platform {
	case PlatformX, PlatformInstagram, PlatformYouTube, PlatformShowroom, PlatformStreamlink:
		return true
	default:
		return false
	}
}

func validateSourceIdentityInput(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", sourceIdentityErr(SourceIdentityInvalid, "请输入账号、用户名或主页链接", nil)
	}
	if len([]rune(value)) > maxSourceIdentityInputRunes {
		return "", sourceIdentityErr(SourceIdentityInvalid, "输入内容过长", nil)
	}
	for _, character := range value {
		if unicode.IsControl(character) {
			return "", sourceIdentityErr(SourceIdentityInvalid, "输入中不能包含控制字符", nil)
		}
	}
	if strings.HasPrefix(value, "-") {
		return "", sourceIdentityErr(SourceIdentityInvalid, "账号输入格式无效", nil)
	}
	return value, nil
}

func (r *ExecSourceIdentityResolver) resolveLocal(platform AccountPlatform, input string) (SourceIdentityResolution, bool, error) {
	if r.catalog == nil {
		return SourceIdentityResolution{}, false, nil
	}
	options, err := r.catalog()
	if err != nil {
		return SourceIdentityResolution{}, false, sourceIdentityErr(SourceIdentityProvider, "本地来源目录暂时无法读取", err)
	}
	matches := make(map[string]SourceOption)
	for _, option := range options {
		if option.Platform != platform || !sourceOptionMatchesInput(option, input) {
			continue
		}
		matches[sourceOptionKey(option.Platform, option.AccountID)] = option
	}
	if len(matches) == 0 {
		return SourceIdentityResolution{}, false, nil
	}
	if len(matches) > 1 {
		return SourceIdentityResolution{}, false, sourceIdentityErr(SourceIdentityConflict, "该输入匹配多个已有来源，请从已有账号列表中选择", nil)
	}
	for _, option := range matches {
		return resolutionFromSourceOption(option), true, nil
	}
	return SourceIdentityResolution{}, false, nil
}

func sourceOptionMatchesInput(option SourceOption, input string) bool {
	needle := strings.TrimSpace(input)
	parsedNeedle, parsedNeedleErr := parseSafeHTTPURL(needle)
	for _, candidate := range []string{option.AccountID, option.Handle, canonicalURLForSourceOption(option)} {
		if candidate != "" && strings.EqualFold(strings.TrimSpace(candidate), needle) {
			return true
		}
		if parsedNeedleErr == nil {
			if parsedCandidate, err := parseSafeHTTPURL(candidate); err == nil && strings.EqualFold(parsedCandidate.String(), parsedNeedle.String()) {
				return true
			}
		}
	}
	if parsedNeedleErr != nil || !sourceIdentityURLHostAllowed(option.Platform, parsedNeedle.Hostname()) {
		return false
	}
	if option.Platform == PlatformStreamlink {
		return false
	}
	segments := nonEmptyPathSegments(parsedNeedle.Path)
	if (option.Platform == PlatformX || option.Platform == PlatformInstagram) && len(segments) != 1 {
		return false
	}
	if option.Platform == PlatformYouTube && len(segments) > 0 {
		switch strings.ToLower(segments[0]) {
		case "watch", "shorts", "live", "playlist":
			return false
		}
	}
	for _, segment := range segments {
		if strings.EqualFold(segment, option.AccountID) || strings.EqualFold(segment, strings.TrimPrefix(option.Handle, "@")) {
			return true
		}
	}
	return false
}

func sourceIdentityURLHostAllowed(platform AccountPlatform, host string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	switch platform {
	case PlatformYouTube:
		return host == "youtube.com" || host == "www.youtube.com" || host == "m.youtube.com" || host == "music.youtube.com"
	case PlatformX:
		return host == "x.com" || host == "www.x.com" || host == "twitter.com" || host == "www.twitter.com" || host == "mobile.twitter.com"
	case PlatformInstagram:
		return host == "instagram.com" || host == "www.instagram.com"
	case PlatformShowroom:
		return host == "showroom-live.com" || host == "www.showroom-live.com"
	case PlatformStreamlink:
		return true
	default:
		return false
	}
}

func resolutionFromSourceOption(option SourceOption) SourceIdentityResolution {
	handle := firstNonEmpty(option.Handle, option.AccountID)
	return SourceIdentityResolution{
		Platform:      option.Platform,
		PlatformLabel: PlatformDisplayName(option.Platform),
		AccountID:     strings.TrimSpace(option.AccountID),
		AccountIDKind: "existing_routing_key",
		Handle:        strings.TrimSpace(handle),
		DisplayName:   firstNonEmpty(option.DisplayName, handle, option.AccountID),
		CanonicalURL:  canonicalURLForSourceOption(option),
		Verified:      false,
		Provider:      "local-catalog",
		Warning:       "已复用现有绑定，平台数字用户 ID 尚未经独立核验",
	}
}

func canonicalURLForSourceOption(option SourceOption) string {
	handle := strings.TrimSpace(option.Handle)
	accountID := strings.TrimSpace(option.AccountID)
	switch option.Platform {
	case PlatformX:
		return "https://x.com/" + strings.TrimPrefix(firstNonEmpty(handle, accountID), "@")
	case PlatformInstagram:
		return "https://www.instagram.com/" + strings.TrimPrefix(firstNonEmpty(handle, accountID), "@") + "/"
	case PlatformYouTube:
		if strings.HasPrefix(handle, "@") {
			return "https://www.youtube.com/" + handle
		}
		if youtubeChannelIDPattern.MatchString(accountID) {
			return "https://www.youtube.com/channel/" + accountID
		}
	case PlatformStreamlink:
		if parsed, err := parseSafeHTTPURL(handle); err == nil {
			return parsed.String()
		}
	}
	return ""
}

func (r *ExecSourceIdentityResolver) resolveYouTube(ctx context.Context, input string) (SourceIdentityResolution, error) {
	canonical, inputHandle, err := normalizeYouTubeIdentity(input)
	if err != nil {
		return SourceIdentityResolution{}, err
	}
	if r.ytdlpPath == "" {
		return SourceIdentityResolution{}, sourceIdentityErr(SourceIdentityUnavailable, "YouTube 自动识别不可用：未配置 yt-dlp", nil)
	}
	if err := r.acquire(); err != nil {
		return SourceIdentityResolution{}, err
	}
	defer r.release()

	resolveCtx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	args := []string{
		"--ignore-config",
		"--dump-single-json",
		"--skip-download",
		"--flat-playlist",
		"--playlist-end", "1",
		"--socket-timeout", "20",
		"--no-warnings",
		"--no-colors",
	}
	if r.youtubeCookies != "" {
		args = append(args, "--cookies", r.youtubeCookies)
	}
	if r.youtubeJSRuntime != "" {
		runtime := r.youtubeJSRuntime
		if r.youtubeJSRuntimePath != "" {
			runtime += ":" + r.youtubeJSRuntimePath
		}
		args = append(args, "--js-runtimes", runtime)
	}
	args = append(args, "--", canonical)
	result, runErr := r.run(resolveCtx, processrun.Options{
		MaxStdoutBytes: 512 * 1024,
		MaxStderrBytes: 64 * 1024,
	}, r.ytdlpPath, args...)
	if runErr != nil {
		message := "无法解析该 YouTube 频道，请确认填写的是频道主页、@Handle 或 UC 频道 ID"
		if errors.Is(resolveCtx.Err(), context.DeadlineExceeded) {
			message = "YouTube 频道识别超时，请稍后重试"
		}
		return SourceIdentityResolution{}, sourceIdentityErr(SourceIdentityProvider, message, runErr)
	}

	var metadata map[string]any
	if err := json.Unmarshal([]byte(result.Stdout), &metadata); err != nil {
		return SourceIdentityResolution{}, sourceIdentityErr(SourceIdentityProvider, "yt-dlp 返回的频道信息无法解析", err)
	}
	accountID := firstNonEmpty(
		jsonString(metadata, "channel_id"),
		jsonString(metadata, "playlist_channel_id"),
	)
	if accountID == "" {
		if candidate := jsonString(metadata, "id"); youtubeChannelIDPattern.MatchString(candidate) {
			accountID = candidate
		}
	}
	if !youtubeChannelIDPattern.MatchString(accountID) {
		return SourceIdentityResolution{}, sourceIdentityErr(SourceIdentityProvider, "yt-dlp 未返回有效的 YouTube 频道 ID", nil)
	}
	handle := firstNonEmpty(
		atHandle(jsonString(metadata, "uploader_id")),
		atHandle(jsonString(metadata, "channel_handle")),
		inputHandle,
		accountID,
	)
	displayName := firstNonEmpty(
		jsonString(metadata, "channel"),
		jsonString(metadata, "playlist_channel"),
		jsonString(metadata, "uploader"),
		jsonString(metadata, "title"),
		handle,
	)
	canonicalURL := firstValidYouTubeChannelURL(
		jsonString(metadata, "channel_url"),
		jsonString(metadata, "uploader_url"),
		canonical,
	)
	return SourceIdentityResolution{
		Platform:      PlatformYouTube,
		PlatformLabel: PlatformDisplayName(PlatformYouTube),
		AccountID:     accountID,
		Handle:        handle,
		DisplayName:   displayName,
		CanonicalURL:  canonicalURL,
		Verified:      true,
		Provider:      "yt-dlp",
	}, nil
}

func normalizeYouTubeIdentity(input string) (canonicalURL, handle string, err error) {
	value := strings.TrimSpace(input)
	if youtubeChannelIDPattern.MatchString(value) {
		return "https://www.youtube.com/channel/" + value, "", nil
	}
	if !strings.Contains(value, "://") {
		candidate := strings.TrimPrefix(value, "@")
		if err := validateYouTubeHandle(candidate); err != nil {
			return "", "", err
		}
		return "https://www.youtube.com/@" + candidate, "@" + candidate, nil
	}
	parsed, parseErr := parseSafeHTTPURL(value)
	if parseErr != nil {
		return "", "", parseErr
	}
	host := strings.ToLower(parsed.Hostname())
	if host == "youtu.be" {
		return "", "", sourceIdentityErr(SourceIdentityInvalid, "请输入 YouTube 频道主页，不要填写单个视频链接", nil)
	}
	if host != "youtube.com" && host != "www.youtube.com" && host != "m.youtube.com" && host != "music.youtube.com" {
		return "", "", sourceIdentityErr(SourceIdentityInvalid, "这不是有效的 YouTube 频道地址", nil)
	}
	segments := nonEmptyPathSegments(parsed.Path)
	if len(segments) == 0 {
		return "", "", sourceIdentityErr(SourceIdentityInvalid, "请输入具体的 YouTube 频道主页", nil)
	}
	first := strings.ToLower(segments[0])
	switch {
	case strings.HasPrefix(segments[0], "@"):
		candidate := strings.TrimPrefix(segments[0], "@")
		if err := validateYouTubeHandle(candidate); err != nil {
			return "", "", err
		}
		return "https://www.youtube.com/@" + candidate, "@" + candidate, nil
	case first == "channel" && len(segments) >= 2 && youtubeChannelIDPattern.MatchString(segments[1]):
		return "https://www.youtube.com/channel/" + segments[1], "", nil
	case (first == "c" || first == "user") && len(segments) >= 2:
		candidate := strings.TrimSpace(segments[1])
		if candidate == "" {
			break
		}
		return "https://www.youtube.com/" + first + "/" + url.PathEscape(candidate), "", nil
	case first == "watch" || first == "shorts" || first == "live" || first == "playlist":
		return "", "", sourceIdentityErr(SourceIdentityInvalid, "请输入 YouTube 频道主页、@Handle 或 UC 频道 ID，不要填写单个视频链接", nil)
	}
	return "", "", sourceIdentityErr(SourceIdentityInvalid, "无法识别该 YouTube 频道地址", nil)
}

func validateYouTubeHandle(handle string) error {
	handle = strings.TrimSpace(handle)
	if handle == "" || len([]rune(handle)) > 100 || strings.ContainsAny(handle, "/\\?#") {
		return sourceIdentityErr(SourceIdentityInvalid, "YouTube Handle 格式无效", nil)
	}
	for _, character := range handle {
		if unicode.IsSpace(character) || unicode.IsControl(character) {
			return sourceIdentityErr(SourceIdentityInvalid, "YouTube Handle 格式无效", nil)
		}
	}
	return nil
}

func firstValidYouTubeChannelURL(values ...string) string {
	for _, value := range values {
		canonical, _, err := normalizeYouTubeIdentity(value)
		if err == nil {
			return canonical
		}
	}
	return ""
}

func (r *ExecSourceIdentityResolver) resolveSocial(ctx context.Context, platform AccountPlatform, input string) (SourceIdentityResolution, error) {
	username, canonical, err := normalizeSocialIdentity(platform, input)
	if err != nil {
		return SourceIdentityResolution{}, err
	}
	resolution := SourceIdentityResolution{
		Platform:      platform,
		PlatformLabel: PlatformDisplayName(platform),
		AccountID:     strings.ToLower(username),
		AccountIDKind: "handle_alias",
		Handle:        "@" + username,
		DisplayName:   "@" + username,
		CanonicalURL:  canonical,
		Verified:      false,
		Provider:      "normalized",
	}
	if r.galleryDLPath == "" {
		resolution.Warning = "gallery-dl 未配置，已按规范化用户名生成绑定"
		return resolution, nil
	}
	if err := r.acquire(); err != nil {
		return SourceIdentityResolution{}, err
	}
	defer r.release()

	resolveCtx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	args := []string{
		"--config-ignore",
		"--no-input",
		"--simulate",
		"--dump-json",
		"--range", "1",
		"--", canonical,
	}
	result, runErr := r.run(resolveCtx, processrun.Options{
		MaxStdoutBytes: 256 * 1024,
		MaxStderrBytes: 64 * 1024,
	}, r.galleryDLPath, args...)
	if runErr != nil {
		resolution.Warning = "gallery-dl 暂时无法验证该账号，已按规范化用户名生成绑定"
		return resolution, nil
	}
	if display := galleryDisplayName(result.Stdout); display != "" {
		resolution.DisplayName = display
	}
	resolution.Provider = "gallery-dl"
	if platformUserID := gallerySocialPlatformUserID(result.Stdout, username); platformUserID != "" {
		resolution.PlatformUserID = platformUserID
		resolution.Verified = true
	} else {
		resolution.Warning = "来源响应可解析，但未核实平台数字用户 ID；现有内部 AccountID 仍按用户名保留"
	}
	return resolution, nil
}

// gallerySocialPlatformUserID deliberately ignores top-level "id", which
// usually identifies a POST, not an account. The author/owner/user record must
// carry BOTH a matching handle and a numeric ID. Mixed, changed or incomplete
// provider responses are not proof of one stable platform identity.
func gallerySocialPlatformUserID(raw, wantedHandle string) string {
	var observed string
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		decoder := json.NewDecoder(strings.NewReader(line))
		decoder.UseNumber()
		var value map[string]any
		if err := decoder.Decode(&value); err != nil || value == nil {
			continue
		}
		for _, ownerKey := range []string{"author", "user", "owner"} {
			owner, ok := value[ownerKey].(map[string]any)
			if !ok {
				continue
			}
			matched := false
			for _, handleKey := range []string{"username", "screen_name", "login"} {
				if handle, ok := owner[handleKey].(string); ok &&
					strings.EqualFold(strings.TrimPrefix(strings.TrimSpace(handle), "@"), wantedHandle) {
					matched = true
				}
			}
			if !matched {
				continue
			}
			var id string
			switch v := owner["id"].(type) {
			case string:
				id = strings.TrimSpace(v)
			case json.Number:
				id = v.String()
			}
			if id == "" || strings.Trim(id, "0123456789") != "" {
				continue
			}
			if observed != "" && observed != id {
				return ""
			}
			observed = id
		}
	}
	return observed
}

func normalizeSocialIdentity(platform AccountPlatform, input string) (username, canonical string, err error) {
	value := strings.TrimSpace(input)
	if !strings.Contains(value, "://") {
		username = strings.TrimPrefix(value, "@")
	} else {
		parsed, parseErr := parseSafeHTTPURL(value)
		if parseErr != nil {
			return "", "", parseErr
		}
		host := strings.ToLower(parsed.Hostname())
		segments := nonEmptyPathSegments(parsed.Path)
		if len(segments) != 1 {
			return "", "", sourceIdentityErr(SourceIdentityInvalid, "请输入账号主页，不要填写单条内容链接", nil)
		}
		username = strings.TrimPrefix(segments[0], "@")
		switch platform {
		case PlatformX:
			if host != "x.com" && host != "www.x.com" && host != "twitter.com" && host != "www.twitter.com" && host != "mobile.twitter.com" {
				return "", "", sourceIdentityErr(SourceIdentityInvalid, "这不是有效的 X 账号主页", nil)
			}
		case PlatformInstagram:
			if host != "instagram.com" && host != "www.instagram.com" {
				return "", "", sourceIdentityErr(SourceIdentityInvalid, "这不是有效的 Instagram 账号主页", nil)
			}
		}
	}
	if platform == PlatformX {
		if !xUsernamePattern.MatchString(username) || reservedXPath(username) {
			return "", "", sourceIdentityErr(SourceIdentityInvalid, "X 用户名格式无效", nil)
		}
		return username, "https://x.com/" + username, nil
	}
	if !instagramUserPattern.MatchString(username) || reservedInstagramPath(username) {
		return "", "", sourceIdentityErr(SourceIdentityInvalid, "Instagram 用户名格式无效", nil)
	}
	return username, "https://www.instagram.com/" + username + "/", nil
}

func reservedXPath(value string) bool {
	switch strings.ToLower(value) {
	case "home", "explore", "search", "settings", "intent", "share", "i":
		return true
	default:
		return false
	}
}

func reservedInstagramPath(value string) bool {
	switch strings.ToLower(value) {
	case "p", "reel", "reels", "stories", "explore", "accounts", "direct":
		return true
	default:
		return false
	}
}

func parseSafeHTTPURL(raw string) (*url.URL, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed == nil || parsed.Hostname() == "" {
		return nil, sourceIdentityErr(SourceIdentityInvalid, "主页链接格式无效", err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, sourceIdentityErr(SourceIdentityInvalid, "主页链接只允许使用 http 或 https", nil)
	}
	if parsed.User != nil {
		return nil, sourceIdentityErr(SourceIdentityInvalid, "主页链接不能包含用户名或密码", nil)
	}
	parsed.RawQuery = ""
	parsed.ForceQuery = false
	parsed.Fragment = ""
	return parsed, nil
}

func nonEmptyPathSegments(path string) []string {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if part = strings.TrimSpace(part); part != "" {
			decoded, err := url.PathUnescape(part)
			if err == nil {
				part = decoded
			}
			out = append(out, part)
		}
	}
	return out
}

func jsonString(value map[string]any, key string) string {
	text, _ := value[key].(string)
	return strings.TrimSpace(text)
}

func atHandle(value string) string {
	value = strings.TrimSpace(value)
	if strings.HasPrefix(value, "@") && len(value) > 1 {
		return value
	}
	return ""
}

func galleryDisplayName(raw string) string {
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var value any
		if err := json.Unmarshal([]byte(line), &value); err != nil {
			continue
		}
		if display := findDisplayName(value); display != "" {
			return display
		}
	}
	return ""
}

func findDisplayName(value any) string {
	switch typed := value.(type) {
	case map[string]any:
		for _, key := range []string{"fullname", "full_name", "display_name", "author_name", "user_name"} {
			if text, ok := typed[key].(string); ok && strings.TrimSpace(text) != "" {
				return strings.TrimSpace(text)
			}
		}
		for _, key := range []string{"user", "author", "owner", "creator"} {
			nested, ok := typed[key].(map[string]any)
			if !ok {
				continue
			}
			for _, nestedKey := range []string{"fullname", "full_name", "display_name", "name"} {
				if text, ok := nested[nestedKey].(string); ok && strings.TrimSpace(text) != "" {
					return strings.TrimSpace(text)
				}
			}
		}
	case []any:
		for _, nested := range typed {
			if display := findDisplayName(nested); display != "" {
				return display
			}
		}
	}
	return ""
}

func (r *ExecSourceIdentityResolver) acquire() error {
	select {
	case r.semaphore <- struct{}{}:
		return nil
	default:
		return sourceIdentityErr(SourceIdentityBusy, "自动识别任务繁忙，请稍后重试", nil)
	}
}

func (r *ExecSourceIdentityResolver) release() {
	select {
	case <-r.semaphore:
	default:
	}
}

func sourceIdentityErr(kind SourceIdentityErrorKind, message string, cause error) error {
	return &SourceIdentityError{Kind: kind, Message: message, Cause: cause}
}

func sourceIdentityHTTPStatus(err error) int {
	var identityErr *SourceIdentityError
	if !errors.As(err, &identityErr) {
		return 502
	}
	switch identityErr.Kind {
	case SourceIdentityInvalid:
		return 400
	case SourceIdentityNotFound:
		return 404
	case SourceIdentityConflict:
		return 409
	case SourceIdentityBusy:
		return 429
	case SourceIdentityUnavailable:
		return 503
	default:
		return 502
	}
}

func (r SourceIdentityResolution) validate() error {
	if !sourceIdentityPlatformSupported(r.Platform) {
		return fmt.Errorf("unsupported platform %q", r.Platform)
	}
	if strings.TrimSpace(r.AccountID) == "" || strings.TrimSpace(r.DisplayName) == "" {
		return errors.New("account id and display name are required")
	}
	return nil
}
