package qqlink

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// RejectedError denotes a confirmed pre-publication failure, safe to retry.
// Raw API bodies, tokens, and URLs must never be attached to this error.
type RejectedError struct {
	Stage      string
	HTTP       int
	Code       int
	RetryAfter time.Duration
}

func (e *RejectedError) Error() string {
	return fmt.Sprintf("QQ %s rejected (HTTP %d, code %d)", e.Stage, e.HTTP, e.Code)
}

type Client struct {
	cfg     Config
	http    *http.Client
	base    string
	authURL string
	token   string
	expires time.Time
	last    time.Time
}

func NewClient(cfg Config) *Client {
	return &Client{cfg: cfg, http: &http.Client{Timeout: 120 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("redirect refused") }}, base: "https://api.bot.qq.com", authURL: "https://api.bot.qq.com/app/getAppAccessToken"}
}

// GroupProactiveAllowed reads the target group's effective permission without sending a message.
func (c *Client) GroupProactiveAllowed(ctx context.Context) (bool, error) {
	if err := c.authenticate(ctx); err != nil {
		return false, err
	}
	endpoint := c.base + "/v2/groups/" + url.PathEscape(c.cfg.Group) + "/bot_state"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return false, &RejectedError{Stage: "group permission request"}
	}
	req.Header.Set("Authorization", "QQBot "+c.token)
	req.Header.Set("X-Union-Appid", c.cfg.AppID)
	resp, err := c.http.Do(req)
	if err != nil {
		return false, &RejectedError{Stage: "group permission lookup"}
	}
	defer resp.Body.Close()
	var state struct {
		Allowed bool `json:"allow_proactive_msg"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&state) != nil {
		if resp.StatusCode == http.StatusUnauthorized {
			c.token = ""
		}
		return false, &RejectedError{Stage: "group permission lookup", HTTP: resp.StatusCode}
	}
	return state.Allowed, nil
}

// VerifyCredentials performs authentication only, never a message send.
func (c *Client) VerifyCredentials(ctx context.Context) error { return c.authenticate(ctx) }
func (c *Client) authenticate(ctx context.Context) error {
	if c.token != "" && time.Now().Before(c.expires.Add(-time.Minute)) {
		return nil
	}
	b, _ := json.Marshal(map[string]string{"appId": c.cfg.AppID, "clientSecret": c.cfg.Secret})
	req, err := http.NewRequestWithContext(ctx, "POST", c.authURL, bytes.NewReader(b))
	if err != nil {
		return &RejectedError{Stage: "auth request"}
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return &RejectedError{Stage: "auth transport"}
	}
	defer resp.Body.Close()
	var result struct {
		Token  string          `json:"access_token"`
		Expiry json.RawMessage `json:"expires_in"`
		Code   int             `json:"code"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&result) != nil || resp.StatusCode != 200 || result.Token == "" {
		return &RejectedError{Stage: "auth", HTTP: resp.StatusCode, Code: result.Code}
	}
	var seconds int64
	if json.Unmarshal(result.Expiry, &seconds) != nil {
		var text string
		if json.Unmarshal(result.Expiry, &text) != nil {
			return &RejectedError{Stage: "auth expiry invalid"}
		}
		var err error
		seconds, err = strconv.ParseInt(text, 10, 64)
		if err != nil {
			return &RejectedError{Stage: "auth expiry invalid"}
		}
	}
	if seconds <= 60 || seconds > 24*60*60 {
		return &RejectedError{Stage: "auth expiry out of bounds"}
	}
	c.token = result.Token
	c.expires = time.Now().Add(time.Duration(seconds) * time.Second)
	return nil
}
func (c *Client) do(ctx context.Context, stage string, body io.Reader, length int64) (map[string]json.RawMessage, error) {
	endpoint := "/messages"
	if stage == "upload" {
		endpoint = "/files"
	}
	return c.api(ctx, stage, endpoint, body, length)
}

