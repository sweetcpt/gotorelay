package showroom

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gotobot/internal/collector"
)

type fakeStates struct{ items []collectors.CollectorState }

func (f fakeStates) List() ([]collectors.CollectorState, error) { return f.items, nil }

func TestDashboardProjectorWritesFreshSchema(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "dashboard.json")
	now := time.Date(2026, 12, 23, 4, 0, 0, 0, time.UTC)
	f := fakeStates{items: []collectors.CollectorState{
		{SourceKey: "showroom:joy_konoa_amano", UpdatedAt: now.Add(-time.Minute), Cursor: `{"was_live":false}`},
		{SourceKey: "showroom:nearlyequal_joy_official", UpdatedAt: now.Add(-2 * time.Minute), LastError: "http_429"},
		{SourceKey: "instagram:ignored", UpdatedAt: now},
	}}
	p := NewDashboardProjector(path, map[string]string{
		"JOY_KONOA_AMANO":          "天野香乃愛",
		"nearlyequal_joy_official": "\u2252JOY公式",
	}, f)
	p.Now = func() time.Time { return now }

	n, err := p.Write()
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("rooms written = %d, want 2 (instagram excluded)", n)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got dashboardFile
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("output is not valid dashboard json: %v", err)
	}
	if got.SchemaVersion != 1 {
		t.Fatalf("schema_version = %d, want 1", got.SchemaVersion)
	}
	if !got.UpdatedAt.Equal(now) {
		t.Fatalf("updated_at = %v, want %v", got.UpdatedAt, now)
	}
	if _, ok := got.Rooms["JOY_KONOA_AMANO"]; !ok {
		t.Fatalf("missing room, got %v", sortedRoomKeys(got.Rooms))
	}
	failed := got.Rooms["nearlyequal_joy_official"]
	if failed.Status != "failed" {
		t.Fatalf("failed room status = %q, want failed", failed.Status)
	}
	if failed.DisplayName != "\u2252JOY公式" {
		t.Fatalf("failed room display name = %q", failed.DisplayName)
	}
}

func TestDashboardProjectorEmptyStateDoesNotClobber(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "dashboard.json")
	if err := os.WriteFile(path, []byte(`{"schema_version":1,"updated_at":"2026-01-01T00:00:00Z"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	p := NewDashboardProjector(path, nil, fakeStates{})
	n, err := p.Write()
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("empty state wrote %d rooms, want 0", n)
	}
	b, _ := os.ReadFile(path)
	if string(b) != `{"schema_version":1,"updated_at":"2026-01-01T00:00:00Z"}` {
		t.Fatalf("empty state must not clobber the dashboard file, got %s", b)
	}
}
