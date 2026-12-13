package config

import "testing"

func TestValidateLoopbackListen(t *testing.T) {
	valid := []string{
		"127.0.0.1:0", "127.0.0.1:8767", "127.0.0.2:9000", "127.255.255.254:1234",
		"[::1]:8767", "[::1]:0",
	}
	for _, addr := range valid {
		if err := ValidateLoopbackListen(addr); err != nil {
			t.Errorf("valid loopback %q rejected: %v", addr, err)
		}
	}
	invalid := []string{
		"", ":8767", "0.0.0.0:8767", "[::]:8767", "localhost:8767",
		"example.com:8767", "192.168.1.10:8767", "127.0.0.1", "127.0.0.1:abc",
		"127.0.0.1:70000", "127.0.0.1:-1", "127.0.0.1:8767 extra", " 127.0.0.1:8767",
	}
	for _, addr := range invalid {
		if err := ValidateLoopbackListen(addr); err == nil {
			t.Errorf("invalid listen %q accepted", addr)
		}
	}
}

func TestTokensMustDiffer(t *testing.T) {
	upstream := "shared-secret"
	if err := TokensMustDiffer(upstream, upstream); err == nil {
		t.Fatal("reusing upstream token as HTTP client token must be rejected")
	}
	if err := TokensMustDiffer(upstream, "different-token"); err != nil {
		t.Fatalf("distinct token rejected: %v", err)
	}
	// Empty client token means "HTTP disabled", not an error here.
	if err := TokensMustDiffer(upstream, ""); err != nil {
		t.Fatalf("empty client token should be allowed (disabled): %v", err)
	}
}

func TestNewConfigRejectsNonLoopbackOrigin(t *testing.T) {
	if _, err := NewForTest("http://192.168.1.10:8767", "t"); err == nil {
		t.Fatal("non-loopback upstream origin must be rejected")
	}
	if _, err := NewForTest("http://127.0.0.1:8767/path", "t"); err == nil {
		t.Fatal("origin with path must be rejected")
	}
	if _, err := NewForTest("http://user@127.0.0.1:8767", "t"); err == nil {
		t.Fatal("origin with userinfo must be rejected")
	}
	if _, err := NewForTest("http://127.0.0.1:8767", "t"); err != nil {
		t.Fatalf("valid loopback origin rejected: %v", err)
	}
}

func TestHTTPStatelessJSONOptIn(t *testing.T) {
	t.Setenv("GOTORELAY_MCP_HTTP_LISTEN", "127.0.0.1:0")
	t.Setenv("GOTORELAY_MCP_HTTP_CLIENT_TOKEN", "fixture-client")
	for _, tc := range []struct {
		value            string
		enabled, invalid bool
	}{
		{"", false, false}, {"false", false, false}, {"true", true, false}, {"invalid", false, true},
	} {
		t.Setenv("GOTORELAY_MCP_HTTP_STATELESS_JSON", tc.value)
		cfg, err := LoadHTTPServer()
		if (err != nil) != tc.invalid || (err == nil && cfg.StatelessJSON != tc.enabled) {
			t.Fatalf("invalid opt-in handling for %q: %v", tc.value, err)
		}
	}
}
