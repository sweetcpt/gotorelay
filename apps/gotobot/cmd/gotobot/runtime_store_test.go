package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gotobot/internal/config"
	"gotobot/internal/store"
)

func TestOpenRuntimeStoreCreatesFreshDatabase(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	db, err := openRuntimeStore(config.Config{StateDir: stateDir})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Join(stateDir, "gotorelay.db")); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("database not created: info=%v err=%v", info, err)
	}
}

func TestOpenRuntimeStoreRequiresLegacyMigration(t *testing.T) {
	stateDir := t.TempDir()
	legacy := filepath.Join(stateDir, "task-ledger.json")
	if err := os.WriteFile(legacy, []byte("[]"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := openRuntimeStore(config.Config{StateDir: stateDir})
	if err == nil || !strings.Contains(err.Error(), "migrate-sqlite") {
		t.Fatalf("error=%v, want offline migration instruction", err)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "gotorelay.db")); !os.IsNotExist(err) {
		t.Fatalf("startup created an empty database over legacy state: %v", err)
	}
}

func TestOpenRuntimeStoreRequiresCollectorStateMigration(t *testing.T) {
	stateDir := t.TempDir()
	legacy := filepath.Join(stateDir, "collector-state.json")
	if err := os.WriteFile(legacy, []byte(`{"youtube:a":{"source_key":"youtube:a","baseline_ready":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := openRuntimeStore(config.Config{StateDir: stateDir, CollectorStateFile: legacy})
	if err == nil || !strings.Contains(err.Error(), "migrate-sqlite") {
		t.Fatalf("error=%v, want offline collector-state migration instruction", err)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "gotorelay.db")); !os.IsNotExist(err) {
		t.Fatalf("startup created an empty database over legacy collector state: %v", err)
	}
}

func TestOpenRuntimeStoreAllowsCompletedMigrationWithLegacySourcesRetained(t *testing.T) {
	stateDir := t.TempDir()
	dbPath := filepath.Join(stateDir, "gotorelay.db")
	db, err := store.Open(t.Context(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "task-ledger.json"), []byte("[]"), 0o600); err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(stateDir, "task-ledger.json")
	cfg := config.Config{StateDir: stateDir}
	if empty, err := openRuntimeStore(cfg); err == nil {
		empty.Close()
		t.Fatal("empty database accepted")
	}
	db, err = store.Open(t.Context(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.StageLegacy(t.Context(), []store.LegacySource{{Kind: store.LegacyTaskLedger, Path: legacy}}); err != nil {
		t.Fatal(err)
	}
	if _, err = db.ProjectLegacyTaskLedger(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = openRuntimeStore(cfg)
	if err != nil {
		t.Fatalf("completed migration should retain its JSON backup/source: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	if err = os.WriteFile(legacy, []byte("[ ]"), 0600); err != nil {
		t.Fatal(err)
	}
	if stale, err := openRuntimeStore(cfg); err == nil {
		stale.Close()
		t.Fatal("changed source accepted")
	}
}
func TestRuntimeExclusiveUntilClose(t *testing.T) {
	cfg := config.Config{StateDir: t.TempDir()}
	first, err := openRuntimeStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if second, err := openRuntimeStore(cfg); err == nil {
		second.Close()
		t.Fatal("second instance admitted")
	} else if !strings.Contains(err.Error(), "runtime lock") {
		t.Fatal(err)
	}
	if err = first.Close(); err != nil {
		t.Fatal(err)
	}
	third, err := openRuntimeStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err = third.Close(); err != nil {
		t.Fatal(err)
	}
}
