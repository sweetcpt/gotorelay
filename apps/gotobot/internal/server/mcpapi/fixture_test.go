package mcpapi

import (
	"context"
	"errors"
	"fmt"
)

// fixtureProvider is a fully synthetic QueryProvider for tests. It never
// touches GotoBot state and contains no real IDs, paths or credentials.
type fixtureProvider struct {
	healthErr error
	listErr   error
	getMiss   bool
	pageSize  int
}

func (f *fixtureProvider) HealthSnapshot(context.Context) (HealthData, error) {
	if f.healthErr != nil {
		return HealthData{}, f.healthErr
	}
	return HealthData{OK: true, ObservedAt: "2026-11-24T00:00:00Z"}, nil
}

func (f *fixtureProvider) ListTasks(_ context.Context, _ TaskFilter, page Page) (TaskPage, error) {
	if f.listErr != nil {
		return TaskPage{}, f.listErr
	}
	n := page.Limit
	if f.pageSize > 0 && f.pageSize < n {
		n = f.pageSize
	}
	start := 0
	items := make([]TaskSummary, 0, n)
	for i := 0; i < n; i++ {
		items = append(items, TaskSummary{
			TaskID: fmt.Sprintf("task-%03d", start+i),
			Kind:   "get",
			Status: "done",
		})
	}
	return TaskPage{Items: items, Limit: page.Limit}, nil
}

func (f *fixtureProvider) GetTask(_ context.Context, id string) (*TaskDetail, error) {
	if f.getMiss {
		return nil, nil
	}
	return &TaskDetail{TaskSummary: TaskSummary{TaskID: id, Kind: "get", Status: "done"}}, nil
}

func (f *fixtureProvider) ListReceipts(_ context.Context, _ string, page Page) (ReceiptPage, error) {
	items := make([]Receipt, 0, page.Limit)
	for i := 0; i < page.Limit; i++ {
		items = append(items, Receipt{
			TargetAlias:    fmt.Sprintf("alias-%d", i),
			Status:         "done",
			StatusEvidence: "receipt",
			HasReceiptID:   false,
		})
	}
	return ReceiptPage{Items: items, Limit: page.Limit}, nil
}

func (f *fixtureProvider) ListMedia(_ context.Context, _ string, page Page) (MediaPage, error) {
	items := make([]Media, 0, page.Limit)
	for i := 0; i < page.Limit; i++ {
		items = append(items, Media{
			ArtifactID: fmt.Sprintf("media-%d", i),
			State:      "present",
		})
	}
	return MediaPage{Items: items, Limit: page.Limit}, nil
}

func (f *fixtureProvider) Overview(context.Context) (OverviewData, error) {
	return OverviewData{
		Tasks: map[string]int{"done": 1},
	}, nil
}

var errFixtureUpstream = errors.New("synthetic upstream failure")

func newTestServer(t interface{ Fatalf(string, ...interface{}) }, provider QueryProvider, scopes ...string) *Server {
	cfg := Config{
		Token:         "unit-test-token-not-a-real-secret",
		AllowedScopes: scopes,
		Owner:         "owner-1",
		Node:          "node-1",
		Provider:      provider,
		MaxPage:       100,
	}
	s, err := New(cfg)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	return s
}
