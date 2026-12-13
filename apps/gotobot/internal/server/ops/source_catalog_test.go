package ops

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"gotobot/internal/collector"
)

func TestSourceOptionConflictingOwnerIsVisibleAndNeverChosenImplicitly(t *testing.T) {
	option := SourceOption{Platform: PlatformInstagram, AccountID: "same_handle", SourceID: "source-same", Enabled: true}
	option = assignSourceOptionOwner(option, Person{ID: "person-one", DisplayName: "One", Enabled: true},
		PersonSourceBinding{ID: "binding-one", SourceID: "source-same", Platform: "instagram", AccountID: "same_handle", Enabled: true})
	if option.PersonID != "person-one" || option.BindingConflict {
		t.Fatalf("first owner not set: %#v", option)
	}
	option = assignSourceOptionOwner(option, Person{ID: "person-two", DisplayName: "Two", Enabled: true},
		PersonSourceBinding{ID: "binding-two", SourceID: "source-same", Platform: "instagram", AccountID: "SAME_HANDLE", Enabled: true})
	if !option.BindingConflict || option.Enabled || option.PersonID != "" || !option.Bound {
		t.Fatalf("conflicting owner was silently selected: %#v", option)
	}
	option = assignSourceOptionOwner(option, Person{ID: "person-three", DisplayName: "Three", Enabled: true},
		PersonSourceBinding{ID: "binding-three", SourceID: "source-same", Platform: "instagram", AccountID: "same_handle", Enabled: true})
	if !option.BindingConflict || option.PersonID != "" {
		t.Fatalf("third owner removed the conflict: %#v", option)
	}
}

