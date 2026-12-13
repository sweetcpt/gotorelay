package qqlink

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gotobot/internal/collector"
)

func TestOpenAcceptsBoundTargetsAndKeepsLegacyConfig(t *testing.T) {
	stateDir := t.TempDir()
	configPath := filepath.Join(stateDir, "config.json")
	config := `{"enabled":true,"app_id":"app","client_secret":"secret","target_group_number":"1127144368","target_group_openid":"legacy-openid","source_rooms":{"joylink":["46"],"melink":["43"]},"baseline_ids":{"joylink:46":"1824701","melink:43":"1824284"},"groups":[{"id":"1127144368","group_number":"1127144368","group_openid":"legacy-openid","enabled":true,"source_rooms":{"joylink":["46"],"melink":["43"]},"baseline_ids":{"joylink:46":"1824701","melink:43":"1824284"}},{"id":"832515626","group_number":"832515626","group_openid":"new-openid","enabled":true,"not_before":"2026-10-26T15:00:00Z","source_rooms":{"joylink":["46"],"melink":["43"]}}]}`
	if err := os.WriteFile(configPath, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	legacy := ledger{Version: 1, Group: "legacy-openid", Started: time.Date(2026, 10, 27, 0, 0, 0, 0, time.UTC), Entries: map[string]*Entry{"joylink:46:1826703": {Key: "joylink:46:1826703", At: time.Date(2026, 10, 27, 13, 38, 39, 0, time.UTC), Operations: []Operation{{Text: "已发送", Status: "done", Receipt: "existing-receipt"}}}}}
	legacyBytes, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "ledger.json"), legacyBytes, 0600); err != nil {
		t.Fatal(err)
	}
	opened, err := Open(configPath, &cacheStub{})
	if err != nil {
		t.Fatalf("Open multi-group config: %v", err)
	}
	if opened == nil {
		t.Fatal("Open returned no runtime for enabled targets")
	}
	if err := opened.Initialize(); err != nil {
		t.Fatalf("Initialize targets: %v", err)
	}
	legacyCopy := filepath.Join(stateDir, "groups", "1127144368", "ledger.json")
	if _, err := os.Stat(legacyCopy); err != nil {
		t.Fatalf("legacy group ledger was not migrated: %v", err)
	}
	var migrated ledger
	migratedBytes, err := os.ReadFile(legacyCopy)
	if err != nil || json.Unmarshal(migratedBytes, &migrated) != nil {
		t.Fatalf("read migrated ledger: %v", err)
	}
	if got := migrated.Entries["joylink:46:1826703"].Operations[0]; got.Status != "done" || got.Receipt != "existing-receipt" {
		t.Fatalf("existing delivery changed during migration: %+v", got)
	}
	originalBytes, err := os.ReadFile(filepath.Join(stateDir, "ledger.json"))
	if err != nil || string(originalBytes) != string(legacyBytes) {
		t.Fatal("legacy ledger backup was changed")
	}
	newLedger := filepath.Join(stateDir, "groups", "832515626", "ledger.json")
	if _, err := os.Stat(newLedger); err != nil {
		t.Fatalf("new target has no independent ledger: %v", err)
	}
}

func TestPersistBoundTargetPreservesOtherGroupsAndRootSettings(t *testing.T) {
	stateDir := t.TempDir()
	configPath := filepath.Join(stateDir, "config.json")
	config := `{"enabled":true,"timezone":"Asia/Tokyo","target_group_number":"1127144368","groups":[{"id":"1127144368","group_number":"1127144368","group_openid":"old-openid","enabled":true,"source_rooms":{"joylink":["46"]}},{"id":"832515626","group_number":"832515626","group_openid":"","enabled":false,"source_rooms":{"joylink":["46"]}}]}`
	if err := os.WriteFile(configPath, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	fleet := &Fleet{configPath: configPath}
	target := TargetConfig{ID: "832515626", GroupNumber: "832515626", Group: "new-openid", Enabled: false, BoundAt: time.Date(2026, 10, 27, 1, 0, 0, 0, time.UTC), BindingMethod: "explicit_group_at_command", Rooms: map[string][]string{"joylink": {"46"}}}
	if err := fleet.persistTarget(1, target); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Timezone string         `json:"timezone"`
		Groups   []TargetConfig `json:"groups"`
	}
	b, err := os.ReadFile(configPath)
	if err != nil || json.Unmarshal(b, &got) != nil {
		t.Fatalf("read saved config: %v", err)
	}
	if got.Timezone != "Asia/Tokyo" || len(got.Groups) != 2 || got.Groups[0].Group != "old-openid" || got.Groups[0].Enabled != true {
		t.Fatal("binding changed another group or root setting")
	}
	if got.Groups[1].Group != "new-openid" || got.Groups[1].Enabled || got.Groups[1].BindingMethod != "explicit_group_at_command" {
		t.Fatalf("new target binding state = %+v", got.Groups[1])
	}
}

