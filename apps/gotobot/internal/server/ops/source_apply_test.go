package ops

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSourceApplyPlannerPlatformMapAndCredentialFreePersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plans.json")
	p, err := NewSourceApplyPlanner(path)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct{ platform, service, mode string }{
		{"x", "idol-monitor", "hot_reload"}, {"instagram", "idol-monitor", "hot_reload"}, {"youtube", "idol-monitor", "hot_reload"},
		{"showroom", "showroom-recorder", "restart"}, {"streamlink", "streamlink-recorder", "hot_reload"},
		{"melink", "tgbot", "restart"}, {"joylink", "tgbot", "restart"}, {"tiktok", "tgbot", "restart"}, {"tiktoklive", "tgbot", "restart"},
	}
	for _, tc := range cases {
		s := Source{ID: "id-" + tc.platform, Platform: tc.platform, AccountID: "acct", TargetURL: "https://example.test/a", RoomID: "room", StatusURL: "https://example.test/status", StatusPath: "/secret/path", Enabled: true, Revision: 2}
		plan, err := p.Plan(s, nil)
		if err != nil {
			t.Fatalf("%s: %v", tc.platform, err)
		}
		if plan.RequiredService != tc.service || plan.Mode != tc.mode || !plan.Manual || plan.Status != "planned" {
			t.Fatalf("bad plan %#v", plan)
		}
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "secret/path") || strings.Contains(string(b), "token") || strings.Contains(string(b), "cookie") || strings.Contains(string(b), "ref") {
		t.Fatalf("secret/path leaked: %s", b)
	}
	reopened, err := NewSourceApplyPlanner(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(reopened.List()) != len(cases) {
		t.Fatalf("reopened plans=%d", len(reopened.List()))
	}
	var raw []map[string]any
	if json.Unmarshal(b, &raw) != nil {
		t.Fatal("invalid json")
	}
}

func TestSourceApplyChecksumIncludesStatusPath(t *testing.T) {
	s := Source{ID: "s", Platform: "tiktoklive", AccountID: "a", RoomID: "r", StatusURL: "https://example.test/status", StatusPath: "/one", Enabled: true}
	a := sourceApplyChecksum(s)
	s.StatusPath = "/two"
	if a == sourceApplyChecksum(s) {
		t.Fatal("status path did not affect checksum")
	}
}

func TestSourceApplyChecksumIncludesTikTokStartDate(t *testing.T) {
	source := Source{Platform: "tiktok", StartDate: "20261123"}
	before := sourceApplyChecksum(source)
	source.StartDate = "20261124"
	if before == sourceApplyChecksum(source) {
		t.Fatal("TikTok start date did not affect checksum")
	}
}

func TestSourceApplyPlannerCheckerBlocksWithoutExecution(t *testing.T) {
	p, err := NewSourceApplyPlanner(filepath.Join(t.TempDir(), "plans.json"))
	if err != nil {
		t.Fatal(err)
	}
	called := false
	plan, err := p.Plan(Source{ID: "s", Platform: "showroom", AccountID: "r", RoomID: "r", Enabled: true, Revision: 1}, func(Source) []string { called = true; return []string{"blocked: helper reports unavailable"} })
	if err != nil || !called || plan.Status != "blocked" || !strings.Contains(strings.Join(plan.Blockers, "|"), "helper reports unavailable") {
		t.Fatalf("plan=%#v err=%v", plan, err)
	}
}

func TestSourceApplyPlannerRejectsDisabledAndArchived(t *testing.T) {
	p, err := NewSourceApplyPlanner(filepath.Join(t.TempDir(), "plans.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, state := range []SourceState{SourceStateDisabled, SourceStateArchived} {
		s := Source{ID: string(state), Platform: "x", AccountID: "a", TargetURL: "https://example.test/a", Enabled: state != SourceStateDisabled, State: state, Revision: 1}
		if _, err := p.Plan(s, nil); !errors.Is(err, ErrSourceApplyUnavailable) {
			t.Fatalf("state=%s err=%v", state, err)
		}
	}
	if got := len(p.List()); got != 0 {
		t.Fatalf("unexpected persisted plans=%d", got)
	}
}
