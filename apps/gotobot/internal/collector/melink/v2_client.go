package melink

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultV2MaxResponseBytes = 8 * 1024 * 1024
	defaultV2RequestTimeout   = 15 * time.Second
	defaultV2MaxRequests      = 400
	defaultV2MaxAttempts      = 3
	defaultV2MaxRetryAfter    = 30 * time.Second
)

// V2ClientConfig configures one tenant-isolated LINK 2.x Connect RPC client.
type V2ClientConfig struct {
	TenantSlug        string
	GatewayURL        string
	Profile           string
	HTTPClient        *http.Client
	SessionStore      V2SessionStore
	// Username and Password are optional refs resolved from existing VPS
	// credentials strictly for initial LOGGED_OUT login; they are never used
	// to bypass UNKNOWN, SAFE_STOPPED, or REAUTH_REQUIRED states.
	Username          string
	Password          string
	MinInterval       time.Duration
	Jitter            time.Duration
	MaxRequestsPerRun int
	MaxResponseBytes  int64
	MaxAttempts       int
	RefreshSkew       time.Duration
	Now               func() time.Time
	Sleep             func(context.Context, time.Duration) error
}

// V2Client speaks LINK 2.x Connect RPC (application/proto) for exactly one tenant.
type V2Client struct {
	tenant      V2Tenant
	profile     V2AuthProfile
	gatewayURL  string
	httpClient  *http.Client
	store       V2SessionStore
	username    string
	password    string
	maxBytes    int64
	maxAttempts int
	refreshSkew time.Duration
	now         func() time.Time
	sleep       func(context.Context, time.Duration) error

	mu      sync.RWMutex
	session V2Session
	refresh v2RefreshCoordinator
	limiter requestLimiter
}

// NewV2Client constructs a strictly isolated LINK 2.x client.
func NewV2Client(cfg V2ClientConfig) (*V2Client, error) {
	tenant, err := NormalizeV2Tenant(cfg.TenantSlug)
	if err != nil {
		return nil, err
	}
	profile, err := ResolveV2AuthProfile(cfg.Profile)
	if err != nil {
		return nil, err
	}
	if !profile.Available {
		return nil, errors.New(profile.UnavailableDescription)
	}
	gatewayURL := strings.TrimSpace(cfg.GatewayURL)
	if gatewayURL == "" {
		gatewayURL = profile.BackendBaseURL
	}
	gatewayURL, err = normalizeBaseURL(gatewayURL)
	if err != nil {
		return nil, fmt.Errorf("LINK v2 gateway URL: %w", err)
	}
	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: defaultV2RequestTimeout}
	}
	maxBytes := cfg.MaxResponseBytes
	if maxBytes <= 0 {
		maxBytes = defaultV2MaxResponseBytes
	}
	maxAttempts := cfg.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = defaultV2MaxAttempts
	}
	maxReqs := cfg.MaxRequestsPerRun
	if maxReqs <= 0 {
		maxReqs = defaultV2MaxRequests
	}
	refreshSkew := cfg.RefreshSkew
	if refreshSkew <= 0 {
		refreshSkew = defaultRefreshSkew
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	sleepFn := cfg.Sleep
	if sleepFn == nil {
		sleepFn = func(ctx context.Context, d time.Duration) error {
			if d <= 0 {
				return nil
			}
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-t.C:
				return nil
			}
		}
	}
	initial := V2Session{
		TenantSlug: tenant.Slug,
		Profile:    profile.Name,
		State:      SessionStateLoggedOut,
	}
	if cfg.SessionStore != nil {
		loaded, found, err := cfg.SessionStore.Load()
		if err != nil {
			return nil, err
		}
		if found {
			initial = loaded
		}
	}
	return &V2Client{
		tenant:      tenant,
		profile:     profile,
		gatewayURL:  gatewayURL,
		httpClient:  httpClient,
		store:       cfg.SessionStore,
		username:    strings.TrimSpace(cfg.Username),
		password:    strings.TrimSpace(cfg.Password),
		maxBytes:    maxBytes,
		maxAttempts: maxAttempts,
		refreshSkew: refreshSkew,
		now:         nowFn,
		sleep:       sleepFn,
		session:     initial,
		limiter: requestLimiter{
			minInterval: cfg.MinInterval,
			jitter:      cfg.Jitter,
			maxRequests: maxReqs,
			now:         nowFn,
		},
	}, nil
}

