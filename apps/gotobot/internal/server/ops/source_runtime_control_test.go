package ops

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"gotobot/internal/collector"
)

type nativeControlCollector struct {
	key  string
	runs *atomic.Int32
}

// Fake aggregate LINK login: there is ONE schedule, but each room's switch
// must be evaluated separately when the existing Runtime performs a poll.
type controlledLINKLoginFixture struct {
	platform string
	gate     func(string, string) error
	chatRuns map[string]int
}

func (c *controlledLINKLoginFixture) SourceKey() string { return c.platform + ":shared-login" }
func (c *controlledLINKLoginFixture) SetRoomPollingGate(gate func(string, string) error) {
	c.gate = gate
}
func (c *controlledLINKLoginFixture) RoomPollingConfigured(platform, roomID string) bool {
	return c.gate != nil && c.platform == platform && (roomID == "10" || roomID == "20")
}
func (c *controlledLINKLoginFixture) Fetch(_ context.Context, _ collectors.CollectorState) (collectors.FetchResult, error) {
	for _, room := range []string{"10", "20"} {
		if c.gate == nil || c.gate(c.platform, room) == nil {
			c.chatRuns[room]++
		}
	}
	return collectors.FetchResult{}, nil
}

func TestSharedLINKRoomRegistryGatesExistingLoginIndependentlyAndAcrossRestart(t *testing.T) {
	for _, platform := range []string{"melink", "joylink"} {
		t.Run(platform, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "registry.json")
			registry, err := OpenSourceRegistry(path, RegistryOptions{})
			if err != nil {
				t.Fatal(err)
			}
			room10, err := registry.Create(Source{Platform: platform, AccountID: "room10", RoomID: "10", Enabled: true})
			if err != nil {
				t.Fatal(err)
			}
			room20, err := registry.Create(Source{Platform: platform, AccountID: "room20", RoomID: "20", Enabled: true})
			if err != nil {
				t.Fatal(err)
			}
			build := func(reg *SourceRegistry) (*Dashboard, *collectors.Runtime, *controlledLINKLoginFixture) {
				d := NewDashboard(nil, "")
				state, stateErr := collectors.NewStateStore(filepath.Join(t.TempDir(), "state.json"))
				if stateErr != nil {
					t.Fatal(stateErr)
				}
				login := &controlledLINKLoginFixture{platform: platform, chatRuns: map[string]int{}}
				runtime := collectors.NewRuntime(state, collectors.RetryPolicy{}, time.Now,
					collectors.RuntimeSchedule{Collector: login})
				runtime.SetHandler(dashboardTestHandler{})
				d.SetSourceRegistry(reg)
				d.SetCollectorRuntime(runtime)
				d.AttachCollectorSourceControl()
				return d, runtime, login
			}
			d, runtime, login := build(registry)
			for _, room := range []Source{room10, room20} {
				view := d.sourceRuntimeControl(room)
				if view.Scope != "go_collector_room_polling" || !view.NativeConfigured ||
					!view.Managed || !view.PollingEnabled || !view.EnabledApplied || view.Reason != "enabled" {
					t.Fatalf("controlled room incorrectly reported: %#v", view)
				}
			}
			if report := runtime.RunOneBySource(context.Background(), platform+":shared-login"); report.Error != nil ||
				login.chatRuns["10"] != 1 || login.chatRuns["20"] != 1 {
				t.Fatalf("shared login did not initially read both rooms: %#v %+v", report, login.chatRuns)
			}
			room10, err = registry.SetEnabled(room10.ID, false)
			if err != nil {
				t.Fatal(err)
			}
			view := d.sourceRuntimeControl(room10)
			if view.Reason != "registry_disabled" || !view.EnabledApplied || view.PollingEnabled != false {
				t.Fatalf("disabled LINK room falsely reported running: %#v", view)
			}
			if report := runtime.RunOneBySource(context.Background(), platform+":shared-login"); report.Error != nil ||
				login.chatRuns["10"] != 1 || login.chatRuns["20"] != 2 {
				t.Fatalf("room disable must not disable shared login or sibling: %#v %+v", report, login.chatRuns)
			}
			registry, err = OpenSourceRegistry(path, RegistryOptions{})
			if err != nil {
				t.Fatal(err)
			}
			d, runtime, login = build(registry)
			if report := runtime.RunOneBySource(context.Background(), platform+":shared-login"); report.Error != nil ||
				login.chatRuns["10"] != 0 || login.chatRuns["20"] != 1 {
				t.Fatalf("restart lost independent room disable: %#v %+v", report, login.chatRuns)
			}
			room10, err = registry.SetEnabled(room10.ID, true)
			if err != nil {
				t.Fatal(err)
			}
			if view := d.sourceRuntimeControl(room10); !view.PollingEnabled || !view.EnabledApplied {
				t.Fatalf("room reenable not applied: %#v", view)
			}
			if report := runtime.RunOneBySource(context.Background(), platform+":shared-login"); report.Error != nil ||
				login.chatRuns["10"] != 1 || login.chatRuns["20"] != 2 {
				t.Fatalf("reenabled room should resume without a new login: %#v %+v", report, login.chatRuns)
			}
			// A coincidentally equal login AccountID never becomes a separate
			// public room schedule; two competing Registry room IDs must fail.
			_, err = registry.Create(Source{Platform: platform, AccountID: "another-room-identity", RoomID: "10", Enabled: true})
			if err != nil {
				t.Fatal(err)
			}
			if gateErr := d.nativeLINKRoomGate(platform, "10"); gateErr == nil || gateErr.Error() != "source_binding_conflict" {
				t.Fatalf("ambiguous registered LINK room was guessed: %v", gateErr)
			}
		})
	}
}

