package gotobotclient

import (
	"context"
	"net/http"
	"net/url"
	"testing"
)

func TestListTasksEncodesOriginAndUncertainOnly(t *testing.T) {
	var query url.Values
	client, closeFn := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.Query()
		writeEnvelope(w, fixtureTaskListEnvelope)
	}))
	defer closeFn()

	if _, serr := client.ListTasks(context.Background(), ListTasksQuery{
		Origin:        "legacy_import",
		UncertainOnly: true,
		FailureKind:   "legacy_import_unverified",
	}); serr != nil {
		t.Fatalf("list tasks: %v", serr)
	}
	if got := query.Get("origin"); got != "legacy_import" {
		t.Fatalf("origin=%q", got)
	}
	if got := query.Get("uncertain_only"); got != "true" {
		t.Fatalf("uncertain_only=%q", got)
	}
	if got := query.Get("failure_kind"); got != "legacy_import_unverified" {
		t.Fatalf("failure_kind=%q", got)
	}
}

func TestListTasksRejectsUnknownOriginAndLegacyFailureKind(t *testing.T) {
	client, closeFn := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("upstream must not be called for invalid filters")
	}))
	defer closeFn()

	cases := []ListTasksQuery{
		{Origin: "legacy-history"},
		{FailureKind: "legacy_import"},
		{Origin: "legacy_import", FailureKind: "bogus"},
	}
	for _, query := range cases {
		if _, serr := client.ListTasks(context.Background(), query); serr == nil || serr.Code != "INVALID_ARGUMENT" {
			t.Fatalf("query %+v: error=%v", query, serr)
		}
	}
}
