// Package melink contains the shared LINK response/pagination implementation.
// ME LINK and JOY LINK reuse the same parsing and retry machinery, but every
// concrete app instance supplies its own endpoints, app identity and secrets.
package melink

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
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

	"gotobot/internal/collector"
)

const (
	defaultAPIBaseURL       = "https://v3.api.equal-love.link.cosm.jp"
	defaultAuthBaseURL      = "https://api.entertainment-platform-auth.cosm.jp"
	defaultUserAgent        = "io.cosm.fc.user.equal.love/1.3.0/iOS/26.4.1/iPhone"
	defaultMaxRequests      = 60
	defaultMaxAttempts      = 3
	defaultResponseBytes    = 4 * 1024 * 1024
	defaultTalkRoomPath     = "/user/v2/talk-room"
	defaultChatPathTemplate = "/user/v2/chat/{room_id}"
)

const (
	ServiceMELink  = "melink"
	ServiceJOYLink = "joylink"
)

// NormalizeService keeps the protocol implementation independent from the
// dashboard display name. Unknown values deliberately fall back to LINK so
// callers cannot silently select an unverified request protocol.
func NormalizeService(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case ServiceJOYLink:
		return ServiceJOYLink
	case ServiceLOVELink:
		return ServiceLOVELink
	default:
		return ServiceMELink
	}
}

// DefaultAPIBaseURL is only a ME LINK compatibility default. JOY LINK must
// supply its real request base explicitly; we never derive one by replacing a
// brand string because the two apps are separate deployments.
func DefaultAPIBaseURL(service string) string {
	if NormalizeService(service) == ServiceJOYLink {
		return ""
	}
	return defaultAPIBaseURL
}

// DefaultAuthBaseURL is retained for ME LINK compatibility. JOY LINK must
// supply its actual authentication service explicitly.
func DefaultAuthBaseURL(service string) string {
	if NormalizeService(service) == ServiceJOYLink {
		return ""
	}
	return defaultAuthBaseURL
}

// TokenPair is held only in the running account client and by the injected
// secret store. It is never serialized as part of a task or collector state.
type TokenPair struct {
	AccessToken  string
	RefreshToken string
}

// TokenSaver persists refreshed tokens in the existing credential boundary.
// Implementations must not write them to logs or API-safe responses.
type TokenSaver func(context.Context, TokenPair) error

type Config struct {
	Service                string
	APIBaseURL             string
	AuthBaseURL            string
	LoginPath              string
	RefreshPath            string
	TalkRoomPath           string
	ChatPathTemplate       string
	HTTPClient             *http.Client
	AccessToken            string
	RefreshToken           string
	Username               string
	Password               string
	DeviceUUID             string
	RequestVerificationKey string
	ArtistGroupUUID        string
	UserAgent              string
	MinInterval            time.Duration
	Jitter                 time.Duration
	MaxRequestsPerRun      int
	MaxResponseBytes       int64
	MaxRequestAttempts     int
	RequestRetryPolicy     collectors.RetryPolicy
	SaveTokens             TokenSaver
	Now                    func() time.Time
}

// Client is a per-account, read-only LINK API client. It has no package
// global token or rate limiter, so one account cannot consume another's quota.
type Client struct {
	cfg Config

	mu           sync.RWMutex
	accessToken  string
	refreshToken string
	manualAuth   bool
	round        *authRound
	limiter      requestLimiter
}

