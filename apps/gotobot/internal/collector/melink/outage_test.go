package melink

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"gotobot/internal/collector"
)

func TestOutagePollDrainsMoreThanSixtyPagesWithFixedBoundary(t *testing.T) {
	var filters []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user/v2/talk-room" {
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"talkRooms": []any{map[string]any{"id": 7, "isAccessible": true}}}})
			return
		}
		filters = append(filters, r.URL.Query().Get("dateSearchInSecs"))
		start, _ := strconv.Atoi(r.URL.Query().Get("pageStartId"))
		if start == 0 {
			start = 76
		}
		id := start - 1
		messages := []any{}
		if id > 0 {
			messages = append(messages, map[string]any{"id": id, "postedDate": 100 + id, "textContent": strconv.Itoa(id)})
		}
		// Simulate the server omitting its cursor even though the full page has older history.
		_ = json.NewEncoder(w).Encode(map[string]any{"data": messages, "nextPageId": 0})
	}))
	defer server.Close()
	client, err := NewClient(Config{APIBaseURL: server.URL, AccessToken: "test", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	c, err := NewCollector(CollectorConfig{AccountID: "test", Client: client, RoomIDs: []string{"7"}, PageSize: 1})
	if err != nil {
		t.Fatal(err)
	}
	result, err := c.Fetch(context.Background(), collectors.CollectorState{BaselineReady: true, Cursor: `{"rooms":{"7":{"latest_published_at":"1970-01-01T00:01:40Z"}}}`})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Posts) != 75 {
		t.Fatalf("drained %d messages, want 75", len(result.Posts))
	}
	for i, post := range result.Posts {
		if post.Source.ContentID != strconv.Itoa(i+1) {
			t.Fatalf("not oldest first at %d: %s", i, post.Source.ContentID)
		}
	}
	for _, filter := range filters {
		if filter != "100" {
			t.Fatalf("lower bound advanced while paging: %v", filters)
		}
	}
}

func TestOutagePageLimitCannotCommitPartialCursor(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user/v2/talk-room" {
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"talkRooms": []any{map[string]any{"id": 7, "isAccessible": true}}}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"id": 50, "postedDate": 500}}, "nextPageId": 40})
	}))
	defer server.Close()
	client, _ := NewClient(Config{APIBaseURL: server.URL, AccessToken: "test", HTTPClient: server.Client()})
	c, _ := NewCollector(CollectorConfig{AccountID: "test", Client: client, RoomIDs: []string{"7"}, MaxPages: 1})
	result, err := c.Fetch(context.Background(), collectors.CollectorState{BaselineReady: true})
	if err == nil || !strings.Contains(err.Error(), "page limit") || result.Cursor != "" || len(result.Posts) != 0 {
		t.Fatalf("partial backlog committed: cursor=%q posts=%d err=%v", result.Cursor, len(result.Posts), err)
	}
}

func TestOutageFixedBoundaryRegression(t *testing.T) {
	var filters []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user/v2/talk-room" {
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"talkRooms": []any{map[string]any{"id": 7, "isAccessible": true}}}})
			return
		}
		filter := r.URL.Query().Get("dateSearchInSecs")
		filters = append(filters, filter)
		id, next := 3, 2
		if r.URL.Query().Get("pageStartId") != "0" {
			id, next = 2, 0
		}
		messages := []any{}
		if filter == "100" {
			messages = append(messages, map[string]any{"id": id, "postedDate": id * 100, "textContent": "original"})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": messages, "nextPageId": next})
	}))
	defer server.Close()
	client, _ := NewClient(Config{APIBaseURL: server.URL, AccessToken: "test", HTTPClient: server.Client()})
	c, _ := NewCollector(CollectorConfig{AccountID: "test", Client: client})
	raw, _ := json.Marshal(sourceCursor{Rooms: map[string]roomCursor{"7": {LatestPublishedAt: time.Unix(100, 0)}}})
	result, err := c.Fetch(context.Background(), collectors.CollectorState{BaselineReady: true, Cursor: string(raw)})
	if err != nil || len(result.Posts) != 2 {
		t.Fatalf("missing outage messages: count=%d filters=%v err=%v", len(result.Posts), filters, err)
	}
}

func TestOutageCursorRemembersNewestIDsAfterLargeDescendingPage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user/v2/talk-room" {
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"talkRooms": []any{map[string]any{"id": 7, "isAccessible": true}}}})
			return
		}
		messages := []any{}
		if r.URL.Query().Get("pageStartId") == "0" {
			for id := 600; id >= 1; id-- {
				messages = append(messages, map[string]any{"id": id, "postedDate": 100 + id})
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": messages, "nextPageId": 0})
	}))
	defer server.Close()
	client, _ := NewClient(Config{APIBaseURL: server.URL, AccessToken: "test", HTTPClient: server.Client()})
	c, _ := NewCollector(CollectorConfig{AccountID: "test", Client: client})
	result, err := c.Fetch(context.Background(), collectors.CollectorState{BaselineReady: true})
	if err != nil {
		t.Fatal(err)
	}
	cursor, _ := decodeCursor(result.Cursor)
	ids := cursor.Rooms["7"].SeenIDs
	if len(ids) != 512 || ids[len(ids)-1] != "600" {
		t.Fatalf("cursor retained old IDs instead of newest: count=%d last=%s", len(ids), ids[len(ids)-1])
	}
}