func (c *V2Client) Tenant() V2Tenant          { return c.tenant }
func (c *V2Client) BeginRun()                 { c.limiter.resetBudget(c.limiter.maxRequests) }
func (c *V2Client) BeginRunWithBudget(n int)  { c.limiter.resetBudget(n) }

func (c *V2Client) SessionSummary() V2SessionSummary {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.session.PublicSummary()
}

// ResolveTenant performs the anonymous gateway precheck for the configured tenant.
func (c *V2Client) ResolveTenant(ctx context.Context) (TenantInfo, error) {
	body := encodeResolveTenantRequest(c.tenant.Slug)
	resp, err := c.callUnary(ctx, StageGatewayPrecheck, "/link.api.public.v3.TenantService/ResolveTenant", body, false, false, false, true, "")
	if err != nil {
		return TenantInfo{}, err
	}
	info, err := decodeResolveTenantResponse(resp)
	if err != nil {
		return TenantInfo{}, &V2Error{Stage: StageGatewayPrecheck, Message: "decode ResolveTenant response", Err: err}
	}
	return info, nil
}

// EnsureInitialLogin logs in with existing VPS credentials (Username/Password)
// strictly when the v2 session is LOGGED_OUT. It refuses to fall back to
// password login from UNKNOWN, SAFE_STOPPED, or REAUTH_REQUIRED states.
func (c *V2Client) EnsureInitialLogin(ctx context.Context) error {
	c.mu.RLock()
	state := c.session.State
	lastReason := c.session.LastErrorReason
	username := c.username
	password := c.password
	c.mu.RUnlock()

	switch state {
	case SessionStateValid, SessionStateAuthorizing, SessionStateRefreshing:
		return nil
	case SessionStateUnknown, SessionStateSafeStopped, SessionStateReauthRequired:
		reason := lastReason
		if reason == "" {
			reason = "password_fallback_blocked"
		}
		return &V2Error{
			Stage:   StageLoginRefresh,
			Reason:  reason,
			Message: fmt.Sprintf("refusing password login while session is %s", state),
		}
	case SessionStateLoggedOut:
		if username == "" || password == "" {
			return nil
		}
		info, err := c.ResolveTenant(ctx)
		if err != nil {
			return err
		}
		if strings.TrimSpace(info.TenantUUID) == "" {
			return &V2Error{
				Stage:   StageGatewayPrecheck,
				Reason:  "missing_tenant_uuid",
				Message: "ResolveTenant response missing tenant_uuid",
			}
		}
		_, err = c.LoginWithPassword(ctx, username, password, info.TenantUUID)
		return err
	default:
		return nil
	}
}

// LoginWithPassword runs the authorized password login flow and persists the session.
// It is never retried automatically on transient errors.
func (c *V2Client) LoginWithPassword(ctx context.Context, email, password, tenantUUID string) (FanSession, error) {
	clientInfo := ClientInfo{
		ClientType: c.profile.ClientType,
		AppVersion: c.profile.AppVersion,
		Platform:   c.profile.Platform,
	}
	body := encodeLoginWithPasswordRequest(email, password, tenantUUID, clientInfo)
	resp, err := c.callUnary(ctx, StageLoginRefresh, "/link.api.public.v3.SessionService/LoginWithPassword", body, false, false, false, false, "")
	if err != nil {
		return FanSession{}, err
	}
	fs, err := decodeFanSessionEnvelope(resp)
	if err != nil {
		return FanSession{}, &V2Error{Stage: StageLoginRefresh, Message: "decode LoginWithPassword response", Err: err}
	}
	if fs.SessionKind == SessionKindConsent {
		c.persistTerminalState(SessionStateReauthRequired, "CONSENT_REQUIRED")
		return fs, &V2Error{Stage: StageLoginRefresh, Reason: "CONSENT_REQUIRED", Message: "user must accept updated terms in official app"}
	}
	if fs.SessionKind == SessionKindLinkIDRegistration {
		c.persistTerminalState(SessionStateReauthRequired, "LINK_ID_REGISTRATION_REQUIRED")
		return fs, &V2Error{Stage: StageLoginRefresh, Reason: "LINK_ID_REGISTRATION_REQUIRED", Message: "user must complete LINK ID registration in official app"}
	}
	if strings.TrimSpace(fs.Tokens.AccessToken) == "" {
		return fs, &V2Error{Stage: StageLoginRefresh, Reason: "incomplete_login_response", Message: "login response missing access token"}
	}
	now := c.now()
	c.mu.Lock()
	resolvedTenantUUID := strings.TrimSpace(fs.TenantUUID)
	if resolvedTenantUUID == "" {
		resolvedTenantUUID = strings.TrimSpace(tenantUUID)
	}
	sess := V2Session{
		TenantSlug:            c.tenant.Slug,
		TenantUUID:            resolvedTenantUUID,
		FanAccountUUID:        fs.FanAccountUUID,
		Profile:               c.profile.Name,
		State:                 SessionStateValid,
		SessionVersion:        c.session.SessionVersion + 1,
		AccessToken:           fs.Tokens.AccessToken,
		AccessTokenExpiresAt:  fs.Tokens.AccessTokenExpiresAt,
		RefreshToken:          fs.Tokens.RefreshToken,
		RefreshTokenExpiresAt: fs.Tokens.RefreshTokenExpiresAt,
		UpdatedAt:             now,
	}
	c.session = sess
	c.mu.Unlock()
	if c.store != nil {
		if err := c.store.Save(sess); err != nil {
			return fs, &V2Error{Stage: StageLoginRefresh, Reason: "storage_write_failed", Err: err}
		}
	}
	return fs, nil
}