func NewClient(cfg Config) (*Client, error) {
	cfg.Service = NormalizeService(cfg.Service)
	if cfg.APIBaseURL == "" {
		cfg.APIBaseURL = DefaultAPIBaseURL(cfg.Service)
	}
	if cfg.AuthBaseURL == "" {
		cfg.AuthBaseURL = DefaultAuthBaseURL(cfg.Service)
	}
	if strings.TrimSpace(cfg.APIBaseURL) == "" {
		return nil, errors.New("LINK API base URL is required for this app")
	}
	if strings.TrimSpace(cfg.AuthBaseURL) == "" {
		return nil, errors.New("LINK auth base URL is required for this app")
	}
	var err error
	if cfg.APIBaseURL, err = normalizeBaseURL(cfg.APIBaseURL); err != nil {
		return nil, fmt.Errorf("LINK API URL: %w", err)
	}
	if cfg.AuthBaseURL, err = normalizeBaseURL(cfg.AuthBaseURL); err != nil {
		return nil, fmt.Errorf("LINK auth URL: %w", err)
	}
	if cfg.Service == ServiceJOYLink {
		if strings.TrimSpace(cfg.RefreshPath) == "" {
			return nil, errors.New("JOY LINK refresh path is required because it is a separate app")
		}
		if strings.TrimSpace(cfg.TalkRoomPath) == "" {
			return nil, errors.New("JOY LINK talk-room path is required because it is a separate app")
		}
		if strings.TrimSpace(cfg.ChatPathTemplate) == "" {
			return nil, errors.New("JOY LINK chat path template is required because it is a separate app")
		}
	}
	if cfg.RefreshPath == "" {
		cfg.RefreshPath = "/token/refresh"
	}
	if cfg.LoginPath == "" {
		cfg.LoginPath = "/login"
	}
	if err := validateEndpointPath("login", cfg.LoginPath, false); err != nil {
		return nil, err
	}
	if cfg.TalkRoomPath == "" {
		cfg.TalkRoomPath = defaultTalkRoomPath
	}
	if cfg.ChatPathTemplate == "" {
		cfg.ChatPathTemplate = defaultChatPathTemplate
	}
	if err := validateEndpointPath("refresh", cfg.RefreshPath, false); err != nil {
		return nil, err
	}
	if err := validateEndpointPath("talk-room", cfg.TalkRoomPath, false); err != nil {
		return nil, err
	}
	if err := validateEndpointPath("chat", cfg.ChatPathTemplate, true); err != nil {
		return nil, err
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 30 * time.Second}
	}
	transport := cfg.HTTPClient.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	if httpTransport, ok := transport.(*http.Transport); ok {
		// The LINK endpoints reject some HTTP/2 clients. Use HTTP/1.1
		// for LINK only and leave the caller's transport untouched.
		linkTransport := httpTransport.Clone()
		linkTransport.Protocols = new(http.Protocols)
		linkTransport.Protocols.SetHTTP1(true)
		if linkTransport.TLSClientConfig != nil {
			linkTransport.TLSClientConfig.NextProtos = []string{"http/1.1"}
		}
		linkClient := *cfg.HTTPClient
		linkClient.Transport = linkTransport
		cfg.HTTPClient = &linkClient
	}
	if cfg.UserAgent == "" {
		if cfg.Service == ServiceJOYLink {
			return nil, errors.New("JOY LINK user agent is required because it is a separate app")
		}
		cfg.UserAgent = defaultUserAgent
	}
	if cfg.MaxRequestsPerRun <= 0 {
		cfg.MaxRequestsPerRun = defaultMaxRequests
	}
	if cfg.MaxResponseBytes <= 0 {
		cfg.MaxResponseBytes = defaultResponseBytes
	}
	if cfg.MaxRequestAttempts <= 0 {
		cfg.MaxRequestAttempts = defaultMaxAttempts
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Client{
		cfg:          cfg,
		round:        &authRound{},
		accessToken:  strings.TrimSpace(cfg.AccessToken),
		refreshToken: strings.TrimSpace(cfg.RefreshToken),
		limiter: requestLimiter{
			minInterval: cfg.MinInterval,
			jitter:      cfg.Jitter,
			maxRequests: cfg.MaxRequestsPerRun,
			now:         cfg.Now,
		},
	}, nil
}

// BeginRun resets only the bounded request counter. Tokens, device identity,
// and the last-request timestamp intentionally survive one polling cycle.

func validateEndpointPath(name, value string, requireRoomID bool) error {
	value = strings.TrimSpace(value)
	if !strings.HasPrefix(value, "/") {
		return fmt.Errorf("LINK %s path must start with '/'", name)
	}
	if strings.Contains(value, "?") || strings.Contains(value, "#") {
		return fmt.Errorf("LINK %s path must not contain query or fragment", name)
	}
	count := strings.Count(value, "{room_id}")
	if requireRoomID && count != 1 {
		return fmt.Errorf("LINK %s path must contain exactly one {room_id}", name)
	}
	if !requireRoomID && count != 0 {
		return fmt.Errorf("LINK %s path must not contain {room_id}", name)
	}
	return nil
}