func TestOpenKeepsLegacySingleTargetFormat(t *testing.T) {
	stateDir := t.TempDir()
	configPath := filepath.Join(stateDir, "config.json")
	config := `{"enabled":true,"app_id":"app","client_secret":"secret","target_group_number":"1127144368","target_group_openid":"legacy-openid","source_rooms":{"joylink":["46"]},"baseline_ids":{"joylink:46":"100"}}`
	if err := os.WriteFile(configPath, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	opened, err := Open(configPath, &cacheStub{})
	if err != nil || opened == nil {
		t.Fatalf("Open legacy config: fleet=%v err=%v", opened, err)
	}
	if err := opened.Initialize(); err != nil {
		t.Fatalf("Initialize legacy config: %v", err)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "ledger.json")); err != nil {
		t.Fatalf("legacy ledger path changed: %v", err)
	}
}

type historyRefreshStub struct {
	err   error
	calls *int
}

func (s historyRefreshStub) Refresh(context.Context, TargetConfig) error {
	if s.calls != nil {
		*s.calls++
	}
	return s.err
}

func TestFleetHistoryRefreshMustCompleteBeforeMarkingTargetReady(t *testing.T) {
	cutoff := time.Date(2026, 10, 26, 15, 0, 0, 0, time.UTC)
	target := TargetConfig{ID: "832515626", GroupNumber: "832515626", NotBefore: cutoff}
	fleet := &Fleet{refresher: historyRefreshStub{err: errors.New("history unavailable")}}
	if err := fleet.refreshHistory(context.Background(), &target); err == nil || target.HistoryBackfilledAt != nil {
		t.Fatalf("failed history refresh marked complete: target=%+v err=%v", target, err)
	}
	fleet.refresher = historyRefreshStub{}
	if err := fleet.refreshHistory(context.Background(), &target); err != nil {
		t.Fatalf("successful history refresh: %v", err)
	}
	if target.HistoryBackfilledAt == nil || target.HistoryBackfilledAt.IsZero() {
		t.Fatal("successful history refresh was not durably trackable")
	}
}

