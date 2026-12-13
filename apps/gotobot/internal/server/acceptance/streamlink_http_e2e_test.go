package acceptance

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gotobot/internal/server/api"
	deliveryruntime "gotobot/internal/delivery"
	"gotobot/internal/scheduler/queue"
	"gotobot/internal/store"
	"gotobot/internal/scheduler/taskqueue"
	"gotobot/internal/scheduler/tasks"
	"gotobot/internal/scheduler/worker"
)

// TestStreamlinkMultiTargetHTTPProcessServer is a cross-process fixture used by
// services/streamlink/test_delivery_integrity.py. It runs the real task API,
// ledger, dispatcher, worker and OpenList uploader against local HTTP targets.
func TestStreamlinkMultiTargetHTTPProcessServer(t *testing.T) {
	if os.Getenv("GOTORELAY_STREAMLINK_E2E_SERVER") != "1" {
		t.Skip("started only by the Streamlink cross-process acceptance test")
	}
	root := os.Getenv("GOTORELAY_STREAMLINK_E2E_ROOT")
	if root == "" {
		t.Fatal("Streamlink acceptance root is required")
	}
	recordingDir := filepath.Join(root, "recordings")
	if info, err := os.Stat(recordingDir); err != nil || !info.IsDir() {
		t.Fatal("Streamlink fixture recording directory is unavailable")
	}

	db, err := store.OpenRuntime(t.Context(), filepath.Join(root, "gotorelay.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ledger, err := tasks.NewSQLiteLedger(db)
	if err != nil {
		t.Fatal(err)
	}
	openList := newOpenListMock(t)
	bili := newStreamlinkBilibiliFixture(t, root)
	dispatcher, backend := taskqueue.NewSQLiteRuntime(ledger, 8, 1, 10*time.Millisecond)
	notifier := &recordingTelegramNotifier{}
	w := worker.New(queue.New(4), nil, notifier, &stubRecentStore{}, ledger, false, "", 50, 1, time.Millisecond)
	w.SetScheduler(dispatcher)
	registry := deliveryruntime.NewRegistry()
	registry.Register(tasks.PlatformOpenList, deliveryruntime.NewOpenListUploader("", nil, deliveryruntime.OpenListTargetConfig{
		ID: "ol-archive", BaseURL: openList.server.URL, MountPath: "/archive",
		Token: "test-openlist-token", VerifyMode: "auto",
	}))
	registry.Register(tasks.PlatformBilibili, bili)
	w.SetUploadRegistry(registry)

	server := api.New(queue.New(4), w, w, ledger, "streamlink-fixture-token", nil)
	server.SetSubmitter(dispatcher)
	server.SetForwardAllowedRoots([]string{recordingDir})
	server.SetPlanner(staticPlanner{deliveries: []tasks.Delivery{
		{TargetID: "bilibili:main", Platform: tasks.PlatformBilibili, AccountID: "main", Required: true, Status: tasks.DeliveryPending},
		{TargetID: "openlist:ol-archive", Platform: tasks.PlatformOpenList, AccountID: "ol-archive", RemoteDir: "streamlink", Required: true, Status: tasks.DeliveryPending},
		{TargetID: "telegram:tg-main", Platform: tasks.PlatformTelegram, Target: tasks.Target{Kind: tasks.PeerChannel, ID: 123456}, Required: true, Status: tasks.DeliveryPending},
	}})

	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = dispatcher.Run(ctx) }()
	go func() { _ = backend.Run(ctx, w) }()

	var createRequests atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/tasks" {
			count := createRequests.Add(1)
			_ = os.WriteFile(filepath.Join(root, "create-request-count"), []byte(fmt.Sprint(count)), 0o600)
		}
		server.Handler().ServeHTTP(w, r)
	})
	httpServer := httptest.NewServer(handler)
	defer func() {
		httpServer.Close()
		cancel()
	}()
	fmt.Printf("STREAMLINK_E2E_ENDPOINT=%s\n", httpServer.URL)

	stopFile := filepath.Join(root, "stop-server")
	for {
		if _, err := os.Stat(stopFile); err == nil {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
}

type streamlinkBilibiliFixture struct {
	client   *http.Client
	endpoint string
	root     string
	calls    atomic.Int32
}

func newStreamlinkBilibiliFixture(t *testing.T, root string) *streamlinkBilibiliFixture {
	t.Helper()
	fixture := &streamlinkBilibiliFixture{client: &http.Client{Timeout: 5 * time.Second}, root: root}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/submit":
			var request struct {
				Account string `json:"account"`
				SHA256  string `json:"sha256"`
			}
			if json.NewDecoder(r.Body).Decode(&request) != nil || request.Account != "main" || len(request.SHA256) != 64 {
				http.Error(w, "invalid local Bilibili fixture request", http.StatusBadRequest)
				return
			}
			_ = os.WriteFile(filepath.Join(fixture.root, "bilibili-submit-started"), []byte(request.SHA256), 0o600)
			deadline := time.Now().Add(30 * time.Second)
			for time.Now().Before(deadline) {
				if _, err := os.Stat(filepath.Join(fixture.root, "allow-bilibili-readback")); err == nil {
					_ = json.NewEncoder(w).Encode(map[string]string{"bvid": "BV1xx411c7mD"})
					return
				}
				if _, err := os.Stat(filepath.Join(fixture.root, "stop-server")); err == nil {
					http.Error(w, "fixture stopped", http.StatusServiceUnavailable)
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
			http.Error(w, "fixture timed out", http.StatusGatewayTimeout)
		case r.Method == http.MethodGet && r.URL.Path == "/archive/BV1xx411c7mD":
			_ = json.NewEncoder(w).Encode(map[string]string{"bvid": "BV1xx411c7mD", "state": "-1"})
		default:
			http.NotFound(w, r)
		}
	}))
	fixture.endpoint = server.URL
	t.Cleanup(server.Close)
	return fixture
}

