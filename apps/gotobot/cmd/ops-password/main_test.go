package main

import "testing"

// TestParsePipedPassword pins the pipe contract. Whitespace is part of the
// password, so only the line terminator may be removed: trimming a leading
// space or a deliberately typed trailing space would hash a different value
// than the operator entered and lock them out of the panel.
func TestParsePipedPassword(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"plain line", "secret\n", "secret"},
		{"surrounding whitespace is kept", " secret value \n", " secret value "},
		{"windows line ending", "secret\r\n", "secret"},
		{"no trailing newline", "secret", "secret"},
		{"tab and inner spaces are kept", "a\tb c\n", "a\tb c"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parsePipedPassword(tc.raw)
			if err != nil {
				t.Fatalf("parsePipedPassword(%q): %v", tc.raw, err)
			}
			if got != tc.want {
				t.Fatalf("parsePipedPassword(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

// TestParsePipedPasswordRejectsEmpty covers the only input that must not reach
// HashPassword: an empty password would produce a hash that accepts nothing.
func TestParsePipedPasswordRejectsEmpty(t *testing.T) {
	for _, raw := range []string{"", "\n", "\r\n"} {
		if _, err := parsePipedPassword(raw); err == nil {
			t.Fatalf("parsePipedPassword(%q) accepted an empty password", raw)
		}
	}
}
