package qqlink

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMediaCaptionAndStreamingUpload(t *testing.T) {
	const caption = "#示例成员13\n2026-10-27 12:34:56 JST\n附件 1/1"
	var uploaded, sent bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var d map[string]any
		if err := json.NewDecoder(r.Body).Decode(&d); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		switch r.URL.Path {
		case "/token":
			_, _ = w.Write([]byte(`{"access_token":"test-token","expires_in":7200}`))
		case "/v2/groups/bound-group/files":
			if r.Header.Get("Authorization") != "QQBot test-token" || d["file_data"] != base64.StdEncoding.EncodeToString([]byte("original-media")) || d["srv_send_msg"] != false || d["file_name"] != "photo.jpg" {
				t.Error("upload auth or original content mismatch")
			}
			uploaded = true
			_, _ = w.Write([]byte(`{"file_info":"verified-upload"}`))
		case "/v2/groups/bound-group/messages":
			if !uploaded || d["content"] != caption || d["msg_type"] != float64(7) || d["media"].(map[string]any)["file_info"] != "verified-upload" {
				t.Error("media lost caption or upload reference")
			}
			sent = true
			_, _ = w.Write([]byte(`{"id":"actual-receipt"}`))
		default:
			t.Errorf("wrong endpoint %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "photo.jpg")
	if err := os.WriteFile(path, []byte("original-media"), 0600); err != nil {
		t.Fatal(err)
	}
	c := NewClient(Config{AppID: "app", Secret: "secret", Group: "bound-group"})
	c.base = server.URL
	c.authURL = server.URL + "/token"
	id, err := c.Send(context.Background(), Operation{Text: caption, Path: path, Type: "image"})
	if err != nil || id != "actual-receipt" || !sent {
		t.Fatalf("receipt=%q error=%v sent=%v", id, err, sent)
	}
}
func TestAsynchronousAcceptanceNeverMeansRetryOrSuccess(t *testing.T) {
	for _, status := range []int{201, 202, 500, 408} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"id":"maybe-accepted"}`))
			}))
			defer srv.Close()
			c := NewClient(Config{Group: "group"})
			c.base = srv.URL
			_, err := c.do(context.Background(), "send", strings.NewReader(`{}`), 2)
			var rejected *RejectedError
			if err == nil || errors.As(err, &rejected) {
				t.Fatalf("ambiguous HTTP %d treated as safe success/retry: %v", status, err)
			}
		})
	}
}

func TestAuthenticationExpiryStringAndNumber(t *testing.T) {
	for _, expiry := range []string{`"7200"`, `7200`} {
		t.Run(expiry, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`{"access_token":"test-token","expires_in":` + expiry + `}`))
			}))
			defer srv.Close()
			c := NewClient(Config{AppID: "app", Secret: "secret"})
			c.authURL = srv.URL
			if err := c.authenticate(context.Background()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCanonicalAPIAndBusinessErrorField(t *testing.T) {
	c := NewClient(Config{Group: "group"})
	if c.base != "https://api.bot.qq.com" || c.authURL != "https://api.bot.qq.com/app/getAppAccessToken" {
		t.Fatal("client does not use documented API host")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"err_code":40034105,"message":"permission denied"}`))
	}))
	defer srv.Close()
	c.base = srv.URL
	_, err := c.do(context.Background(), "send", strings.NewReader(`{}`), 2)
	var rejected *RejectedError
	if !errors.As(err, &rejected) || rejected.Code != 40034105 {
		t.Fatalf("documented business error was not preserved: %v", err)
	}
}

func TestGroupProactivePermissionIsReadWithoutSending(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != http.MethodGet || r.URL.Path != "/v2/groups/bound-group/bot_state" {
			t.Errorf("unexpected group permission request: %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "QQBot test-token" || r.Header.Get("X-Union-Appid") != "app" {
			t.Error("group permission request missing auth headers")
		}
		_, _ = w.Write([]byte(`{"allow_proactive_msg":false}`))
	}))
	defer srv.Close()
	c := NewClient(Config{AppID: "app", Group: "bound-group"})
	c.base = srv.URL
	c.token = "test-token"
	c.expires = time.Now().Add(time.Hour)
	allowed, err := c.GroupProactiveAllowed(context.Background())
	if err != nil || allowed || calls != 1 {
		t.Fatalf("allowed=%v calls=%d err=%v", allowed, calls, err)
	}
}

func TestMediaExtensionsMapToInlineImageType(t *testing.T) {
	for _, kind := range []string{"image", "photo", "jpg", "jpeg", "png", "gif", "image/jpeg", "image/png"} {
		if got := fileType(kind); got != 1 {
			t.Errorf("fileType(%q) = %d, want image type 1", kind, got)
		}
	}
}

func TestMalformedCodeOrReceiptNeverTreatedAsSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			_, _ = w.Write([]byte(`{"access_token":"test-token","expires_in":7200}`))
		case "/v2/groups/too-large/messages":
			_, _ = w.Write([]byte(`{"id":"receipt-1"}` + strings.Repeat(" ", 1<<20)))
		case "/v2/groups/bad-code/messages":
			_, _ = w.Write([]byte(`{"code":"not-an-int","id":"receipt-1"}`))
		case "/v2/groups/bad-id/messages":
			_, _ = w.Write([]byte(`{"id":12345}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	c := NewClient(Config{AppID: "app", Secret: "secret", Group: "too-large"})
	c.base = srv.URL
	c.authURL = srv.URL + "/token"
	var rejected *RejectedError
	if _, err := c.Send(t.Context(), Operation{Text: "hi"}); err == nil || errors.As(err, &rejected) {
		t.Fatalf("oversized HTTP 200 must stay uncertain, got %v", err)
	}

	c1 := NewClient(Config{AppID: "app", Secret: "secret", Group: "bad-code"})
	c1.base = srv.URL
	c1.authURL = srv.URL + "/token"
	if _, err := c1.Send(context.Background(), Operation{Text: "hi"}); err == nil {
		t.Fatal("malformed code field was treated as success")
	} else {
		var rejected *RejectedError
		if errors.As(err, &rejected) {
			t.Fatalf("malformed 200 send code must remain uncertain, got RejectedError: %v", err)
		}
	}

	c2 := NewClient(Config{AppID: "app", Secret: "secret", Group: "bad-id"})
	c2.base = srv.URL
	c2.authURL = srv.URL + "/token"
	if _, err := c2.Send(context.Background(), Operation{Text: "hi"}); err == nil || !strings.Contains(err.Error(), "invalid message receipt") {
		t.Fatalf("expected invalid message receipt error, got %v", err)
	}
}
