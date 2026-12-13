package ops

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

func TestStoreRetainsNewestEvents(t *testing.T) {
	store, err := NewStore(filepath.Join(t.TempDir(), "events.jsonl"), 2)
	if err != nil {
		t.Fatal(err)
	}
	for _, subject := range []string{"first", "second", "third"} {
		if err := store.Add(Event{Source: "x", Subject: subject, Stage: "discovered", Status: "ok"}); err != nil {
			t.Fatal(err)
		}
	}
	events := store.Events(10)
	if len(events) != 2 || events[0].Subject != "third" || events[1].Subject != "second" {
		t.Fatalf("retained events = %#v, want third then second", events)
	}
}

func TestDashboardRejectsBadEventToken(t *testing.T) {
	store, err := NewStore(filepath.Join(t.TempDir(), "events.jsonl"), 10)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	NewDashboard(store, "event-secret").Register(mux)
	body, _ := json.Marshal(Event{Source: "instagram", Subject: "示例成员10", Stage: "forwarded", Status: "ok"})
	req := httptest.NewRequest(http.MethodPost, "/api/events", bytes.NewReader(body))
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, req)
	if res.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", res.Code, http.StatusUnauthorized)
	}
	req = httptest.NewRequest(http.MethodPost, "/api/events", bytes.NewReader(body))
	req.Header.Set("X-Ops-Token", "event-secret")
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, req)
	if res.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want %d", res.Code, http.StatusAccepted)
	}
}
