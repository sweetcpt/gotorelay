package ops

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDeliverySourceBindingCanonicalPersistenceAndConflicts(t *testing.T) {
	d, _, _, _, mux := newAdminDashboard(t)
	path := filepath.Join(t.TempDir(), "people.yaml")
	if err := os.WriteFile(path, []byte("people: []\ntargets: []\n"), 0600); err != nil {
		t.Fatal(err)
	}
	people, err := NewSourcesTargetsStore(path)
	if err != nil {
		t.Fatal(err)
	}
	d.SetSourcesTargetsStore(people)
	reg := NewSourceRegistry(RegistryOptions{})
	for _, account := range []string{"hanako", "other"} {
		if _, err := reg.Create(Source{Platform: "instagram", AccountID: account, TargetURL: "https://www.instagram.com/" + account, DisplayName: "Name " + account, Enabled: true}); err != nil {
			t.Fatal(err)
		}
	}
	d.SetSourceRegistry(reg)
	if _, err := people.UpsertPerson(Person{ID: "person-a", DisplayName: "Alice", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := people.UpsertPerson(Person{ID: "person-b", DisplayName: "Bob", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	cookie := csrfCookie(t, mux)
	request := func(path string, body string) *httptest.ResponseRecorder {
		t.Helper()
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, adminRequest(http.MethodPost, path, []byte(body), cookie))
		return res
	}
	res := request("/api/people/bind-source", `{"platform":"instagram","account_id":"hanako","person_id":"person-a"}`)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"binding_saved":true`) {
		t.Fatalf("bind existing person: %d %s", res.Code, res.Body.String())
	}
	res = request("/api/people/bind-source", `{"platform":"instagram","account_id":"hanako","person_id":"person-a"}`)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"binding_saved":false`) {
		t.Fatalf("idempotent retry: %d %s", res.Code, res.Body.String())
	}
	res = request("/api/people/bind-source", `{"platform":"instagram","account_id":"hanako","person_id":"person-b"}`)
	if res.Code != http.StatusConflict || !strings.Contains(res.Body.String(), "belongs") {
		t.Fatalf("cross-person conflict: %d %s", res.Code, res.Body.String())
	}
	res = request("/api/people/bind-source", `{"platform":"instagram","account_id":"unknown","person_id":"person-b"}`)
	if res.Code != http.StatusConflict {
		t.Fatalf("invented source accepted: %d %s", res.Code, res.Body.String())
	}
	res = request("/api/people/bind-source", `{"platform":"instagram","account_id":"other","new_person_id":"person-new","new_person_name":"新人 山田"}`)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"binding_saved":true`) {
		t.Fatalf("create person and bind: %d %s", res.Code, res.Body.String())
	}
	res = request("/api/people/bind-source", `{"platform":"instagram","account_id":"other","new_person_id":"person-new","new_person_name":"新人 山田"}`)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"binding_saved":false`) {
		t.Fatalf("new person idempotent retry: %d %s", res.Code, res.Body.String())
	}
	// A new store simulates a daemon restart and reads the exact same YAML.
	restarted, err := NewSourcesTargetsStore(path)
	if err != nil {
		t.Fatal(err)
	}
	current, err := restarted.People()
	if err != nil {
		t.Fatal(err)
	}
	if len(current) != 3 {
		t.Fatalf("restart people=%#v", current)
	}
	for _, person := range current {
		if len(person.Bindings) != 1 && person.ID != "person-b" {
			t.Fatalf("unexpected persisted bindings: %#v", person)
		}
		if person.ID == "person-b" && len(person.Bindings) != 0 {
			t.Fatalf("conflicting source bound to Bob: %#v", person)
		}
	}
	options, err := d.sourceOptions()
	if err != nil {
		t.Fatal(err)
	}
	owners := map[string]string{}
	for _, option := range options {
		owners[option.AccountID] = option.PersonID
	}
	if owners["hanako"] != "person-a" || owners["other"] != "person-new" {
		t.Fatalf("People and Source Registry disagree: %#v", options)
	}
	// The delivery rule API consumes the same saved person ID; it does not
	// maintain another binding record.
	accounts, err := NewAccountStore(filepath.Join(t.TempDir(), "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	d.SetAccountStore(accounts)
	res = request("/api/delivery/rules", `{"source_platform":"instagram","room_key":"hanako","person_id":"person-a","source_display_name":"Name hanako"}`)
	if res.Code != http.StatusCreated {
		t.Fatalf("rule after binding: %d %s", res.Code, res.Body.String())
	}
	var rule RoomDeliveryRule
	if err := json.Unmarshal(res.Body.Bytes(), &rule); err != nil || rule.PersonID != "person-a" {
		t.Fatalf("rule/person mismatch: %#v %v", rule, err)
	}
	// A failed delivery-rule write must preserve the previous rule and the
	// already persisted People binding, so the operator can safely retry.
	res = request("/api/delivery/rules", `{"source_platform":"instagram","room_key":"hanako","person_id":"person-a","telegram_enabled":true,"telegram_target_ids":["unverified-destination"]}`)
	if res.Code == http.StatusCreated || res.Code == http.StatusOK {
		t.Fatalf("invalid destination unexpectedly saved: %d %s", res.Code, res.Body.String())
	}
	currentRule, found := accounts.DeliveryRule(PlatformInstagram, "hanako")
	if !found || currentRule.PersonID != "person-a" || currentRule.TelegramEnabled {
		t.Fatalf("previous delivery rule lost after invalid save: %#v found=%t", currentRule, found)
	}
	res = request("/api/delivery/rules", `{"source_platform":"instagram","room_key":"other","person_id":"person-new","telegram_enabled":true,"telegram_target_ids":["unverified-destination"]}`)
	if res.Code == http.StatusCreated || res.Code == http.StatusOK {
		t.Fatalf("invalid new delivery rule unexpectedly saved: %d %s", res.Code, res.Body.String())
	}
	if _, found := accounts.DeliveryRule(PlatformInstagram, "other"); found {
		t.Fatal("failed delivery rule was created")
	}
	newPerson, found, err := people.Person("person-new")
	if err != nil || !found || len(newPerson.Bindings) != 1 {
		t.Fatalf("saved global binding lost after failed delivery rule: %#v %t %v", newPerson, found, err)
	}
}

func TestDeliverySourceBindingRequiresAuthorizedWrite(t *testing.T) {
	_, _, _, _, mux := newAdminDashboard(t)
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequest(http.MethodPost, "https://ops.example.test/api/people/bind-source", strings.NewReader(`{}`)))
	if res.Code != http.StatusForbidden && res.Code != http.StatusUnauthorized {
		t.Fatalf("unauthorized write status=%d", res.Code)
	}
}

// Reproduces the actual production shape without any real account names:
// one Person has an old Instagram handle-only shadow AND the canonical
// Instagram Registry binding. Saving an unrelated X delivery rule must not
// reject that untouched IG binding as "already bound to person".
func TestDeliveryXRulePreservesExistingInstagramRegistryAndVerifiedTelegramTarget(t *testing.T) {
	d, _, _, _, mux := newAdminDashboard(t)
	root := t.TempDir()
	path := filepath.Join(root, "people.yaml")
	accountsPath := filepath.Join(root, "ops-accounts.json")
	reg := NewSourceRegistry(RegistryOptions{})
	ig, err := reg.Create(Source{Platform: "instagram", AccountID: "ig_creator",
		TargetURL: "https://www.instagram.com/ig_creator/", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	x, err := reg.Create(Source{Platform: "x", AccountID: "x_creator",
		TargetURL: "https://x.com/x_creator", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	fixture := fmt.Sprintf("x:\n  enabled: true\ninstagram:\n  enabled: true\ntargets: []\npeople:\n"+
		"  - id: person-1\n    display_name: Test Person\n    enabled: true\n    bindings:\n"+
		"      - id: ig-shadow\n        platform: instagram\n        account_id: ig_creator\n        handle: '@ig_creator'\n        enabled: true\n"+
		"      - id: ig-canonical\n        source_id: %q\n        platform: instagram\n        account_id: ig_creator\n        handle: https://www.instagram.com/ig_creator\n        enabled: true\n"+
		"      - id: x-shadow\n        platform: x\n        account_id: legacy_creator\n        handle: legacy_creator\n        enabled: true\n"+
		"      - id: x-canonical\n        source_id: legacy-source\n        platform: x\n        account_id: legacy_creator\n        handle: https://x.com/legacy_creator\n        enabled: true\n"+
		"  - id: person-other\n    display_name: Other Person\n    enabled: true\n    bindings: []\n"+
		"  - id: person-legacy\n    display_name: Legacy Person\n    enabled: true\n    bindings:\n"+
		"      - id: old-ig\n        platform: instagram\n        account_id: second_ig\n        handle: second_ig\n        enabled: true\n"+
		"      - id: new-ig\n        source_id: second-ig-source\n        platform: instagram\n        account_id: second_ig\n        handle: https://www.instagram.com/second_ig\n        enabled: true\n"+
		"      - id: old-x\n        platform: x\n        account_id: second_x\n        handle: second_x\n        enabled: true\n"+
		"      - id: new-x\n        source_id: second-x-source\n        platform: x\n        account_id: second_x\n        handle: https://x.com/second_x\n        enabled: true\n", ig.ID)
	if err := os.WriteFile(path, []byte(fixture), 0600); err != nil {
		t.Fatal(err)
	}
	people, err := NewSourcesTargetsStore(path)
	if err != nil {
		t.Fatal(err)
	}
	accounts, err := NewAccountStore(accountsPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := accounts.UpsertTelegramTarget(TelegramTarget{
		ID: "tg-main", Platform: PlatformTelegram, ChatID: 1001,
		DisplayName: "Verified target", Enabled: true, Verification: TargetVerified,
	}); err != nil {
		t.Fatal(err)
	}
	d.SetSourcesTargetsStore(people)
	d.SetSourceRegistry(reg)
	d.SetAccountStore(accounts)
	cookie := csrfCookie(t, mux)
	post := func(url, body string) *httptest.ResponseRecorder {
		t.Helper()
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, adminRequest(http.MethodPost, url, []byte(body), cookie))
		return res
	}
	beforeOptions, err := d.sourceOptions()
	if err != nil {
		t.Fatal(err)
	}
	for _, option := range beforeOptions {
		if option.Platform == PlatformInstagram && option.AccountID == "ig_creator" {
			if option.BindingConflict || option.PersonID != "person-1" || option.SourceID != ig.ID ||
				option.BindingID != "ig-canonical" {
				t.Fatalf("shadow displaced authoritative IG binding: %#v", option)
			}
		}
	}
	bindRequest := fmt.Sprintf(`{"platform":"x","account_id":"x_creator","source_id":%q,"person_id":"person-1"}`, x.ID)
	res := post("/api/people/bind-source", bindRequest)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"binding_saved":true`) {
		t.Fatalf("X person binding should not fail due to existing Instagram shadow: %d %s", res.Code, res.Body.String())
	}
	res = post("/api/people/bind-source", bindRequest)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"binding_saved":false`) {
		t.Fatalf("retry must reuse canonical X binding without creating duplicates: %d %s", res.Code, res.Body.String())
	}
	res = post("/api/people/bind-source",
		fmt.Sprintf(`{"platform":"x","account_id":"x_creator","source_id":%q,"person_id":"person-other"}`, x.ID))
	if res.Code != http.StatusConflict {
		t.Fatalf("cross-person rebinding must fail: %d %s", res.Code, res.Body.String())
	}
	res = post("/api/delivery/rules", `{"source_platform":"x","room_key":"x_creator","person_id":"person-1","telegram_enabled":true,"telegram_target_ids":["tg-main"]}`)
	if res.Code != http.StatusCreated {
		t.Fatalf("saving X rule with verified Telegram target failed: %d %s", res.Code, res.Body.String())
	}
	res = post("/api/delivery/rules", `{"source_platform":"instagram","room_key":"ig_creator","person_id":"person-1","telegram_enabled":true,"telegram_target_ids":["tg-main"]}`)
	if res.Code != http.StatusCreated {
		t.Fatalf("existing Instagram source should remain independently routable: %d %s", res.Code, res.Body.String())
	}
	restartedPeople, err := NewSourcesTargetsStore(path)
	if err != nil {
		t.Fatal(err)
	}
	person, found, err := restartedPeople.Person("person-1")
	if err != nil || !found || len(person.Bindings) != 5 {
		t.Fatalf("People restart lost canonical/shadow bindings: %#v found=%t err=%v", person, found, err)
	}
	ids := map[string]PersonSourceBinding{}
	for _, b := range person.Bindings {
		ids[b.ID] = b
	}
	if ids["ig-shadow"].SourceID != "" || ids["ig-canonical"].SourceID != ig.ID {
		t.Fatalf("unrelated Instagram bindings were modified: %#v", person.Bindings)
	}
	xBindings := 0
	for _, b := range person.Bindings {
		if b.Platform == "x" && b.AccountID == "x_creator" {
			xBindings++
			if b.SourceID != x.ID || b.AccountID != "x_creator" {
				t.Fatalf("X binding replaced the wrong account: %#v", b)
			}
		}
	}
	if xBindings != 1 {
		t.Fatalf("expected one original X binding, got %d", xBindings)
	}
	restartedAccounts, err := NewAccountStore(accountsPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		platform AccountPlatform
		account  string
	}{{PlatformX, "x_creator"}, {PlatformInstagram, "ig_creator"}} {
		rule, ok := restartedAccounts.DeliveryRule(tc.platform, tc.account)
		if !ok || !rule.TelegramEnabled || rule.PersonID != "person-1" ||
			len(rule.TelegramTargetIDs) != 1 || rule.TelegramTargetIDs[0] != "tg-main" {
			t.Fatalf("persisted independent source rule lost: platform=%q rule=%#v found=%t", tc.platform, rule, ok)
		}
	}
	if target, ok := restartedAccounts.TelegramTarget("tg-main"); !ok ||
		!target.Enabled || target.Verification != TargetVerified || target.ChatID != 1001 {
		t.Fatalf("Telegram verification/target mutated by source rule: %#v found=%t", target, ok)
	}
}

func TestDeliveryXRuleSavePrefersCanonicalBindingOverXShadow(t *testing.T) {
	d, _, _, _, mux := newAdminDashboard(t)
	root := t.TempDir()
	peoplePath := filepath.Join(root, "people.yaml")
	accountsPath := filepath.Join(root, "ops-accounts.json")
	registry := NewSourceRegistry(RegistryOptions{})
	ig, err := registry.Create(Source{Platform: "instagram", AccountID: "ig_creator",
		TargetURL: "https://www.instagram.com/ig_creator/", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	x, err := registry.Create(Source{Platform: "x", AccountID: "x_creator",
		TargetURL: "https://x.com/x_creator", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	fixture := fmt.Sprintf("x:\n  enabled: true\ninstagram:\n  enabled: true\ntargets: []\npeople:\n"+
		"  - id: person-1\n    display_name: Test Person\n    enabled: true\n    bindings:\n"+
		"      - id: a-x-shadow\n        platform: x\n        account_id: x_creator\n        handle: '@x_creator'\n        enabled: true\n"+
		"      - id: z-x-canonical\n        source_id: %q\n        platform: x\n        account_id: x_creator\n        handle: x_creator\n        enabled: true\n"+
		"      - id: a-ig-canonical\n        source_id: %q\n        platform: instagram\n        account_id: ig_creator\n        handle: ig_creator\n        enabled: true\n"+
		"      - id: z-ig-shadow\n        platform: instagram\n        account_id: ig_creator\n        handle: '@ig_creator'\n        enabled: true\n"+
		"  - id: person-other\n    display_name: Other Person\n    enabled: true\n    bindings: []\n", x.ID, ig.ID)
	if err := os.WriteFile(peoplePath, []byte(fixture), 0600); err != nil {
		t.Fatal(err)
	}
	people, err := NewSourcesTargetsStore(peoplePath)
	if err != nil {
		t.Fatal(err)
	}
	accounts, err := NewAccountStore(accountsPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := accounts.UpsertTelegramTarget(TelegramTarget{
		ID: "tg-main", Platform: PlatformTelegram, ChatID: 1001,
		DisplayName: "Verified target", Enabled: true, Verification: TargetVerified,
	}); err != nil {
		t.Fatal(err)
	}
	d.SetSourcesTargetsStore(people)
	d.SetSourceRegistry(registry)
	d.SetAccountStore(accounts)
	cookie := csrfCookie(t, mux)
	post := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, adminRequest(http.MethodPost, "/api/delivery/rules", []byte(body), cookie))
		return res
	}

	res := post(`{"source_platform":"instagram","room_key":"ig_creator","person_id":"person-1","telegram_enabled":true,"telegram_target_ids":["tg-main"]}`)
	if res.Code != http.StatusCreated {
		t.Fatalf("existing Instagram rule should save: %d %s", res.Code, res.Body.String())
	}
	res = post(`{"source_platform":"x","room_key":"x_creator","person_id":"person-1","telegram_enabled":true,"telegram_target_ids":["tg-main"]}`)
	if res.Code != http.StatusCreated {
		t.Fatalf("X rule should reuse its canonical binding instead of rewriting the shadow: %d %s", res.Code, res.Body.String())
	}

	person, found, err := people.Person("person-1")
	if err != nil || !found || len(person.Bindings) != 4 {
		t.Fatalf("person bindings changed during rule save: %#v found=%t err=%v", person, found, err)
	}
	bindings := make(map[string]PersonSourceBinding, len(person.Bindings))
	for _, binding := range person.Bindings {
		bindings[binding.ID] = binding
	}
	for _, id := range []string{"a-x-shadow", "z-x-canonical", "a-ig-canonical", "z-ig-shadow"} {
		if _, found := bindings[id]; !found {
			t.Fatalf("existing BindingID %q was rewritten or lost: %#v", id, bindings)
		}
	}
	if bindings["a-x-shadow"].SourceID != "" || bindings["z-x-canonical"].SourceID != x.ID ||
		bindings["z-ig-shadow"].SourceID != "" || bindings["a-ig-canonical"].SourceID != ig.ID {
		t.Fatalf("existing binding SourceIDs were rewritten: %#v", bindings)
	}
	rules := accounts.RoomRules()
	if len(rules) != 2 {
		t.Fatalf("expected independent X and Instagram rules, got %d", len(rules))
	}
	if target, ok := accounts.TelegramTarget("tg-main"); !ok ||
		!target.Enabled || target.Verification != TargetVerified || target.ChatID != 1001 {
		t.Fatalf("existing verified Telegram target changed: %#v found=%t", target, ok)
	}
}

func TestDeliveryXRuleStillRejectsCrossPersonLegacyAlias(t *testing.T) {
	d, _, _, _, mux := newAdminDashboard(t)
	root := t.TempDir()
	peoplePath := filepath.Join(root, "people.yaml")
	registry := NewSourceRegistry(RegistryOptions{})
	x, err := registry.Create(Source{Platform: "x", AccountID: "x_creator",
		TargetURL: "https://x.com/x_creator", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	fixture := fmt.Sprintf("x:\n  enabled: true\ntargets: []\npeople:\n"+
		"  - id: person-1\n    display_name: Test Person\n    enabled: true\n    bindings:\n"+
		"      - id: x-canonical\n        source_id: %q\n        platform: x\n        account_id: x_creator\n        handle: x_creator\n        enabled: true\n"+
		"  - id: person-other\n    display_name: Other Person\n    enabled: true\n    bindings:\n"+
		"      - id: x-shadow\n        platform: x\n        account_id: x_creator\n        handle: '@x_creator'\n        enabled: true\n", x.ID)
	if err := os.WriteFile(peoplePath, []byte(fixture), 0600); err != nil {
		t.Fatal(err)
	}
	people, err := NewSourcesTargetsStore(peoplePath)
	if err != nil {
		t.Fatal(err)
	}
	accounts, err := NewAccountStore(filepath.Join(root, "ops-accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := accounts.UpsertTelegramTarget(TelegramTarget{
		ID: "tg-main", Platform: PlatformTelegram, ChatID: 1001,
		DisplayName: "Verified target", Enabled: true, Verification: TargetVerified,
	}); err != nil {
		t.Fatal(err)
	}
	d.SetSourcesTargetsStore(people)
	d.SetSourceRegistry(registry)
	d.SetAccountStore(accounts)
	res := httptest.NewRecorder()
	cookie := csrfCookie(t, mux)
	body := `{"source_platform":"x","room_key":"x_creator","person_id":"person-1","telegram_enabled":true,"telegram_target_ids":["tg-main"]}`
	mux.ServeHTTP(res, adminRequest(http.MethodPost, "/api/delivery/rules", []byte(body), cookie))
	if res.Code == http.StatusCreated || res.Code == http.StatusOK {
		t.Fatalf("cross-person legacy alias was accepted: %d", res.Code)
	}
	if _, found := accounts.DeliveryRule(PlatformX, "x_creator"); found {
		t.Fatal("rule was created despite a cross-person binding conflict")
	}
}
