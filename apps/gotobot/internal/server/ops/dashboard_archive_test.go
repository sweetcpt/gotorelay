package ops

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDashboardOpenListFormIncludesPublicBaseURL(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("web", "dashboard.js"))
	if err != nil {
		t.Fatal(err)
	}
	js := string(raw)
	for _, needle := range []string{
		"delivery-openlist-public-base-url",
		"public_base_url:olPublicBaseURL.value.trim()",
		"target.public_base_url",
		"公网入口",
	} {
		if !strings.Contains(js, needle) {
			t.Fatalf("dashboard.js missing %q", needle)
		}
	}
}
