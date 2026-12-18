package api

import (
	"gotobot/internal/scheduler/queue"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestForwardKeepsLegacyInstagramRoute(t *testing.T) {
	q := queue.New(2)
	server := New(q, nil, nil, nil, "test-token", nil)
	req := httptest.NewRequest(http.MethodPost, "/forward", strings.NewReader(`{"url":"https://www.instagram.com/p/FIXTURE/","telegram_public_instagram":true,"target":{"kind":"channel","id":123}}`))
	req.Header.Set("X-Auth-Token", "test-token")
	reply := httptest.NewRecorder()
	server.Handler().ServeHTTP(reply, req)
	if reply.Code >= 300 {
		t.Fatalf("HTTP %d: %s", reply.Code, reply.Body.String())
	}
	select {
	case task := <-q.Pop():
		if task.TelegramPublicInstagram {
			t.Fatal("external request entered Telegram route")
		}
	default:
		t.Fatal("expected queued URL")
	}
}
