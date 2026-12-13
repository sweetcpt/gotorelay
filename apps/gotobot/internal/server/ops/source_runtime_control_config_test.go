package ops

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeNativeControlConfig(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func attachNativeControlConfig(t *testing.T, d *Dashboard, path, platform string) *SourcesTargetsStore {
	t.Helper()
	targets, err := NewSourcesTargetsStore(path)
	if err != nil {
		t.Fatal(err)
	}
	d.SetSourcesTargetsStore(targets)
	if platform == "x" || platform == "instagram" {
		legacy, err := NewSourcesStoreForPlatform(path, platform)
		if err != nil {
			t.Fatal(err)
		}
		if platform == "x" {
			d.SetSourcesXStore(legacy)
		} else {
			d.SetSourcesInstagramStore(legacy)
		}
	}
	return targets
}

func nativeControlConfigSeed(platform string) Source {
	if platform == "tiktok" {
		return nativeTikTokSeed()
	}
	host := "https://x.com/"
	if platform == "instagram" {
		host = "https://www.instagram.com/"
	}
	return Source{Platform: platform, AccountID: "1234567890123456789", TargetURL: host + "alice", Enabled: true}
}

func canonicalControlConfig(source Source, sourceID string, personEnabled, bindingEnabled bool) string {
	id := ""
	if sourceID != "" {
		id = fmt.Sprintf("        source_id: %q\n", sourceID)
	}
	platformBlock := fmt.Sprintf("%s:\n  enabled: false\n", source.Platform)
	if source.Platform == "instagram" {
		platformBlock += fmt.Sprintf("  native_owner_account_ids: [%q]\n", source.AccountID)
	}
	return fmt.Sprintf("%stargets: []\npeople:\n  - id: person-one\n    display_name: Fixture\n    enabled: %t\n    bindings:\n      - id: binding-one\n%s        platform: %s\n        account_id: %q\n        handle: alice\n        enabled: %t\n",
		platformBlock, personEnabled, id, source.Platform, source.AccountID, bindingEnabled)
}

func TestNativeSourceControlCanonicalDisablesApplyOnNextPollAndRestart(t *testing.T) {
	for _, platform := range []string{"x", "instagram", "tiktok"} {
		for _, withSourceID := range []bool{false, true} {
			for _, disabled := range []string{"person", "binding"} {
				t.Run(fmt.Sprintf("%s/source_id_%t/%s", platform, withSourceID, disabled), func(t *testing.T) {
					root := t.TempDir()
					path, registryPath := filepath.Join(root, "monitor.yaml"), filepath.Join(root, "registry.json")
					writeNativeControlConfig(t, path, fmt.Sprintf("%s:\n  enabled: false\ntargets: []\n", platform))
					registry, err := OpenSourceRegistry(registryPath, RegistryOptions{})
					if err != nil {
						t.Fatal(err)
					}
					d := NewDashboard(nil, "")
					attachNativeControlConfig(t, d, path, platform)
					seed := nativeControlConfigSeed(platform)
					runtime, source, runs := attachNativeControlFixture(t, d, registry, seed, false)
					bindingSourceID := ""
					if withSourceID {
						bindingSourceID = source.ID
					}
					writeNativeControlConfig(t, path, canonicalControlConfig(source, bindingSourceID, true, true))
					if platform == "instagram" && !withSourceID {
						if result := runtime.RunOneBySource(context.Background(), nativeSourceKey(source)); result.Error == nil || result.Error.Error() != "legacy_ownership_unverified" || runs.Load() != 0 {
							t.Fatalf("Instagram Stories require a linked canonical source ID: %#v runs=%d", result, runs.Load())
						}
						return
					}
					if result := runtime.RunOneBySource(context.Background(), nativeSourceKey(source)); result.Error != nil || runs.Load() != 1 {
						t.Fatalf("enabled canonical source did not poll: %#v", result)
					}
					writeNativeControlConfig(t, path, canonicalControlConfig(source, bindingSourceID, disabled != "person", disabled != "binding"))
					wantReason := disabled + "_disabled"
					if result := runtime.RunOneBySource(context.Background(), nativeSourceKey(source)); result.Error == nil || result.Error.Error() != wantReason || runs.Load() != 1 {
						t.Fatalf("file disable did not stop subsequent Fetch: %#v runs=%d", result, runs.Load())
					}
					if control := d.sourceRuntimeControl(source); control.PollingEnabled || control.EnabledApplied || control.Reason != wantReason {
						t.Fatalf("configuration evidence did not explain the closed gate: %#v", control)
					}
					registry, err = OpenSourceRegistry(registryPath, RegistryOptions{})
					if err != nil {
						t.Fatal(err)
					}
					d = NewDashboard(nil, "")
					attachNativeControlConfig(t, d, path, platform)
					runtime, source, runs = attachNativeControlFixture(t, d, registry, seed, false)
					if result := runtime.RunOneBySource(context.Background(), nativeSourceKey(source)); result.Error == nil || result.Error.Error() != wantReason || runs.Load() != 0 {
						t.Fatalf("restart ignored the canonical disable: %#v runs=%d", result, runs.Load())
					}
					writeNativeControlConfig(t, path, canonicalControlConfig(source, bindingSourceID, true, true))
					if result := runtime.RunOneBySource(context.Background(), nativeSourceKey(source)); result.Error != nil || runs.Load() != 1 {
						t.Fatalf("verified canonical re-enable did not resume polling: %#v", result)
					}
				})
			}
		}
	}
}

func TestNativeSourceControlLegacyTargetDisableDoesNotBecomeCanonicalDisable(t *testing.T) {
	for _, platform := range []string{"x", "instagram"} {
		t.Run(platform, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "monitor.yaml")
			field := "x_username"
			if platform == "instagram" {
				field = "ins_username"
			}
			body := fmt.Sprintf("%s:\n  enabled: true\ntargets:\n  - name: Fixture\n    person_id: legacy-person\n    %s: alice\n    enabled: false\n", platform, field)
			writeNativeControlConfig(t, path, body)
			d := NewDashboard(nil, "")
			targets := attachNativeControlConfig(t, d, path, platform)
			people, err := targets.People()
			if err != nil || len(people) != 1 || people[0].Enabled {
				t.Fatalf("fixture did not reproduce the compatibility projection: %#v err=%v", people, err)
			}
			seed := nativeControlConfigSeed(platform)
			seed.AccountID = "alice"
			runtime, source, runs := attachNativeControlFixture(t, d, NewSourceRegistry(RegistryOptions{}), seed, false)
			if platform == "instagram" {
				if result := runtime.RunOneBySource(context.Background(), nativeSourceKey(source)); result.Error == nil || result.Error.Error() != "legacy_ownership_unverified" || runs.Load() != 0 {
					t.Fatalf("an unlinked Instagram source must remain closed: %#v", result)
				}
			} else if result := runtime.RunOneBySource(context.Background(), nativeSourceKey(source)); result.Error != nil || runs.Load() != 1 {
				t.Fatalf("legacy handoff was mistaken for a canonical disable: %#v", result)
			}
			after, err := os.ReadFile(path)
			if err != nil || string(after) != body {
				t.Fatal("polling admission changed the legacy configuration")
			}
		})
	}
}

