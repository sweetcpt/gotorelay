package melink

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gotobot/internal/collector"
)

func TestLINKClientUsesHTTP1WithoutChangingSharedTransport(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 1 {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = io.WriteString(w, `{"data":{"talkRooms":[]}}`)
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()

	shared := server.Client()
	cfg := Config{APIBaseURL: server.URL, AuthBaseURL: server.URL, HTTPClient: shared}
	client, err := NewClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.GetTalkRooms(context.Background(), 1); err != nil {
		t.Fatalf("LINK room catalog: %v", err)
	}

	resp, err := shared.Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.ProtoMajor != 2 || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("shared client response = %s %d, want HTTP/2 403", resp.Proto, resp.StatusCode)
	}
}

func TestClientRefreshesOnceAfterUnauthorized(t *testing.T) {
	var chatCalls atomic.Int32
	var refreshCalls atomic.Int32
	var saved TokenPair
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/user/v2/talk-room":
			call := chatCalls.Add(1)
			if call == 1 {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if got := r.Header.Get("Authorization"); got != "Bearer new-access" {
				t.Fatalf("retried request authorization = %q", got)
			}
			_, _ = io.WriteString(w, `{"data":{"talkRooms":[]}}`)
		case "/token/refresh":
			refreshCalls.Add(1)
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Fatalf("read refresh body: %v", err)
			}
			if !strings.Contains(string(body), `"deviceUuid":"device-1"`) {
				t.Fatalf("refresh body did not contain device UUID: %s", body)
			}
			_, _ = io.WriteString(w, `{"accessToken":"new-access","refreshToken":"new-refresh"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := NewClient(Config{
		APIBaseURL:             server.URL,
		AuthBaseURL:            server.URL,
		HTTPClient:             server.Client(),
		AccessToken:            "old-access",
		RefreshToken:           "old-refresh",
		DeviceUUID:             "device-1",
		RequestVerificationKey: "verification-1",
		ArtistGroupUUID:        "artist-1",
		MinInterval:            0,
		MaxRequestsPerRun:      10,
		MaxResponseBytes:       1024 * 1024,
		RequestRetryPolicy:     collectors.RetryPolicy{BaseDelay: 0, MaxDelay: 0},
		SaveTokens:             func(_ context.Context, pair TokenPair) error { saved = pair; return nil },
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	if _, err := client.GetTalkRooms(context.Background(), 1); err != nil {
		t.Fatalf("GetTalkRooms: %v", err)
	}
	if got := chatCalls.Load(); got != 2 {
		t.Fatalf("chat calls = %d, want 2", got)
	}
	if got := refreshCalls.Load(); got != 1 {
		t.Fatalf("refresh calls = %d, want 1", got)
	}
	if saved.AccessToken != "new-access" || saved.RefreshToken != "new-refresh" {
		t.Fatalf("saved token pair = %#v", saved)
	}
}

// A LINK message with an unknown chatMedia shape is not a text-only message.
// Returning a normal page would advance its cursor and permanently lose the
// attachment without telling the operator.
func TestGetChatRejectsUnknownMediaShapeInsteadOfLosingAttachments(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/user/v2/chat/7" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, `{"data":[{"id":"1","textContent":"with attachment","chatMedia":{"unknown":"shape"}}],"nextPageId":0}`)
	}))
	defer server.Close()
	client, err := NewClient(Config{
		APIBaseURL: server.URL, HTTPClient: server.Client(),
		AccessToken: "test-access", DeviceUUID: "test-device",
		RequestVerificationKey: "test-verification", ArtistGroupUUID: "test-artist",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.GetChat(context.Background(), "7", ChatRequest{Page: 1}); err == nil || !strings.Contains(err.Error(), "chatMedia") {
		t.Fatalf("GetChat unknown media shape = %v; want explicit schema error", err)
	}
}

func TestClientFallsBackToPasswordLoginAfterRefreshUnauthorized(t *testing.T) {
	var roomCalls atomic.Int32
	var refreshCalls atomic.Int32
	var loginCalls atomic.Int32
	var saved TokenPair
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/user/v2/talk-room":
			call := roomCalls.Add(1)
			if call == 1 {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if got := r.Header.Get("Authorization"); got != "Bearer login-access" {
				t.Fatalf("retried request authorization = %q", got)
			}
			_, _ = io.WriteString(w, `{"data":{"talkRooms":[]}}`)
		case "/token/refresh":
			refreshCalls.Add(1)
			w.WriteHeader(http.StatusUnauthorized)
		case "/login":
			loginCalls.Add(1)
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatalf("decode login body: %v", err)
			}
			for key, want := range map[string]string{
				"username":   "talk-vault@example.invalid",
				"password":   "test-password",
				"deviceUuid": "device-1",
			} {
				if body[key] != want {
					t.Fatalf("login body %s = %q, want %q", key, body[key], want)
				}
			}
			_, _ = io.WriteString(w, `{"accessToken":"login-access","refreshToken":"login-refresh"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := NewClient(Config{
		APIBaseURL:             server.URL,
		AuthBaseURL:            server.URL,
		HTTPClient:             server.Client(),
		AccessToken:            "old-access",
		RefreshToken:           "old-refresh",
		Username:               "talk-vault@example.invalid",
		Password:               "test-password",
		DeviceUUID:             "device-1",
		RequestVerificationKey: "verification-1",
		ArtistGroupUUID:        "artist-1",
		MinInterval:            0,
		MaxRequestsPerRun:      10,
		RequestRetryPolicy:     collectors.RetryPolicy{BaseDelay: 0, MaxDelay: 0},
		SaveTokens:             func(_ context.Context, pair TokenPair) error { saved = pair; return nil },
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	if _, err := client.GetTalkRooms(context.Background(), 1); err != nil {
		t.Fatalf("GetTalkRooms: %v", err)
	}
	if got := roomCalls.Load(); got != 2 {
		t.Fatalf("room calls = %d, want 2", got)
	}
	if got := refreshCalls.Load(); got != 1 {
		t.Fatalf("refresh calls = %d, want 1", got)
	}
	if got := loginCalls.Load(); got != 1 {
		t.Fatalf("login calls = %d, want 1", got)
	}
	if saved.AccessToken != "login-access" || saved.RefreshToken != "login-refresh" {
		t.Fatalf("saved token pair = %#v", saved)
	}
}

func TestClientDoesNotRefreshForbidden(t *testing.T) {
	var refreshCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token/refresh" {
			refreshCalls.Add(1)
		}
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()

	client, err := NewClient(Config{
		APIBaseURL:             server.URL,
		AuthBaseURL:            server.URL,
		HTTPClient:             server.Client(),
		AccessToken:            "access",
		RefreshToken:           "refresh",
		DeviceUUID:             "device-1",
		RequestVerificationKey: "verification-1",
		ArtistGroupUUID:        "artist-1",
		MinInterval:            0,
		MaxRequestsPerRun:      10,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	_, err = client.GetTalkRooms(context.Background(), 1)
	var collectorErr *collectors.CollectorError
	if err == nil || !errors.As(err, &collectorErr) || collectorErr.StatusCode != http.StatusForbidden {
		t.Fatalf("error = %v, want collector 403", err)
	}
	if got := refreshCalls.Load(); got != 0 {
		t.Fatalf("refresh calls = %d, want 0", got)
	}
}

func TestClientParsesRoomAndChatResponses(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/user/v2/talk-room":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"talkRooms": []any{
				map[string]any{"id": 7, "name": "Room", "isAccessible": true},
			}}})
		case "/user/v2/chat/7":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{
				map[string]any{"id": 11, "postedDate": "2026-08-08T10:00:00Z", "textContent": "hello", "chatMedia": []any{
					map[string]any{"id": "media-1", "fileExtension": "jpg", "url": "https://media.invalid/signed"},
				}},
			}, "nextPageId": 0})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := NewClient(Config{
		APIBaseURL:             server.URL,
		HTTPClient:             server.Client(),
		AccessToken:            "access",
		DeviceUUID:             "device-1",
		RequestVerificationKey: "verification-1",
		ArtistGroupUUID:        "artist-1",
		MinInterval:            0,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	rooms, err := client.GetTalkRooms(context.Background(), 1)
	if err != nil || len(rooms) != 1 || rooms[0].ID != "7" || !rooms[0].Accessible {
		t.Fatalf("rooms = %#v, err = %v", rooms, err)
	}
	chat, err := client.GetChat(context.Background(), "7", ChatRequest{Page: 1})
	if err != nil || len(chat.Messages) != 1 || chat.Messages[0].ID != "11" || chat.Messages[0].Text != "hello" || len(chat.Messages[0].Media) != 1 {
		t.Fatalf("chat = %#v, err = %v", chat, err)
	}
}

func TestClientParsesUnixPostedDateInSecondsAndMilliseconds(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/user/v2/chat/7" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, `{"data":[
  {"id":"seconds","postedDate":1786327200,"textContent":"seconds"},
  {"id":"milliseconds","postedDate":"1786327200123","textContent":"milliseconds"}
],"nextPageId":0}`)
	}))
	defer server.Close()

	client, err := NewClient(Config{
		APIBaseURL: server.URL, HTTPClient: server.Client(), AccessToken: "access", DeviceUUID: "device-1",
		RequestVerificationKey: "verification-1", ArtistGroupUUID: "artist-1", MinInterval: 0,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	chat, err := client.GetChat(context.Background(), "7", ChatRequest{Page: 1})
	if err != nil {
		t.Fatalf("GetChat: %v", err)
	}
	if len(chat.Messages) != 2 {
		t.Fatalf("messages = %d, want 2", len(chat.Messages))
	}
	wantSeconds := time.Unix(1786327200, 0).UTC()
	wantMilliseconds := time.Unix(1786327200, 123*int64(time.Millisecond)).UTC()
	if got := chat.Messages[0].PublishedAt; !got.Equal(wantSeconds) {
		t.Fatalf("seconds timestamp = %s, want %s", got, wantSeconds)
	}
	if got := chat.Messages[1].PublishedAt; !got.Equal(wantMilliseconds) {
		t.Fatalf("milliseconds timestamp = %s, want %s", got, wantMilliseconds)
	}
}

func TestClientAcceptsTransportManagedGzipResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/user/v2/talk-room" {
			http.NotFound(w, r)
			return
		}
		// Go's default Transport adds gzip itself when the caller does not force
		// Accept-Encoding, and transparently decompresses the response.
		if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			t.Fatalf("transport did not negotiate gzip: %q", r.Header.Get("Accept-Encoding"))
		}
		w.Header().Set("Content-Encoding", "gzip")
		zw := gzip.NewWriter(w)
		_, _ = io.WriteString(zw, `{"data":{"talkRooms":[{"id":7,"name":"Room","isAccessible":true}]}}`)
		_ = zw.Close()
	}))
	defer server.Close()
	client, err := NewClient(Config{APIBaseURL: server.URL, HTTPClient: server.Client(), AccessToken: "access", DeviceUUID: "device-1"})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	rooms, err := client.GetTalkRooms(context.Background(), 1)
	if err != nil || len(rooms) != 1 || rooms[0].ID != "7" {
		t.Fatalf("rooms=%#v err=%v", rooms, err)
	}
}

func TestClientForbiddenBecomesStickyManualAuthState(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()
	client, err := NewClient(Config{APIBaseURL: server.URL, HTTPClient: server.Client(), AccessToken: "access", DeviceUUID: "device-1"})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	collector, err := NewCollector(CollectorConfig{AccountID: "account", Client: client})
	if err != nil {
		t.Fatalf("NewCollector: %v", err)
	}
	if _, err := collector.Fetch(context.Background(), collectors.CollectorState{}); err == nil {
		t.Fatal("first forbidden Fetch unexpectedly succeeded")
	}
	if !client.NeedsManualAuth() {
		t.Fatal("403 did not mark manual authentication recovery")
	}
	if _, err := collector.Fetch(context.Background(), collectors.CollectorState{}); err == nil {
		t.Fatal("second Fetch unexpectedly retried a blocked source")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("HTTP calls after sticky 403 = %d, want 1", got)
	}
	firstFailure := collectors.CollectorState{LastError: "http_403", ConsecutiveFail: 1}
	if _, err := collector.Fetch(context.Background(), firstFailure); err == nil {
		t.Fatal("the one recheck should still return forbidden")
	}
	secondFailure := collectors.CollectorState{LastError: "http_403", ConsecutiveFail: 2}
	if _, err := collector.Fetch(context.Background(), secondFailure); err == nil {
		t.Fatal("the collector should still report a blocked source")
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("HTTP calls after the recheck = %d, want 2", got)
	}
}

func TestClientStopsOnRateLimitAndRetriesServerErrors(t *testing.T) {
	for _, testCase := range []struct {
		name   string
		status int
	}{
		{name: "rate limit", status: http.StatusTooManyRequests},
		{name: "server error", status: http.StatusServiceUnavailable},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 {
					w.Header().Set("Retry-After", "120")
					w.WriteHeader(testCase.status)
					return
				}
				_, _ = io.WriteString(w, `{"data":{"talkRooms":[]}}`)
			}))
			defer server.Close()
			client, err := NewClient(Config{
				APIBaseURL:         server.URL,
				HTTPClient:         server.Client(),
				AccessToken:        "access",
				DeviceUUID:         "device-1",
				MaxRequestAttempts: 2,
				RequestRetryPolicy: collectors.RetryPolicy{BaseDelay: time.Millisecond, MaxDelay: time.Millisecond},
			})
			if err != nil {
				t.Fatalf("NewClient: %v", err)
			}
			_, err = client.GetTalkRooms(context.Background(), 1)
			if testCase.status == http.StatusTooManyRequests {
				var failure *collectors.CollectorError
				if !errors.As(err, &failure) || failure.StatusCode != 429 || failure.RetryAfter != 120*time.Second || calls.Load() != 1 {
					t.Fatalf("rate limit: calls %d, err %v", calls.Load(), err)
				}
				return
			}
			if err != nil {
				t.Fatalf("GetTalkRooms after retry: %v", err)
			}
			if got := calls.Load(); got != 2 {
				t.Fatalf("HTTP calls = %d, want 2", got)
			}
		})
	}
}

func TestJOYClientRequiresAppSpecificPaths(t *testing.T) {
	base := Config{
		Service: ServiceJOYLink, APIBaseURL: "https://joy.example", AuthBaseURL: "https://joy-auth.example",
		AccessToken: "access", RefreshToken: "refresh", UserAgent: "joy-app/1",
	}
	if _, err := NewClient(base); err == nil || !strings.Contains(err.Error(), "refresh path") {
		t.Fatalf("missing refresh path error = %v", err)
	}
	base.RefreshPath = "/joy/token/refresh"
	if _, err := NewClient(base); err == nil || !strings.Contains(err.Error(), "talk-room path") {
		t.Fatalf("missing talk-room path error = %v", err)
	}
	base.TalkRoomPath = "/joy/rooms"
	if _, err := NewClient(base); err == nil || !strings.Contains(err.Error(), "chat path") {
		t.Fatalf("missing chat path error = %v", err)
	}
	base.ChatPathTemplate = "/joy/chat/{room_id}"
	if _, err := NewClient(base); err != nil {
		t.Fatalf("complete JOY app config rejected: %v", err)
	}
}
