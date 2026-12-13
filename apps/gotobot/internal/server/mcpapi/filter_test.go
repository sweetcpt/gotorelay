package mcpapi

import (
	"context"
	"net/http"
	"testing"
)

type captureTaskProvider struct {
	fixtureProvider
	filter TaskFilter
	page   Page
	called bool
	items  []TaskSummary
}

func (p *captureTaskProvider) ListTasks(_ context.Context, filter TaskFilter, page Page) (TaskPage, error) {
	p.called = true
	p.filter = filter
	p.page = page
	items := p.items
	if items == nil {
		items = []TaskSummary{}
	}
	return TaskPage{Items: items, Limit: page.Limit}, nil
}

func TestTaskListFilterAcceptsOriginAndUncertainOnly(t *testing.T) {
	provider := &captureTaskProvider{}
	server := newTestServer(t, provider, ScopeTasks)
	rec := serve(server, http.MethodGet,
		"/api/mcp/v1/tasks?origin=legacy_import&uncertain_only=true&failure_kind=legacy_import_unverified&limit=5",
		authHeaders())
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !provider.called {
		t.Fatal("provider was not called")
	}
	if provider.filter.Origin != "legacy_import" || !provider.filter.UncertainOnly ||
		provider.filter.FailureKind != "legacy_import_unverified" {
		t.Fatalf("filter not propagated: %+v", provider.filter)
	}
	if provider.page.Limit != 5 {
		t.Fatalf("page limit=%d", provider.page.Limit)
	}
}

func TestTaskListFilterRejectsUnknownOriginAndFailureKind(t *testing.T) {
	for _, query := range []string{
		"origin=legacy-history",
		"failure_kind=legacy_import",
		"origin=live&failure_kind=bogus",
	} {
		provider := &captureTaskProvider{}
		server := newTestServer(t, provider, ScopeTasks)
		rec := serve(server, http.MethodGet, "/api/mcp/v1/tasks?"+query, authHeaders())
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("query %q status=%d body=%s", query, rec.Code, rec.Body.String())
		}
		if provider.called {
			t.Fatalf("invalid query %q reached provider", query)
		}
	}
}

func TestTaskListFilterRejectsNonBooleanUncertainOnly(t *testing.T) {
	provider := &captureTaskProvider{}
	server := newTestServer(t, provider, ScopeTasks)
	rec := serve(server, http.MethodGet, "/api/mcp/v1/tasks?uncertain_only=yes", authHeaders())
	if rec.Code != http.StatusBadRequest || provider.called {
		t.Fatalf("non-boolean uncertain_only: status=%d called=%t", rec.Code, provider.called)
	}
}