func (u *streamlinkBilibiliFixture) Upload(ctx context.Context, request deliveryruntime.Request) (deliveryruntime.Result, error) {
	if u.calls.Add(1) == 1 {
		return deliveryruntime.Result{}, errors.New("synthetic rejection before Bilibili submission")
	}
	if len(request.Files) != 1 {
		return deliveryruntime.Result{}, errors.New("Bilibili fixture expected one recording")
	}
	file, err := os.Open(request.Files[0])
	if err != nil {
		return deliveryruntime.Result{}, err
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		_ = file.Close()
		return deliveryruntime.Result{}, err
	}
	_ = file.Close()
	body, _ := json.Marshal(map[string]string{"account": request.AccountID, "sha256": hex.EncodeToString(hash.Sum(nil))})
	post, err := http.NewRequestWithContext(ctx, http.MethodPost, u.endpoint+"/submit", strings.NewReader(string(body)))
	if err != nil {
		return deliveryruntime.Result{}, err
	}
	post.Header.Set("Content-Type", "application/json")
	response, err := u.client.Do(post)
	if err != nil {
		return deliveryruntime.Result{}, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return deliveryruntime.Result{}, fmt.Errorf("Bilibili fixture submission returned %d", response.StatusCode)
	}
	var submitted struct {
		BVID string `json:"bvid"`
	}
	if err := json.NewDecoder(response.Body).Decode(&submitted); err != nil || submitted.BVID != "BV1xx411c7mD" {
		return deliveryruntime.Result{}, errors.New("Bilibili fixture returned an invalid publication identity")
	}
	readback, err := u.client.Get(u.endpoint + "/archive/" + submitted.BVID)
	if err != nil {
		return deliveryruntime.Result{}, err
	}
	defer readback.Body.Close()
	var archive struct {
		BVID  string `json:"bvid"`
		State string `json:"state"`
	}
	if readback.StatusCode != http.StatusOK || json.NewDecoder(readback.Body).Decode(&archive) != nil || archive.BVID != submitted.BVID {
		return deliveryruntime.Result{}, errors.New("Bilibili fixture archive readback did not match the submitted video")
	}
	return deliveryruntime.Result{
		ExternalID: archive.BVID, ExternalURL: "https://www.bilibili.com/video/" + archive.BVID,
		RemoteState: archive.State, ReceiptVerifiedAt: time.Now().UTC(),
	}, nil
}
