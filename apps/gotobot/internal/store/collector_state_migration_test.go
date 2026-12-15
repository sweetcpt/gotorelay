package store

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestProjectLegacyCollectorStateRejectsMismatchedSourceIdentity(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	legacy := filepath.Join(root, "collector-state.json")
	if err := os.WriteFile(legacy, []byte(`{"youtube:a":{"source_key":"youtube:b","cursor":"x","baseline_ready":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := Open(ctx, filepath.Join(root, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.StageLegacy(ctx, []LegacySource{{Kind: LegacyCollectorState, Path: legacy}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ProjectLegacyCollectorState(ctx); err == nil {
		t.Fatal("accepted collector state whose source_key differs from its JSON key")
	}
	var count int
	if err := db.read.QueryRowContext(ctx, "SELECT count(*) FROM collector_state").Scan(&count); err != nil || count != 0 {
		t.Fatalf("partial collector state projection: count=%d err=%v", count, err)
	}
}
