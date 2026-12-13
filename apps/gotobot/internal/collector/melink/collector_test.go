package melink

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gotobot/internal/collector"
)

func TestCollectorUsesRoomCursorAndDoesNotRepeatMessages(t *testing.T) {
	var chatCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/user/v2/talk-room":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"talkRooms": []any{
				map[string]any{"id": 7, "name": "Room", "isAccessible": true},
			}}})
		case "/user/v2/chat/7":
			call := chatCalls.Add(1)
			messages := []any{
				map[string]any{"id": "2", "postedDate": "2026-08-08T10:02:00Z", "textContent": "second"},
			}
			if call == 1 {
				messages = append([]any{map[string]any{"id": "1", "postedDate": "2026-08-08T10:01:00Z", "textContent": "first"}}, messages...)
			} else {
				messages = append(messages, map[string]any{"id": "3", "postedDate": "2026-08-08T10:03:00Z", "textContent": "third", "chatMedia": []any{
					map[string]any{"id": "m-3", "fileExtension": "jpg", "url": "https://media.invalid/signed"},
				}})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": messages, "nextPageId": 0})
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
	collector, err := NewCollector(CollectorConfig{AccountID: "account-1", Client: client, Now: func() time.Time { return time.Date(2026, 8, 8, 10, 4, 0, 0, time.UTC) }})
	if err != nil {
		t.Fatalf("NewCollector: %v", err)
	}

	first, err := collector.Fetch(context.Background(), collectors.CollectorState{})
	if err != nil {
		t.Fatalf("first Fetch: %v", err)
	}
	if len(first.Posts) != 2 || first.Posts[0].Source.Account != "7" || first.Posts[0].ExternalKey() != "melink:7:1" {
		t.Fatalf("first posts = %#v", first.Posts)
	}
	if len(first.Posts[1].Media) != 0 {
		t.Fatalf("first post unexpectedly has media = %#v", first.Posts[1].Media)
	}

	second, err := collector.Fetch(context.Background(), collectors.CollectorState{Cursor: first.Cursor, BaselineReady: true})
	if err != nil {
		t.Fatalf("second Fetch: %v", err)
	}
	if len(second.Posts) != 1 || second.Posts[0].Source.ContentID != "3" || len(second.Posts[0].Media) != 1 {
		t.Fatalf("second posts = %#v", second.Posts)
	}
	if second.Posts[0].Media[0].URL != "https://media.invalid/signed" {
		t.Fatalf("media candidate = %#v", second.Posts[0].Media[0])
	}
	if first.Cursor == second.Cursor {
		t.Fatal("cursor did not advance")
	}
}

