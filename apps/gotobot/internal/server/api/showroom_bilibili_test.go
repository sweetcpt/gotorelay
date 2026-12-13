package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gotobot/internal/scheduler/tasks"
)

func TestShowroomBilibiliDelegation(t *testing.T) {
	server, _, q, _ := newV1Server(t, 4)
	root := t.TempDir()
	media := filepath.Join(root, "recording.mp4")
	if err := os.WriteFile(media, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	server.SetForwardAllowedRoots([]string{root})
	key := tasks.ShowroomBilibiliKey("room", filepath.Base(media))
	planner := &countingV1Planner{delivery: tasks.Delivery{
		TargetID: "bilibili:main", Platform: tasks.PlatformBilibili, AccountID: "main",
		Status: tasks.DeliveryPending,
	}}
	server.SetPlanner(planner)
	post := func(hash, host, k string) *httptest.ResponseRecorder {
		body := fmt.Sprintf(`{"producer_id":"showroom-bilibili","route_mode":"showroom_bilibili","payload_class":"media","source_ownership":"external","media_paths":[%q],"source":{"site":"showroom","account":"room","content_id":%q}}`, media, hash)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/tasks", strings.NewReader(body))
		req.RemoteAddr = host
		req.Header.Set("X-Auth-Token", "secret")
		req.Header.Set("Idempotency-Key", k)
		res := httptest.NewRecorder()
		server.Handler().ServeHTTP(res, req)
		return res
	}
	hash := strings.Repeat("a", 64)
	if r := post(hash, "127.0.0.1:1234", key); r.Code != 403 {
		t.Fatalf("disabled: %d %s", r.Code, r.Body)
	}
	server.SetShowroomBilibiliViaGotoBot(true)
	if r := post(hash, "192.0.2.1:1234", key); r.Code != 403 {
		t.Fatalf("remote: %d %s", r.Code, r.Body)
	}
	if r := post(hash, "127.0.0.1:1234", "wrong"); r.Code != 400 {
		t.Fatalf("key: %d %s", r.Code, r.Body)
	}
	r := post(hash, "127.0.0.1:1234", key)
	if r.Code != 202 {
		t.Fatalf("create: %d %s", r.Code, r.Body)
	}
	first := decodeTaskResponse(t, r)
	task := <-q.Pop()
	if task.ID != first.TaskID || len(task.Deliveries) != 1 || task.Deliveries[0].Platform != tasks.PlatformBilibili || !task.Deliveries[0].Required {
		t.Fatalf("unsafe delegation: %+v", task)
	}
	if r := post(hash, "127.0.0.1:1234", key); r.Code != 200 || decodeTaskResponse(t, r).TaskID != first.TaskID {
		t.Fatalf("duplicate: %d %s", r.Code, r.Body)
	}
	if r := post(strings.Repeat("b", 64), "127.0.0.1:1234", key); r.Code != 409 {
		t.Fatalf("changed source: %d %s", r.Code, r.Body)
	}
	select {
	case duplicate := <-q.Pop():
		t.Fatalf("duplicate queued: %+v", duplicate)
	default:
	}
}