func (c nativeControlCollector) SourceKey() string { return c.key }
func (c nativeControlCollector) Fetch(context.Context, collectors.CollectorState) (collectors.FetchResult, error) {
	c.runs.Add(1)
	return collectors.FetchResult{}, nil
}

func attachNativeControlFixture(t *testing.T, d *Dashboard, registry *SourceRegistry, seed Source, paused bool) (*collectors.Runtime, Source, *atomic.Int32) {
	t.Helper()
	state, err := collectors.NewStateStore(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	runs := &atomic.Int32{}
	runtime := collectors.NewRuntime(state, collectors.RetryPolicy{}, time.Now,
		collectors.RuntimeSchedule{Collector: nativeControlCollector{key: nativeSourceKey(seed), runs: runs}, Paused: paused})
	runtime.SetHandler(dashboardTestHandler{})
	d.SetSourceRegistry(registry)
	d.SetCollectorRuntime(runtime)
	if report := d.SetNativeSourceSeeds([]Source{seed}); report.Skipped != 0 || len(report.Errors) != 0 {
		t.Fatalf("seed import failed: %#v", report)
	}
	d.AttachCollectorSourceControl()
	for _, source := range registry.List() {
		if nativeSourceKey(source) == nativeSourceKey(seed) {
			return runtime, source, runs
		}
	}
	t.Fatal("native source missing from registry")
	return nil, Source{}, nil
}

func nativeTikTokSeed() Source {
	return Source{Platform: "tiktok", AccountID: "creator", TargetURL: "https://www.tiktok.com/@creator", Enabled: true}
}

func TestNativeSourceControlPersistsDisableAndResumesAfterRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "registry.json")
	registry, err := OpenSourceRegistry(path, RegistryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	d := NewDashboard(nil, "")
	runtime, source, runs := attachNativeControlFixture(t, d, registry, nativeTikTokSeed(), false)
	if report := runtime.RunOneBySource(context.Background(), nativeSourceKey(source)); report.Error != nil || runs.Load() != 1 {
		t.Fatalf("initial poll: %#v runs=%d", report, runs.Load())
	}
	if _, err := registry.SetEnabled(source.ID, false); err != nil {
		t.Fatal(err)
	}
	if report := runtime.RunOneBySource(context.Background(), nativeSourceKey(source)); report.Error == nil || runs.Load() != 1 {
		t.Fatal("persistent registry disable did not close the live gate")
	}
	registry, err = OpenSourceRegistry(path, RegistryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	d = NewDashboard(nil, "")
	runtime, source, runs = attachNativeControlFixture(t, d, registry, nativeTikTokSeed(), false)
	if report := runtime.RunOneBySource(context.Background(), nativeSourceKey(source)); report.Error == nil || runs.Load() != 0 {
		t.Fatal("restart ignored persistent registry disable")
	}
	source, err = registry.SetEnabled(source.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if control := d.sourceRuntimeControl(source); !control.EnabledApplied || !control.PollingEnabled || control.EffectiveFrom != "next_poll" {
		t.Fatalf("resume was not supported by runtime evidence: %#v", control)
	}
	if report := runtime.RunOneBySource(context.Background(), nativeSourceKey(source)); report.Error != nil || runs.Load() != 1 {
		t.Fatalf("poll did not resume after restart: %#v runs=%d", report, runs.Load())
	}
	options, err := d.sourceOptions()
	if err != nil || len(options) != 1 || options[0].Runtime == nil || !options[0].Runtime.PollingEnabled {
		t.Fatalf("source-options omitted actual runtime evidence: %#v err=%v", options, err)
	}
}

func TestNativeYouTubeLiveOwnerGateIsOptInAndRequiresVerifiedHandoff(t *testing.T) {
	tests := []struct {
		name, owners, targetURL, bindingSourceID, want string
	}{
		{name: "unclaimed account remains Monitor-owned", targetURL: "https://www.youtube.com/@creator", bindingSourceID: "source-youtube", want: "legacy_owner_conflict"},
		{name: "verified explicit handoff", owners: "  native_owner_account_ids: [\"UC1234567890123456789012\"]\n", targetURL: "https://www.youtube.com/@creator", bindingSourceID: "source-youtube", want: "enabled"},
		{name: "mismatched channel locator is blocked", owners: "  native_owner_account_ids: [\"UC1234567890123456789012\"]\n", targetURL: "https://www.youtube.com/@other", bindingSourceID: "source-youtube", want: "legacy_owner_conflict"},
		{name: "unlinked People binding cannot hand off", owners: "  native_owner_account_ids: [\"UC1234567890123456789012\"]\n", targetURL: "https://www.youtube.com/@creator", want: "legacy_ownership_unverified"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			monitorConfig := filepath.Join(t.TempDir(), "monitor.yaml")
			body := "youtube:\n  enabled: true\n" + tc.owners + "people:\n  - id: person-youtube\n    display_name: Creator\n    enabled: true\n    bindings:\n      - id: binding-youtube\n        source_id: " + tc.bindingSourceID + "\n        platform: youtube\n        account_id: UC1234567890123456789012\n        handle: '@creator'\n        enabled: true\n"
			if err := os.WriteFile(monitorConfig, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			sources, err := NewSourcesTargetsStore(monitorConfig)
			if err != nil {
				t.Fatal(err)
			}
			registry, err := OpenSourceRegistry(filepath.Join(t.TempDir(), "registry.json"), RegistryOptions{IDGenerator: func() string { return "source-youtube" }})
			if err != nil {
				t.Fatal(err)
			}
			seed := Source{ID: "source-youtube", Platform: "youtube", AccountID: "UC1234567890123456789012", TargetURL: tc.targetURL, Enabled: true}
			if _, err := registry.Create(seed); err != nil {
				t.Fatal(err)
			}
			dashboard := NewDashboard(nil, "")
			dashboard.SetSourcesTargetsStore(sources)
			dashboard.SetSourceRegistry(registry)
			state, err := collectors.NewStateStore(filepath.Join(t.TempDir(), "state.json"))
			if err != nil {
				t.Fatal(err)
			}
			runs := &atomic.Int32{}
			runtime := collectors.NewRuntime(state, collectors.RetryPolicy{}, time.Now,
				collectors.RuntimeSchedule{Collector: nativeControlCollector{key: "youtube:uc1234567890123456789012", runs: runs}})
			runtime.SetHandler(dashboardTestHandler{})
			dashboard.SetCollectorRuntime(runtime)
			if report := dashboard.SetNativeSourceSeeds([]Source{seed}); report.Skipped != 0 {
				t.Fatalf("source seed rejected: %#v", report)
			}
			dashboard.SetNativeYouTubeLiveSources([]Source{seed})
			dashboard.AttachCollectorSourceControl()
			registered, err := registry.Get("source-youtube")
			if err != nil {
				t.Fatal(err)
			}
			view := dashboard.sourceRuntimeControl(registered)
			if view.Reason != tc.want {
				t.Fatalf("owner gate reason = %q, want %q (view=%#v)", view.Reason, tc.want, view)
			}
			report := runtime.RunOneBySource(context.Background(), "youtube:uc1234567890123456789012")
			if tc.want == "enabled" {
				if report.Error != nil || runs.Load() != 1 {
					t.Fatalf("verified live source did not run: %#v runs=%d", report, runs.Load())
				}
			} else if report.Error == nil || runs.Load() != 0 {
				t.Fatalf("Monitor-owned or unverified source ran: %#v runs=%d", report, runs.Load())
			}
		})
	}
}

func TestNativeSourceControlFailedPersistenceCannotEnablePolling(t *testing.T) {
	registry := NewSourceRegistry(RegistryOptions{Path: filepath.Join(t.TempDir(), "registry.json")})
	d := NewDashboard(nil, "")
	runtime, source, runs := attachNativeControlFixture(t, d, registry, nativeTikTokSeed(), false)
	if _, err := registry.SetEnabled(source.ID, false); err != nil {
		t.Fatal(err)
	}
	registry.path = filepath.Join(t.TempDir(), "missing-directory", "registry.json")
	if _, err := registry.SetEnabled(source.ID, true); err == nil {
		t.Fatal("expected persistence failure")
	}
	if report := runtime.RunOneBySource(context.Background(), nativeSourceKey(source)); report.Error == nil || runs.Load() != 0 {
		t.Fatal("failed registry write opened the polling gate")
	}
}

func TestNativeSourceControlPreservesStartupPauseAndRequiresConfiguration(t *testing.T) {
	for _, paused := range []bool{false, true} {
		t.Run(fmt.Sprint(paused), func(t *testing.T) {
			d := NewDashboard(nil, "")
			registry := NewSourceRegistry(RegistryOptions{})
			runtime, source, runs := attachNativeControlFixture(t, d, registry, nativeTikTokSeed(), paused)
			if paused {
				control := d.sourceRuntimeControl(source)
				if control.EnabledApplied || control.PollingEnabled || control.Reason != "startup_polling_disabled" {
					t.Fatalf("replay-only source was promoted: %#v", control)
				}
			} else {
				source.TargetURL = "https://www.tiktok.com/@changed"
				var err error
				source, err = registry.Update(source.ID, source)
				if err != nil {
					t.Fatal(err)
				}
				control := d.sourceRuntimeControl(source)
				if control.EnabledApplied || control.Reason != "configuration_mismatch" {
					t.Fatalf("unapplied URL edit claimed success: %#v", control)
				}
			}
			if report := runtime.RunOneBySource(context.Background(), nativeSourceKey(source)); report.Error == nil || runs.Load() != 0 {
				t.Fatal("startup/configuration boundary was bypassed")
			}
		})
	}
}

func TestNativeSourceControlBlocksActiveOrUnknownLegacyXInstagramOwner(t *testing.T) {
	for _, platform := range []string{"x", "instagram"} {
		for _, tc := range []struct {
			name            string
			platformEnabled bool
			targetEnabled   bool
			unwired         bool
			malformed       bool
			wantReason      string
		}{
			{"active_target", true, true, false, false, "legacy_owner_conflict"},
			{"platform_disabled", false, true, false, false, ""},
			{"target_disabled", true, false, false, false, ""},
			{"unwired", false, false, true, false, "legacy_ownership_unverified"},
			{"malformed", true, true, false, true, "legacy_ownership_unverified"},
		} {
			t.Run(platform+"/"+tc.name, func(t *testing.T) {
				d := NewDashboard(nil, "")
				if !tc.unwired {
					path := filepath.Join(t.TempDir(), "legacy.yaml")
					field := "x_username"
					if platform == "instagram" {
						field = "ins_username"
					}
					body := fmt.Sprintf("%s:\n  enabled: %t\ntargets:\n  - name: Fixture\n    %s: creator\n    enabled: %t\n",
						platform, tc.platformEnabled, field, tc.targetEnabled)
					if tc.malformed {
						body = "broken: ["
					}
					if err := os.WriteFile(path, []byte(body), 0600); err != nil {
						t.Fatal(err)
					}
					legacy, err := NewSourcesStoreForPlatform(path, platform)
					if err != nil {
						t.Fatal(err)
					}
					if platform == "x" {
						d.SetSourcesXStore(legacy)
					} else {
						d.SetSourcesInstagramStore(legacy)
					}
					targets, err := NewSourcesTargetsStore(path)
					if err != nil {
						t.Fatal(err)
					}
					d.SetSourcesTargetsStore(targets)
				}
				seed := Source{Platform: platform, AccountID: "creator", Enabled: true}
				runtime, source, runs := attachNativeControlFixture(t, d, NewSourceRegistry(RegistryOptions{}), seed, false)
				control := d.sourceRuntimeControl(source)
				report := runtime.RunOneBySource(context.Background(), nativeSourceKey(source))
				wantReason := tc.wantReason
				if platform == "instagram" {
					wantReason = "legacy_ownership_unverified"
				}
				if wantReason != "" {
					if control.EnabledApplied || control.PollingEnabled || control.Reason != wantReason || report.Error == nil || runs.Load() != 0 {
						t.Fatalf("legacy ownership was not blocked: %#v report=%#v runs=%d", control, report, runs.Load())
					}
				} else if !control.PollingEnabled || report.Error != nil || runs.Load() != 1 {
					t.Fatalf("verified disabled legacy owner blocked native polling: %#v report=%#v", control, report)
				}
			})
		}
	}
}

func TestRegistryEnableReportsSavedButNotAppliedForLegacyOnlySource(t *testing.T) {
	d, mux, registry, session, csrf := registryTestDashboard(t)
	d.SetSourceRegistry(registry)
	source, err := registry.Create(Source{Platform: "x", AccountID: "creator", TargetURL: "https://x.com/creator", Enabled: false})
	if err != nil {
		t.Fatal(err)
	}
	req := adminRequest(http.MethodPost, "/api/sources/registry/"+source.ID+"/enable", nil, csrf)
	req.AddCookie(session)
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, req)
	var view sourceRegistryView
	if err := json.Unmarshal(response.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusAccepted || !view.Enabled || view.Runtime.EnabledApplied || view.Runtime.NativeConfigured {
		t.Fatalf("legacy-only enable pretended to control a native collector: status=%d view=%#v", response.Code, view)
	}
}

func TestNativeSourceControlDoesNotJoinLINKRoomToLoginSchedule(t *testing.T) {
	d := NewDashboard(nil, "")
	registry := NewSourceRegistry(RegistryOptions{})
	d.SetSourceRegistry(registry)
	state, err := collectors.NewStateStore(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	runs := &atomic.Int32{}
	runtime := collectors.NewRuntime(state, collectors.RetryPolicy{}, time.Now,
		collectors.RuntimeSchedule{Collector: nativeControlCollector{key: "melink:login", runs: runs}})
	runtime.SetHandler(dashboardTestHandler{})
	d.SetCollectorRuntime(runtime)
	report := d.SetNativeSourceSeeds([]Source{{Platform: "melink", AccountID: "43", RoomID: "43", Enabled: false}})
	if report.Imported != 1 {
		t.Fatalf("room import: %#v", report)
	}
	d.AttachCollectorSourceControl()
	room := registry.List()[0]
	control := d.sourceRuntimeControl(room)
	if control.NativeConfigured || control.Managed || control.EnabledApplied || control.Reason != "shared_runtime_requires_configuration" {
		t.Fatalf("room was wrongly joined to login schedule: %#v", control)
	}
	if result := runtime.RunOneBySource(context.Background(), "melink:login"); result.Error != nil || runs.Load() != 1 {
		t.Fatalf("room switch changed unrelated shared schedule: %#v", result)
	}
}

func TestNativeLegacyOwnerUsesStableIDAndVerifiedProfileHandle(t *testing.T) {
	for _, platform := range []string{"x", "instagram"} {
		for _, tc := range []struct {
			name          string
			accountID     string
			profileHandle string
			legacyHandle  string
			want          string
		}{
			{"numeric_same_profile", "1234567890123456789", "alice", "alice", "legacy_owner_conflict"},
			{"numeric_other_profile", "1234567890123456789", "alice", "bob", ""},
			{"numeric_missing_profile", "1234567890123456789", "", "alice", "legacy_ownership_unverified"},
			{"conflicting_profile_mapping", "alice", "bob", "carol", "legacy_ownership_unverified"},
		} {
			t.Run(platform+"/"+tc.name, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "legacy.yaml")
				field := "x_username"
				host := "https://x.com/"
				if platform == "instagram" {
					field = "ins_username"
					host = "https://www.instagram.com/"
				}
				body := fmt.Sprintf("%s:\n  enabled: true\ntargets:\n  - name: Fixture\n    %s: %s\n    enabled: true\n", platform, field, tc.legacyHandle)
				if err := os.WriteFile(path, []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
				legacy, err := NewSourcesStoreForPlatform(path, platform)
				if err != nil {
					t.Fatal(err)
				}
				targets, err := NewSourcesTargetsStore(path)
				if err != nil {
					t.Fatal(err)
				}
				d := NewDashboard(nil, "")
				d.SetSourcesTargetsStore(targets)
				if platform == "x" {
					d.SetSourcesXStore(legacy)
				} else {
					d.SetSourcesInstagramStore(legacy)
				}
				source := Source{Platform: platform, AccountID: tc.accountID}
				if tc.profileHandle != "" {
					source.TargetURL = host + tc.profileHandle
				}
				if got := d.nativeLegacyOwnerBlock(source); got != tc.want {
					t.Fatalf("stable ID/profile ownership result=%q want %q", got, tc.want)
				}
			})
		}
	}
}

func TestNativeSourceControlLINKRoomIDCollisionDoesNotControlSharedLogin(t *testing.T) {
	for _, platform := range []string{"melink", "joylink"} {
		t.Run(platform, func(t *testing.T) {
			d := NewDashboard(nil, "")
			registry := NewSourceRegistry(RegistryOptions{})
			seed := Source{Platform: platform, AccountID: "43", RoomID: "43", Enabled: false}
			runtime, room, runs := attachNativeControlFixture(t, d, registry, seed, false)
			control := d.sourceRuntimeControl(room)
			if control.NativeConfigured || control.Managed || control.EnabledApplied || control.Reason != "shared_runtime_requires_configuration" {
				t.Fatalf("coincidental room/login key equality was treated as ownership: %#v", control)
			}
			if result := runtime.RunOneBySource(context.Background(), platform+":43"); result.Error != nil || runs.Load() != 1 {
				t.Fatalf("disabled room stopped the shared login schedule: %#v runs=%d", result, runs.Load())
			}
		})
	}
}

func TestNativeSourceSeedsDoNotGuessProfileForStableNumericID(t *testing.T) {
	for _, platform := range []string{"x", "instagram"} {
		d := NewDashboard(nil, "")
		registry := NewSourceRegistry(RegistryOptions{})
		d.SetSourceRegistry(registry)
		report := d.SetNativeSourceSeeds([]Source{{
			Platform: platform, AccountID: "1234567890123456789", Enabled: true,
		}})
		if report.Imported != 0 || report.Skipped != 1 || len(report.Errors) == 0 || len(registry.List()) != 0 || len(d.nativeSourceSeeds) != 0 {
			t.Fatalf("%s stable ID without profile acquired a guessed locator: %#v", platform, report)
		}
	}
}

func TestSourceOperationalFieldsChangedNormalizationAndStartDateMismatch(t *testing.T) {
	base := Source{
		Platform:   "tiktok",
		AccountID:  "creator",
		TargetURL:  "https://www.tiktok.com/@creator",
		StartDate:  "20260108",
		StatusPath: "/",
		Enabled:    true,
	}
	if sourceOperationalFieldsChanged(base, Source{
		Platform:   " TIKTOK ",
		AccountID:  "@Creator",
		TargetURL:  "HTTPS://WWW.TIKTOK.COM/@creator/",
		StartDate:  " 20260108 ",
		StatusPath: "/",
		Enabled:    true,
	}) {
		t.Fatal("equivalent normalized operational fields falsely flagged a mismatch")
	}
	changedStartDate := base
	changedStartDate.StartDate = "20260201"
	if !sourceOperationalFieldsChanged(base, changedStartDate) {
		t.Fatal("StartDate change was not detected as operational change")
	}
	showroomA := Source{Platform: "showroom", AccountID: "room", RoomID: "room", StatusURL: "https://sr.example/api", StatusPath: "", Enabled: true}
	showroomB := Source{Platform: "showroom", AccountID: "room", RoomID: "room", StatusURL: "https://sr.example/api/", StatusPath: "/", Enabled: true}
	if sourceOperationalFieldsChanged(showroomA, showroomB) {
		t.Fatal("equivalent showroom trailing slash and default status path falsely flagged mismatch")
	}
}

func TestNativeSourceControlTikTokStartDateMismatchBlocksUntilMatched(t *testing.T) {
	d := NewDashboard(nil, "")
	registry := NewSourceRegistry(RegistryOptions{})
	seed := nativeTikTokSeed()
	seed.StartDate = "20260108"
	runtime, source, runs := attachNativeControlFixture(t, d, registry, seed, false)

	if control := d.sourceRuntimeControl(source); !control.PollingEnabled || control.Reason != "enabled" {
		t.Fatalf("matching TikTok StartDate did not enable polling: %#v", control)
	}
	if report := runtime.RunOneBySource(context.Background(), nativeSourceKey(source)); report.Error != nil || runs.Load() != 1 {
		t.Fatalf("matching TikTok StartDate failed run: %#v runs=%d", report, runs.Load())
	}

	source.StartDate = "20260201"
	source, err := registry.Update(source.ID, source)
	if err != nil {
		t.Fatal(err)
	}
	if control := d.sourceRuntimeControl(source); control.PollingEnabled || control.Reason != "configuration_mismatch" {
		t.Fatalf("mismatched TikTok StartDate did not trigger configuration_mismatch: %#v", control)
	}
}

func TestYouTubeUnregisteredScheduleCannotBypassOwnership(t *testing.T) {
	d := &Dashboard{}
	if err := d.nativePollingGate("youtube:unknown"); err == nil || err.Error() != "native_configuration_unavailable" {
		t.Fatalf("unverified owner admitted: %v", err)
	}
}