// SelectTenant binds a tenant selection session to a specific tenant UUID.
func (c *V2Client) SelectTenant(ctx context.Context, tenantUUID string) (FanSession, error) {
	body := encodeSelectTenantRequest(tenantUUID)
	resp, err := c.callUnary(ctx, StageLoginRefresh, "/link.api.public.v3.SessionService/SelectTenant", body, true, false, false, false, "")
	if err != nil {
		return FanSession{}, err
	}
	fs, err := decodeFanSessionEnvelope(resp)
	if err != nil {
		return FanSession{}, &V2Error{Stage: StageLoginRefresh, Message: "decode SelectTenant response", Err: err}
	}
	return fs, nil
}

func (c *V2Client) callRefreshSession(ctx context.Context, refreshToken string) (RefreshSessionV2Response, error) {
	body := encodeRefreshSessionRequest(refreshToken, c.profile.AppVersion)
	resp, err := c.callUnary(ctx, StageLoginRefresh, "/link.api.public.v3.SessionService/RefreshSession", body, false, false, false, false, "")
	if err != nil {
		return RefreshSessionV2Response{}, err
	}
	out, err := decodeRefreshSessionResponse(resp)
	if err != nil {
		return RefreshSessionV2Response{}, &V2Error{Stage: StageLoginRefresh, Message: "decode RefreshSession response", Err: err}
	}
	return out, nil
}

// RevokeSession revokes the given refresh token for this device or all devices.
func (c *V2Client) RevokeSession(ctx context.Context, scope RevokeScope) error {
	c.mu.RLock()
	rt := c.session.RefreshToken
	c.mu.RUnlock()
	if strings.TrimSpace(rt) == "" {
		return nil
	}
	body := encodeRevokeSessionRequest(rt, scope)
	_, err := c.callUnary(ctx, StageLoginRefresh, "/link.api.public.v3.SessionService/RevokeSession", body, false, false, false, false, "")
	if err != nil {
		return err
	}
	c.persistTerminalState(SessionStateLoggedOut, "revoked")
	return nil
}

// ListTalkRooms returns all rooms for the authenticated tenant session.
func (c *V2Client) ListTalkRooms(ctx context.Context) ([]FanTalkRoom, error) {
	resp, err := c.callAuthed(ctx, StageRooms, "/link.api.fan.v3.TalkService/ListTalkRooms", nil, true)
	if err != nil {
		return nil, err
	}
	rooms, err := decodeListTalkRoomsResponse(resp)
	if err != nil {
		return nil, &V2Error{Stage: StageRooms, Message: "decode ListTalkRooms response", Err: err}
	}
	return rooms, nil
}

// GetTalkRoom fetches metadata for a single room UUID.
func (c *V2Client) GetTalkRoom(ctx context.Context, roomUUID string) (FanTalkRoom, error) {
	body := encodeGetTalkRoomRequest(roomUUID)
	resp, err := c.callAuthed(ctx, StageRooms, "/link.api.fan.v3.TalkService/GetTalkRoom", body, true)
	if err != nil {
		return FanTalkRoom{}, err
	}
	room, err := decodeGetTalkRoomResponse(resp)
	if err != nil {
		return FanTalkRoom{}, &V2Error{Stage: StageRooms, Message: "decode GetTalkRoom response", Err: err}
	}
	return room, nil
}