func TestSharedLINKLoginRoomGateStopsOnlyDisabledRoomWithoutAdvancingCursor(t *testing.T) {
	var maximumID atomic.Int32
	maximumID.Store(1)
	var disabled atomic.Bool
	chatCalls := map[string]int{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/user/v2/talk-room":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"talkRooms": []any{
				map[string]any{"id": 10, "isAccessible": true},
				map[string]any{"id": 20, "isAccessible": true},
			}}})
		case "/user/v2/chat/10", "/user/v2/chat/20":
			chatCalls[r.URL.Path]++
			messages := []any{}
			for id := maximumID.Load(); id >= 1; id-- {
				messages = append(messages, map[string]any{
					"id":          id,
					"postedDate":  time.Date(2026, 8, 8, 10, int(id), 0, 0, time.UTC).Format(time.RFC3339),
					"textContent": "message",
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": messages, "nextPageId": 0})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, err := NewClient(Config{APIBaseURL: server.URL, HTTPClient: server.Client(),
		AccessToken: "access", DeviceUUID: "device-1", MinInterval: 0})
	if err != nil {
		t.Fatal(err)
	}
	collector, err := NewCollector(CollectorConfig{AccountID: "shared-login", Client: client, RoomIDs: []string{"10", "20"}})
	if err != nil {
		t.Fatal(err)
	}
	collector.SetRoomPollingGate(func(platform, roomID string) error {
		if platform != "melink" {
			return errors.New("wrong_link_service")
		}
		if roomID == "10" && disabled.Load() {
			return errors.New("registry_disabled")
		}
		return nil
	})
	if !collector.RoomPollingConfigured("melink", "10") ||
		collector.RoomPollingConfigured("melink", "not-configured") ||
		collector.RoomPollingConfigured("joylink", "10") {
		t.Fatal("room membership collided with login or another LINK platform")
	}
	first, err := collector.Fetch(context.Background(), collectors.CollectorState{})
	if err != nil || len(first.Posts) != 2 {
		t.Fatalf("first room scan posts=%d err=%v", len(first.Posts), err)
	}
	var firstCursor sourceCursor
	if err := json.Unmarshal([]byte(first.Cursor), &firstCursor); err != nil {
		t.Fatal(err)
	}
	disabled.Store(true)
	maximumID.Store(2)
	beforeRoom10 := chatCalls["/user/v2/chat/10"]
	second, err := collector.Fetch(context.Background(), collectors.CollectorState{Cursor: first.Cursor, BaselineReady: true})
	if err != nil || len(second.Posts) != 1 || second.Posts[0].Source.Account != "20" ||
		chatCalls["/user/v2/chat/10"] != beforeRoom10 {
		t.Fatalf("disabling room 10 affected sibling or still fetched disabled room: posts=%+v calls=%v err=%v", second.Posts, chatCalls, err)
	}
	var secondCursor sourceCursor
	if err := json.Unmarshal([]byte(second.Cursor), &secondCursor); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(firstCursor.Rooms["10"], secondCursor.Rooms["10"]) {
		t.Fatal("disabled room cursor advanced, losing unseen messages")
	}
	disabled.Store(false)
	maximumID.Store(3)
	third, err := collector.Fetch(context.Background(), collectors.CollectorState{Cursor: second.Cursor, BaselineReady: true})
	if err != nil {
		t.Fatal(err)
	}
	room10, room20 := 0, 0
	for _, post := range third.Posts {
		if post.Source.Account == "10" {
			room10++
		}
		if post.Source.Account == "20" {
			room20++
		}
	}
	if room10 != 2 || room20 != 1 {
		t.Fatalf("reenabled room did not catch up its own unseen messages: 10=%d 20=%d", room10, room20)
	}
	// Same login re-created after restart; the existing per-room cursor still
	// prevents duplicate submissions with no second login or new DB.
	restarted, err := NewCollector(CollectorConfig{AccountID: "shared-login", Client: client, RoomIDs: []string{"10", "20"}})
	if err != nil {
		t.Fatal(err)
	}
	restarted.SetRoomPollingGate(func(platform, roomID string) error { return nil })
	last, err := restarted.Fetch(context.Background(), collectors.CollectorState{Cursor: third.Cursor, BaselineReady: true})
	if err != nil || len(last.Posts) != 0 {
		t.Fatalf("restart repeated LINK content: posts=%d err=%v", len(last.Posts), err)
	}
	// Explicit operator history replay remains possible even while ordinary
	// polling for room 10 is disabled; it does not alter the live cursor.
	disabled.Store(true)
	history, err := collector.FetchHistorySince(context.Background(), time.Date(2026, 8, 8, 10, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	foundDisabledRoom := false
	for _, post := range history.Posts {
		if post.Source.Account == "10" {
			foundDisabledRoom = true
		}
	}
	if !foundDisabledRoom {
		t.Fatal("explicit room replay was inadvertently disabled")
	}
}

func TestCollectorRejectsConfiguredRoomMissingFromTalkRoomList(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user/v2/talk-room" {
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"talkRooms": []any{
				map[string]any{"id": 43, "isAccessible": true},
			}}})
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	client, err := NewClient(Config{APIBaseURL: server.URL, HTTPClient: server.Client(), AccessToken: "access", DeviceUUID: "device-1", MinInterval: 0})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	collector, err := NewCollector(CollectorConfig{AccountID: "account-1", Client: client, RoomIDs: []string{"46"}})
	if err != nil {
		t.Fatalf("NewCollector: %v", err)
	}
	if _, err := collector.Fetch(context.Background(), collectors.CollectorState{}); err == nil || !strings.Contains(err.Error(), "LINK configured room 46") {
		t.Fatalf("missing configured room error = %v", err)
	}
}

