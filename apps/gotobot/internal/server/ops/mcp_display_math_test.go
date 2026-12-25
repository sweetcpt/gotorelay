package ops

import "testing"

// TestMCPDisplayAllowsLeadingMathSymbols locks the requirement that official
// SHOWROOM account names beginning with relational symbols (≒ U+2252 / ≠ U+2260)
// survive the display-name sanitizer instead of being blanked out.
func TestMCPDisplayAllowsLeadingMathSymbols(t *testing.T) {
	approx := "\u2252" // ≒ APPROXIMATELY EQUAL TO OR THE IMAGE OF
	neq := "\u2260"    // ≠ NOT EQUAL TO
	cases := []struct{ in, want string }{
		{approx + "JOY公式", approx + "JOY公式"},
		{neq + "ME公式", neq + "ME公式"},
		{"市原愛弓", "市原愛弓"},
		{"小澤愛実", "小澤愛実"},
		{"尾木波菜", "尾木波菜"},
	}
	for _, c := range cases {
		if got := mcpDisplay(c.in); got != c.want {
			t.Fatalf("mcpDisplay(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	// Credential-shaped / URL-shaped text must still be rejected.
	for _, bad := range []string{"a/b", "token=abc", "foo@bar", "http://x", "x:y"} {
		if got := mcpDisplay(bad); got != "" {
			t.Fatalf("mcpDisplay(%q) = %q, want empty", bad, got)
		}
	}
}
