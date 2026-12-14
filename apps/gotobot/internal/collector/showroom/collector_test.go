package showroom

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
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

type officialTransport func(*http.Request) (*http.Response, error)

func (f officialTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestOfficialRoomPolling(t *testing.T) {
	lookups := 0
	body := `{"live_status":1}`
	client := &http.Client{Transport: officialTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Scheme != "https" || r.URL.Host != "www.showroom-live.com" {
			t.Fatal(r.URL)
		}
		data := body
		switch r.URL.RequestURI() {
		case "/api/room/status?room_url_key=demo-room":
			lookups++
			data = `{"room_id":123}`
		case "/api/live/live_info?room_id=123":
		default:
			t.Fatal(r.URL)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data)), Header: http.Header{}}, nil
	})}
	c, err := NewCollector(Config{RoomID: "demo-room", HTTPClient: client})
	if err != nil {
		t.Fatal(err)
	}
	state := collectors.CollectorState{BaselineReady: true}
	for i := 0; i < 65; i++ {
		result, err := c.Fetch(context.Background(), state)
		if err != nil || len(result.Posts) != 0 {
			t.Fatal(i, result, err)
		}
		state.Cursor = result.Cursor
	}
	body = `{"live_status":2,"live_id":72,"url":"https://example.invalid"}`
	result, err := c.Fetch(context.Background(), state)
	if err != nil || len(result.Posts) != 1 || result.Posts[0].URL != "https://www.showroom-live.com/r/demo-room" || lookups != 1 {
		t.Fatal(result, err, lookups)
	}
	body = `{"live_status":3}`
	if _, err := c.Fetch(context.Background(), state); err == nil {
		t.Fatal("unknown status accepted")
	}
}
