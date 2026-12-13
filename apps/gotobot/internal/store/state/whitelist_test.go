package state

import (
	"path/filepath"
	"testing"
)

func TestUpsertPreservesExistingAdminFlag(t *testing.T) {
	path := filepath.Join(t.TempDir(), "whitelist.json")
	store, err := NewWhitelistStore(path, []int64{100})
	if err != nil {
		t.Fatalf("NewWhitelistStore: %v", err)
	}
	if !store.IsAdmin(100) {
		t.Fatal("bootstrap admin missing")
	}

	// Re-allowing an existing admin (e.g. /allow to refresh username) must not demote them.
	if err := store.Upsert(WhitelistEntry{UserID: 100, Username: "boss"}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	if !store.IsAdmin(100) {
		t.Fatal("Upsert silently demoted an existing admin")
	}
	entries := store.List()
	if len(entries) != 1 || entries[0].Username != "boss" {
		t.Fatalf("unexpected entries after upsert: %+v", entries)
	}
}

func TestUpsertAddsRegularUser(t *testing.T) {
	path := filepath.Join(t.TempDir(), "whitelist.json")
	store, err := NewWhitelistStore(path, []int64{100})
	if err != nil {
		t.Fatalf("NewWhitelistStore: %v", err)
	}
	if err := store.Upsert(WhitelistEntry{UserID: 200, Username: "fan"}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	if store.IsAdmin(200) {
		t.Fatal("regular user must not become admin")
	}
	if !store.IsAllowed(200) {
		t.Fatal("regular user should be whitelisted")
	}
}