func TestInstagramNativeStoriesRequiresExplicitStreamOwnerClaim(t *testing.T) {
	for _, tc := range []struct {
		name, owner, want string
	}{
		{"missing", "", "legacy_owner_conflict"},
		{"unclaimed", "native_owner_account_ids: [\"different-account\"]", "legacy_owner_conflict"},
		{"malformed", "native_owner_account_ids: [1234567890123456789]", "legacy_ownership_unverified"},
		{"claimed", "native_owner_account_ids: [\"1234567890123456789\"]", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "monitor.yaml")
			writeNativeControlConfig(t, path, "instagram:\n  enabled: false\ntargets: []\n")
			d := NewDashboard(nil, "")
			attachNativeControlConfig(t, d, path, "instagram")
			runtime, source, runs := attachNativeControlFixture(t, d, NewSourceRegistry(RegistryOptions{}), nativeControlConfigSeed("instagram"), false)
			// Keep the canonical binding attached to the actual imported ID.
			body := canonicalControlConfig(source, source.ID, true, true)
			if tc.owner == "" {
				body = strings.Replace(body, fmt.Sprintf("  native_owner_account_ids: [%q]\n", source.AccountID), "", 1)
			} else {
				body = strings.Replace(body, fmt.Sprintf("native_owner_account_ids: [%q]", source.AccountID), tc.owner, 1)
			}
			writeNativeControlConfig(t, path, body)
			report := runtime.RunOneBySource(context.Background(), nativeSourceKey(source))
			if tc.want != "" {
				if report.Error == nil || report.Error.Error() != tc.want || runs.Load() != 0 {
					t.Fatalf("missing/invalid Stories owner proof opened polling: report=%#v runs=%d", report, runs.Load())
				}
			} else if report.Error != nil || runs.Load() != 1 {
				t.Fatalf("valid Stories owner proof blocked polling: report=%#v runs=%d", report, runs.Load())
			}
		})
	}
}

