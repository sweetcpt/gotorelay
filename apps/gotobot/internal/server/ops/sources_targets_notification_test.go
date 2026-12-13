package ops

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPersonDisplayNameForSourceRequiresUniqueEnabledBinding(t *testing.T) {
	path := filepath.Join(t.TempDir(), "people.yaml")
	content := `people:
  - id: person-1
    display_name: 示例成员13
    enabled: true
    bindings:
      - id: binding-1
        platform: x
        account_id: stable-account
        enabled: true
  - id: person-disabled
    display_name: Disabled
    enabled: false
    bindings:
      - id: binding-2
        platform: x
        account_id: other-account
        enabled: true
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := NewSourcesTargetsStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := store.PersonDisplayNameForSource("X", "stable-account"); got != "示例成员13" {
		t.Fatalf("bound display name=%q", got)
	}
	if got := store.PersonDisplayNameForSource("x", "other-account"); got != "" {
		t.Fatalf("disabled binding resolved to %q", got)
	}
	if got := store.PersonDisplayNameForSource("x", "unbound-account"); got != "" {
		t.Fatalf("unbound source resolved to %q", got)
	}
}
