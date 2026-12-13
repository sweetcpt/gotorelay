package ops

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gotobot/internal/collector"
	"gotobot/internal/scheduler/tasks"
)

func TestCollectorRunAPIStartsOnlyConfiguredSource(t *testing.T) {
	store, err := collectors.NewStateStore(t.TempDir() + "/state.json")
	if err != nil {
		t.Fatalf("NewStateStore: %v", err)
	}
	runtime := collectors.NewRuntime(store, collectors.RetryPolicy{}, time.Now, collectors.RuntimeSchedule{Collector: dashboardTestCollector{key: "youtube:one"}})
	runtime.SetHandler(dashboardTestHandler{})
	dashboard := NewDashboard(nil, "")
	dashboard.SetCollectorRuntime(runtime)
	csrf := "collector-test-csrf"
	dashboard.csrf[csrf] = time.Now().UTC().Add(time.Hour)

	request := httptest.NewRequest(http.MethodPost, "/api/collectors/run", strings.NewReader(`{"source_key":"youtube:one"}`))
	authorizeCollectorWrite(request, csrf)
	response := httptest.NewRecorder()
	dashboard.collectorRunAPI(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"status":"ok"`) {
		t.Fatalf("run response = %d %s", response.Code, response.Body.String())
	}

	unknown := httptest.NewRequest(http.MethodPost, "/api/collectors/run", strings.NewReader(`{"source_key":"youtube:missing"}`))
	authorizeCollectorWrite(unknown, csrf)
	unknownResponse := httptest.NewRecorder()
	dashboard.collectorRunAPI(unknownResponse, unknown)
	if unknownResponse.Code != http.StatusBadGateway || !strings.Contains(unknownResponse.Body.String(), `"status":"failed"`) {
		t.Fatalf("unknown response = %d %s", unknownResponse.Code, unknownResponse.Body.String())
	}
}

type dashboardTestCollector struct{ key string }

func (c dashboardTestCollector) SourceKey() string { return c.key }

func (c dashboardTestCollector) Fetch(context.Context, collectors.CollectorState) (collectors.FetchResult, error) {
	return collectors.FetchResult{}, nil
}

type dashboardTestHandler struct{}

func (dashboardTestHandler) Handle(context.Context, collectors.CollectedPost, bool) error { return nil }

type dashboardTestReplayDeliverer struct{}

func (dashboardTestReplayDeliverer) DeliverReplay(context.Context, tasks.Target, string, string, []string) error {
	return nil
}

type dashboardHistoricalCollector struct {
	key   string
	posts []collectors.CollectedPost
}

func (c dashboardHistoricalCollector) SourceKey() string { return c.key }

func (c dashboardHistoricalCollector) Fetch(context.Context, collectors.CollectorState) (collectors.FetchResult, error) {
	return collectors.FetchResult{}, nil
}

func (c dashboardHistoricalCollector) FetchHistory(context.Context) (collectors.FetchResult, error) {
	return collectors.FetchResult{Posts: append([]collectors.CollectedPost(nil), c.posts...)}, nil
}

func TestCollectorRunAPIRejectsMissingCSRF(t *testing.T) {
	store, err := collectors.NewStateStore(t.TempDir() + "/state.json")
	if err != nil {
		t.Fatalf("NewStateStore: %v", err)
	}
	runtime := collectors.NewRuntime(store, collectors.RetryPolicy{}, time.Now, collectors.RuntimeSchedule{Collector: dashboardTestCollector{key: "youtube:one"}})
	runtime.SetHandler(dashboardTestHandler{})
	dashboard := NewDashboard(nil, "")
	dashboard.SetCollectorRuntime(runtime)

	request := httptest.NewRequest(http.MethodPost, "/api/collectors/run", strings.NewReader(`{"source_key":"youtube:one"}`))
	response := httptest.NewRecorder()
	dashboard.collectorRunAPI(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF response = %d, want 403", response.Code)
	}
}

func TestCollectorReplayTimestampAPIRefreshesCacheWithoutDelivery(t *testing.T) {
	dir := t.TempDir()
	cache, err := collectors.NewReplayCacheStore(filepath.Join(dir, "replay-cache.json"), dir)
	if err != nil {
		t.Fatal(err)
	}
	post := collectors.CollectedPost{Source: collectors.SourceIdentity{Platform: "joylink", Account: "46", ContentID: "1305920"}, Text: "cached"}
	if err := cache.Store(post, nil); err != nil {
		t.Fatal(err)
	}
	replay, err := collectors.NewReplayCoordinator(collectors.ReplayConfig{
		Path:      filepath.Join(dir, "replay.json"),
		History:   cache,
		Deliverer: dashboardTestReplayDeliverer{},
	})
	if err != nil {
		t.Fatal(err)
	}
	historical := dashboardHistoricalCollector{
		key: "joylink:kainan-joy",
		posts: []collectors.CollectedPost{{
			Source:      post.Source,
			PublishedAt: time.Date(2026, 8, 16, 10, 48, 52, 0, time.UTC),
		}},
	}
	state, err := collectors.NewStateStore(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	runtime := collectors.NewRuntime(state, collectors.RetryPolicy{}, time.Now, collectors.RuntimeSchedule{Collector: historical})
	dashboard := NewDashboard(nil, "")
	dashboard.SetCollectorRuntime(runtime)
	dashboard.SetCollectorReplay(replay)
	csrf := "timestamp-refresh-csrf"
	dashboard.csrf[csrf] = time.Now().UTC().Add(time.Hour)
	request := httptest.NewRequest(http.MethodPost, "/api/collectors/replay/refresh-timestamps", strings.NewReader(`{"source_key":"joylink:kainan-joy","room_id":"46","confirm":true}`))
	authorizeCollectorWrite(request, csrf)
	response := httptest.NewRecorder()
	dashboard.collectorReplayTimestampAPI(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"updated":1`) || !strings.Contains(response.Body.String(), `"missing_published":0`) {
		t.Fatalf("timestamp refresh response = %d %s", response.Code, response.Body.String())
	}
	entries, err := cache.List("joylink:kainan-joy", "46")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Post.PublishedAt.IsZero() {
		t.Fatalf("cache after timestamp refresh = %#v", entries)
	}
}