func TestRepeatedGroupBindingCommandDoesNotRepeatBackfillOrCreateRuntime(t *testing.T) {
	stateDir := t.TempDir()
	configPath := filepath.Join(stateDir, "config.json")
	config := `{"groups":[{"id":"832515626","group_number":"832515626","group_openid":"","enabled":false,"not_before":"2026-10-26T15:00:00Z","source_rooms":{"joylink":["46"],"melink":["43"]}}]}`
	if err := os.WriteFile(configPath, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	refreshCalls, permissionCalls := 0, 0
	fleet := &Fleet{
		app:           Config{AppID: "app", Secret: "secret"},
		stateDir:      stateDir,
		configPath:    configPath,
		history:       &cacheStub{},
		targetConfigs: []TargetConfig{{ID: "832515626", GroupNumber: "832515626", Rooms: map[string][]string{"joylink": {"46"}, "melink": {"43"}}, NotBefore: time.Date(2026, 10, 26, 15, 0, 0, 0, time.UTC)}},
		refresher:     historyRefreshStub{calls: &refreshCalls},
		permissionCheck: func(context.Context, Config) (bool, error) {
			permissionCalls++
			return true, nil
		},
	}
	request := GroupBindingRequest{GroupNumber: "832515626", GroupOpenID: "opaque-new-group"}
	if err := fleet.bindGroup(context.Background(), request); err != nil {
		t.Fatalf("first bind: %v", err)
	}
	if err := fleet.bindGroup(context.Background(), request); err != nil {
		t.Fatalf("repeated bind: %v", err)
	}
	if refreshCalls != 1 || permissionCalls != 1 || len(fleet.targets) != 1 {
		t.Fatalf("repeated bind side effects: history=%d permission=%d runtimes=%d", refreshCalls, permissionCalls, len(fleet.targets))
	}
}

func TestBindingWorkerImmediatelyRechecksPreviouslyBoundDisabledGroups(t *testing.T) {
	checked := make(chan struct{}, 1)
	fleet := &Fleet{
		app:           Config{AppID: "app", Secret: "secret"},
		targetConfigs: []TargetConfig{{ID: "832515626", GroupNumber: "832515626", Group: "opaque-new-group", Enabled: false, BindingMethod: "explicit_group_at_command", Rooms: map[string][]string{"joylink": {"46"}}}},
		permissionCheck: func(context.Context, Config) (bool, error) {
			checked <- struct{}{}
			return false, nil
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { fleet.runBindingWorker(ctx, make(chan GroupBindingRequest)); close(done) }()
	select {
	case <-checked:
		cancel()
	case <-time.After(time.Second):
		cancel()
		t.Fatal("binding worker did not immediately recheck the group")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("binding worker failed to stop")
	}
}

func TestBackfillStartDateAlsoCoversLaterDiscoveredPosts(t *testing.T) {
	start := time.Date(2026, 10, 26, 15, 0, 0, 0, time.UTC)
	cache := &cacheStub{entries: []collectors.ReplayCachedPost{}}
	before := post(start.Add(-time.Second), "before")
	first := post(start, "first")
	cache.entries = append(cache.entries, before, first)
	sender := &senderStub{}
	r, err := New(Config{Enabled: true, Group: "new-openid", Rooms: map[string][]string{"joylink": {"46"}}, NotBefore: start}, filepath.Join(t.TempDir(), "ledger.json"), cache, sender)
	if err != nil {
		t.Fatal(err)
	}
	r.now = func() time.Time { return start.Add(24 * time.Hour) }
	if err := r.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(sender.calls) != 1 || r.state.Entries["joylink:46:first"] == nil || r.state.Entries["joylink:46:before"] != nil {
		t.Fatalf("initial day backfill sends = %v", sender.calls)
	}
	cache.entries = append(cache.entries, post(start.Add(-time.Minute), "late-old"), post(start.Add(2*24*time.Hour), "future"))
	if err := r.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(sender.calls) != 2 || r.state.Entries["joylink:46:future"] == nil || r.state.Entries["joylink:46:late-old"] != nil {
		t.Fatalf("late or future delivery selection = %v", sender.calls)
	}
}

func TestFleetContinuesOtherGroupAfterUnknownResult(t *testing.T) {
	now := time.Date(2026, 10, 27, 1, 0, 0, 0, time.UTC)
	cache := &cacheStub{entries: []collectors.ReplayCachedPost{post(now.Add(time.Second), "same-source")}}
	failed := &senderStub{err: errors.New("send acknowledgement unknown")}
	good := &senderStub{}
	config := Config{Enabled: true, AppID: "app", Secret: "secret", Groups: []TargetConfig{
		{ID: "1127144368", GroupNumber: "1127144368", Group: "opaque-old", Enabled: true, Rooms: map[string][]string{"joylink": {"46"}}, NotBefore: now.Add(-time.Hour)},
		{ID: "832515626", GroupNumber: "832515626", Group: "opaque-new", Enabled: true, Rooms: map[string][]string{"joylink": {"46"}}, NotBefore: now.Add(-time.Hour)},
	}}
	fleet, err := newFleet(config, t.TempDir(), "", cache, func(cfg Config) Sender {
		if cfg.Group == "opaque-old" {
			return failed
		}
		return good
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range fleet.targets {
		target.runtime.now = func() time.Time { return now }
	}
	if err := fleet.Initialize(); err != nil {
		t.Fatal(err)
	}
	if err := fleet.Tick(context.Background()); err == nil {
		t.Fatal("unknown result was hidden")
	}
	if len(failed.calls) != 1 || len(good.calls) != 1 {
		t.Fatalf("target sends old=%d new=%d, want both attempted", len(failed.calls), len(good.calls))
	}
	if got := fleet.targets[0].runtime.state.Entries["joylink:46:same-source"].Operations[0].Status; got != "uncertain" {
		t.Fatalf("failed group's operation status = %q", got)
	}
	if got := fleet.targets[1].runtime.state.Entries["joylink:46:same-source"].Operations[0].Status; got != "done" {
		t.Fatalf("healthy group's operation status = %q", got)
	}
}