func TestInstagramFeedReelsOwnerClaimIsIndependentAndBindingScoped(t *testing.T) {
	for _, tc := range []struct {
		name         string
		streams      []string
		storiesClaim bool
		feedClaim    bool
		mutate       string
		want         string
	}{
		{"stories_claim_does_not_authorize_feed", []string{"feed_reels"}, true, false, "", "legacy_owner_conflict"},
		{"feed_claim_does_not_authorize_legacy_stories", []string{"stories"}, false, true, "", "legacy_owner_conflict"},
		{"feed_only_opt_in", []string{"feed_reels"}, false, true, "", ""},
		{"both_streams_require_both_claims", []string{"stories", "feed_reels"}, true, false, "", "legacy_owner_conflict"},
		{"both_streams_claimed", []string{"stories", "feed_reels"}, true, true, "", ""},
		{"profile_mismatch", []string{"feed_reels"}, false, true, "handle: alice", "legacy_ownership_unverified"},
		{"source_id_mismatch", []string{"feed_reels"}, false, true, "source_id: ", "source_binding_conflict"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "monitor.yaml")
			d := NewDashboard(nil, "")
			attachNativeControlConfig(t, d, path, "instagram")
			seed := nativeControlConfigSeed("instagram")
			registry := NewSourceRegistry(RegistryOptions{})
			_, source, _ := attachNativeControlFixture(t, d, registry, seed, false)
			body := canonicalControlConfig(source, source.ID, true, true)
			ownerLines := ""
			if tc.storiesClaim {
				ownerLines += fmt.Sprintf("  native_owner_account_ids: [%q]\n", source.AccountID)
			}
			if tc.feedClaim {
				ownerLines += fmt.Sprintf("  native_owner_feed_reels_account_ids: [%q]\n", source.AccountID)
			}
			body = strings.Replace(body, fmt.Sprintf("  native_owner_account_ids: [%q]\n", source.AccountID), ownerLines, 1)
			if tc.mutate == "handle: alice" {
				body = strings.Replace(body, "handle: alice", "handle: bob", 1)
			} else if tc.mutate == "source_id: " {
				body = strings.Replace(body, fmt.Sprintf("source_id: %q", source.ID), "source_id: another-source", 1)
			}
			writeNativeControlConfig(t, path, body)
			d.SetNativeInstagramStreams(map[string][]string{source.AccountID: tc.streams})
			snapshot, err := d.sourcesTargets.readSourceControlSnapshot("instagram")
			if err != nil {
				t.Fatal(err)
			}
			if got := d.nativeInstagramStreamOwnerBlock(source, snapshot); got != tc.want {
				t.Fatalf("stream owner gate = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestNativeSourceControlCanonicalBindingConflictsFailClosed(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(Source, string) string
		want   string
	}{
		{"same_source_id_other_account", func(source Source, body string) string {
			return strings.Replace(body, "account_id: \""+source.AccountID+"\"", "account_id: other-stable-id", 1)
		}, "source_binding_conflict"},
		{"same_account_other_source_id", func(source Source, body string) string {
			return strings.Replace(body, "source_id: \""+source.ID+"\"", "source_id: other-source-id", 1)
		}, "source_binding_conflict"},
		{"same_source_id_other_platform", func(_ Source, body string) string {
			return strings.Replace(body, "platform: x", "platform: instagram", 1)
		}, "source_binding_conflict"},
		{"duplicate_account_conflicting_enabled", func(source Source, body string) string {
			return body + fmt.Sprintf("  - id: person-two\n    display_name: Other\n    enabled: false\n    bindings:\n      - id: binding-two\n        platform: x\n        account_id: %q\n        enabled: false\n", source.AccountID)
		}, "source_binding_conflict"},
		{"duplicate_source_id", func(source Source, body string) string {
			return body + fmt.Sprintf("  - id: person-two\n    display_name: Other\n    bindings:\n      - id: binding-two\n        source_id: %q\n        platform: x\n        account_id: other-stable-id\n", source.ID)
		}, "source_binding_conflict"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "monitor.yaml")
			writeNativeControlConfig(t, path, "x:\n  enabled: false\ntargets: []\n")
			d := NewDashboard(nil, "")
			attachNativeControlConfig(t, d, path, "x")
			runtime, source, runs := attachNativeControlFixture(t, d, NewSourceRegistry(RegistryOptions{}), nativeControlConfigSeed("x"), false)
			body := tc.mutate(source, canonicalControlConfig(source, source.ID, true, true))
			writeNativeControlConfig(t, path, body)
			if result := runtime.RunOneBySource(context.Background(), nativeSourceKey(source)); result.Error == nil || result.Error.Error() != tc.want || runs.Load() != 0 {
				t.Fatalf("contradictory canonical binding opened polling: %#v runs=%d", result, runs.Load())
			}
		})
	}
}