func (c *Client) BeginRun() {
	if c == nil {
		return
	}
	c.limiter.resetBudget(c.cfg.MaxRequestsPerRun)
}

// BeginHistoryRun uses a dedicated bounded request budget for an
// operator-confirmed history replay. Request pacing remains unchanged.
func (c *Client) BeginHistoryRun(maxRequests int) {
	if c == nil {
		return
	}
	if maxRequests <= 0 {
		maxRequests = c.cfg.MaxRequestsPerRun
	}
	c.limiter.resetBudget(maxRequests)
}

func (c *Client) NeedsManualAuth() bool {
	if c == nil {
		return true
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.manualAuth
}

func (c *Client) GetTalkRooms(ctx context.Context, page int) ([]TalkRoom, error) {
	if page < 1 {
		page = 1
	}
	var envelope roomsEnvelope
	if err := c.getJSON(ctx, c.cfg.TalkRoomPath, url.Values{"page": {strconv.Itoa(page)}}, nil, &envelope); err != nil {
		return nil, err
	}
	if envelope.Data.TalkRooms == nil {
		return nil, errors.New("LINK talk-room response is missing its room list")
	}
	rooms := make([]TalkRoom, 0, len(envelope.Data.TalkRooms))
	for _, raw := range envelope.Data.TalkRooms {
		id := rawString(raw.ID)
		if id == "" {
			continue
		}
		rooms = append(rooms, TalkRoom{
			ID:         id,
			Name:       rawString(raw.Name),
			Accessible: rawBool(raw.Accessible, true),
		})
	}
	return rooms, nil
}

type ChatRequest struct {
	Page             int
	PageSize         int
	HasMedia         bool
	IsFavorite       bool
	IsSentFanLetter  bool
	DateSearchInSecs int64
	PageStartID      int64
	OrderBy          int
}

func (c *Client) GetChat(ctx context.Context, roomID string, query ChatRequest) (ChatPage, error) {
	roomID = strings.TrimSpace(roomID)
	if roomID == "" {
		return ChatPage{}, errors.New("LINK room ID is required")
	}
	if query.Page < 1 {
		query.Page = 1
	}
	if query.PageSize <= 0 {
		query.PageSize = 25
	}
	if query.OrderBy == 0 {
		query.OrderBy = 1
	}
	params := url.Values{
		"page":             {strconv.Itoa(query.Page)},
		"pageSize":         {strconv.Itoa(query.PageSize)},
		"hasMedia":         {strconv.FormatBool(query.HasMedia)},
		"isFavorite":       {strconv.FormatBool(query.IsFavorite)},
		"isSentFanLetter":  {strconv.FormatBool(query.IsSentFanLetter)},
		"dateSearchInSecs": {strconv.FormatInt(query.DateSearchInSecs, 10)},
		"pageStartId":      {strconv.FormatInt(query.PageStartID, 10)},
		"orderBy":          {strconv.Itoa(query.OrderBy)},
	}
	var envelope chatEnvelope
	path := strings.ReplaceAll(c.cfg.ChatPathTemplate, "{room_id}", url.PathEscape(roomID))
	if err := c.getJSON(ctx, path, params, nil, &envelope); err != nil {
		return ChatPage{}, err
	}
	if envelope.Data == nil {
		return ChatPage{}, errors.New("LINK chat response is missing its message list")
	}
	if value := strings.TrimSpace(rawString(envelope.NextPageID)); value != "" {
		if number, err := strconv.ParseInt(value, 10, 64); err != nil || number < 0 {
			return ChatPage{}, errors.New("LINK chat response has an invalid nextPageId")
		}
	}
	messages := make([]ChatMessage, 0, len(envelope.Data))
	for _, raw := range envelope.Data {
		media, err := parseMedia(raw.Media)
		if err != nil {
			return ChatPage{}, fmt.Errorf("decode LINK chat attachments: %w", err)
		}
		text, err := optionalText(raw.Text)
		if err != nil {
			return ChatPage{}, errors.New("LINK chat response has an invalid textContent")
		}
		publishedAt := parseTime(raw.PublishedAt)
		if strings.TrimSpace(rawString(raw.PublishedAt)) != "" && publishedAt.IsZero() {
			return ChatPage{}, errors.New("LINK chat response has an invalid postedDate")
		}
		message := ChatMessage{
			ID:          rawString(raw.ID),
			ChatID:      rawString(raw.ChatID),
			Text:        text,
			Author:      strings.TrimSpace(rawString(raw.Author)),
			PublishedAt: publishedAt,
			Media:       media,
		}
		messages = append(messages, message)
	}
	return ChatPage{Messages: messages, NextPageID: rawInt64(envelope.NextPageID)}, nil
}

func (c *Client) getJSON(ctx context.Context, path string, query url.Values, body any, destination any) error {
	if c == nil {
		return errors.New("LINK client is not configured")
	}
	var payload []byte
	var err error
	if body != nil {
		payload, err = json.Marshal(body)
		if err != nil {
			return errors.New("encode LINK request")
		}
	}
	recovered := false
	for attempt := 1; attempt <= c.cfg.MaxRequestAttempts; attempt++ {
		if err := c.limiter.wait(ctx); err != nil {
			return &collectors.CollectorError{StatusCode: 0, Err: err}
		}
		reqURL, err := url.Parse(c.cfg.APIBaseURL + path)
		if err != nil {
			return errors.New("build LINK request URL")
		}
		reqURL.RawQuery = query.Encode()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL.String(), bytes.NewReader(payload))
		if err != nil {
			return errors.New("build LINK request")
		}
		access, round, canRefresh := c.setHeaders(req)
		resp, err := c.cfg.HTTPClient.Do(req)
		if err != nil {
			var networkErr net.Error
			if !recovered && ctx.Err() == nil && !(errors.As(err, &networkErr) && networkErr.Timeout()) && attempt < c.cfg.MaxRequestAttempts {
				if err := c.sleepRetry(ctx, attempt, collectors.RetryEvent{Temporary: true}); err != nil {
					return &collectors.CollectorError{StatusCode: 0, Err: err}
				}
				continue
			}
			return &collectors.CollectorError{StatusCode: 0, Err: errors.New("LINK request failed")}
		}
		status := resp.StatusCode
		retryAfter := parseRetryAfter(resp.Header.Get("Retry-After"), c.cfg.Now())
		if status == http.StatusUnauthorized && !recovered {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
			_ = resp.Body.Close()
			recovered = true
			if err := c.recoverAuth(ctx, round); err != nil {
				return err
			}
			attempt--
			continue
		}
		if status >= 500 && status <= 599 {
			_ = resp.Body.Close()
			event := collectors.RetryEvent{StatusCode: status, RetryAfter: retryAfter}
			if !recovered && attempt < c.cfg.MaxRequestAttempts {
				if err := c.sleepRetry(ctx, attempt, event); err != nil {
					return &collectors.CollectorError{StatusCode: status, RetryAfter: retryAfter, Err: err}
				}
				continue
			}
			return &collectors.CollectorError{StatusCode: status, RetryAfter: retryAfter, Err: fmt.Errorf("LINK returned HTTP %d", status)}
		}
		if status < 200 || status >= 300 {
			_ = resp.Body.Close()
			if status == http.StatusForbidden {
				c.markManualAuth(true)
			}
			return &collectors.CollectorError{StatusCode: status, RetryAfter: retryAfter, Err: fmt.Errorf("LINK returned HTTP %d", status)}
		}
		data, err := readLimited(resp.Body, c.cfg.MaxResponseBytes)
		_ = resp.Body.Close()
		if err != nil {
			return &collectors.CollectorError{StatusCode: status, Err: errors.New("read LINK response")}
		}
		if _, rooms := destination.(*roomsEnvelope); rooms && !recovered && canRefresh && status == http.StatusOK && expiredAccess(access, c.cfg.Now()) && emptyObject(data) {
			recovered = true
			if err := c.recoverAuth(ctx, round); err != nil {
				return err
			}
			attempt--
			continue
		}
		if destination == nil {
			return nil
		}
		if len(bytes.TrimSpace(data)) == 0 {
			return errors.New("LINK returned an empty response")
		}
		if err := json.Unmarshal(data, destination); err != nil {
			return errors.New("decode LINK response")
		}
		return nil
	}
	return errors.New("LINK request attempts exhausted")
}