func TestDisabledSharedLINKRoomMissingFromCatalogDoesNotBlockSibling(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/user/v2/talk-room":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"talkRooms": []any{
				map[string]any{"id": 20, "isAccessible": true},
			}}})
		case "/user/v2/chat/20":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{
				map[string]any{"id": "200", "textContent": "active room"},
			}, "nextPageId": 0})
		default:
			t.Fatalf("disabled or unknown room was fetched: %s", r.URL.Path)
		}
	}))
	defer server.Close()
	client, err := NewClient(Config{APIBaseURL: server.URL, HTTPClient: server.Client(),
		AccessToken: "access", DeviceUUID: "device-1"})
	if err != nil {
		t.Fatal(err)
	}
	collector, err := NewCollector(CollectorConfig{AccountID: "shared-login", Client: client, RoomIDs: []string{"10", "20"}})
	if err != nil {
		t.Fatal(err)
	}
	collector.SetRoomPollingGate(func(platform, roomID string) error {
		if roomID == "10" {
			return errors.New("registry_disabled")
		}
		return nil
	})
	got, err := collector.Fetch(context.Background(), collectors.CollectorState{})
	if err != nil || len(got.Posts) != 1 || got.Posts[0].Source.Account != "20" {
		t.Fatalf("disabled room absent from catalog blocked healthy room: posts=%+v err=%v", got.Posts, err)
	}
	var cursor sourceCursor
	if err := json.Unmarshal([]byte(got.Cursor), &cursor); err != nil {
		t.Fatal(err)
	}
	if _, exists := cursor.Rooms["10"]; exists {
		t.Fatal("disabled absent room acquired a new cursor")
	}
}

func TestCollectorRestoresPaginationCursorWithinRoom(t *testing.T) {
	var seenStartIDs []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user/v2/talk-room" {
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"talkRooms": []any{map[string]any{"id": 7, "isAccessible": true}}}})
			return
		}
		if r.URL.Path != "/user/v2/chat/7" {
			http.NotFound(w, r)
			return
		}
		seenStartIDs = append(seenStartIDs, r.URL.Query().Get("pageStartId"))
		if r.URL.Query().Get("pageStartId") == "0" {
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"id": "1", "textContent": "one"}}, "nextPageId": 42})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"id": "2", "textContent": "two"}}, "nextPageId": 0})
	}))
	defer server.Close()
	client, err := NewClient(Config{APIBaseURL: server.URL, HTTPClient: server.Client(), AccessToken: "access", DeviceUUID: "device-1", MinInterval: 0})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	collector, err := NewCollector(CollectorConfig{AccountID: "account-1", Client: client})
	if err != nil {
		t.Fatalf("NewCollector: %v", err)
	}
	result, err := collector.Fetch(context.Background(), collectors.CollectorState{})
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if len(result.Posts) != 2 || len(seenStartIDs) != 2 || seenStartIDs[0] != "0" || seenStartIDs[1] != "42" {
		t.Fatalf("posts=%d pageStartIDs=%v", len(result.Posts), seenStartIDs)
	}
	var cursor sourceCursor
	if err := json.Unmarshal([]byte(result.Cursor), &cursor); err != nil {
		t.Fatalf("decode cursor: %v", err)
	}
	if cursor.Rooms["7"].LastPageStartID != 42 {
		t.Fatalf("room cursor = %#v", cursor.Rooms["7"])
	}
}

func TestCollectorRejectsCorruptCursor(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user/v2/talk-room" {
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"talkRooms": []any{}}})
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	client, err := NewClient(Config{APIBaseURL: server.URL, HTTPClient: server.Client(), AccessToken: "access", DeviceUUID: "device-1", MinInterval: 0})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	collector, err := NewCollector(CollectorConfig{AccountID: "account-1", Client: client})
	if err != nil {
		t.Fatalf("NewCollector: %v", err)
	}
	if _, err := collector.Fetch(context.Background(), collectors.CollectorState{Cursor: "not-json"}); err == nil {
		t.Fatal("corrupt cursor was silently reset")
	}
}

