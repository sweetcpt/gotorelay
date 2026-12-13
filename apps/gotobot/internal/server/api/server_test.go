package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gotobot/internal/server/ops"
	"gotobot/internal/scheduler/queue"
	"gotobot/internal/scheduler/tasks"
)

type recordingForwarder struct{ calls int }

func TestStableSourceForwardIDPreservesContentCase(t *testing.T) {
	a := legacyForwardSourceTaskID(tasks.RouteSource{Site: "showroom", Account: "JOY_ROOM", ContentID: "Ab"})
	b := legacyForwardSourceTaskID(tasks.RouteSource{Site: "showroom", Account: "joy_room", ContentID: "Ab"})
	c := legacyForwardSourceTaskID(tasks.RouteSource{Site: "showroom", Account: "joy_room", ContentID: "aB"})
	if a == "" || a != b || a == c {
		t.Fatalf("source identity key does not preserve account normalization and content case")
	}
	if legacyForwardSourceTaskID(tasks.RouteSource{Site: "showroom", Account: "room"}) != "" {
		t.Fatal("missing content ID must not create a shared deduplication key")
	}
}

func TestSyncForwardRetryWithoutIDUsesSourceDedupe(t *testing.T) {
	ledger, err := tasks.NewLedger(filepath.Join(t.TempDir(), "ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	path := filepath.Join(root, "session.mp4")
	if err := os.WriteFile(path, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	forwarder := &recordingForwarder{}
	server := New(queue.New(2), forwarder, &recordingRetryer{}, ledger, "test-token", nil)
	server.SetForwardAllowedRoots([]string{root})
	body := fmt.Sprintf(`{"source":{"site":"showroom","account":"JOY_ROOM","content_id":"20261103_120000"},"target":{"kind":"channel","id":123},"media_paths":[%q]}`, path)
	for i := 0; i < 2; i++ {
		req := httptest.NewRequest(http.MethodPost, "/forward?sync=true", strings.NewReader(body))
		req.Header.Set("X-Auth-Token", "test-token")
		res := httptest.NewRecorder()
		server.Handler().ServeHTTP(res, req)
		if res.Code != http.StatusOK {
			t.Fatalf("attempt %d: HTTP %d: %s", i, res.Code, res.Body.String())
		}
	}
	if forwarder.calls != 1 {
		t.Fatalf("source retry was delivered %d times", forwarder.calls)
	}
}

func (f *recordingForwarder) ProcessForward(context.Context, *tasks.Task) error {
	f.calls++
	return nil
}

type recordingRetryer struct{ calls int }

func (r *recordingRetryer) Retry(context.Context, tasks.Task) error {
	r.calls++
	return nil
}

type fixedPlanner struct{ delivery tasks.Delivery }

func (p fixedPlanner) Plan(task tasks.Task) (tasks.Task, error) {
	task.Deliveries = []tasks.Delivery{p.delivery}
	return task, nil
}

func TestHandlerIncludesOpsDashboard(t *testing.T) {
	store, err := ops.NewStore(filepath.Join(t.TempDir(), "events.jsonl"), 10)
	if err != nil {
		t.Fatal(err)
	}
	server := New(nil, nil, nil, nil, "", ops.NewDashboard(store, "token"))
	req := httptest.NewRequest(http.MethodGet, "/api/summary", nil)
	res := httptest.NewRecorder()
	server.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", res.Code, http.StatusOK)
	}
}

func TestNotifyRequiresAuthAndStructuredEvent(t *testing.T) {
	server := New(nil, nil, nil, nil, "secret", nil)
	var received string
	server.SetManagementNotifier(func(_ context.Context, message string) error {
		received = message
		return nil
	})
	body := `{"character":"示例成员13","platform":"X","stage":"开始抓取","occurred_at":"2026-11-23T08:47:00Z","status":"started"}`
	unauthorized := httptest.NewRequest(http.MethodPost, "/notify", strings.NewReader(body))
	unauthorizedResult := httptest.NewRecorder()
	server.Handler().ServeHTTP(unauthorizedResult, unauthorized)
	if unauthorizedResult.Code != http.StatusUnauthorized {
		t.Fatalf("unauthorized /notify status = %d", unauthorizedResult.Code)
	}
	req := httptest.NewRequest(http.MethodPost, "/notify", strings.NewReader(body))
	req.Header.Set("X-Auth-Token", "secret")
	result := httptest.NewRecorder()
	server.Handler().ServeHTTP(result, req)
	if result.Code != http.StatusNoContent {
		t.Fatalf("/notify status=%d message=%q", result.Code, received)
	}
	for _, expected := range []string{"#示例成员13 #X", "17:47:00 JST", "开始抓取"} {
		if !strings.Contains(received, expected) {
			t.Fatalf("/notify message missing %q: %q", expected, received)
		}
	}
	bad := httptest.NewRequest(http.MethodPost, "/notify", strings.NewReader(`{"text":"unstructured"}`))
	bad.Header.Set("X-Auth-Token", "secret")
	badResult := httptest.NewRecorder()
	server.Handler().ServeHTTP(badResult, bad)
	if badResult.Code != http.StatusBadRequest {
		t.Fatalf("unstructured /notify status = %d", badResult.Code)
	}
}

func TestForwardSameExternalIDIsIdempotentAndTaskCanBeRead(t *testing.T) {
	ledger, err := tasks.NewLedger(filepath.Join(t.TempDir(), "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	forwarder := &recordingForwarder{}
	server := New(queue.New(2), forwarder, &recordingRetryer{}, ledger, "secret", nil)
	mediaRoot := t.TempDir()
	mediaPath := filepath.Join(mediaRoot, "recording.mp4")
	if err := os.WriteFile(mediaPath, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	server.SetForwardAllowedRoots([]string{mediaRoot})
	body := fmt.Sprintf(`{"id":"showroom-1","target":{"kind":"channel","id":123},"media_paths":[%q]}`, mediaPath)

	for i := 0; i < 2; i++ {
		req := httptest.NewRequest(http.MethodPost, "/forward?sync=true", strings.NewReader(body))
		req.Header.Set("X-Auth-Token", "secret")
		res := httptest.NewRecorder()
		server.Handler().ServeHTTP(res, req)
		if res.Code != http.StatusOK {
			t.Fatalf("request %d status = %d, body=%s", i, res.Code, res.Body.String())
		}
	}
	if forwarder.calls != 1 {
		t.Fatalf("forward calls = %d, want 1", forwarder.calls)
	}

	req := httptest.NewRequest(http.MethodGet, "/tasks/showroom-1", nil)
	req.Header.Set("X-Auth-Token", "secret")
	res := httptest.NewRecorder()
	server.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("lookup status = %d, body=%s", res.Code, res.Body.String())
	}
	var record tasks.Record
	if err := json.NewDecoder(res.Body).Decode(&record); err != nil {
		t.Fatal(err)
	}
	if record.ID != "showroom-1" || record.ManagedByTGBot {
		t.Fatalf("record = %#v", record)
	}
}

func TestRetryRequiresFailedManagedArtifact(t *testing.T) {
	ledger, err := tasks.NewLedger(filepath.Join(t.TempDir(), "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	task := tasks.Task{ID: "download-1", Kind: tasks.KindGet, Target: tasks.Target{Kind: tasks.PeerChannel, ID: 4}}
	if _, _, err := ledger.CreateOrGet(tasks.RecordForTask(task, "telegram", true)); err != nil {
		t.Fatal(err)
	}
	retryer := &recordingRetryer{}
	server := New(queue.New(2), nil, retryer, ledger, "secret", nil)

	req := httptest.NewRequest(http.MethodPost, "/tasks/download-1/retry", nil)
	req.Header.Set("X-Auth-Token", "secret")
	res := httptest.NewRecorder()
	server.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusConflict || retryer.calls != 0 {
		t.Fatalf("ineligible retry: status=%d calls=%d", res.Code, retryer.calls)
	}

	if _, err := ledger.Update(task.ID, func(r *tasks.Record) {
		r.Status = tasks.StatusFailed
		r.ArtifactPaths = []string{"C:/managed/video.mp4"}
	}); err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest(http.MethodPost, "/tasks/download-1/retry", nil)
	req.Header.Set("X-Auth-Token", "secret")
	res = httptest.NewRecorder()
	server.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusAccepted || retryer.calls != 1 {
		t.Fatalf("eligible retry: status=%d calls=%d body=%s", res.Code, retryer.calls, res.Body.String())
	}
}

func TestForwardUsesPlannerBeforeLedgerSnapshot(t *testing.T) {
	ledger, err := tasks.NewLedger(filepath.Join(t.TempDir(), "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	server := New(queue.New(2), nil, &recordingRetryer{}, ledger, "secret", nil)
	routedTarget := tasks.Target{Kind: tasks.PeerChannel, ID: 77, Title: "Routed"}
	server.SetPlanner(fixedPlanner{delivery: tasks.Delivery{TargetID: "route-target", DisplayName: "Routed", Target: routedTarget, Required: true, Status: tasks.DeliveryPending}})
	mediaRoot := t.TempDir()
	mediaPath := filepath.Join(mediaRoot, "recording.mp4")
	if err := os.WriteFile(mediaPath, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	server.SetForwardAllowedRoots([]string{mediaRoot})

	body := fmt.Sprintf(`{"id":"planned-forward","target":{"kind":"channel","id":123},"media_paths":[%q]}`, mediaPath)
	req := httptest.NewRequest(http.MethodPost, "/forward", strings.NewReader(body))
	req.Header.Set("X-Auth-Token", "secret")
	res := httptest.NewRecorder()
	server.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body=%s", res.Code, res.Body.String())
	}
	record, found := ledger.Get("planned-forward")
	if !found || len(record.Deliveries) != 1 || record.Deliveries[0].TargetID != "route-target" {
		t.Fatalf("ledger snapshot = %#v", record)
	}
}

func TestForwardRejectsMediaPathOutsideAllowedRoots(t *testing.T) {
	// Without a root allowlist a token holder could name any local path and
	// have its contents uploaded to Telegram.
	allowed := t.TempDir()
	inside := filepath.Join(allowed, "clip.mp4")
	if err := os.WriteFile(inside, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}

	srv := New(nil, &recordingForwarder{}, nil, nil, "", nil)
	srv.SetForwardAllowedRoots([]string{allowed})

	if got, err := srv.checkForwardPaths([]string{inside}); err != nil {
		t.Fatalf("path inside the allowed root must pass: %v", err)
	} else if len(got) != 1 || got[0] != inside {
		t.Fatalf("canonical path = %#v, want %q", got, inside)
	}
	if _, err := srv.checkForwardPaths([]string{outside}); err == nil {
		t.Fatal("path outside the allowed root must be rejected")
	}
	escape := filepath.Join(allowed, "..", "etc", "passwd")
	if _, err := srv.checkForwardPaths([]string{escape}); err == nil {
		t.Fatal("traversal out of the allowed root must be rejected")
	}
}

func TestForwardRejectsWhenNoRootsConfigured(t *testing.T) {
	srv := New(nil, &recordingForwarder{}, nil, nil, "", nil)
	if _, err := srv.checkForwardPaths([]string{"/etc/passwd"}); err == nil {
		t.Fatal("empty allowlist must reject media paths")
	}
}

func TestForwardPathRejectsSymlinkAndDirectory(t *testing.T) {
	root := t.TempDir()
	allowed := filepath.Join(root, "recordings")
	outside := filepath.Join(root, "outside")
	if err := os.MkdirAll(allowed, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	media := filepath.Join(allowed, "ok.mp4")
	if err := os.WriteFile(media, []byte("media"), 0o600); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secret, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(allowed, "escape.mp4")
	if err := os.Symlink(secret, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	srv := New(nil, nil, nil, nil, "", nil)
	srv.SetForwardAllowedRoots([]string{allowed})
	if _, err := srv.checkForwardPaths([]string{link}); err == nil {
		t.Fatal("final symlink was accepted")
	}
	if _, err := srv.checkForwardPaths([]string{allowed}); err == nil {
		t.Fatal("directory was accepted")
	}
	if _, err := srv.checkForwardPaths([]string{secret}); err == nil {
		t.Fatal("outside file was accepted")
	}
}

func TestForwardPathRejectsSymlinkedParent(t *testing.T) {
	root := t.TempDir()
	allowed := filepath.Join(root, "allowed")
	outside := filepath.Join(root, "outside")
	if err := os.MkdirAll(allowed, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(outside, "secret.mp4")
	if err := os.WriteFile(secret, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	parentLink := filepath.Join(allowed, "linked")
	if err := os.Symlink(outside, parentLink); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	srv := New(nil, nil, nil, nil, "", nil)
	srv.SetForwardAllowedRoots([]string{allowed})
	if _, err := srv.checkForwardPaths([]string{filepath.Join(parentLink, "secret.mp4")}); err == nil {
		t.Fatal("symlinked parent escaped allowed root")
	}
}

func TestForwardPathRejectsHardLink(t *testing.T) {
	root := t.TempDir()
	allowed := filepath.Join(root, "allowed")
	outside := filepath.Join(root, "outside")
	if err := os.MkdirAll(allowed, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	media := filepath.Join(allowed, "ok.mp4")
	if err := os.WriteFile(media, []byte("media"), 0o600); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(outside, "secret.mp4")
	if err := os.WriteFile(secret, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(allowed, "escape.mp4")
	if err := os.Link(secret, link); err != nil {
		t.Skipf("hard link unavailable on this filesystem: %v", err)
	}

	srv := New(nil, nil, nil, nil, "", nil)
	srv.SetForwardAllowedRoots([]string{allowed})
	if _, err := srv.checkForwardPaths([]string{link}); err == nil {
		t.Fatal("hard link escaping the allowed root was accepted")
	}
	if _, err := srv.checkForwardPaths([]string{media}); err != nil {
		t.Fatalf("regular file inside the allowed root must pass: %v", err)
	}
}

func TestGeneratedTaskIDsAreUniqueWithinTheSameMillisecond(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		id := "api-" + time.Now().Format("20060102-150405.000") + "-" + randomIDSuffix()
		if seen[id] {
			t.Fatalf("duplicate generated task id %s", id)
		}
		seen[id] = true
	}
}
