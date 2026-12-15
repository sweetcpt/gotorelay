package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gotobot/internal/scheduler/tasks"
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

func TestRunCleanupResumesFingerprintVerifiedRetryUnderExplicitRoot(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "collector-media")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	ledgerPath := filepath.Join(base, "task-ledger.json")
	ledger, err := tasks.NewLedger(ledgerPath)
	if err != nil {
		t.Fatal(err)
	}
	artifact := filepath.Join(root, "recording.mp4")
	content := []byte("verified recording")
	if err := os.WriteFile(artifact, content, 0o600); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(content)
	now := time.Now().UTC()
	task := tasks.Task{ID: "cleanup-cli-test", Kind: tasks.KindGet, URL: "https://example.invalid/video", Target: tasks.Target{Kind: tasks.PeerChannel, ID: 1}}
	if _, _, err := ledger.CreateOrGet(tasks.RecordForTask(task, "telegram", true)); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Update(task.ID, func(record *tasks.Record) {
		record.Status = tasks.StatusCleanupPending
		record.ManagedByTGBot = true
		record.Queue.State = tasks.QueueCompleted
		record.ArtifactPaths = []string{artifact}
		record.CleanupAfter = now.Add(-time.Hour)
		record.NextCleanupAt = now.Add(time.Hour)
		record.Error = `cleanup failed: unsafe artifact path: "` + artifact + `"`
		record.Deliveries = []tasks.Delivery{{TargetID: "legacy:telegram", Required: true, Status: tasks.DeliverySuccess, Target: tasks.Target{Kind: tasks.PeerChannel, ID: 1}, Attempts: 1, UpdatedAt: now}}
		record.Artifacts = []tasks.ArtifactRef{{Path: artifact, Owner: tasks.SourceOwnedByTGBot, State: tasks.ArtifactRetained, DeletePolicy: tasks.DeleteAfterRetention, SHA256: hex.EncodeToString(digest[:])}}
	}); err != nil {
		t.Fatal(err)
	}
	if err := runCleanup([]string{"--ledger", ledgerPath, "--root", root, "--offline-confirmed", "--resume-unsafe-root"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(artifact); !os.IsNotExist(err) {
		t.Fatalf("verified expired artifact remains, stat err=%v", err)
	}
	reloaded, err := tasks.NewLedger(ledgerPath)
	if err != nil {
		t.Fatal(err)
	}
	cleaned, found := reloaded.Get(task.ID)
	if !found || cleaned.Status != tasks.StatusCleaned {
		t.Fatalf("cleanup task = %#v, want cleaned", cleaned)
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