func TestNativeControlRecognizesSamePersonLegacyAliasAndUniqueRegistryBinding(t *testing.T) {
	for _, platform := range []string{"x", "instagram"} {
		t.Run(platform, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "idol-monitor.yaml")
			writeNativeControlConfig(t, path, fmt.Sprintf("%s:\n  enabled: false\ntargets: []\n", platform))
			d := NewDashboard(nil, "")
			attachNativeControlConfig(t, d, path, platform)
			seed := nativeControlConfigSeed(platform)
			seed.AccountID = "alice"
			runtime, source, runs := attachNativeControlFixture(t, d, NewSourceRegistry(RegistryOptions{}), seed, false)
			base := func(shadowEnabled bool, shadowPerson, shadowSource string) string {
				legacySource := ""
				if shadowSource != "" {
					legacySource = fmt.Sprintf("        source_id: %q\n", shadowSource)
				}
				body := fmt.Sprintf("%s:\n  enabled: false\ntargets: []\npeople:\n  - id: person-one\n    display_name: Fixture\n    enabled: true\n    bindings:\n      - id: binding-canonical\n        source_id: %q\n        platform: %s\n        account_id: alice\n        handle: alice\n        enabled: true\n  - id: %s\n    display_name: Shadow\n    enabled: true\n    bindings:\n      - id: binding-shadow\n%s        platform: %s\n        account_id: alice\n        handle: '@alice'\n        enabled: %t\n",
					platform, source.ID, platform, shadowPerson, legacySource, platform, shadowEnabled)
				if platform == "instagram" {
					body = strings.Replace(body, "instagram:\n  enabled: false\n", fmt.Sprintf("instagram:\n  enabled: false\n  native_owner_account_ids: [%q]\n", source.AccountID), 1)
				}
				return body
			}
			// Two People with the same account always remain blocked.
			writeNativeControlConfig(t, path, base(true, "person-different", ""))
			if report := runtime.RunOneBySource(context.Background(), nativeSourceKey(source)); report.Error == nil ||
				report.Error.Error() != "source_binding_conflict" || runs.Load() != 0 {
				t.Fatalf("two people must not claim the same account: %#v runs=%d", report, runs.Load())
			}
			// Same person, one linked and one legacy unlinked binding is safe
			// only when both enabled flags agree. This is actual production shape.
			body := fmt.Sprintf("%s:\n  enabled: false\ntargets: []\npeople:\n  - id: person-one\n    display_name: Fixture\n    enabled: true\n    bindings:\n      - id: binding-shadow\n        platform: %s\n        account_id: alice\n        handle: '@alice'\n        enabled: true\n      - id: binding-canonical\n        source_id: %q\n        platform: %s\n        account_id: alice\n        handle: alice\n        enabled: true\n", platform, platform, source.ID, platform)
			if platform == "instagram" {
				body = strings.Replace(body, "instagram:\n  enabled: false\n", fmt.Sprintf("instagram:\n  enabled: false\n  native_owner_account_ids: [%q]\n", source.AccountID), 1)
			}
			writeNativeControlConfig(t, path, body)
			if report := runtime.RunOneBySource(context.Background(), nativeSourceKey(source)); report.Error != nil || runs.Load() != 1 {
				t.Fatalf("same-person alias blocked canonical Registry source: %#v runs=%d", report, runs.Load())
			}
			if view := d.sourceRuntimeControl(source); !view.PollingEnabled || view.Reason != "enabled" {
				t.Fatalf("existing canonical identity not recognized: %#v", view)
			}
			// A legacy shadow disable is not silently ignored.
			writeNativeControlConfig(t, path, strings.Replace(body, "handle: '@alice'\n        enabled: true", "handle: '@alice'\n        enabled: false", 1))
			if report := runtime.RunOneBySource(context.Background(), nativeSourceKey(source)); report.Error == nil ||
				report.Error.Error() != "source_binding_conflict" || runs.Load() != 1 {
				t.Fatalf("conflicting old/new enabled flags must fail closed: %#v runs=%d", report, runs.Load())
			}
			// An additional linked binding cannot choose the wrong SourceID.
			withSecondSource := strings.Replace(body, "id: binding-shadow\n        platform", "id: binding-shadow\n        source_id: another-source\n        platform", 1)
			writeNativeControlConfig(t, path, withSecondSource)
			if report := runtime.RunOneBySource(context.Background(), nativeSourceKey(source)); report.Error == nil ||
				report.Error.Error() != "source_binding_conflict" || runs.Load() != 1 {
				t.Fatalf("two linked sources must remain ambiguous: %#v runs=%d", report, runs.Load())
			}
		})
	}
}