// ListMessages fetches one page of timeline entries using an opaque string cursor.
func (c *V2Client) ListMessages(ctx context.Context, req ListMessagesV2Request) (ListMessagesV2Response, error) {
	if strings.TrimSpace(req.TalkRoomUUID) == "" {
		return ListMessagesV2Response{}, &V2Error{Stage: StageMessages, Code: ConnectCodeInvalidArgument, Message: "talk_room_uuid is required"}
	}
	if req.PageSize <= 0 {
		req.PageSize = 50
	}
	if req.PageSize > 100 {
		req.PageSize = 100
	}
	if req.OrderBy == OrderByUnspecified {
		req.OrderBy = OrderByAtDesc
	}
	body := encodeListMessagesRequest(req)
	resp, err := c.callAuthed(ctx, StageMessages, "/link.api.fan.v3.TalkService/ListMessages", body, true)
	if err != nil {
		return ListMessagesV2Response{}, err
	}
	out, err := decodeListMessagesResponse(resp)
	if err != nil {
		return ListMessagesV2Response{}, &V2Error{Stage: StageMessages, Message: "decode ListMessages response", Err: err}
	}
	return out, nil
}

func (c *V2Client) callAuthed(ctx context.Context, stage V2Stage, procedure string, body []byte, idempotent bool) ([]byte, error) {
	sess, err := c.EnsureValidSession(ctx, false)
	if err != nil {
		return nil, &V2Error{Stage: stage, Reason: extractV2Reason(err), Message: err.Error(), Err: err}
	}
	resp, err := c.callUnary(ctx, stage, procedure, body, true, true, false, idempotent, "")
	if err == nil {
		return resp, nil
	}
	var verr *V2Error
	if !errors.As(err, &verr) {
		return nil, err
	}
	if verr.IsUnauthenticated() && !verr.IsTerminalAuth() {
		// One single-flight refresh retry on unauthenticated (e.g. SESSION_EXPIRED).
		if _, refreshErr := c.refreshSingleFlight(ctx, sess.SessionVersion); refreshErr != nil {
			return nil, refreshErr
		}
		return c.callUnary(ctx, stage, procedure, body, true, true, false, idempotent, "")
	}
	if verr.IsTerminalAuth() {
		c.persistTerminalState(SessionStateSafeStopped, verr.Reason)
	} else if verr.RequiresReauth() {
		c.persistTerminalState(SessionStateReauthRequired, verr.Reason)
	}
	return nil, verr
}

func (c *V2Client) callUnary(
	ctx context.Context,
	stage V2Stage,
	procedure string,
	body []byte,
	withAuth bool,
	withTenant bool,
	withIdempotencyKey bool,
	retryable bool,
	idempotencyKey string,
) ([]byte, error) {
	attempts := 1
	if retryable {
		attempts = c.maxAttempts
	}
	if withIdempotencyKey && idempotencyKey == "" {
		idempotencyKey, _ = newOpaqueID()
	}
	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		if err := c.limiter.wait(ctx); err != nil {
			return nil, &V2Error{Stage: stage, Code: ConnectCodeResourceExhausted, Err: err}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.gatewayURL+procedure, bytes.NewReader(body))
		if err != nil {
			return nil, &V2Error{Stage: stage, Message: "build Connect RPC request", Err: err}
		}
		req.Header.Set("Content-Type", "application/proto")
		req.Header.Set("Accept", "application/proto")
		req.Header.Set("Connect-Protocol-Version", "1")
		req.Header.Set("Connect-Timeout-Ms", strconv.FormatInt(defaultV2RequestTimeout.Milliseconds(), 10))
		req.Header.Set("x-link-client", c.profile.ClientHeader)

		if withAuth || withTenant {
			c.mu.RLock()
			accessToken := c.session.AccessToken
			tenantUUID := c.session.TenantUUID
			c.mu.RUnlock()
			if withAuth && accessToken != "" {
				req.Header.Set("Authorization", "Bearer "+accessToken)
			}
			if withTenant && tenantUUID != "" {
				req.Header.Set("X-Link-Tenant", tenantUUID)
			}
		}
		if withIdempotencyKey && idempotencyKey != "" {
			req.Header.Set("Idempotency-Key", idempotencyKey)
		}

		resp, err := c.httpClient.Do(req)
		if err != nil {
			verr := &V2Error{Stage: stage, Code: ConnectCodeUnavailable, Temporary: true, Message: "transport error", Err: err}
			lastErr = verr
			if retryable && attempt < attempts && ctx.Err() == nil {
				if serr := c.sleep(ctx, v2Backoff(attempt, 0)); serr != nil {
					return nil, &V2Error{Stage: stage, Code: ConnectCodeCanceled, Err: serr}
				}
				continue
			}
			return nil, verr
		}
		respBytes, readErr := readLimited(resp.Body, c.maxBytes)
		_ = resp.Body.Close()
		retryAfter := parseRetryAfter(resp.Header.Get("Retry-After"), c.now())
		if retryAfter > defaultV2MaxRetryAfter {
			retryAfter = defaultV2MaxRetryAfter
		}
		if readErr != nil {
			return nil, &V2Error{Stage: stage, HTTPStatus: resp.StatusCode, Message: "read Connect RPC response", Err: readErr}
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			verr := ParseConnectError(stage, resp.StatusCode, retryAfter, respBytes)
			lastErr = verr
			if retryable && attempt < attempts && verr.IsRetryableCode() && !verr.IsForbidden() && !verr.IsUnauthenticated() {
				if serr := c.sleep(ctx, v2Backoff(attempt, retryAfter)); serr != nil {
					return nil, &V2Error{Stage: stage, Code: ConnectCodeCanceled, Err: serr}
				}
				continue
			}
			return nil, verr
		}
		return respBytes, nil
	}
	return nil, lastErr
}

