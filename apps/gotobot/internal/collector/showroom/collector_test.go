package showroom

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"gotobot/internal/collector"
)

func TestCollectorEmitsOneLiveStartPerSession(t *testing.T) {
	online := true
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"is_onlive": online, "live_id": "live-1", "title": "Live"})
	}))
	defer server.Close()
	c, err := NewCollector(Config{RoomID: "7", StatusURL: server.URL, HTTPClient: server.Client()})
	if err != nil {
		t.Fatalf("NewCollector: %v", err)
	}
	first, err := c.Fetch(context.Background(), collectors.CollectorState{})
	if err != nil || len(first.Posts) != 0 {
		t.Fatalf("first = %#v, err=%v", first, err)
	}
	second, err := c.Fetch(context.Background(), collectors.CollectorState{Cursor: first.Cursor, BaselineReady: true})
	if err != nil || len(second.Posts) != 0 {
		t.Fatalf("second = %#v, err=%v", second, err)
	}
	online = false
	off, err := c.Fetch(context.Background(), collectors.CollectorState{Cursor: second.Cursor, BaselineReady: true})
	if err != nil || len(off.Posts) != 0 {
		t.Fatalf("off = %#v, err=%v", off, err)
	}
	online = true
	third, err := c.Fetch(context.Background(), collectors.CollectorState{Cursor: off.Cursor, BaselineReady: true})
	if err != nil || len(third.Posts) != 1 {
		t.Fatalf("third = %#v, err=%v", third, err)
	}
}

func TestCollectorRejectsUnidentifiableActiveSession(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"is_onlive": true, "title": "live"})
	}))
	defer server.Close()
	collector, err := NewCollector(Config{RoomID: "room", StatusURL: server.URL, HTTPClient: server.Client()})
	if err != nil {
		t.Fatalf("NewCollector: %v", err)
	}
	if _, err := collector.Fetch(context.Background(), collectors.CollectorState{BaselineReady: true}); err == nil {
		t.Fatal("active session without stable identity was accepted")
	}
}