func TestNativeSourceControlDoesNotGuessCanonicalIdentityFromHandle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "monitor.yaml")
	writeNativeControlConfig(t, path, "x:\n  enabled: false\ntargets: []\n")
	d := NewDashboard(nil, "")
	attachNativeControlConfig(t, d, path, "x")
	runtime, source, runs := attachNativeControlFixture(t, d, NewSourceRegistry(RegistryOptions{}), nativeControlConfigSeed("x"), false)
	body := canonicalControlConfig(source, "", false, false)
	body = strings.Replace(body, "account_id: \""+source.AccountID+"\"", "account_id: unrelated-stable-id", 1)
	writeNativeControlConfig(t, path, body)
	if result := runtime.RunOneBySource(context.Background(), nativeSourceKey(source)); result.Error != nil || runs.Load() != 1 {
		t.Fatalf("handle-only similarity was treated as a verified canonical identity: %#v", result)
	}
}

func TestNativeSourceControlRejectsInvalidConfigurationShapes(t *testing.T) {
	for _, platform := range []string{"x", "instagram"} {
		for _, tc := range []struct{ name, body, want string }{
			{"targets_null", "PLATFORM: {enabled: false}\ntargets: null\n", "legacy_ownership_unverified"},
			{"targets_string", "PLATFORM: {enabled: true}\ntargets: disabled\n", "legacy_ownership_unverified"},
			{"targets_mapping", "PLATFORM: {enabled: true}\ntargets: {}\n", "legacy_ownership_unverified"},
			{"target_string_member", "PLATFORM: {enabled: true}\ntargets: [ignored]\n", "legacy_ownership_unverified"},
			{"target_null_member", "PLATFORM: {enabled: true}\ntargets: [null]\n", "legacy_ownership_unverified"},
			{"target_wrong_enabled", "PLATFORM: {enabled: true}\ntargets: [{name: Fixture, enabled: 'false'}]\n", "legacy_ownership_unverified"},
			{"target_wrong_identity", "PLATFORM: {enabled: true}\ntargets: [{name: Fixture, x_username: [alice]}]\n", "legacy_ownership_unverified"},
			{"platform_null", "PLATFORM: null\ntargets: []\n", "legacy_ownership_unverified"},
			{"platform_scalar", "PLATFORM: disabled\ntargets: []\n", "legacy_ownership_unverified"},
			{"platform_enabled_string", "PLATFORM: {enabled: 'false'}\ntargets: []\n", "legacy_ownership_unverified"},
			{"platform_enabled_null", "PLATFORM: {enabled: null}\ntargets: []\n", "legacy_ownership_unverified"},
			{"platform_enabled_number", "PLATFORM: {enabled: 0}\ntargets: []\n", "legacy_ownership_unverified"},
			{"people_null", "PLATFORM: {enabled: false}\npeople: null\n", "people_configuration_unverified"},
			{"people_string", "PLATFORM: {enabled: false}\npeople: disabled\n", "people_configuration_unverified"},
			{"people_member_string", "PLATFORM: {enabled: false}\npeople: [ignored]\n", "people_configuration_unverified"},
			{"person_enabled_string", "PLATFORM: {enabled: false}\npeople: [{id: p, display_name: Fixture, enabled: 'false', bindings: []}]\n", "people_configuration_unverified"},
			{"bindings_null", "PLATFORM: {enabled: false}\npeople: [{id: p, display_name: Fixture, bindings: null}]\n", "people_configuration_unverified"},
			{"bindings_string", "PLATFORM: {enabled: false}\npeople: [{id: p, display_name: Fixture, bindings: disabled}]\n", "people_configuration_unverified"},
			{"binding_member_string", "PLATFORM: {enabled: false}\npeople: [{id: p, display_name: Fixture, bindings: [ignored]}]\n", "people_configuration_unverified"},
			{"binding_enabled_number", "PLATFORM: {enabled: false}\npeople: [{id: p, display_name: Fixture, bindings: [{platform: x, account_id: alice, enabled: 0}]}]\n", "people_configuration_unverified"},
			{"root_null", "null\n", "legacy_ownership_unverified"},
			{"root_list", "[]\n", "legacy_ownership_unverified"},
			{"multiple_documents", "PLATFORM: {enabled: false}\ntargets: []\n---\ntargets: [ignored]\n", "legacy_ownership_unverified"},
			{"syntax_error_redacted", "private_value: fixture-not-for-errors\nbroken: [\n", "legacy_ownership_unverified"},
		} {
			t.Run(platform+"/"+tc.name, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "monitor.yaml")
				body := strings.ReplaceAll(tc.body, "PLATFORM", platform)
				writeNativeControlConfig(t, path, body)
				d := NewDashboard(nil, "")
				attachNativeControlConfig(t, d, path, platform)
				runtime, source, runs := attachNativeControlFixture(t, d, NewSourceRegistry(RegistryOptions{}), nativeControlConfigSeed(platform), false)
				if result := runtime.RunOneBySource(context.Background(), nativeSourceKey(source)); result.Error == nil || result.Error.Error() != tc.want || runs.Load() != 0 {
					t.Fatalf("invalid configuration did not close the gate with a fixed reason: %#v runs=%d", result, runs.Load())
				}
				after, err := os.ReadFile(path)
				if err != nil || !bytes.Equal(after, []byte(body)) {
					t.Fatal("control validation rewrote the invalid source configuration")
				}
			})
		}
	}
}

