package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"gotobot/internal/scheduler/queue"
	"gotobot/internal/scheduler/tasks"
)

func TestForwardSourceChangedPayloadReturnsConflict(t *testing.T) {
	for _, endpoint := range []string{"/forward", "/forward?sync=true"} {
		t.Run(endpoint, func(t *testing.T) {
			ledger, err := tasks.NewLedger(filepath.Join(t.TempDir(), "ledger.json"))
			if err != nil {
				t.Fatal(err)
			}
			forwarder := &recordingForwarder{}
			q := queue.New(4)
			server := New(q, forwarder, nil, ledger, "test-token", nil)
			for i, caption := range []string{"original caption", "changed caption"} {
				task := tasks.Task{
					Text:   caption,
					Target: tasks.Target{Kind: tasks.PeerChannel, ID: 42},
					Source: tasks.RouteSource{Site: "showroom", Account: "room", ContentID: "recording"},
				}
				body, err := json.Marshal(task)
				if err != nil {
					t.Fatal(err)
				}
				req := httptest.NewRequest(http.MethodPost, endpoint, strings.NewReader(string(body)))
				req.Header.Set("X-Auth-Token", "test-token")
				res := httptest.NewRecorder()
				server.Handler().ServeHTTP(res, req)
				if i == 0 && res.Code != http.StatusOK && res.Code != http.StatusAccepted {
					t.Fatalf("initial request: HTTP %d %s", res.Code, res.Body.String())
				}
				if i == 1 && res.Code != http.StatusConflict {
					t.Fatalf("changed source payload: HTTP %d %s", res.Code, res.Body.String())
				}
			}
			if len(ledger.Records()) != 1 || forwarder.calls > 1 {
				t.Fatalf("conflict executed duplicate work: records=%d calls=%d", len(ledger.Records()), forwarder.calls)
			}
		})
	}
}

func TestSyncForwardReusesHistoricalSourceTask(t *testing.T) {
	ledger, err := tasks.NewLedger(filepath.Join(t.TempDir(), "ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	historical := tasks.Task{
		ID: "api-old-random", Kind: tasks.KindForward, Text: "caption",
		Target: tasks.Target{Kind: tasks.PeerChannel, ID: 42},
		Source: tasks.RouteSource{Site: "showroom", Account: "room", ContentID: "recording"},
		Status: tasks.StatusUploading,
	}
	if _, _, err := ledger.CreateOrGet(tasks.RecordForTask(historical, "forward", false)); err != nil {
		t.Fatal(err)
	}
	forwarder := &recordingForwarder{}
	server := New(nil, forwarder, nil, ledger, "test-token", nil)
	historical.ID = ""
	body, err := json.Marshal(historical)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/forward?sync=true", strings.NewReader(string(body)))
	req.Header.Set("X-Auth-Token", "test-token")
	res := httptest.NewRecorder()
	server.Handler().ServeHTTP(res, req)
	var response map[string]string
	if err := json.Unmarshal(res.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if res.Code != http.StatusOK || response["id"] != "api-old-random" || response["status"] != string(tasks.StatusUploading) || forwarder.calls != 0 {
		t.Fatalf("in-flight historical task not reused: HTTP %d response=%v calls=%d", res.Code, response, forwarder.calls)
	}
}

type forwardConflictSubmitter struct{}

func (forwardConflictSubmitter) Submit(context.Context, tasks.Record) (tasks.Record, bool, error) {
	return tasks.Record{}, false, tasks.ErrIdempotencyConflict
}

func TestDurableForwardConflictIsNotReportedAsServerFailure(t *testing.T) {
	server := New(nil, nil, nil, nil, "test-token", nil)
	server.SetSubmitter(forwardConflictSubmitter{})
	req := httptest.NewRequest(http.MethodPost, "/forward", strings.NewReader(`{"id":"same-id","text":"changed","target":{"kind":"channel","id":42}}`))
	req.Header.Set("X-Auth-Token", "test-token")
	res := httptest.NewRecorder()
	server.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusConflict {
		t.Fatalf("durable conflict: HTTP %d %s", res.Code, res.Body.String())
	}
}

func TestForwardStableGetIDRejectsChangedCaptionAndQueuesOnce(t *testing.T) {
	ledger, err := tasks.NewLedger(filepath.Join(t.TempDir(), "ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	q := queue.New(4)
	server := New(q, nil, nil, ledger, "test-token", nil)
	base := `{"id":"legacy-social-get-stable","url":"https://x.com/example/status/123","text":"original caption","target":{"kind":"channel","id":42},"source":{"site":"x","account":"example","content_id":"123"}}`
	for attempt := 0; attempt < 2; attempt++ {
		req := httptest.NewRequest(http.MethodPost, "/forward", strings.NewReader(base))
		req.Header.Set("X-Auth-Token", "test-token")
		res := httptest.NewRecorder()
		server.Handler().ServeHTTP(res, req)
		want := http.StatusAccepted
		if attempt == 1 {
			want = http.StatusOK
		}
		if res.Code != want {
			t.Fatalf("attempt %d: HTTP %d %s, want %d", attempt, res.Code, res.Body.String(), want)
		}
	}
	queued := <-q.Pop()
	if queued.ID != "legacy-social-get-stable" || queued.Kind != tasks.KindGet || queued.Text != "original caption" {
		t.Fatalf("queued task = %#v", queued)
	}
	select {
	case duplicate := <-q.Pop():
		t.Fatalf("stable retry queued duplicate task %#v", duplicate)
	default:
	}

	changed := strings.Replace(base, "original caption", "changed caption", 1)
	req := httptest.NewRequest(http.MethodPost, "/forward", strings.NewReader(changed))
	req.Header.Set("X-Auth-Token", "test-token")
	res := httptest.NewRecorder()
	server.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusConflict {
		t.Fatalf("changed caption: HTTP %d %s, want 409", res.Code, res.Body.String())
	}
}
