package ops

import (
	"path/filepath"
	"testing"

	"gotobot/internal/scheduler/tasks"
)

func newTestManager(t *testing.T) (*Manager, string, string, string) {
	t.Helper()
	dir := t.TempDir()
	targetsPath := filepath.Join(dir, "ops-targets.json")
	routesPath := filepath.Join(dir, "ops-routes.json")
	auditPath := filepath.Join(dir, "ops-audit.json")
	manager, err := NewManager(targetsPath, routesPath, auditPath)
	if err != nil {
		t.Fatal(err)
	}
	return manager, targetsPath, routesPath, auditPath
}

func TestManagerUsesFirstMatchingPriority(t *testing.T) {
	manager, _, _, _ := newTestManager(t)
	for _, target := range []Target{
		{ID: "high", DisplayName: "High priority", Kind: tasks.PeerChannel, TelegramID: 11, Enabled: true},
		{ID: "low", DisplayName: "Low priority", Kind: tasks.PeerChannel, TelegramID: 22, Enabled: true},
	} {
		if _, err := manager.CreateTarget(target); err != nil {
			t.Fatal(err)
		}
	}
	for _, rule := range []RouteRule{
		{ID: "later", Name: "Later", Priority: 20, Enabled: true, Match: tasks.RouteSource{Site: "example.test"}, Destinations: []RouteDestination{{TargetID: "low", Required: true}}},
		{ID: "first", Name: "First", Priority: 10, Enabled: true, Match: tasks.RouteSource{Site: "example.test"}, Destinations: []RouteDestination{{TargetID: "high", Required: true}}},
	} {
		if _, err := manager.CreateRoute(rule); err != nil {
			t.Fatal(err)
		}
	}

	planned, err := manager.Plan(tasks.Task{ID: "task-1", Kind: tasks.KindGet, URL: "https://example.test/video", Target: tasks.Target{Kind: tasks.PeerChannel, ID: 99}})
	if err != nil {
		t.Fatal(err)
	}
	if len(planned.Deliveries) != 1 || planned.Deliveries[0].TargetID != "high" {
		t.Fatalf("planned deliveries = %#v, want priority-10 target", planned.Deliveries)
	}
}

func TestManagerSnapshotDoesNotChangeAfterRuleEdit(t *testing.T) {
	manager, _, _, _ := newTestManager(t)
	for _, target := range []Target{
		{ID: "a", DisplayName: "Target A", Kind: tasks.PeerChannel, TelegramID: 11, Enabled: true},
		{ID: "b", DisplayName: "Target B", Kind: tasks.PeerChannel, TelegramID: 22, Enabled: true},
	} {
		if _, err := manager.CreateTarget(target); err != nil {
			t.Fatal(err)
		}
	}
	rule := RouteRule{ID: "route", Name: "Route", Priority: 1, Enabled: true, Match: tasks.RouteSource{Account: "artist"}, Destinations: []RouteDestination{{TargetID: "a", Required: true}}}
	if _, err := manager.CreateRoute(rule); err != nil {
		t.Fatal(err)
	}
	planned, err := manager.Plan(tasks.Task{ID: "task-1", Target: tasks.Target{Kind: tasks.PeerChannel, ID: 99}, Source: tasks.RouteSource{Account: "artist"}})
	if err != nil {
		t.Fatal(err)
	}
	rule.Destinations = []RouteDestination{{TargetID: "b", Required: true}}
	if _, err := manager.UpdateRoute(rule.ID, rule); err != nil {
		t.Fatal(err)
	}
	if planned.Deliveries[0].TargetID != "a" {
		t.Fatalf("frozen snapshot changed to %#v", planned.Deliveries)
	}

	replanned, err := manager.Plan(tasks.Task{ID: "task-2", Target: tasks.Target{Kind: tasks.PeerChannel, ID: 99}, Source: tasks.RouteSource{Account: "artist"}})
	if err != nil {
		t.Fatal(err)
	}
	if replanned.Deliveries[0].TargetID != "b" {
		t.Fatalf("new task deliveries = %#v, want target b", replanned.Deliveries)
	}
}

func TestManagerRejectsInvalidTargetAndAtomicallyReloads(t *testing.T) {
	manager, targetsPath, routesPath, auditPath := newTestManager(t)
	if _, err := manager.CreateTarget(Target{ID: "invalid", DisplayName: "Invalid", Kind: tasks.PeerUnknown, Enabled: true}); err == nil {
		t.Fatal("invalid target was accepted")
	}
	valid := Target{ID: "target", DisplayName: "Channel", Kind: tasks.PeerChannel, TelegramID: 77, Enabled: true}
	if _, err := manager.CreateTarget(valid); err != nil {
		t.Fatal(err)
	}
	rule := RouteRule{ID: "route", Name: "Route", Priority: 3, Enabled: true, Match: tasks.RouteSource{ContentID: "abc"}, Destinations: []RouteDestination{{TargetID: valid.ID, Required: true}}}
	if _, err := manager.CreateRoute(rule); err != nil {
		t.Fatal(err)
	}

	reloaded, err := NewManager(targetsPath, routesPath, auditPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded.Targets()) != 1 || len(reloaded.Routes()) != 1 {
		t.Fatalf("reloaded state targets=%#v routes=%#v", reloaded.Targets(), reloaded.Routes())
	}
	if len(reloaded.Audit()) < 2 {
		t.Fatalf("audit = %#v, want CRUD entries", reloaded.Audit())
	}
}

