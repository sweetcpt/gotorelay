package joylink

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gotobot/internal/collector"
)

func TestJOYLinkReusesProtocolCodeButUsesItsOwnAppConfiguration(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer joy-access-token" {
			t.Fatalf("authorization = %q", r.Header.Get("Authorization"))
		}
		if r.Header.Get("User-Agent") != "joy-app/9.9" {
			t.Fatalf("user agent = %q", r.Header.Get("User-Agent"))
		}
		if r.Header.Get("X-Artist-Group-UUID") != "joy-artist-id" {
			t.Fatalf("artist id = %q", r.Header.Get("X-Artist-Group-UUID"))
		}
		if r.Header.Get("X-Request-Verification-Key") != "joy-verification" {
			t.Fatalf("verification = %q", r.Header.Get("X-Request-Verification-Key"))
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/joy-app/rooms":
			_, _ = w.Write([]byte(`{"data":{"talkRooms":[{"id":"joy-room-1","isAccessible":true}]}}`))
		case r.URL.Path == "/joy-app/chat/joy-room-1/messages":
			_, _ = w.Write([]byte(`{"data":[{"id":"joy-message-1","textContent":"hello from joy"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	collector, err := NewCollector(Config{
		AccountID:              "joy-account-1",
		APIBaseURL:             server.URL,
		AuthBaseURL:            server.URL,
		RefreshPath:            "/joy-app/token/refresh",
		TalkRoomPath:           "/joy-app/rooms",
		ChatPathTemplate:       "/joy-app/chat/{room_id}/messages",
		UserAgent:              "joy-app/9.9",
		AccessToken:            "joy-access-token",
		RefreshToken:           "joy-refresh-token",
		DeviceUUID:             "joy-device-id",
		RequestVerificationKey: "joy-verification",
		ArtistGroupUUID:        "joy-artist-id",
		HTTPClient:             server.Client(),
		MaxPages:               1,
	})
	if err != nil {
		t.Fatalf("NewCollector: %v", err)
	}
	if got := collector.SourceKey(); got != "joylink:joy-account-1" {
		t.Fatalf("source key = %q", got)
	}
	result, err := collector.Fetch(context.Background(), collectors.CollectorState{})
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if len(result.Posts) != 1 || result.Posts[0].Source.Platform != "joylink" || !strings.Contains(result.Posts[0].Text, "hello from joy") {
		t.Fatalf("posts = %#v", result.Posts)
	}
}