func (c *Client) refreshOrLogin(ctx context.Context) error {
	err := c.refresh(ctx)
	var failure *collectors.CollectorError
	if !errors.As(err, &failure) || failure.StatusCode != http.StatusUnauthorized ||
		strings.TrimSpace(c.cfg.Username) == "" || strings.TrimSpace(c.cfg.Password) == "" {
		return err
	}
	return c.login(ctx)
}

func (c *Client) refresh(ctx context.Context) error {
	c.mu.RLock()
	refreshToken := c.refreshToken
	accessToken := c.accessToken
	c.mu.RUnlock()
	if refreshToken == "" {
		c.markManualAuth(true)
		return &collectors.CollectorError{StatusCode: http.StatusUnauthorized, Err: errors.New("LINK refresh token is unavailable")}
	}
	if err := c.limiter.wait(ctx); err != nil {
		return &collectors.CollectorError{StatusCode: 0, Err: err}
	}
	body, err := json.Marshal(map[string]string{"refreshToken": refreshToken, "deviceUuid": c.cfg.DeviceUUID})
	if err != nil {
		return errors.New("encode LINK token refresh")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.AuthBaseURL+c.cfg.RefreshPath, bytes.NewReader(body))
	if err != nil {
		return errors.New("build LINK token refresh request")
	}
	setCommonHeaders(req, c.cfg.UserAgent, c.cfg.DeviceUUID, c.cfg.RequestVerificationKey, c.cfg.ArtistGroupUUID)
	if accessToken != "" {
		req.Header.Set("Authorization", "Bearer "+accessToken)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.cfg.HTTPClient.Do(req)
	if err != nil {
		c.markManualAuth(true)
		return &collectors.CollectorError{StatusCode: 0, Err: errors.New("LINK token refresh failed")}
	}
	data, readErr := readLimited(resp.Body, c.cfg.MaxResponseBytes)
	_ = resp.Body.Close()
	if readErr != nil && resp.StatusCode == http.StatusUnauthorized {
		c.markManualAuth(true)
		return errors.New("incomplete LINK token refresh response")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		c.markManualAuth(true)
		return &collectors.CollectorError{StatusCode: resp.StatusCode, RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After"), c.cfg.Now()), Err: fmt.Errorf("LINK token refresh returned HTTP %d", resp.StatusCode)}
	}
	if readErr != nil {
		c.markManualAuth(true)
		return errors.New("read LINK token refresh response")
	}
	pair, err := parseTokenPair(data)
	if err != nil {
		c.markManualAuth(true)
		return err
	}
	if pair.RefreshToken == "" {
		pair.RefreshToken = refreshToken
	}
	if c.cfg.SaveTokens != nil {
		if err := c.cfg.SaveTokens(ctx, pair); err != nil {
			c.markManualAuth(true)
			return errors.New("persist LINK refreshed token")
		}
	}
	c.mu.Lock()
	c.round = &authRound{}
	c.accessToken = pair.AccessToken
	if pair.RefreshToken != "" {
		c.refreshToken = pair.RefreshToken
	}
	c.manualAuth = false
	c.mu.Unlock()
	return nil
}

func (c *Client) login(ctx context.Context) error {
	c.mu.RLock()
	username := c.cfg.Username
	password := c.cfg.Password
	accessToken := c.accessToken
	existingRefresh := c.refreshToken
	c.mu.RUnlock()
	if strings.TrimSpace(username) == "" || strings.TrimSpace(password) == "" {
		c.markManualAuth(true)
		return &collectors.CollectorError{StatusCode: http.StatusUnauthorized, Err: errors.New("LINK login credentials are unavailable")}
	}
	if err := c.limiter.wait(ctx); err != nil {
		c.markManualAuth(true)
		return &collectors.CollectorError{StatusCode: 0, Err: err}
	}
	body, err := json.Marshal(map[string]string{
		"username":   username,
		"password":   password,
		"deviceUuid": c.cfg.DeviceUUID,
	})
	if err != nil {
		c.markManualAuth(true)
		return errors.New("encode LINK login request")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.AuthBaseURL+c.cfg.LoginPath, bytes.NewReader(body))
	if err != nil {
		c.markManualAuth(true)
		return errors.New("build LINK login request")
	}
	setCommonHeaders(req, c.cfg.UserAgent, c.cfg.DeviceUUID, c.cfg.RequestVerificationKey, c.cfg.ArtistGroupUUID)
	if accessToken != "" {
		req.Header.Set("Authorization", "Bearer "+accessToken)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.cfg.HTTPClient.Do(req)
	if err != nil {
		c.markManualAuth(true)
		return &collectors.CollectorError{StatusCode: 0, Err: errors.New("LINK login request failed")}
	}
	data, readErr := readLimited(resp.Body, c.cfg.MaxResponseBytes)
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		c.markManualAuth(true)
		return &collectors.CollectorError{StatusCode: resp.StatusCode, RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After"), c.cfg.Now()), Err: fmt.Errorf("LINK login returned HTTP %d", resp.StatusCode)}
	}
	if readErr != nil {
		c.markManualAuth(true)
		return errors.New("read LINK login response")
	}
	pair, err := parseTokenPair(data)
	if err != nil {
		c.markManualAuth(true)
		return err
	}
	if pair.RefreshToken == "" {
		pair.RefreshToken = existingRefresh
	}
	if c.cfg.SaveTokens != nil {
		if err := c.cfg.SaveTokens(ctx, pair); err != nil {
			c.markManualAuth(true)
			return errors.New("persist LINK logged-in token")
		}
	}
	c.mu.Lock()
	c.round = &authRound{}
	c.accessToken = pair.AccessToken
	if pair.RefreshToken != "" {
		c.refreshToken = pair.RefreshToken
	}
	c.manualAuth = false
	c.mu.Unlock()
	return nil
}

func (c *Client) setHeaders(req *http.Request) (string, *authRound, bool) {
	c.mu.RLock()
	accessToken, round, canRefresh := c.accessToken, c.round, c.refreshToken != ""
	c.mu.RUnlock()
	setCommonHeaders(req, c.cfg.UserAgent, c.cfg.DeviceUUID, c.cfg.RequestVerificationKey, c.cfg.ArtistGroupUUID)
	if accessToken != "" {
		req.Header.Set("Authorization", "Bearer "+accessToken)
	}
	req.Header.Set("Accept", "application/json")
	return accessToken, round, canRefresh
}

func setCommonHeaders(req *http.Request, userAgent, deviceUUID, verificationKey, artistGroupUUID string) {
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept-Language", "ja")
	if deviceUUID != "" {
		req.Header.Set("X-Device-UUID", deviceUUID)
	}
	if verificationKey != "" {
		req.Header.Set("X-Request-Verification-Key", verificationKey)
	}
	if artistGroupUUID != "" {
		req.Header.Set("X-Artist-Group-UUID", artistGroupUUID)
	}
}

func (c *Client) sleepRetry(ctx context.Context, attempt int, event collectors.RetryEvent) error {
	delay := c.cfg.RequestRetryPolicy.Delay(attempt, event)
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

func (c *Client) markManualAuth(value bool) {
	c.mu.Lock()
	c.manualAuth = value
	c.mu.Unlock()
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

type roomsEnvelope struct {
	Data struct {
		TalkRooms []roomWire `json:"talkRooms"`
	} `json:"data"`
}

type roomWire struct {
	ID         json.RawMessage `json:"id"`
	Name       json.RawMessage `json:"name"`
	Accessible json.RawMessage `json:"isAccessible"`
}

type chatEnvelope struct {
	Data       []messageWire   `json:"data"`
	NextPageID json.RawMessage `json:"nextPageId"`
}

type messageWire struct {
	ID          json.RawMessage `json:"id"`
	ChatID      json.RawMessage `json:"chatId"`
	Text        json.RawMessage `json:"textContent"`
	Author      json.RawMessage `json:"postedUsername"`
	PublishedAt json.RawMessage `json:"postedDate"`
	Media       json.RawMessage `json:"chatMedia"`
}

type TalkRoom struct {
	ID         string
	Name       string
	Accessible bool
}

type ChatPage struct {
	Messages   []ChatMessage
	NextPageID int64
}

type ChatMessage struct {
	ID          string
	ChatID      string
	Author      string
	Text        string
	PublishedAt time.Time
	Media       []collectors.MediaCandidate
}

type mediaWire struct {
	ID       json.RawMessage `json:"id"`
	Type     json.RawMessage `json:"fileExtension"`
	URL      json.RawMessage `json:"url"`
	AltText  json.RawMessage `json:"altText"`
	MediaURL json.RawMessage `json:"mediaUrl"`
	FileURL  json.RawMessage `json:"fileUrl"`
}

func parseMedia(raw json.RawMessage) ([]collectors.MediaCandidate, error) {
	if len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		return nil, nil
	}
	var values []mediaWire
	if err := json.Unmarshal(raw, &values); err != nil {
		return nil, errors.New("unsupported chatMedia structure")
	}
	result := make([]collectors.MediaCandidate, 0, len(values))
	for index, item := range values {
		mediaURL := ""
		for _, candidate := range []json.RawMessage{item.URL, item.MediaURL, item.FileURL} {
			value, err := optionalText(candidate)
			if err != nil {
				return nil, fmt.Errorf("chatMedia item %d has an invalid URL field", index)
			}
			if value != "" && mediaURL == "" {
				mediaURL = value
			}
		}
		parsed, err := url.Parse(mediaURL)
		if err != nil || parsed.Host == "" || parsed.User != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") {
			return nil, fmt.Errorf("chatMedia item %d has no usable HTTP(S) URL", index)
		}
		result = append(result, collectors.MediaCandidate{ID: rawString(item.ID), Type: rawString(item.Type), URL: mediaURL, AltText: rawString(item.AltText)})
	}
	return result, nil
}

// Reject unexpected structures instead of coercing them into message text or
// losing a malformed attachment while advancing the source cursor.
func optionalText(raw json.RawMessage) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", nil
	}
	var value string
	if err := json.Unmarshal(trimmed, &value); err != nil {
		return "", errors.New("expected a string")
	}
	return strings.TrimSpace(value), nil
}

func parseTokenPair(data []byte) (TokenPair, error) {
	var raw struct {
		AccessToken  string `json:"accessToken"`
		RefreshToken string `json:"refreshToken"`
		Data         struct {
			AccessToken  string `json:"accessToken"`
			RefreshToken string `json:"refreshToken"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return TokenPair{}, errors.New("decode LINK token response")
	}
	if raw.AccessToken == "" {
		raw.AccessToken = raw.Data.AccessToken
	}
	if raw.RefreshToken == "" {
		raw.RefreshToken = raw.Data.RefreshToken
	}
	if strings.TrimSpace(raw.AccessToken) == "" {
		return TokenPair{}, errors.New("LINK token response did not contain an access token")
	}
	return TokenPair{AccessToken: raw.AccessToken, RefreshToken: raw.RefreshToken}, nil
}

func rawString(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return ""
	}
	var value string
	if raw[0] == '"' && json.Unmarshal(raw, &value) == nil {
		return value
	}
	return string(raw)
}

func rawBool(raw json.RawMessage, fallback bool) bool {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return fallback
	}
	value, err := strconv.ParseBool(rawString(raw))
	if err != nil {
		return fallback
	}
	return value
}

func rawInt64(raw json.RawMessage) int64 {
	value, _ := strconv.ParseInt(rawString(raw), 10, 64)
	return value
}

func parseTime(raw json.RawMessage) time.Time {
	value := strings.TrimSpace(rawString(raw))
	if value == "" {
		if number := rawInt64(raw); number > 0 {
			return unixTimestamp(number)
		}
		return time.Time{}
	}
	if number, err := strconv.ParseInt(value, 10, 64); err == nil && number > 0 {
		return unixTimestamp(number)
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05"} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed.UTC()
		}
	}
	return time.Time{}
}

func unixTimestamp(value int64) time.Time {
	if value >= 1_000_000_000_000 {
		return time.Unix(value/1000, (value%1000)*int64(time.Millisecond)).UTC()
	}
	return time.Unix(value, 0).UTC()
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
		maxBytes = defaultResponseBytes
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