type stubRoomRules struct {
	rule    RoomDeliveryRule
	found   bool
	targets []TelegramTarget
}

func (s stubRoomRules) RoomRule(string) (RoomDeliveryRule, bool) { return s.rule, s.found }
func (s stubRoomRules) TelegramTargets() []TelegramTarget        { return s.targets }

func showroomTask() tasks.Task {
	return tasks.Task{
		ID:         "sr-1",
		Kind:       tasks.KindForward,
		Target:     tasks.Target{Kind: tasks.PeerChannel, Username: "producer_default", ID: 111},
		MediaPaths: []string{"/opt/showroom-recorder/config/videos/ROOM_DEMO_18_20260727_010203.mp4"},
		Source:     tasks.RouteSource{Site: "showroom", Account: "ROOM_DEMO_18"},
	}
}

func TestPlanUsesPanelRoomRule(t *testing.T) {
	manager, _, _, _ := newTestManager(t)
	manager.SetRoomRules(stubRoomRules{
		found:   true,
		rule:    RoomDeliveryRule{RoomKey: "room_demo_18", TelegramEnabled: true, TelegramTargetIDs: []string{"tg-showroom"}},
		targets: []TelegramTarget{{ID: "tg-showroom", ChatID: -1004327336391, DisplayName: "showroom录播频道", Enabled: true, Verification: TargetVerified}},
	})

	planned, err := manager.Plan(showroomTask())
	if err != nil {
		t.Fatal(err)
	}
	if len(planned.Deliveries) != 1 {
		t.Fatalf("deliveries = %#v", planned.Deliveries)
	}
	delivery := planned.Deliveries[0]
	if delivery.DisplayName != "showroom录播频道" {
		t.Fatalf("display name = %q", delivery.DisplayName)
	}
	// Bot API -100... must be converted to the bare MTProto channel id.
	if delivery.Target.ID != 4327336391 {
		t.Fatalf("target id = %d, want the bare channel id 4327336391", delivery.Target.ID)
	}
	if !delivery.Required {
		t.Fatal("a configured room delivery must be required")
	}
}

func TestPlanFallsBackToProducerTargetWhenRuleUnusable(t *testing.T) {
	// Every one of these must leave today's behaviour untouched rather than
	// silently dropping the delivery.
	cases := map[string]stubRoomRules{
		"no rule":           {found: false},
		"telegram disabled": {found: true, rule: RoomDeliveryRule{RoomKey: "room_demo_18", TelegramEnabled: false, TelegramTargetIDs: []string{"tg-showroom"}}, targets: []TelegramTarget{{ID: "tg-showroom", ChatID: -1004327336391, Enabled: true, Verification: TargetVerified}}},
		"no target ids":     {found: true, rule: RoomDeliveryRule{RoomKey: "room_demo_18", TelegramEnabled: true}},
		"target missing":    {found: true, rule: RoomDeliveryRule{RoomKey: "room_demo_18", TelegramEnabled: true, TelegramTargetIDs: []string{"ghost"}}},
		"target disabled":   {found: true, rule: RoomDeliveryRule{RoomKey: "room_demo_18", TelegramEnabled: true, TelegramTargetIDs: []string{"tg-showroom"}}, targets: []TelegramTarget{{ID: "tg-showroom", ChatID: -1004327336391, Enabled: false, Verification: TargetVerified}}},
		"target unverified": {found: true, rule: RoomDeliveryRule{RoomKey: "room_demo_18", TelegramEnabled: true, TelegramTargetIDs: []string{"tg-showroom"}}, targets: []TelegramTarget{{ID: "tg-showroom", ChatID: -1004327336391, Enabled: true, Verification: TargetPending}}},
		"chat id missing":   {found: true, rule: RoomDeliveryRule{RoomKey: "room_demo_18", TelegramEnabled: true, TelegramTargetIDs: []string{"tg-showroom"}}, targets: []TelegramTarget{{ID: "tg-showroom", Enabled: true, Verification: TargetVerified}}},
	}
	for name, stub := range cases {
		t.Run(name, func(t *testing.T) {
			manager, _, _, _ := newTestManager(t)
			manager.SetRoomRules(stub)
			planned, err := manager.Plan(showroomTask())
			if err != nil {
				t.Fatal(err)
			}
			if len(planned.Deliveries) != 1 {
				t.Fatalf("deliveries = %#v", planned.Deliveries)
			}
			if planned.Deliveries[0].Target.ID != 111 {
				t.Fatalf("expected the producer target to survive, got %#v", planned.Deliveries[0])
			}
		})
	}
}

func TestPlanWithoutRoomRuleSourceIsUnchanged(t *testing.T) {
	manager, _, _, _ := newTestManager(t)
	planned, err := manager.Plan(showroomTask())
	if err != nil {
		t.Fatal(err)
	}
	if len(planned.Deliveries) != 1 || planned.Deliveries[0].Target.ID != 111 {
		t.Fatalf("deliveries = %#v", planned.Deliveries)
	}
}
