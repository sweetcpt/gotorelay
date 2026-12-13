package ops

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSourceRegistryStableNumericIdentitySurvivesCreateUpdateImportAndReopen(t *testing.T) {
	for _, platform := range []string{"x", "instagram"} {
		t.Run(platform, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "registry.json")
			registry, err := OpenSourceRegistry(path, RegistryOptions{})
			if err != nil {
				t.Fatal(err)
			}
			profile := "https://twitter.com/Alice/"
			if platform == "instagram" {
				profile = "https://instagram.com/Alice/"
			}
			const stableID = "1234567890123456789"
			created, err := registry.Create(Source{Platform: platform, AccountID: stableID, TargetURL: profile, Enabled: true})
			if err != nil || created.AccountID != stableID || created.TargetURL != profile {
				t.Fatalf("numeric identity was rejected or rewritten: %#v err=%v", created, err)
			}
			renamedProfile := strings.Replace(profile, "Alice", "Renamed_1", 1)
			updated := created
			updated.TargetURL = renamedProfile
			updated.Enabled = false
			updated, err = registry.Update(created.ID, updated)
			if err != nil || updated.ID != created.ID || updated.AccountID != stableID || updated.TargetURL != renamedProfile || updated.Enabled {
				t.Fatalf("profile update changed stable identity: %#v err=%v", updated, err)
			}
			report := registry.ImportLegacySources([]Source{{Platform: platform, AccountID: stableID, TargetURL: profile, Enabled: true}})
			if report.Existing != 1 || report.Imported != 0 || report.Skipped != 0 {
				t.Fatalf("repeat import changed identity ownership: %#v", report)
			}
			got, err := registry.Get(created.ID)
			if err != nil || got.Revision != updated.Revision || got.Enabled || got.TargetURL != renamedProfile {
				t.Fatalf("import overwrote newer configuration: %#v err=%v", got, err)
			}
			if _, err := registry.Create(Source{Platform: platform, AccountID: stableID, TargetURL: profile, Enabled: true}); !errors.Is(err, ErrSourceDuplicate) {
				t.Fatalf("same stable ID was not deduplicated: %v", err)
			}
			registry, err = OpenSourceRegistry(path, RegistryOptions{})
			if err != nil {
				t.Fatal(err)
			}
			got, err = registry.Get(created.ID)
			if err != nil || got.ID != created.ID || got.AccountID != stableID || got.TargetURL != renamedProfile || got.Enabled {
				t.Fatalf("reopen changed identity or locator: %#v err=%v", got, err)
			}
			other, err := registry.Create(Source{Platform: platform, AccountID: "9876543210987654321", TargetURL: strings.Replace(profile, "Alice", "Other", 1), Enabled: true})
			if err != nil || other.ID == created.ID || len(registry.List()) != 2 {
				t.Fatalf("different stable IDs were merged: %#v err=%v", other, err)
			}
		})
	}
}

func TestSourceRegistryStableNumericIdentityRequiresSafePublicProfile(t *testing.T) {
	for _, platform := range []string{"x", "instagram"} {
		host := "https://x.com/"
		if platform == "instagram" {
			host = "https://www.instagram.com/"
		}
		for _, target := range []string{
			"", "alice", host + "alice?marker=TEST_MARKER", host + "alice?",
			host + "alice#fragment", strings.Replace(host, "https://", "https://test-user:test-value@", 1) + "alice",
			"https://example.invalid/alice", host + "alice/status/123",
			"file:///tmp/profile", "ftp://x.com/alice",
		} {
			registry := NewSourceRegistry(RegistryOptions{})
			if _, err := registry.Create(Source{Platform: platform, AccountID: "1234567890123456789", TargetURL: target, Enabled: true}); !errors.Is(err, ErrSourceInvalid) {
				t.Fatalf("%s accepted an unsafe or non-profile locator: %v", platform, err)
			}
			if len(registry.List()) != 0 {
				t.Fatal("rejected source changed registry")
			}
		}
		registry := NewSourceRegistry(RegistryOptions{})
		if _, err := registry.Create(Source{Platform: platform, AccountID: "alice", TargetURL: host + "bob", Enabled: true}); !errors.Is(err, ErrSourceInvalid) {
			t.Fatalf("%s non-numeric handle/profile mismatch became legal: %v", platform, err)
		}
	}
}

func TestSourceRegistryStableNumericIdentityImportsNativeSeedsAndJoinsPeopleByID(t *testing.T) {
	for _, platform := range []string{"x", "instagram"} {
		t.Run(platform, func(t *testing.T) {
			registry := NewSourceRegistry(RegistryOptions{})
			dashboard := NewDashboard(nil, "")
			dashboard.SetSourceRegistry(registry)
			profile := "https://x.com/alice"
			if platform == "instagram" {
				profile = "https://www.instagram.com/alice/"
			}
			const stableID = "1234567890123456789"
			report := dashboard.SetNativeSourceSeeds([]Source{{Platform: platform, AccountID: stableID, TargetURL: profile, Enabled: true}})
			if report.Imported != 1 || report.Skipped != 0 || len(report.Errors) != 0 {
				t.Fatalf("native stable-ID seed was not imported: %#v", report)
			}
			source := registry.List()[0]
			path := filepath.Join(t.TempDir(), "people.yaml")
			if err := os.WriteFile(path, []byte("people: []\ntargets: []\n"), 0600); err != nil {
				t.Fatal(err)
			}
			people, err := NewSourcesTargetsStore(path)
			if err != nil {
				t.Fatal(err)
			}
			dashboard.SetSourcesTargetsStore(people)
			person := Person{ID: "person-1", DisplayName: "Fixture", Enabled: true,
				Bindings: []PersonSourceBinding{{ID: "binding-1", SourceID: source.ID, Handle: "@alice", Enabled: true}}}
			dashboard.populateRegistryBindings(&person)
			if person.Bindings[0].AccountID != stableID || person.Bindings[0].Handle != "@alice" {
				t.Fatalf("binding replaced stable ID with handle: %#v", person.Bindings[0])
			}
			if err := dashboard.validateRegistryBindings(person, false); err != nil {
				t.Fatalf("stable-ID binding rejected: %v", err)
			}
			if _, err := people.UpsertPerson(person); err != nil {
				t.Fatal(err)
			}
			options, err := dashboard.sourceOptions()
			if err != nil || len(options) != 1 || options[0].SourceID != source.ID || options[0].AccountID != stableID ||
				!options[0].Bound || options[0].BindingConflict || options[0].PersonID != person.ID || options[0].Handle != "@alice" {
				t.Fatalf("People/Registry join changed identity: %#v err=%v", options, err)
			}
			person.Bindings[0].AccountID = "alice"
			if err := dashboard.validateRegistryBindings(person, false); err == nil {
				t.Fatal("unverified handle alias was accepted as the stable account ID")
			}
		})
	}
}
