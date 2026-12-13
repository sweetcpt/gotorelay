package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"gotobot/internal/scheduler/queue"
	"gotobot/internal/scheduler/tasks"
)

func TestShowroomIntegrationLifecycleIsLoopbackTokenBoundAndIdempotent(t *testing.T) {
	ledger, err := tasks.NewLedger(filepath.Join(t.TempDir(), "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	server := New(queue.New(1), nil, nil, ledger, "legacy", nil)
	server.SetIntegrationToken("integration-secret")
	httpServer := httptest.NewServer(server.Handler())
	defer httpServer.Close()

	body := `{"recording_id":"rec-api-1","room_key":"room_demo_28","room_name":"Demo","file_name":"room_demo_28_20260719_110000.mp4"}`
	request := func(method, path, payload, token string) *http.Response {
		req, reqErr := http.NewRequest(method, httpServer.URL+path, strings.NewReader(payload))
		if reqErr != nil {
			t.Fatal(reqErr)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Integration-Token", token)
		res, reqErr := http.DefaultClient.Do(req)
		if reqErr != nil {
			t.Fatal(reqErr)
		}
		return res
	}

	if res := request(http.MethodPost, "/integrations/showroom/v1/recordings", body, "wrong"); res.StatusCode != http.StatusUnauthorized {
		res.Body.Close()
		t.Fatalf("wrong token status=%d", res.StatusCode)
	} else {
		res.Body.Close()
	}
	for i := 0; i < 2; i++ {
		res := request(http.MethodPost, "/integrations/showroom/v1/recordings", body, "integration-secret")
		if want := http.StatusCreated; res.StatusCode != want && res.StatusCode != http.StatusOK {
			t.Fatalf("create status=%d body=%s", res.StatusCode, readBody(res))
		}
		res.Body.Close()
	}

	event := `{"event_id":"evt-api-1","state":"recording","at":"2026-07-19T03:01:00Z"}`
	for i := 0; i < 2; i++ {
		res := request(http.MethodPost, "/integrations/showroom/v1/recordings/rec-api-1/events", event, "integration-secret")
		if res.StatusCode != http.StatusOK {
			t.Fatalf("event status=%d body=%s", res.StatusCode, readBody(res))
		}
		res.Body.Close()
	}
	ready := `{"event_id":"evt-api-2","state":"file_ready","file_name":"room_demo_28_20260719_110000.mp4","size_bytes":10}`
	res := request(http.MethodPost, "/integrations/showroom/v1/recordings/rec-api-1/events", ready, "integration-secret")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("ready status=%d body=%s", res.StatusCode, readBody(res))
	}
	res.Body.Close()

	claim := `{"recording_id":"rec-api-1","delivery_id":"telegram:main","worker_id":"fake-tg","lease_seconds":60}`
	res = request(http.MethodPost, "/integrations/showroom/v1/deliveries/claim", claim, "integration-secret")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("claim status=%d body=%s", res.StatusCode, readBody(res))
	}
	res.Body.Close()
	complete := `{"recording_id":"rec-api-1","delivery_id":"telegram:main","worker_id":"fake-tg","outcome":"success","external_id":"msg-1","external_url":"https://t.me/c/1"}`
	res = request(http.MethodPost, "/integrations/showroom/v1/deliveries/telegram:main/complete", complete, "integration-secret")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("complete status=%d body=%s", res.StatusCode, readBody(res))
	}
	res.Body.Close()

	res = request(http.MethodPost, "/integrations/showroom/v1/deliveries/claim", `{"recording_id":"rec-api-1","delivery_id":"bilibili:default","worker_id":"fake-bili","lease_seconds":60}`, "integration-secret")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("bili claim status=%d body=%s", res.StatusCode, readBody(res))
	}
	res.Body.Close()

	record, found := ledger.Get("rec-api-1")
	if !found || record.P3 == nil || record.P3.RetentionUntil.IsZero() {
		t.Fatalf("record=%#v", record)
	}
}

func readBody(res *http.Response) string {
	var value any
	if err := json.NewDecoder(res.Body).Decode(&value); err != nil {
		return err.Error()
	}
	data, _ := json.Marshal(value)
	return string(data)
}
