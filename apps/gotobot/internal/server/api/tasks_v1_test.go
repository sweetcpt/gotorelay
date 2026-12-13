package api

import (
	"encoding/json"
	"fmt"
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

func newV1Server(t *testing.T, capacity int) (*Server, *tasks.Ledger, *queue.Queue, *recordingRetryer) {
	t.Helper()
	ledger, err := tasks.NewLedger(filepath.Join(t.TempDir(), "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	q := queue.New(capacity)
	retryer := &recordingRetryer{}
	return New(q, nil, retryer, ledger, "secret", nil), ledger, q, retryer
}

func postV1Task(t *testing.T, server *Server, body, key string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/tasks", strings.NewReader(body))
	req.Header.Set("X-Auth-Token", "secret")
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	res := httptest.NewRecorder()
	server.Handler().ServeHTTP(res, req)
	return res
}

func decodeTaskResponse(t *testing.T, res *httptest.ResponseRecorder) taskResponse {
	t.Helper()
	var response taskResponse
	if err := json.NewDecoder(res.Body).Decode(&response); err != nil {
		t.Fatalf("decode task response: %v, body=%s", err, res.Body.String())
	}
	return response
}

func TestV1CreateTaskIsIdempotentAndQueuesOnce(t *testing.T) {
	server, _, q, _ := newV1Server(t, 4)
	body := `{"producer_id":"idol-monitor","external_key":"x:123","target":{"kind":"channel","id":123},"text":"caption"}`

	first := postV1Task(t, server, body, "x:123")
	if first.Code != http.StatusAccepted {
		t.Fatalf("first status=%d body=%s", first.Code, first.Body.String())
	}
	firstResponse := decodeTaskResponse(t, first)
	if !firstResponse.Accepted || firstResponse.Existing || firstResponse.TaskID == "" {
		t.Fatalf("first response = %#v", firstResponse)
	}
	if first.Header().Get("Location") != "/api/v1/tasks/"+firstResponse.TaskID {
		t.Fatalf("Location = %q", first.Header().Get("Location"))
	}

	queued := <-q.Pop()
	if queued.ID != firstResponse.TaskID || queued.ProducerID != "idol-monitor" || queued.PayloadClass != tasks.PayloadText {
		t.Fatalf("queued task = %#v", queued)
	}

	second := postV1Task(t, server, body, "x:123")
	if second.Code != http.StatusOK {
		t.Fatalf("duplicate status=%d body=%s", second.Code, second.Body.String())
	}
	secondResponse := decodeTaskResponse(t, second)
	if !secondResponse.Existing || secondResponse.TaskID != firstResponse.TaskID {
		t.Fatalf("duplicate response = %#v", secondResponse)
	}
	select {
	case duplicate := <-q.Pop():
		t.Fatalf("duplicate task was queued: %#v", duplicate)
	default:
	}
}

type countingV1Planner struct {
	calls    int
	delivery tasks.Delivery
}

func (p *countingV1Planner) Plan(task tasks.Task) (tasks.Task, error) {
	p.calls++
	task.Deliveries = []tasks.Delivery{p.delivery}
	return task, nil
}

func TestV1RejectsInvalidRouteMode(t *testing.T) {
	server, _, _, _ := newV1Server(t, 1)
	res := postV1Task(t, server, `{"producer_id":"producer","route_mode":"direct","target":{"kind":"channel","id":1},"text":"caption"}`, "invalid-route-mode")
	if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), "invalid_route_mode") {
		t.Fatalf("status=%d body=%s", res.Code, res.Body.String())
	}
}

func TestV1ExplicitTargetBypassesPlannerAndFreezesSingleTelegramDelivery(t *testing.T) {
	server, ledger, q, _ := newV1Server(t, 1)
	planner := &countingV1Planner{delivery: tasks.Delivery{
		TargetID: "planned-target", Target: tasks.Target{Kind: tasks.PeerChannel, ID: 99},
		Required: true, Status: tasks.DeliveryPending,
	}}
	server.SetPlanner(planner)
	res := postV1Task(t, server, `{"producer_id":"producer","route_mode":"explicit_target","target":{"kind":"channel","id":123},"text":"caption"}`, "explicit-target")
	if res.Code != http.StatusAccepted {
		t.Fatalf("status=%d body=%s", res.Code, res.Body.String())
	}
	response := decodeTaskResponse(t, res)
	queued := <-q.Pop()
	if planner.calls != 0 {
		t.Fatalf("planner calls=%d, want 0", planner.calls)
	}
	if len(queued.Deliveries) != 1 {
		t.Fatalf("queued deliveries=%d, want 1", len(queued.Deliveries))
	}
	delivery := queued.Deliveries[0]
	if delivery.Target.Kind != tasks.PeerChannel || delivery.Target.ID != 123 || delivery.Platform != tasks.PlatformTelegram || !delivery.Required {
		t.Fatalf("queued delivery=%#v", delivery)
	}
	record, found := ledger.Get(response.TaskID)
	if !found || len(record.Deliveries) != 1 || record.Deliveries[0].Target.ID != 123 {
		t.Fatalf("ledger record=%#v", record)
	}
}

func TestV1ExplicitTargetAcceptsUsernameOnlyTelegramTarget(t *testing.T) {
	server, ledger, q, _ := newV1Server(t, 1)
	res := postV1Task(t, server, `{"producer_id":"showroom","route_mode":"explicit_target","target":{"username":"ikonoijoy_showroom"},"text":"caption"}`, "explicit-username-target")
	if res.Code != http.StatusAccepted {
		t.Fatalf("status=%d body=%s", res.Code, res.Body.String())
	}
	queued := <-q.Pop()
	if len(queued.Deliveries) != 1 {
		t.Fatalf("queued deliveries=%d, want 1", len(queued.Deliveries))
	}
	delivery := queued.Deliveries[0]
	if delivery.Target.Username != "ikonoijoy_showroom" || delivery.Platform != tasks.PlatformTelegram || !delivery.Required {
		t.Fatalf("queued delivery=%#v", delivery)
	}
	if record, found := ledger.Get(decodeTaskResponse(t, res).TaskID); !found || len(record.Deliveries) != 1 || record.Deliveries[0].Target.Username != "ikonoijoy_showroom" {
		t.Fatalf("ledger record=%#v", record)
	}
}

func TestV1PlannedRouteStillUsesPlanner(t *testing.T) {
	server, _, q, _ := newV1Server(t, 1)
	planner := &countingV1Planner{delivery: tasks.Delivery{
		TargetID: "planned-target", Target: tasks.Target{Kind: tasks.PeerChannel, ID: 99},
		Required: true, Status: tasks.DeliveryPending,
	}}
	server.SetPlanner(planner)
	res := postV1Task(t, server, `{"producer_id":"producer","target":{"kind":"channel","id":123},"text":"caption"}`, "planned-route")
	if res.Code != http.StatusAccepted {
		t.Fatalf("status=%d body=%s", res.Code, res.Body.String())
	}
	queued := <-q.Pop()
	if planner.calls != 1 || len(queued.Deliveries) != 1 || queued.Deliveries[0].Target.ID != 99 {
		t.Fatalf("planner calls=%d queued=%#v", planner.calls, queued)
	}
}

func TestV1RejectsIdempotencyPayloadMismatch(t *testing.T) {
	server, _, q, _ := newV1Server(t, 4)
	first := postV1Task(t, server, `{"producer_id":"idol-monitor","target":{"kind":"channel","id":1},"text":"first"}`, "same-key")
	if first.Code != http.StatusAccepted {
		t.Fatalf("first status=%d body=%s", first.Code, first.Body.String())
	}
	<-q.Pop()
	second := postV1Task(t, server, `{"producer_id":"idol-monitor","target":{"kind":"channel","id":1},"text":"different"}`, "same-key")
	if second.Code != http.StatusConflict {
		t.Fatalf("mismatch status=%d body=%s", second.Code, second.Body.String())
	}
}

func TestV1SameExternalKeyAllowsSeparateTextAndMedia(t *testing.T) {
	server, _, q, _ := newV1Server(t, 4)
	root := t.TempDir()
	media := filepath.Join(root, "video.mp4")
	if err := os.WriteFile(media, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	server.SetForwardAllowedRoots([]string{root})

	text := postV1Task(t, server, `{"producer_id":"idol-monitor","target":{"kind":"channel","id":1},"text":"caption"}`, "x:456")
	mediaBody := fmt.Sprintf(`{"producer_id":"idol-monitor","target":{"kind":"channel","id":1},"media_paths":[%q]}`, media)
	mediaResponse := postV1Task(t, server, mediaBody, "x:456")
	if text.Code != http.StatusAccepted || mediaResponse.Code != http.StatusAccepted {
		t.Fatalf("text=%d media=%d mediaBody=%s", text.Code, mediaResponse.Code, mediaResponse.Body.String())
	}
	first := <-q.Pop()
	second := <-q.Pop()
	if first.PayloadClass == second.PayloadClass {
		t.Fatalf("payload classes = %q and %q", first.PayloadClass, second.PayloadClass)
	}
}

func TestV1StatusReturnsSafeSourceDisposition(t *testing.T) {
	server, ledger, q, _ := newV1Server(t, 2)
	root := t.TempDir()
	media := filepath.Join(root, "video.mp4")
	if err := os.WriteFile(media, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	server.SetForwardAllowedRoots([]string{root})
	body := fmt.Sprintf(`{"producer_id":"showroom","target":{"kind":"channel","id":1},"media_paths":[%q]}`, media)
	created := postV1Task(t, server, body, "showroom:live:1")
	response := decodeTaskResponse(t, created)
	queued := <-q.Pop()
	if queued.ID != response.TaskID {
		t.Fatalf("queued ID=%q response ID=%q", queued.ID, response.TaskID)
	}
	if _, err := ledger.Update(response.TaskID, func(record *tasks.Record) {
		record.Status = tasks.StatusDone
		record.ArtifactPaths = []string{media}
		for i := range record.Deliveries {
			record.Deliveries[i].Status = tasks.DeliveryDone
			record.Deliveries[i].Attempts = 1
			record.Deliveries[i].UpdatedAt = time.Now().UTC()
		}
	}); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/tasks/"+response.TaskID, nil)
	req.Header.Set("X-Auth-Token", "secret")
	res := httptest.NewRecorder()
	server.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", res.Code, res.Body.String())
	}
	status := decodeTaskResponse(t, res)
	if !status.Terminal || !status.RequiredDeliveriesComplete || status.SourceDisposition != tasks.DispositionCallerMayDelete {
		t.Fatalf("status response = %#v", status)
	}
}

func TestV1RetrySupportsTextOnlyFailedDelivery(t *testing.T) {
	server, ledger, q, retryer := newV1Server(t, 2)
	created := postV1Task(t, server, `{"producer_id":"idol-monitor","target":{"kind":"channel","id":1},"text":"caption"}`, "x:text:retry")
	response := decodeTaskResponse(t, created)
	<-q.Pop()
	if _, err := ledger.Update(response.TaskID, func(record *tasks.Record) {
		record.Status = tasks.StatusFailed
		for i := range record.Deliveries {
			record.Deliveries[i].Status = tasks.DeliveryFailed
			record.Deliveries[i].Error = "offline"
		}
	}); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/tasks/"+response.TaskID+"/retry", nil)
	req.Header.Set("X-Auth-Token", "secret")
	res := httptest.NewRecorder()
	server.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusAccepted || retryer.calls != 1 {
		t.Fatalf("retry status=%d calls=%d body=%s", res.Code, retryer.calls, res.Body.String())
	}
	retryResponse := decodeTaskResponse(t, res)
	if retryResponse.Status != tasks.StatusPending || retryResponse.Retryable {
		t.Fatalf("retry response = %#v", retryResponse)
	}
}

func TestV1QueueFailureDoesNotStrandIdempotencyKey(t *testing.T) {
	server, ledger, _, _ := newV1Server(t, 0)
	body := `{"producer_id":"idol-monitor","target":{"kind":"channel","id":1},"text":"caption"}`
	failed := postV1Task(t, server, body, "queue-full-key")
	if failed.Code != http.StatusServiceUnavailable {
		t.Fatalf("queue failure status=%d body=%s", failed.Code, failed.Body.String())
	}
	if records := ledger.Records(); len(records) != 0 {
		t.Fatalf("queue failure left records: %#v", records)
	}

	q := queue.New(1)
	server.queue = q
	retry := postV1Task(t, server, body, "queue-full-key")
	if retry.Code != http.StatusAccepted {
		t.Fatalf("retry status=%d body=%s", retry.Code, retry.Body.String())
	}
	select {
	case <-q.Pop():
	default:
		t.Fatal("retried request was not queued")
	}
}

func TestV1RejectsMediaOutsideAllowedRoots(t *testing.T) {
	server, _, _, _ := newV1Server(t, 1)
	allowed := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.mp4")
	if err := os.WriteFile(outside, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	server.SetForwardAllowedRoots([]string{allowed})
	body := fmt.Sprintf(`{"producer_id":"showroom","target":{"kind":"channel","id":1},"media_paths":[%q]}`, outside)
	res := postV1Task(t, server, body, "outside-file")
	if res.Code != http.StatusForbidden {
		t.Fatalf("outside media status=%d body=%s", res.Code, res.Body.String())
	}
}

func TestV1RequiresProducerAndIdempotencyKey(t *testing.T) {
	server, _, _, _ := newV1Server(t, 1)
	missingProducer := postV1Task(t, server, `{"target":{"kind":"channel","id":1},"text":"caption"}`, "key")
	if missingProducer.Code != http.StatusBadRequest {
		t.Fatalf("missing producer status=%d", missingProducer.Code)
	}
	missingKey := postV1Task(t, server, `{"producer_id":"idol-monitor","target":{"kind":"channel","id":1},"text":"caption"}`, "")
	if missingKey.Code != http.StatusBadRequest {
		t.Fatalf("missing key status=%d", missingKey.Code)
	}
}

func TestV1RejectsUnknownFields(t *testing.T) {
	server, _, _, _ := newV1Server(t, 1)
	res := postV1Task(t, server, `{"producer_id":"idol-monitor","target":{"kind":"channel","id":1},"text":"caption","unexpected":true}`, "key")
	if res.Code != http.StatusBadRequest {
		t.Fatalf("unknown field status=%d body=%s", res.Code, res.Body.String())
	}
}

func TestMarkFailedClosesActiveDeliveryStates(t *testing.T) {
	server, ledger, _, _ := newV1Server(t, 1)
	task := tasks.Task{
		ID: "queue-error", Kind: tasks.KindForward, Text: "caption",
		Deliveries: []tasks.Delivery{{TargetID: "telegram", Required: true, Status: tasks.DeliveryPending}},
	}
	if _, _, err := ledger.CreateOrGet(tasks.RecordForTask(task, "api-v1", false)); err != nil {
		t.Fatal(err)
	}
	server.markFailed(task.ID, "queue unavailable")
	record, found := ledger.Get(task.ID)
	if !found || record.Status != tasks.StatusFailed || record.Deliveries[0].Status != tasks.DeliveryFailed {
		t.Fatalf("failed record = %#v", record)
	}
}

func TestTaskResponseOptionalFailureRetainsExternalMedia(t *testing.T) {
	now := time.Now().UTC()
	record := tasks.RecordForTask(tasks.Task{
		ID: "optional-failure", Kind: tasks.KindForward,
		MediaPaths:      []string{"C:/recordings/video.mp4"},
		SourceOwnership: tasks.SourceOwnedExternal,
		Deliveries: []tasks.Delivery{
			{TargetID: "telegram", Required: true, Status: tasks.DeliveryDone, Attempts: 1, UpdatedAt: now},
			{TargetID: "bilibili", Required: false, Status: tasks.DeliveryFailed, Error: "offline"},
		},
	}, "api-v1", false)
	record.Status = tasks.StatusDone
	record.ArtifactPaths = append([]string(nil), record.Task.MediaPaths...)
	response := taskResponseForRecord(record, false, false, now)
	if !response.Terminal || !response.RequiredDeliveriesComplete || !response.RetryableDeliveriesRemaining || response.SourceDisposition != tasks.DispositionRetain {
		t.Fatalf("response = %#v", response)
	}
}

func TestV1URLTaskAllowsCaptionText(t *testing.T) {
	server, _, q, _ := newV1Server(t, 1)
	res := postV1Task(t, server, `{"producer_id":"idol-monitor","target":{"kind":"channel","id":1},"url":"https://example.test/video","text":"source caption"}`, "youtube:video:1")
	if res.Code != http.StatusAccepted {
		t.Fatalf("status=%d body=%s", res.Code, res.Body.String())
	}
	queued := <-q.Pop()
	if queued.Kind != tasks.KindGet || queued.PayloadClass != tasks.PayloadURL || queued.Text != "source caption" {
		t.Fatalf("queued task = %#v", queued)
	}
}

func TestV1ArtifactSummaryNeverExposesLocalPath(t *testing.T) {
	server, ledger, q, _ := newV1Server(t, 1)
	root := t.TempDir()
	media := filepath.Join(root, "private-recording.mp4")
	if err := os.WriteFile(media, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	server.SetForwardAllowedRoots([]string{root})
	created := postV1Task(t, server, fmt.Sprintf(`{"producer_id":"showroom","target":{"kind":"channel","id":1},"media_paths":[%q]}`, media), "showroom:artifact:1")
	response := decodeTaskResponse(t, created)
	<-q.Pop()
	if _, err := ledger.Update(response.TaskID, func(record *tasks.Record) {
		record.Status = tasks.StatusDone
		for i := range record.Deliveries {
			record.Deliveries[i].Status = tasks.DeliveryDone
			record.Deliveries[i].Attempts = 1
			record.Deliveries[i].UpdatedAt = time.Now().UTC()
		}
	}); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/tasks/"+response.TaskID, nil)
	req.Header.Set("X-Auth-Token", "secret")
	res := httptest.NewRecorder()
	server.Handler().ServeHTTP(res, req)
	if strings.Contains(res.Body.String(), media) || strings.Contains(res.Body.String(), "artifact_paths") || strings.Contains(res.Body.String(), `"path"`) {
		t.Fatalf("API leaked local path: %s", res.Body.String())
	}
	status := decodeTaskResponse(t, res)
	if len(status.Artifacts) != 1 || status.Artifacts[0].ID == "" || status.Artifacts[0].Owner != tasks.SourceOwnedExternal {
		t.Fatalf("artifact summary = %#v", status.Artifacts)
	}
}

func TestV1TaskResponseRedactsPrivateArtifactPaths(t *testing.T) {
	privatePath := filepath.Join(t.TempDir(), "private-video.mp4")
	now := time.Now().UTC()
	record := tasks.Record{
		ID:            "task-private-path",
		Status:        tasks.StatusFailed,
		Error:         "cleanup failed: remove " + privatePath,
		Warning:       "retained at " + privatePath,
		ArtifactPaths: []string{privatePath},
		Task: tasks.Task{
			ID:          "task-private-path",
			MediaPaths:  []string{privatePath},
			ProducerID:  "showroom-recorder",
			ExternalKey: "showroom:room:1",
		},
		Artifacts: []tasks.ArtifactRef{{
			ID: "artifact-one", Path: privatePath, Owner: tasks.SourceOwnedExternal,
			State: tasks.ArtifactRetained, DeletePolicy: tasks.DeleteByExternalOwner,
			LastError: "remove " + privatePath, CreatedAt: now, UpdatedAt: now,
		}},
		Deliveries: []tasks.Delivery{{
			TargetID: "telegram:1", Status: tasks.DeliveryFailed, Error: "open " + privatePath,
		}},
		CreatedAt: now,
		UpdatedAt: now,
	}
	response := taskResponseForRecord(record, false, false, now)
	encoded, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	body := string(encoded)
	if strings.Contains(body, privatePath) || strings.Contains(body, filepath.ToSlash(privatePath)) {
		t.Fatalf("private artifact path leaked: %s", body)
	}
	if strings.Contains(body, "last_error") {
		t.Fatalf("private artifact error leaked: %s", body)
	}
	var decoded taskResponse
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("decode redacted response: %v", err)
	}
	if !strings.Contains(decoded.Error, "<artifact>") ||
		!strings.Contains(decoded.Warning, "<artifact>") ||
		len(decoded.Deliveries) != 1 ||
		!strings.Contains(decoded.Deliveries[0].Error, "<artifact>") {
		t.Fatalf("expected stable redaction markers after JSON decoding: %#v", decoded)
	}
}
