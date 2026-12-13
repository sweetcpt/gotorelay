package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRunMigrateApplyCreatesUnifiedLayout(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "legacy")
	target := filepath.Join(base, "data")
	if err := os.MkdirAll(source, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "config.yaml"), []byte("token: x\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := runMigrate([]string{"--from", source, "--to", target, "--apply"}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(target, "config", "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "token: x\n" {
		t.Fatalf("unexpected migrated config: %q", data)
	}
	for _, name := range []string{"state", "media", "tmp"} {
		info, err := os.Stat(filepath.Join(target, name))
		if err != nil {
			t.Fatalf("unified layout missing %s: %v", name, err)
		}
		if !info.IsDir() {
			t.Fatalf("unified layout path %s is not a directory", name)
		}
	}
}

func TestRunMigrateCollisionDoesNotCreateTarget(t *testing.T) {
	base := t.TempDir()
	source := filepath.Join(base, "legacy")
	target := filepath.Join(base, "data")
	for path, content := range map[string]string{
		filepath.Join(source, "config.json"):           "{\"source\":\"root\"}\n",
		filepath.Join(source, "config", "config.json"): "{\"source\":\"nested\"}\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	err := runMigrate([]string{"--from", source, "--to", target, "--service", "showroom", "--apply"})
	if err == nil {
		t.Fatal("migration with colliding destinations was accepted")
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("blocked migration created the target tree: %v", err)
	}
}