func authorizeCollectorWrite(request *http.Request, token string) {
	request.Host = "panel.example"
	request.Header.Set("Origin", "https://panel.example")
	request.Header.Set("X-CSRF-Token", token)
	request.AddCookie(&http.Cookie{Name: csrfCookieName, Value: token})
}

func TestCollectorOverviewUsesConfiguredSourcesAndBoundsArchivePayload(t *testing.T) {
	dir := t.TempDir()
	state, err := collectors.NewStateStore(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	archive, err := collectors.NewArchiveStore(collectors.ArchiveConfig{Path: filepath.Join(dir, "archive.json")})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < collectorOverviewArchiveLimit+5; i++ {
		_, err := archive.SaveDiscovered(collectors.CollectedPost{
			Source:       collectors.SourceIdentity{Platform: "melink", Account: "artist", ContentID: fmt.Sprintf("%03d", collectorOverviewArchiveLimit+4-i)},
			Text:         "safe summary",
			DiscoveredAt: time.Date(2026, 8, 8, 0, 0, i, 0, time.UTC),
		}, nil)
		if err != nil {
			t.Fatalf("save archive %d: %v", i, err)
		}
	}
	runtime := collectors.NewRuntime(state, collectors.RetryPolicy{}, time.Now,
		collectors.RuntimeSchedule{Collector: dashboardTestCollector{key: "joylink:second"}},
		collectors.RuntimeSchedule{Collector: dashboardTestCollector{key: "melink:first"}},
	)
	dashboard := NewDashboard(nil, "")
	dashboard.SetCollectorStores(state, archive)
	dashboard.SetCollectorRuntime(runtime)
	overview, err := dashboard.collectorOverviewSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if len(overview.Archive) != collectorOverviewArchiveLimit {
		t.Fatalf("overview archive = %d, want %d", len(overview.Archive), collectorOverviewArchiveLimit)
	}
	if overview.ByArchiveState[string(collectors.ArchiveDiscovered)] != collectorOverviewArchiveLimit+5 {
		t.Fatalf("archive state counts must use full archive: %#v", overview.ByArchiveState)
	}
	if len(overview.ConfiguredSources) != 2 || overview.ConfiguredSources[0] != "joylink:second" || overview.ConfiguredSources[1] != "melink:first" {
		t.Fatalf("configured sources = %#v", overview.ConfiguredSources)
	}
	if overview.ByPlatform["joylink"] != 1 || overview.ByPlatform["melink"] != 1 {
		t.Fatalf("platform counts = %#v", overview.ByPlatform)
	}
	if overview.Archive[0].Source.ContentID != "099" || overview.Archive[len(overview.Archive)-1].Source.ContentID != "000" {
		t.Fatalf("bounded archive window = first %q last %q", overview.Archive[0].Source.ContentID, overview.Archive[len(overview.Archive)-1].Source.ContentID)
	}
	overviewJSON, err := json.Marshal(overview)
	if err != nil {
		t.Fatal(err)
	}
	if body := string(overviewJSON); !strings.Contains(body, `"replay_format"`) || !strings.Contains(body, `"media_mode":"preview_media"`) || !strings.Contains(body, `#示例成员10`) {
		t.Fatalf("overview replay format = %s", body)
	}
}

func TestCollectorOverviewDoesNotPromoteHistoricalStateToCurrentRuntime(t *testing.T) {
	dir := t.TempDir()
	state, err := collectors.NewStateStore(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := state.Save(collectors.CollectorState{
		SourceKey:     "x:retired",
		LastSuccessAt: time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC),
	}); err != nil {
		t.Fatal(err)
	}
	archive, err := collectors.NewArchiveStore(collectors.ArchiveConfig{Path: filepath.Join(dir, "archive.json")})
	if err != nil {
		t.Fatal(err)
	}
	dashboard := NewDashboard(nil, "")
	dashboard.SetCollectorStores(state, archive)
	overview, err := dashboard.collectorOverviewSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if len(overview.ConfiguredSources) != 0 {
		t.Fatalf("historical state became configured source: %#v", overview.ConfiguredSources)
	}
	if len(overview.States) != 1 || overview.States[0].SourceKey != "x:retired" {
		t.Fatalf("historical evidence should remain readable: %#v", overview.States)
	}
	if len(overview.ByPlatform) != 0 {
		t.Fatalf("historical state became current platform inventory: %#v", overview.ByPlatform)
	}
}

func TestCollectorArchiveSortUsesCreationTimeWhenUpdatesTie(t *testing.T) {
	updatedAt := time.Date(2026, 8, 8, 12, 0, 0, 0, time.UTC)
	records := []collectors.ArchivePublicRecord{
		{ExternalKey: "melink:artist:z-old", CreatedAt: updatedAt.Add(-time.Minute), UpdatedAt: updatedAt},
		{ExternalKey: "melink:artist:a-new", CreatedAt: updatedAt, UpdatedAt: updatedAt},
	}
	sortArchivePublicRecords(records)
	if records[0].ExternalKey != "melink:artist:z-old" || records[1].ExternalKey != "melink:artist:a-new" {
		t.Fatalf("same-update records must retain creation order, got %#v", records)
	}
}

func TestCollectorArchiveAPIAppliesLimitAfterChronologicalSort(t *testing.T) {
	dir := t.TempDir()
	archive, err := collectors.NewArchiveStore(collectors.ArchiveConfig{Path: filepath.Join(dir, "archive.json")})
	if err != nil {
		t.Fatal(err)
	}
	// External keys intentionally sort in the opposite direction from insertion
	// time. The API must return the latest records, not the lexicographically
	// last keys from ArchiveStore.ListPublic().
	for _, contentID := range []string{"z-old", "m-middle", "a-new"} {
		if _, err := archive.SaveDiscovered(collectors.CollectedPost{
			Source: collectors.SourceIdentity{Platform: "tiktok", Account: "creator", ContentID: contentID},
			Text:   "safe",
		}, nil); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
	}
	dashboard := NewDashboard(nil, "")
	dashboard.SetCollectorStores(nil, archive)
	response := httptest.NewRecorder()
	dashboard.collectorArchiveAPI(response, httptest.NewRequest(http.MethodGet, "/api/collectors/archive?platform=tiktok&limit=2", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("archive response = %d body=%s", response.Code, response.Body.String())
	}
	var records []collectors.ArchivePublicRecord
	if err := json.NewDecoder(response.Body).Decode(&records); err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 || records[0].Source.ContentID != "m-middle" || records[1].Source.ContentID != "a-new" {
		t.Fatalf("recent archive = %#v", records)
	}
}
