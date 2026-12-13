package ops

import (
	"path/filepath"
	"testing"

	"gotobot/internal/scheduler/tasks"
)

func TestRouteAuthoritySelectsAccountStoreWithoutDeletingLegacyRoutes(t *testing.T) {
	dir := t.TempDir()
	manager, err := NewManager(filepath.Join(dir, "targets.json"), filepath.Join(dir, "routes.json"), filepath.Join(dir, "audit.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.CreateTarget(Target{ID: "legacy", DisplayName: "Legacy", Kind: tasks.PeerChannel, TelegramID: 11, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.CreateRoute(RouteRule{ID: "legacy-route", Name: "Legacy", Enabled: true, Match: tasks.RouteSource{Site: "showroom", Account: "room"}, Destinations: []RouteDestination{{TargetID: "legacy", Required: true}}}); err != nil {
		t.Fatal(err)
	}
	manager.SetRoomRules(stubRoomRules{
		found:   true,
		rule:    RoomDeliveryRule{RoomKey: "room", SourcePlatform: PlatformShowroom, TelegramEnabled: true, TelegramTargetIDs: []string{"account"}},
		targets: []TelegramTarget{{ID: "account", ChatID: -1000000000022, DisplayName: "Account", Enabled: true, Verification: TargetVerified}},
	})
	task := tasks.Task{ID: "route", Kind: tasks.KindForward, Text: "x", Source: tasks.RouteSource{Site: "showroom", Account: "room"}, Target: tasks.Target{Kind: tasks.PeerChannel, ID: 99}}

	planned, err := manager.Plan(task)
	if err != nil || len(planned.Deliveries) != 1 || planned.Deliveries[0].TargetID != "legacy" {
		t.Fatalf("legacy first=%#v err=%v", planned.Deliveries, err)
	}
	if err := manager.SetRouteAuthority("account_store_first"); err != nil {
		t.Fatal(err)
	}
	planned, err = manager.Plan(task)
	if err != nil || len(planned.Deliveries) != 1 || planned.Deliveries[0].Target.ID != 22 {
		t.Fatalf("account first=%#v err=%v", planned.Deliveries, err)
	}
	if err := manager.SetRouteAuthority("legacy_first"); err != nil {
		t.Fatal(err)
	}
	planned, _ = manager.Plan(task)
	if planned.Deliveries[0].TargetID != "legacy" {
		t.Fatalf("rollback did not restore legacy route: %#v", planned.Deliveries)
	}
}

func TestRouteAuthorityAccountOnlyIgnoresLegacyButKeepsProducerFallback(t *testing.T) {
	dir := t.TempDir()
	manager, err := NewManager(filepath.Join(dir, "targets.json"), filepath.Join(dir, "routes.json"), filepath.Join(dir, "audit.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.CreateTarget(Target{ID: "legacy", DisplayName: "Legacy", Kind: tasks.PeerChannel, TelegramID: 11, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.CreateRoute(RouteRule{ID: "legacy-route", Name: "Legacy", Enabled: true, Match: tasks.RouteSource{Site: "x", Account: "missing"}, Destinations: []RouteDestination{{TargetID: "legacy", Required: true}}}); err != nil {
		t.Fatal(err)
	}
	if err := manager.SetRouteAuthority("account_store_only"); err != nil {
		t.Fatal(err)
	}
	planned, err := manager.Plan(tasks.Task{ID: "fallback", Kind: tasks.KindForward, Text: "x", Source: tasks.RouteSource{Site: "x", Account: "missing"}, Target: tasks.Target{Kind: tasks.PeerChannel, ID: 99}})
	if err != nil || len(planned.Deliveries) != 1 || planned.Deliveries[0].Target.ID != 99 {
		t.Fatalf("fallback=%#v err=%v", planned.Deliveries, err)
	}
	if err := manager.SetRouteAuthority("unknown"); err == nil {
		t.Fatal("invalid authority accepted")
	}
}

func TestManagerRouteAuthorityReportsEffectiveDefaultAndUpdates(t *testing.T) {
	dir := t.TempDir()
	manager, err := NewManager(filepath.Join(dir, "targets.json"), filepath.Join(dir, "routes.json"), filepath.Join(dir, "audit.json"))
	if err != nil {
		t.Fatal(err)
	}
	if got := manager.RouteAuthority(); got != RouteLegacyFirst {
		t.Fatalf("default authority = %q, want %q", got, RouteLegacyFirst)
	}
	if err := manager.SetRouteAuthority("account_store_only"); err != nil {
		t.Fatal(err)
	}
	if got := manager.RouteAuthority(); got != RouteAccountOnly {
		t.Fatalf("updated authority = %q, want %q", got, RouteAccountOnly)
	}
}
