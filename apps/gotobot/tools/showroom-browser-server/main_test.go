package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"gotobot/internal/server/ops"
)

func TestDashboardPreviewHandlerKeepsDashboardTasksRoute(t *testing.T) {
	handler := dashboardPreviewHandler(ops.NewDashboard(nil, ""))
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/tasks", nil))
	if res.Code != http.StatusOK {
		t.Fatalf("tasks page status = %d, body=%s", res.Code, res.Body.String())
	}
}

func TestDashboardFileFromArgsUsesExistingFileWithoutCleanup(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "dashboard.json")
	if err := os.WriteFile(path, []byte(`{"schema_version":1}`), 0600); err != nil {
		t.Fatal(err)
	}

	got, cleanup, err := dashboardFileFromArgs([]string{"-dashboard-file", path})
	if err != nil {
		t.Fatal(err)
	}
	if got != path {
		t.Fatalf("path = %q, want %q", got, path)
	}
	cleanup()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("explicit dashboard file was removed: %v", err)
	}
}

func TestDashboardFileFromArgsRejectsMissingFile(t *testing.T) {
	_, cleanup, err := dashboardFileFromArgs([]string{"-dashboard-file", filepath.Join(t.TempDir(), "missing.json")})
	if cleanup != nil {
		cleanup()
	}
	if err == nil {
		t.Fatal("expected missing dashboard file error")
	}
}

func TestDashboardFileFromArgsCreatesFixtureByDefault(t *testing.T) {
	path, cleanup, err := dashboardFileFromArgs(nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("fixture file missing: %v", err)
	}
	cleanup()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("fixture file still exists after cleanup, err=%v", err)
	}
}
