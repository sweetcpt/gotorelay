package ops

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUpsertPersonRejectsNewLegacyDuplicate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("targets: []\n"), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := NewSourcesTargetsStore(path)
	if err != nil {
		t.Fatal(err)
	}
	person := Person{ID: "person-one", DisplayName: "One", Enabled: true, Bindings: []PersonSourceBinding{
		{ID: "canonical", SourceID: "source-one", Platform: "x", AccountID: "alice", Handle: "alice", Enabled: true},
	}}
	if _, err := store.UpsertPerson(person); err != nil {
		t.Fatal(err)
	}
	person.Bindings = append(person.Bindings, PersonSourceBinding{ID: "old", Platform: "x", AccountID: "alice", Handle: "alice", Enabled: true})
	if _, err := store.UpsertPerson(person); err == nil {
		t.Fatal("new duplicate legacy binding was accepted")
	}
	saved, found, err := store.Person(person.ID)
	if err != nil || !found || len(saved.Bindings) != 1 {
		t.Fatalf("saved bindings changed: %+v, %v", saved.Bindings, err)
	}
}

func TestSourcesTargetsWindowsRenameFallbackPreservesUpdate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("targets: []\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	store, err := NewSourcesTargetsStore(path)
	if err != nil {
		t.Fatal(err)
	}
	original := sourcesTargetsRename
	defer func() { sourcesTargetsRename = original }()
	calls := 0
	sourcesTargetsRename = func(old, new string) error {
		calls++
		if calls == 1 {
			return errors.New("replace existing")
		}
		return os.Rename(old, new)
	}
	if _, err := store.UpsertPerson(Person{ID: "person-fallback", DisplayName: "Fallback", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if calls < 3 {
		t.Fatalf("rename calls=%d", calls)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
}

func TestSourcesTargetsRenameFailureRestoresOriginal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	originalBody := []byte("targets: []\nmarker: original\n")
	if err := os.WriteFile(path, originalBody, 0o600); err != nil {
		t.Fatal(err)
	}
	store, _ := NewSourcesTargetsStore(path)
	original := sourcesTargetsRename
	defer func() { sourcesTargetsRename = original }()
	calls := 0
	sourcesTargetsRename = func(old, new string) error {
		calls++
		if calls == 1 || calls == 3 {
			return errors.New("injected rename failure")
		}
		return os.Rename(old, new)
	}
	if _, err := store.UpsertPerson(Person{ID: "person-fail", DisplayName: "Fail", Enabled: true}); err == nil {
		t.Fatal("expected replacement error")
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != string(originalBody) {
		t.Fatalf("original not restored: %s", body)
	}
}

func TestSourcesTargetsRecoversUniqueBackupWhenPrimaryMissing(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	backup := path + ".source-target-backup-crash"
	if err := os.WriteFile(backup, []byte("targets: []\nmarker: backup\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := NewSourcesTargetsStore(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Targets) != 0 {
		t.Fatalf("recovered config=%+v", cfg)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(backup); !os.IsNotExist(err) {
		t.Fatalf("backup remains, err=%v", err)
	}
}

func TestSourcesTargetsMigratesLegacyTargetsToStablePeopleAndPersistsBindings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(`tgbot:
  token: SECRET-MUST-SURVIVE
targets:
  - name: 示例成员10
    x_username: sample_creator_
    ins_username: sample_creator_official
`), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := NewSourcesTargetsStore(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.People) != 1 || !strings.HasPrefix(cfg.People[0].ID, "person-") || len(cfg.People[0].Bindings) != 2 {
		t.Fatalf("legacy migration = %#v", cfg)
	}
	person := cfg.People[0]
	person.Bindings = append(person.Bindings, PersonSourceBinding{ID: "binding-youtube-main", Platform: "youtube", AccountID: "UC-stable-channel", Handle: "@sample", DisplayName: "YouTube", Enabled: true})
	stored, err := store.UpsertPerson(person)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored.Bindings) != 3 {
		t.Fatalf("stored person = %#v", stored)
	}
	reloaded, err := NewSourcesTargetsStore(path)
	if err != nil {
		t.Fatal(err)
	}
	after, err := reloaded.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(after.People) != 1 || len(after.People[0].Bindings) != 3 || after.People[0].Bindings[2].AccountID != "UC-stable-channel" {
		t.Fatalf("people after restart = %#v", after.People)
	}
	if len(after.Targets) != 1 || after.Targets[0].PersonID != person.ID || after.Targets[0].YouTubeID != "@sample" {
		t.Fatalf("legacy monitor projection = %#v", after.Targets)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "SECRET-MUST-SURVIVE") || !strings.Contains(string(body), "people:") || !strings.Contains(string(body), "person_id:") {
		t.Fatalf("persisted YAML = %s", body)
	}
}

func TestSourcesTargetsDeletePersonRemovesLegacyMonitorTarget(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("targets: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, _ := NewSourcesTargetsStore(path)
	if _, err := store.UpsertPerson(Person{ID: "person-one", DisplayName: "One", Enabled: true, Bindings: []PersonSourceBinding{{ID: "binding-x-one", Platform: "x", AccountID: "x-one", Handle: "x_one", Enabled: true}}}); err != nil {
		t.Fatal(err)
	}
	if err := store.DeletePerson("person-one"); err != nil {
		t.Fatal(err)
	}
	cfg, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.People) != 0 || len(cfg.Targets) != 0 {
		t.Fatalf("deleted config = %#v", cfg)
	}
}

func TestSourcesTargetsPersistsBindingSourceIDAcrossRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("targets: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := NewSourcesTargetsStore(path)
	if err != nil {
		t.Fatal(err)
	}
	person := Person{
		ID:          "person-source-id",
		DisplayName: "Source ID",
		Enabled:     true,
		Bindings: []PersonSourceBinding{{
			ID:        "binding-source-id",
			SourceID:  "source-account-123",
			Platform:  "x",
			AccountID: "account-123",
			Handle:    "@source",
			Enabled:   true,
		}},
	}
	if _, err := store.UpsertPerson(person); err != nil {
		t.Fatal(err)
	}

	reloaded, err := NewSourcesTargetsStore(path)
	if err != nil {
		t.Fatal(err)
	}
	people, err := reloaded.People()
	if err != nil {
		t.Fatal(err)
	}
	if len(people) != 1 || len(people[0].Bindings) != 1 || people[0].Bindings[0].SourceID != "source-account-123" {
		t.Fatalf("binding source id after restart = %#v", people)
	}
	cfg, err := reloaded.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Targets) != 1 || cfg.Targets[0].XUsername != "@source" || cfg.Targets[0].PersonID != "person-source-id" {
		t.Fatalf("legacy monitor projection changed = %#v", cfg.Targets)
	}
}