func (c *Client) api(ctx context.Context, stage, endpoint string, body io.Reader, length int64) (map[string]json.RawMessage, error) {
	req, err := http.NewRequestWithContext(ctx, "POST", c.base+"/v2/groups/"+url.PathEscape(c.cfg.Group)+endpoint, body)
	if err != nil {
		return nil, &RejectedError{Stage: "request"}
	}
	if length >= 0 {
		req.ContentLength = length
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "QQBot "+c.token)
	req.Header.Set("X-Union-Appid", c.cfg.AppID)
	resp, err := c.http.Do(req)
	if err != nil {
		if stage == "upload" {
			return nil, &RejectedError{Stage: "upload transport"}
		}
		return nil, errors.New("QQ send transport result unknown")
	}
	defer resp.Body.Close()
	var data map[string]json.RawMessage
	decodeErr := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&data)
	var code int
	if decodeErr == nil {
		if raw := bytes.TrimSpace(data["code"]); len(raw) > 0 && !bytes.Equal(raw, []byte("null")) {
			if err := json.Unmarshal(raw, &code); err != nil {
				decodeErr = fmt.Errorf("parse QQ response code: %w", err)
			}
		}
		if decodeErr == nil && code == 0 {
			if raw := bytes.TrimSpace(data["err_code"]); len(raw) > 0 && !bytes.Equal(raw, []byte("null")) {
				if err := json.Unmarshal(raw, &code); err != nil {
					decodeErr = fmt.Errorf("parse QQ response err_code: %w", err)
				}
			}
		}
	}
	// 201/202 and malformed/5xx responses are not proof of non-delivery.
	if resp.StatusCode == 200 && decodeErr == nil && code == 0 {
		return data, nil
	}
	confirmedRejection := resp.StatusCode == 400 || resp.StatusCode == 401 || resp.StatusCode == 403 || resp.StatusCode == 404 || resp.StatusCode == 413 || resp.StatusCode == 415 || resp.StatusCode == 422 || resp.StatusCode == 429
	if stage == "upload" || confirmedRejection || (resp.StatusCode == 200 && decodeErr == nil && code != 0) {
		if resp.StatusCode == 401 {
			c.token = ""
		}
		var retryAfter time.Duration
		if seconds, parseErr := strconv.Atoi(resp.Header.Get("Retry-After")); parseErr == nil {
			retryAfter = time.Duration(seconds) * time.Second
		} else if when, parseErr := http.ParseTime(resp.Header.Get("Retry-After")); parseErr == nil {
			retryAfter = time.Until(when)
		}
		return nil, &RejectedError{Stage: stage, HTTP: resp.StatusCode, Code: code, RetryAfter: retryAfter}
	}
	return nil, errors.New("QQ send acknowledgement unknown")
}
func fileType(kind string) int {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "image", "photo", "jpg", "jpeg", "png", "gif", "bmp", "webp",
		"image/jpg", "image/jpeg", "image/png", "image/gif", "image/bmp", "image/webp":
		return 1
	case "video", "mp4", "mov", "video/mp4", "video/quicktime":
		return 2
	case "audio", "voice", "mp3", "wav", "silk", "flac", "audio/mpeg", "audio/mp3", "audio/wav", "audio/x-wav", "audio/flac", "audio/silk":
		return 3
	default:
		return 4
	}
}
func (c *Client) upload(ctx context.Context, o Operation) (string, error) {
	f, err := os.Open(o.Path)
	if err != nil {
		return "", &RejectedError{Stage: "local media missing"}
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 200*1024*1024 {
		return "", &RejectedError{Stage: "media size or type"}
	}
	if info.Size() >= 5_000_000 {
		return c.uploadChunked(ctx, o, f, info)
	}
	// Stream base64 instead of keeping the original and encoded copies in RAM.
	filename, _ := json.Marshal(filepath.Base(o.Path))
	prefix := fmt.Sprintf(`{"file_type":%d,"file_name":%s,"srv_send_msg":false,"file_data":"`, fileType(o.Type), filename)
	suffix := `"}`
	r, w := io.Pipe()
	defer r.Close()
	go func() {
		_, err := io.WriteString(w, prefix)
		if err == nil {
			encoder := base64.NewEncoder(base64.StdEncoding, w)
			_, err = io.Copy(encoder, f)
			closeErr := encoder.Close()
			if err == nil {
				err = closeErr
			}
		}
		if err == nil {
			_, err = io.WriteString(w, suffix)
		}
		_ = w.CloseWithError(err)
	}()
	length := int64(len(prefix)+len(suffix)) + int64(base64.StdEncoding.EncodedLen(int(info.Size())))
	data, err := c.do(ctx, "upload", r, length)
	if err != nil {
		return "", err
	}
	rawFileInfo := bytes.TrimSpace(data["file_info"])
	if len(rawFileInfo) == 0 || bytes.Equal(rawFileInfo, []byte("null")) {
		return "", &RejectedError{Stage: "upload receipt missing"}
	}
	var fileInfo string
	if err := json.Unmarshal(rawFileInfo, &fileInfo); err != nil {
		return "", &RejectedError{Stage: fmt.Sprintf("upload receipt invalid: %v", err)}
	}
	if fileInfo == "" {
		return "", &RejectedError{Stage: "upload receipt missing"}
	}
	return fileInfo, nil
}
func (c *Client) Send(ctx context.Context, o Operation) (string, error) {
	if err := c.authenticate(ctx); err != nil {
		return "", err
	}
	payload := map[string]any{"content": o.Text, "msg_type": 0}
	if o.Path != "" {
		fileInfo, err := c.upload(ctx, o)
		if err != nil {
			// Uploads always use srv_send_msg=false: no message was published.
			// Keep these failures retryable without exposing signed upload URLs.
			var rejected *RejectedError
			if errors.As(err, &rejected) {
				return "", err
			}
			return "", &RejectedError{Stage: "upload incomplete"}
		}
		payload["msg_type"] = 7
		payload["media"] = map[string]string{"file_info": fileInfo}
	}
	// A group accepts at most 20 proactive messages per minute.
	if wait := time.Until(c.last.Add(3100 * time.Millisecond)); wait > 0 {
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return "", &RejectedError{Stage: "cancelled before send"}
		case <-t.C:
		}
	}
	b, _ := json.Marshal(payload)
	c.last = time.Now()
	data, err := c.do(ctx, "send", bytes.NewReader(b), int64(len(b)))
	if err != nil {
		return "", err
	}
	rawID := bytes.TrimSpace(data["id"])
	if len(rawID) == 0 || bytes.Equal(rawID, []byte("null")) {
		return "", errors.New("QQ response has no message receipt")
	}
	var id string
	if err := json.Unmarshal(rawID, &id); err != nil {
		return "", fmt.Errorf("QQ response has invalid message receipt: %w", err)
	}
	if id == "" {
		return "", errors.New("QQ response has no message receipt")
	}
	return id, nil
}
