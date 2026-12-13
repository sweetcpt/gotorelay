package qqlink

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func TestGatewayReadyHeartbeatAndDisconnect(t *testing.T) {
	var srv *httptest.Server
	heartbeat := make(chan struct{}, 1)
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			_, _ = w.Write([]byte(`{"access_token":"gateway-test-token","expires_in":"7200"}`))
		case "/gateway/bot":
			_ = json.NewEncoder(w).Encode(map[string]string{"url": "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"})
		case "/ws":
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.CloseNow()
			ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
			defer cancel()
			_ = wsjson.Write(ctx, conn, map[string]any{"op": 10, "d": map[string]int{"heartbeat_interval": 1000}})
			var identify struct {
				Op int `json:"op"`
				D  struct {
					Token   string `json:"token"`
					Intents int    `json:"intents"`
				} `json:"d"`
			}
			if wsjson.Read(ctx, conn, &identify) != nil || identify.Op != 2 || identify.D.Token != "QQBot gateway-test-token" || identify.D.Intents != 1<<25 {
				t.Error("gateway identify mismatch")
				return
			}
			_ = wsjson.Write(ctx, conn, map[string]any{"op": 0, "s": 1, "t": "READY", "d": map[string]any{}})
			var beat struct {
				Op int   `json:"op"`
				D  int64 `json:"d"`
			}
			if wsjson.Read(ctx, conn, &beat) != nil || beat.Op != 1 || beat.D != 1 {
				t.Error("heartbeat sequence mismatch")
				return
			}
			_ = wsjson.Write(ctx, conn, map[string]int{"op": 11})
			heartbeat <- struct{}{}
			<-ctx.Done()
		default:
			t.Error("unexpected gateway endpoint")
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	c := NewClient(Config{AppID: "app", Secret: "secret", Group: "bound"})
	c.base = srv.URL
	c.authURL = srv.URL + "/token"
	var ready atomic.Bool
	g := &Gateway{client: c, path: filepath.Join(t.TempDir(), "gateway-status.json"), ready: &ready, allowTestWS: true}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- g.connect(ctx) }()
	select {
	case <-heartbeat:
	case <-time.After(5 * time.Second):
		t.Fatal("no heartbeat")
	}
	if !ready.Load() {
		t.Fatal("READY not exposed")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("gateway failed to stop")
	}
	if ready.Load() {
		t.Fatal("stale online status after disconnect")
	}
}

func TestGatewayCapturesOnlyConfiguredGroupBindingCommand(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			_, _ = w.Write([]byte(`{"access_token":"gateway-test-token","expires_in":"7200"}`))
		case "/gateway/bot":
			_ = json.NewEncoder(w).Encode(map[string]string{"url": "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"})
		case "/ws":
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.CloseNow()
			ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
			defer cancel()
			_ = wsjson.Write(ctx, conn, map[string]any{"op": 10, "d": map[string]int{"heartbeat_interval": 120000}})
			var identify struct {
				Op int `json:"op"`
			}
			if wsjson.Read(ctx, conn, &identify) != nil || identify.Op != 2 {
				t.Error("gateway identify missing")
				return
			}
			_ = wsjson.Write(ctx, conn, map[string]any{"op": 0, "s": 1, "t": "READY", "d": map[string]any{}})
			_ = wsjson.Write(ctx, conn, map[string]any{"op": 0, "s": 2, "t": "GROUP_AT_MESSAGE_CREATE", "d": map[string]string{"group_openid": "old-openid", "content": "<@!bot>绑定832515626"}})
			_ = wsjson.Write(ctx, conn, map[string]any{"op": 0, "s": 3, "t": "GROUP_AT_MESSAGE_CREATE", "d": map[string]string{"group_openid": "new-openid", "content": "<@!bot>绑定832515626"}})
			<-ctx.Done()
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	client := NewClient(Config{AppID: "app", Secret: "secret"})
	client.base = srv.URL
	client.authURL = srv.URL + "/token"
	var ready atomic.Bool
	requests := make(chan GroupBindingRequest, 2)
	gateway := &Gateway{client: client, path: filepath.Join(t.TempDir(), "gateway-status.json"), ready: &ready, allowTestWS: true, groupNumbers: map[string]string{"old-openid": "1127144368"}, pendingGroupNumbers: map[string]struct{}{"832515626": {}}, bindRequests: requests}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- gateway.connect(ctx) }()
	select {
	case got := <-requests:
		if got.GroupNumber != "832515626" || got.GroupOpenID != "new-openid" {
			t.Fatalf("binding event = %+v", got)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("no configured group binding event received")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("gateway failed to stop")
	}
}