func TestNativeSourceControlMissingConfigDoesNotRestoreBackup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "monitor.yaml")
	backup := path + ".source-target-backup-fixture"
	writeNativeControlConfig(t, backup, "x:\n  enabled: false\ntargets: []\n")
	d := NewDashboard(nil, "")
	attachNativeControlConfig(t, d, path, "x")
	runtime, source, runs := attachNativeControlFixture(t, d, NewSourceRegistry(RegistryOptions{}), nativeControlConfigSeed("x"), false)
	if result := runtime.RunOneBySource(context.Background(), nativeSourceKey(source)); result.Error == nil || result.Error.Error() != "legacy_ownership_unverified" || runs.Load() != 0 {
		t.Fatalf("missing primary config opened native polling: %#v", result)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("control-only read recovered or created the primary config")
	}
	if _, err := os.Stat(backup); err != nil {
		t.Fatal("control-only read moved the recovery backup")
	}
}

func TestNativeSourceControlDoesNotSilentlyDiscardNamelessActiveLegacyTarget(t *testing.T) {
	path := filepath.Join(t.TempDir(), "monitor.yaml")
	writeNativeControlConfig(t, path, "x: {}\ntargets: [{x_username: alice}]\n")
	d := NewDashboard(nil, "")
	attachNativeControlConfig(t, d, path, "x")
	runtime, source, runs := attachNativeControlFixture(t, d, NewSourceRegistry(RegistryOptions{}), nativeControlConfigSeed("x"), false)
	if result := runtime.RunOneBySource(context.Background(), nativeSourceKey(source)); result.Error == nil || result.Error.Error() != "legacy_owner_conflict" || runs.Load() != 0 {
		t.Fatalf("an active owner disappeared when display metadata was absent: %#v", result)
	}
}