func TestCollectorEnumeratesTalkRoomPagesUntilEmpty(t *testing.T) {
	var pages []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/user/v2/talk-room":
			page := r.URL.Query().Get("page")
			pages = append(pages, page)
			switch page {
			case "1":
				_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"talkRooms": []any{map[string]any{"id": 1, "isAccessible": true}}}})
			case "2":
				_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"talkRooms": []any{map[string]any{"id": 2, "isAccessible": true}}}})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"talkRooms": []any{}}})
			}
		case "/user/v2/chat/1", "/user/v2/chat/2":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{}, "nextPageId": 0})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, err := NewClient(Config{APIBaseURL: server.URL, HTTPClient: server.Client(), AccessToken: "access", DeviceUUID: "device-1"})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	collector, err := NewCollector(CollectorConfig{AccountID: "account", Client: client, MaxPages: 5})
	if err != nil {
		t.Fatalf("NewCollector: %v", err)
	}
	if _, err := collector.Fetch(context.Background(), collectors.CollectorState{}); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if got, want := strings.Join(pages, ","), "1,2,3"; got != want {
		t.Fatalf("talk-room pages = %q, want %q", got, want)
	}
}

func TestCollectorFetchHistoryUsesDedicatedRequestBudget(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/user/v2/talk-room":
			if r.URL.Query().Get("page") == "1" {
				_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"talkRooms": []any{map[string]any{"id": 7, "isAccessible": true}}}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"talkRooms": []any{}}})
		case "/user/v2/chat/7":
			switch r.URL.Query().Get("pageStartId") {
			case "0":
				_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"id": "1", "textContent": "one"}}, "nextPageId": 11})
			case "11":
				_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"id": "2", "textContent": "two"}}, "nextPageId": 22})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"id": "3", "textContent": "three"}}, "nextPageId": 0})
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, err := NewClient(Config{APIBaseURL: server.URL, HTTPClient: server.Client(), AccessToken: "access", DeviceUUID: "device-1", MinInterval: 0, MaxRequestsPerRun: 2})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	collector, err := NewCollector(CollectorConfig{AccountID: "account", Client: client})
	if err != nil {
		t.Fatalf("NewCollector: %v", err)
	}
	result, err := collector.FetchHistory(context.Background())
	if err != nil {
		t.Fatalf("FetchHistory: %v", err)
	}
	if got, want := len(result.Posts), 3; got != want {
		t.Fatalf("history posts = %d, want %d", got, want)
	}
}

func TestCollectorFetchHistoryDoesNotCarryLatestDateFilterIntoOlderPages(t *testing.T) {
	var dateSearchInSecs []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/user/v2/talk-room":
			if r.URL.Query().Get("page") == "1" {
				_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"talkRooms": []any{map[string]any{"id": 7, "isAccessible": true}}}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"talkRooms": []any{}}})
		case "/user/v2/chat/7":
			dateSearchInSecs = append(dateSearchInSecs, r.URL.Query().Get("dateSearchInSecs"))
			if r.URL.Query().Get("pageStartId") == "0" {
				_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"id": 2, "postedDate": 200, "textContent": "newer"}}, "nextPageId": 2})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"id": 1, "postedDate": 100, "textContent": "older"}}, "nextPageId": 0})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := NewClient(Config{APIBaseURL: server.URL, HTTPClient: server.Client(), AccessToken: "access", DeviceUUID: "device-1", MinInterval: 0})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	collector, err := NewCollector(CollectorConfig{AccountID: "account-1", Client: client})
	if err != nil {
		t.Fatalf("NewCollector: %v", err)
	}
	result, err := collector.FetchHistory(context.Background())
	if err != nil {
		t.Fatalf("FetchHistory: %v", err)
	}
	if len(result.Posts) != 2 || len(dateSearchInSecs) < 2 {
		t.Fatalf("history posts=%d dateSearchInSecs=%v", len(result.Posts), dateSearchInSecs)
	}
	for _, value := range dateSearchInSecs {
		if value != "0" {
			t.Fatalf("history dateSearchInSecs=%v, want all zero", dateSearchInSecs)
		}
	}
}

