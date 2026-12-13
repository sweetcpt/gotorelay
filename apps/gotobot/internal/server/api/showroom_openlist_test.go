package api

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gotobot/internal/scheduler/queue"
	"gotobot/internal/scheduler/tasks"
)

// TestShowroomOpenListContractProcessServer is a test-only real API process
// used by the SHOWROOM Python bridge contract test. It deliberately starts no
// worker, so accepted tasks cannot reach an uploader or external service.
func TestShowroomOpenListContractProcessServer(t *testing.T) {
	if os.Getenv("GOTOBOT_OPENLIST_CONTRACT_SERVER") != "1" {
		t.Skip("started only by the SHOWROOM cross-process contract test")
	}
	root := os.Getenv("GOTOBOT_OPENLIST_CONTRACT_ROOT")
	if root == "" {
		t.Fatal("GOTOBOT_OPENLIST_CONTRACT_ROOT is required")
	}
	ledger, err := tasks.NewLedger(filepath.Join(root, "ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	server := New(queue.New(4), nil, nil, ledger, "test-token", nil)
	server.SetForwardAllowedRoots([]string{root})
	server.SetShowroomOpenListViaGotoBot(true)
	server.SetPlanner(&multiV1Planner{deliveries: []tasks.Delivery{{
		TargetID: "openlist:archive", Platform: tasks.PlatformOpenList,
		AccountID: "archive", Status: tasks.DeliveryPending, Required: true,
	}}})

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	httpServer := &http.Server{Handler: server.Handler()}
	serveDone := make(chan error, 1)
	go func() { serveDone <- httpServer.Serve(listener) }()
	fmt.Printf("OPENLIST_CONTRACT_ENDPOINT=http://%s/api/v1/tasks\n", listener.Addr().String())

	stopFile := os.Getenv("GOTOBOT_OPENLIST_CONTRACT_STOP")
	if stopFile == "" {
		t.Fatal("GOTOBOT_OPENLIST_CONTRACT_STOP is required")
	}
	for {
		if _, err := os.Stat(stopFile); err == nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	_ = httpServer.Close()
	if err := <-serveDone; err != nil && err != http.ErrServerClosed {
		t.Fatalf("contract server stopped: %v", err)
	}
}

func TestShowroomOpenListDelegationFreezesOnlyExplicitTarget(t *testing.T) {
	server, _, q, _ := newV1Server(t, 4)
	root := t.TempDir()
	media := filepath.Join(root, "recording.mp4")
	if err := os.WriteFile(media, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	server.SetForwardAllowedRoots([]string{root})
	planner := &multiV1Planner{deliveries: []tasks.Delivery{
		{TargetID: "openlist:archive", Platform: tasks.PlatformOpenList, AccountID: "archive", Status: tasks.DeliveryPending},
		{TargetID: "bilibili:main", Platform: tasks.PlatformBilibili, AccountID: "main", Status: tasks.DeliveryPending},
	}}
	server.SetPlanner(planner)
	key := tasks.ShowroomOpenListKey("room", filepath.Base(media))
	post := func(hash, host, idempotencyKey string) *httptest.ResponseRecorder {
		body := fmt.Sprintf(`{"producer_id":"showroom-openlist","route_mode":"showroom_openlist","delivery_target_id":"openlist:archive","payload_class":"media","source_ownership":"external","media_paths":[%q],"source":{"site":"showroom","account":"room","content_id":%q}}`, media, hash)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/tasks", strings.NewReader(body))
		req.RemoteAddr = host
		req.Header.Set("X-Auth-Token", "secret")
		req.Header.Set("Idempotency-Key", idempotencyKey)
		res := httptest.NewRecorder()
		server.Handler().ServeHTTP(res, req)
		return res
	}
	hash := strings.Repeat("a", 64)
	if r := post(hash, "127.0.0.1:1234", key); r.Code != http.StatusForbidden {
		t.Fatalf("disabled: %d %s", r.Code, r.Body)
	}
	server.SetShowroomOpenListViaGotoBot(true)
	if r := post(hash, "192.0.2.1:1234", key); r.Code != http.StatusForbidden {
		t.Fatalf("remote: %d %s", r.Code, r.Body)
	}
	if r := post(hash, "127.0.0.1:1234", key); r.Code != http.StatusAccepted {
		t.Fatalf("create: %d %s", r.Code, r.Body)
	}
	task := <-q.Pop()
	if task.ProducerID != tasks.ShowroomOpenListProducer || len(task.Deliveries) != 1 ||
		task.Deliveries[0].TargetID != "openlist:archive" || task.Deliveries[0].Platform != tasks.PlatformOpenList || !task.Deliveries[0].Required {
		t.Fatalf("unsafe delegation: %+v", task)
	}
	if r := post(hash, "127.0.0.1:1234", key); r.Code != http.StatusOK || decodeTaskResponse(t, r).TaskID != task.ID {
		t.Fatalf("duplicate: %d %s", r.Code, r.Body)
	}
	if r := post(strings.Repeat("b", 64), "127.0.0.1:1234", key); r.Code != http.StatusConflict {
		t.Fatalf("changed source: %d %s", r.Code, r.Body)
	}
	select {
	case duplicate := <-q.Pop():
		t.Fatalf("duplicate queued: %+v", duplicate)
	default:
	}
}

type multiV1Planner struct{ deliveries []tasks.Delivery }

func (p *multiV1Planner) Plan(task tasks.Task) (tasks.Task, error) {
	task.Deliveries = append([]tasks.Delivery(nil), p.deliveries...)
	return task, nil
}

func TestShowroomOpenListDelegationRejectsDisabledOrAmbiguousTarget(t *testing.T) {
	cases := []struct {
		name       string
		deliveries []tasks.Delivery
	}{
		{name: "missing or disabled", deliveries: []tasks.Delivery{{TargetID: "other", Platform: tasks.PlatformOpenList, AccountID: "archive", Status: tasks.DeliveryPending}}},
		{name: "not pending", deliveries: []tasks.Delivery{{TargetID: "openlist:archive", Platform: tasks.PlatformOpenList, AccountID: "archive", Status: tasks.DeliveryFailed}}},
		{name: "dependency remains required", deliveries: []tasks.Delivery{{TargetID: "openlist:archive", Platform: tasks.PlatformOpenList, AccountID: "archive", Status: tasks.DeliveryPending, DependsOn: []string{"telegram:main"}}}},
		{name: "ambiguous", deliveries: []tasks.Delivery{
			{TargetID: "openlist:archive", Platform: tasks.PlatformOpenList, AccountID: "archive", Status: tasks.DeliveryPending},
			{TargetID: "openlist:other", Platform: tasks.PlatformOpenList, AccountID: "other", Status: tasks.DeliveryPending},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server, _, q, _ := newV1Server(t, 4)
			root := t.TempDir()
			media := filepath.Join(root, "recording.mp4")
			if err := os.WriteFile(media, []byte("fixture"), 0600); err != nil {
				t.Fatal(err)
			}
			server.SetForwardAllowedRoots([]string{root})
			server.SetShowroomOpenListViaGotoBot(true)
			server.SetPlanner(&multiV1Planner{deliveries: tc.deliveries})
			key := tasks.ShowroomOpenListKey("room", filepath.Base(media))
			body := fmt.Sprintf(`{"producer_id":"showroom-openlist","route_mode":"showroom_openlist","delivery_target_id":"openlist:archive","media_paths":[%q],"source":{"site":"showroom","account":"room","content_id":"%s"}}`, media, strings.Repeat("a", 64))
			req := httptest.NewRequest(http.MethodPost, "/api/v1/tasks", strings.NewReader(body))
			req.RemoteAddr = "127.0.0.1:1234"
			req.Header.Set("X-Auth-Token", "secret")
			req.Header.Set("Idempotency-Key", key)
			res := httptest.NewRecorder()
			server.Handler().ServeHTTP(res, req)
			if res.Code != http.StatusUnprocessableEntity {
				t.Fatalf("status=%d body=%s", res.Code, res.Body)
			}
			select {
			case got := <-q.Pop():
				t.Fatalf("invalid task queued: %+v", got)
			default:
			}
		})
	}
}