func TestSourceOptionsPreferRegistryAndAssociateBinding(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "people.yaml")
	if err := os.WriteFile(path, []byte("people: []\ntargets: []\n"), 0600); err != nil {
		t.Fatal(err)
	}
	people, err := NewSourcesTargetsStore(path)
	if err != nil {
		t.Fatal(err)
	}
	reg := NewSourceRegistry(RegistryOptions{IDGenerator: func() string { return "src-alice" }})
	src, err := reg.Create(Source{Platform: "x", AccountID: "alice", TargetURL: "https://x.example/alice", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := people.UpsertPerson(Person{ID: "p1", DisplayName: "Alice", Enabled: true, Bindings: []PersonSourceBinding{{ID: "b1", SourceID: src.ID, Platform: "x", AccountID: "alice", Handle: "alice", Enabled: true}}}); err != nil {
		t.Fatal(err)
	}
	d := NewDashboard(nil, "")
	d.SetSourceRegistry(reg)
	d.SetSourcesTargetsStore(people)
	options, err := d.sourceOptions()
	if err != nil {
		t.Fatal(err)
	}
	if len(options) != 1 || options[0].SourceID != src.ID || !options[0].Bound || options[0].Legacy || options[0].RegistryState != SourceStatePendingApply || options[0].RegistryRevision != 1 {
		t.Fatalf("registry option=%#v", options)
	}
}

func TestSourceOptionsMergeLegacyBindingWithRegistryIdentity(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "people.yaml")
	if err := os.WriteFile(path, []byte("people: []\ntargets: []\n"), 0600); err != nil {
		t.Fatal(err)
	}
	people, _ := NewSourcesTargetsStore(path)
	if _, err := people.UpsertPerson(Person{ID: "p1", DisplayName: "Alice", Enabled: true, Bindings: []PersonSourceBinding{{ID: "b1", Platform: "x", AccountID: "alice", Handle: "@alice", Enabled: true}}}); err != nil {
		t.Fatal(err)
	}
	reg := NewSourceRegistry(RegistryOptions{IDGenerator: func() string { return "src-alice" }})
	if _, err := reg.Create(Source{Platform: "x", AccountID: "alice", TargetURL: "https://x.example/alice", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	d := NewDashboard(nil, "")
	d.SetSourceRegistry(reg)
	d.SetSourcesTargetsStore(people)
	options, err := d.sourceOptions()
	if err != nil {
		t.Fatal(err)
	}
	if len(options) != 1 || options[0].SourceID != "src-alice" || !options[0].Bound || options[0].PersonID != "p1" || options[0].BindingID != "b1" {
		t.Fatalf("options=%#v", options)
	}
}

func TestSourceOptionsMergeXURLAndUsernameVariantsWithoutDroppingBindings(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "people.yaml")
	if err := os.WriteFile(path, []byte("people: []\ntargets: []\n"), 0600); err != nil {
		t.Fatal(err)
	}
	people, err := NewSourcesTargetsStore(path)
	if err != nil {
		t.Fatal(err)
	}
	registry := NewSourceRegistry(RegistryOptions{})
	identities := []struct {
		name, accountID, targetURL, legacyID string
	}{
		{"Demo", "demo_singer", "https://x.com/demo_singer", "demo_singer"},
		{"Sample", "sample_creator_", "https://x.com/sample_creator_", "@Sample_Creator_"},
		{"Example", "example_artist_", "https://x.com/example_artist_", "https://twitter.com/Example_Artist_/"},
	}
	for _, identity := range identities {
		_, err := registry.Create(Source{Platform: "x", AccountID: identity.accountID, TargetURL: identity.targetURL, DisplayName: identity.name, Enabled: true})
		if err != nil {
			t.Fatal(err)
		}
		_, err = people.UpsertPerson(Person{ID: "person-" + identity.accountID, DisplayName: identity.name, Enabled: true, Bindings: []PersonSourceBinding{{ID: "binding-" + identity.accountID, Platform: "x", AccountID: identity.legacyID, Handle: identity.legacyID, Enabled: true}}})
		if err != nil {
			t.Fatal(err)
		}
	}
	dashboard := NewDashboard(nil, "")
	dashboard.SetSourceRegistry(registry)
	dashboard.SetSourcesTargetsStore(people)
	options, err := dashboard.sourceOptions()
	if err != nil {
		t.Fatal(err)
	}
	if len(options) != len(identities) {
		t.Fatalf("duplicate X identities were exposed as separate options: %#v", options)
	}
	for _, option := range options {
		if option.SourceID == "" || !option.Bound || option.PersonID == "" || option.BindingID == "" || option.Legacy {
			t.Errorf("legacy binding was not merged into its canonical registry identity: %#v", option)
		}
	}
}

func TestSourceOptionsMELinkUsesRoomInsteadOfLoginProfile(t *testing.T) {
	ids := []string{"src-room", "src-login"}
	nextID := 0
	reg := NewSourceRegistry(RegistryOptions{IDGenerator: func() string { id := ids[nextID]; nextID++; return id }})
	room, err := reg.Create(Source{Platform: "melink", AccountID: "43", RoomID: "43", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Create(Source{Platform: "melink", AccountID: "talk-vault", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	runtime := collectors.NewRuntime(nil, collectors.RetryPolicy{}, time.Now, collectors.RuntimeSchedule{Collector: dashboardTestCollector{key: "melink:talk-vault"}})
	d := NewDashboard(nil, "")
	d.SetSourceRegistry(reg)
	d.SetCollectorRuntime(runtime)
	options, err := d.sourceOptions()
	if err != nil {
		t.Fatal(err)
	}
	if len(options) != 1 || options[0].SourceID != room.ID || options[0].AccountID != "43" || options[0].Handle != "43" {
		t.Fatalf("ME LINK options=%#v", options)
	}
}

func TestLegacyProfileURLCanonicalizesHandlesAndSkipsUnsafe(t *testing.T) {
	tests := map[string]string{
		"x|@alice":         "https://x.com/alice",
		"instagram|@alice": "https://www.instagram.com/alice",
		"youtube|@alice":   "https://www.youtube.com/@alice",
		"youtube|UCabc123": "https://www.youtube.com/channel/UCabc123",
	}
	for input, want := range tests {
		parts := splitCatalogTestKey(input)
		if got := legacyProfileURL(parts[0], parts[1]); got != want {
			t.Errorf("legacyProfileURL(%q,%q)=%q, want %q", parts[0], parts[1], got, want)
		}
	}
	for _, raw := range []string{"@alice?token=secret", "https://x.com/alice?token=secret", "https://x.com/alice#frag", "https://user:pass@x.com/alice"} {
		if got := legacyProfileURL("x", raw); got != "" {
			t.Errorf("unsafe URL %q became %q", raw, got)
		}
	}
}

func TestImportLegacySourceMetadataUsesPublicHandleURL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "people.yaml")
	if err := os.WriteFile(path, []byte("people: []\ntargets: []\n"), 0600); err != nil {
		t.Fatal(err)
	}
	people, _ := NewSourcesTargetsStore(path)
	if _, err := people.UpsertPerson(Person{ID: "p1", DisplayName: "Alice", Enabled: true, Bindings: []PersonSourceBinding{{ID: "b1", Platform: "x", AccountID: "alice", Handle: "@alice", Enabled: true}}}); err != nil {
		t.Fatal(err)
	}
	reg := NewSourceRegistry(RegistryOptions{IDGenerator: func() string { return "src-import" }})
	d := NewDashboard(nil, "")
	d.SetSourcesTargetsStore(people)
	d.SetSourceRegistry(reg)
	report := d.ImportLegacySourceMetadata()
	if report.Imported != 1 || report.Skipped != 0 {
		t.Fatalf("import report=%#v", report)
	}
	sources := reg.List()
	if len(sources) != 1 || sources[0].TargetURL != "https://x.com/alice" {
		t.Fatalf("imported sources=%#v", sources)
	}
}

func TestImportLegacySourceMetadataUsesAccountIDWhenHandleMissing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "people.yaml")
	if err := os.WriteFile(path, []byte("people: []\ntargets: []\n"), 0600); err != nil {
		t.Fatal(err)
	}
	people, _ := NewSourcesTargetsStore(path)
	if _, err := people.UpsertPerson(Person{ID: "p1", DisplayName: "Alice", Enabled: true, Bindings: []PersonSourceBinding{{ID: "b1", Platform: "instagram", AccountID: "alice", Enabled: true}}}); err != nil {
		t.Fatal(err)
	}
	reg := NewSourceRegistry(RegistryOptions{IDGenerator: func() string { return "src-import" }})
	d := NewDashboard(nil, "")
	d.SetSourcesTargetsStore(people)
	d.SetSourceRegistry(reg)
	report := d.ImportLegacySourceMetadata()
	if report.Imported != 1 || report.Skipped != 0 {
		t.Fatalf("import report=%#v", report)
	}
	sources := reg.List()
	if len(sources) != 1 || sources[0].TargetURL != "https://www.instagram.com/alice/" {
		t.Fatalf("imported sources=%#v", sources)
	}
}

func splitCatalogTestKey(value string) []string {
	for i := 0; i < len(value); i++ {
		if value[i] == '|' {
			return []string{value[:i], value[i+1:]}
		}
	}
	return []string{value, ""}
}