func TestCollectorFetchHistorySinceStopsAtCutoffAndKeepsEqualTimestamp(t *testing.T) {
	var pageStarts []string
	var dateSearch []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/user/v2/talk-room":
			if r.URL.Query().Get("page") == "1" {
				_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"talkRooms": []any{map[string]any{"id": 7, "isAccessible": true}}}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"talkRooms": []any{}}})
		case "/user/v2/chat/7":
			start := r.URL.Query().Get("pageStartId")
			pageStarts = append(pageStarts, start)
			dateSearch = append(dateSearch, r.URL.Query().Get("dateSearchInSecs"))
			if start == "0" {
				_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"id": 5, "postedDate": 200, "textContent": "after cutoff"}, map[string]any{"id": 4, "postedDate": 150, "textContent": "after cutoff"}}, "nextPageId": 99})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"id": 3, "postedDate": 100, "textContent": "at cutoff"}, map[string]any{"id": 2, "postedDate": 99, "textContent": "before cutoff"}}, "nextPageId": 0})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, err := NewClient(Config{APIBaseURL: server.URL, HTTPClient: server.Client(), AccessToken: "access", DeviceUUID: "device-1", MinInterval: 0})
	if err != nil {
		t.Fatal(err)
	}
	collector, err := NewCollector(CollectorConfig{Platform: ServiceJOYLink, AccountID: "account-1", Client: client, RoomIDs: []string{"7"}, PageSize: 2})
	if err != nil {
		t.Fatal(err)
	}
	cutoff := time.Unix(100, 0).UTC()
	result, err := collector.FetchHistorySince(context.Background(), cutoff)
	if err != nil {
		t.Fatalf("FetchHistorySince: %v", err)
	}
	if got := strings.Join(pageStarts, ","); got != "0,99" {
		t.Fatalf("history page starts = %s, want only pages through the cutoff", got)
	}
	if len(dateSearch) != 2 || dateSearch[0] != "100" || dateSearch[1] != "100" {
		t.Fatalf("dateSearchInSecs = %#v, want stable cutoff 100", dateSearch)
	}
	if len(result.Posts) != 3 || result.Posts[2].PublishedAt.Before(cutoff) {
		t.Fatalf("cutoff posts = %#v, want 3 posts including timestamp equal to cutoff", result.Posts)
	}
}

func TestCollectorFetchHistoryContinuesFromOldestMessageWhenNextPageIsZero(t *testing.T) {
	var pageStartIDs []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/user/v2/talk-room":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"talkRooms": []any{
				map[string]any{"id": 7, "isAccessible": true},
			}}})
		case "/user/v2/chat/7":
			start := r.URL.Query().Get("pageStartId")
			pageStartIDs = append(pageStartIDs, start)
			if start == "0" {
				_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{
					map[string]any{"id": 3, "postedDate": 1786327200, "textContent": "newer"},
					map[string]any{"id": 2, "postedDate": 1786323600, "textContent": "older"},
				}, "nextPageId": 50})
				return
			}
			if start == "2" {
				_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{
					map[string]any{"id": 1, "postedDate": 1786320000, "textContent": "oldest"},
				}, "nextPageId": 0})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{}, "nextPageId": 0})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := NewClient(Config{APIBaseURL: server.URL, HTTPClient: server.Client(), AccessToken: "access", DeviceUUID: "device-1", MinInterval: 0})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	collector, err := NewCollector(CollectorConfig{AccountID: "account-1", Client: client})
	if err != nil {
		t.Fatalf("NewCollector: %v", err)
	}
	result, err := collector.FetchHistory(context.Background())
	if err != nil {
		t.Fatalf("FetchHistory: %v", err)
	}
	if len(result.Posts) != 3 || strings.Join(pageStartIDs, ",") != "0,50,2,1" {
		t.Fatalf("history posts=%d pageStartIDs=%v", len(result.Posts), pageStartIDs)
	}
}