func v2Backoff(attempt int, retryAfter time.Duration) time.Duration {
	if retryAfter > 0 {
		return retryAfter
	}
	base := 4 * time.Second
	for i := 1; i < attempt; i++ {
		base *= 2
		if base >= 60*time.Second {
			return 60 * time.Second
		}
	}
	return base
}

func extractV2Reason(err error) string {
	var verr *V2Error
	if errors.As(err, &verr) {
		return verr.Reason
	}
	return ""
}

type requestLimiter struct {
	mu          sync.Mutex
	minInterval time.Duration
	jitter      time.Duration
	maxRequests int
	now         func() time.Time
	last        time.Time
	used        int
}

func (l *requestLimiter) resetBudget(maxRequests int) {
	l.mu.Lock()
	l.used = 0
	l.maxRequests = maxRequests
	l.mu.Unlock()
}

func (l *requestLimiter) wait(ctx context.Context) error {
	l.mu.Lock()
	if l.maxRequests > 0 && l.used >= l.maxRequests {
		l.mu.Unlock()
		return errors.New("LINK request limit reached for this run")
	}
	now := l.now()
	delay := time.Duration(0)
	if !l.last.IsZero() && l.minInterval > 0 {
		delay = l.last.Add(l.minInterval).Sub(now)
		if delay < 0 {
			delay = 0
		}
	}
	if l.jitter > 0 {
		var raw [8]byte
		if _, err := rand.Read(raw[:]); err == nil {
			delay += time.Duration(binary.LittleEndian.Uint64(raw[:]) % uint64(l.jitter+1))
		}
	}
	l.used++
	l.last = now.Add(delay)
	l.mu.Unlock()
	if delay <= 0 {
		return nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func normalizeBaseURL(raw string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" || parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", errors.New("base URL must be an absolute HTTP(S) URL")
	}
	if parsed.Scheme == "http" {
		host := parsed.Hostname()
		if host != "localhost" && (net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback()) {
			return "", errors.New("base URL must use HTTPS unless it is local")
		}
	}
	return strings.TrimRight(parsed.String(), "/"), nil
}

func parseRetryAfter(raw string, now time.Time) time.Duration {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	if seconds, err := strconv.Atoi(raw); err == nil && seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	if when, err := http.ParseTime(raw); err == nil {
		if delay := when.Sub(now); delay > 0 {
			return delay
		}
	}
	return 0
}

func readLimited(reader io.Reader, maxBytes int64) ([]byte, error) {
	if maxBytes <= 0 {
		maxBytes = defaultV2MaxResponseBytes
	}
	data, err := io.ReadAll(io.LimitReader(reader, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, errors.New("response exceeds limit")
	}
	return data, nil
}

func newOpaqueID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	raw[6] = (raw[6] & 0x0f) | 0x40
	raw[8] = (raw[8] & 0x3f) | 0x80
	encoded := hex.EncodeToString(raw[:])
	return encoded[:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:], nil
}
