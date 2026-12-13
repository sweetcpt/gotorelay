package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"gotobot/internal/scheduler/tasks"
)

type ledgerCanceler struct {
	ledger *tasks.Ledger
	calls  int
}

func (c *ledgerCanceler) CancelTask(_ context.Context, id string) (tasks.Record, error) {
	c.calls++
	return c.ledger.Cancel(id, time.Now().UTC())
}

func postV1Cancel(t *testing.T, server *Server, id string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/tasks/"+id+"/cancel", nil)
	req.Header.Set("X-Auth-Token", "secret")
	res := httptest.NewRecorder()
	server.Handler().ServeHTTP(res, req)
	return res
}

func TestV1CancelMarksTaskCanceled(t *testing.T) {
	server, _, q, _ := newV1Server(t, 2)
	canceler := &ledgerCanceler{ledger: server.ledger}
	server.SetTaskCanceler(canceler)

	created := postV1Task(t, server, `{"producer_id":"idol-monitor","target":{"kind":"channel","id":1},"text":"caption"}`, "cancel:one")
	response := decodeTaskResponse(t, created)
	<-q.Pop()

	res := postV1Cancel(t, server, response.TaskID)
	if res.Code != http.StatusOK || canceler.calls != 1 {
		t.Fatalf("cancel status=%d calls=%d body=%s", res.Code, canceler.calls, res.Body.String())
	}
	canceled := decodeTaskResponse(t, res)
	if canceled.Status != tasks.StatusCanceled {
		t.Fatalf("status = %q, want canceled", canceled.Status)
	}
}

func TestV1CancelRefusesAnInFlightUpload(t *testing.T) {
	server, ledger, q, _ := newV1Server(t, 2)
	server.SetTaskCanceler(&ledgerCanceler{ledger: ledger})

	created := postV1Task(t, server, `{"producer_id":"idol-monitor","target":{"kind":"channel","id":1},"text":"caption"}`, "cancel:uploading")
	response := decodeTaskResponse(t, created)
	<-q.Pop()
	if _, err := ledger.Update(response.TaskID, func(record *tasks.Record) {
		record.Status = tasks.StatusUploading
		for index := range record.Deliveries {
			record.Deliveries[index].Status = tasks.DeliveryUploading
		}
	}); err != nil {
		t.Fatal(err)
	}

	res := postV1Cancel(t, server, response.TaskID)
	if res.Code != http.StatusConflict {
		t.Fatalf("status=%d, want 409 (canceling an upload in flight is a false claim)", res.Code)
	}
}

func TestV1CancelUnknownTaskReturns404(t *testing.T) {
	server, ledger, _, _ := newV1Server(t, 2)
	server.SetTaskCanceler(&ledgerCanceler{ledger: ledger})
	if res := postV1Cancel(t, server, "missing-task"); res.Code != http.StatusNotFound {
		t.Fatalf("status=%d, want 404", res.Code)
	}
}

func TestV1CancelWithoutServiceReturns503(t *testing.T) {
	server, _, q, _ := newV1Server(t, 2)
	created := postV1Task(t, server, `{"producer_id":"idol-monitor","target":{"kind":"channel","id":1},"text":"caption"}`, "cancel:no-service")
	response := decodeTaskResponse(t, created)
	<-q.Pop()
	if res := postV1Cancel(t, server, response.TaskID); res.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d, want 503", res.Code)
	}
}
