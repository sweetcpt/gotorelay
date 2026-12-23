package store

import (
	"context"
	"path/filepath"
	"testing"
)

func TestOpenListPublicBaseURLAndArchiveColumnsMigrateAndRoundTrip(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "gotorelay.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	for _, tc := range []struct{ table, column string }{
		{"ops_openlist_targets", "public_base_url"},
		{"task_deliveries", "openlist_web_url"},
		{"task_deliveries", "openlist_files_json"},
		{"task_deliveries", "archive_notify"},
		{"task_deliveries", "archive_notified"},
	} {
		var exists bool
		if err := db.read.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pragma_table_info('`+tc.table+`') WHERE name=?)`, tc.column).Scan(&exists); err != nil || !exists {
			t.Fatalf("column %s.%s missing: exists=%v err=%v", tc.table, tc.column, exists, err)
		}
	}

	state := OpsAccountState{SchemaVersion: 4}
	state.OpenListTargets = append(state.OpenListTargets, OpsOpenListTargetRow{
		ID: "openlist-gdrive", DisplayName: "GDrive", BaseURL: "http://127.0.0.1:5244",
		PublicBaseURL: "https://play.example.com", MountPath: "/", Enabled: true,
	})
	if err := db.ReplaceOpsAccountState(state); err != nil {
		t.Fatal(err)
	}
	loaded, err := db.LoadOpsAccountState()
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.OpenListTargets) != 1 || loaded.OpenListTargets[0].PublicBaseURL != "https://play.example.com" {
		t.Fatalf("public_base_url did not round-trip: %#v", loaded.OpenListTargets)
	}
}
