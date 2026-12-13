package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func loadMCPConfig(t *testing.T, extra string) Config {
	t.Helper()
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	data := "token: t\napi_id: 1\napi_hash: h\napi_listen: 127.0.0.1:8765\nops_ui_listen: 127.0.0.1:8766\n" + extra
	if err := os.WriteFile(configPath, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestMCPDefaultsDisabledWithLoopbackListen(t *testing.T) {
	cfg := loadMCPConfig(t, "")
	if cfg.MCPEnabled {
		t.Fatal("MCP must be disabled by default")
	}
	if cfg.MCPListen != "127.0.0.1:8767" {
		t.Fatalf("default mcp_listen = %q", cfg.MCPListen)
	}
}

func TestValidateMCPRequiresTokenAndScopes(t *testing.T) {
	cfg := loadMCPConfig(t, "mcp_enabled: true\n")
	if err := cfg.ValidateStartup(); err == nil || !strings.Contains(err.Error(), "mcp_token") {
		t.Fatalf("expected mcp_token requirement, got %v", err)
	}
}

func TestValidateMCPRejectsRemoteListen(t *testing.T) {
	cfg := loadMCPConfig(t, "mcp_enabled: true\nmcp_token: mcp-fixture-auth-secret-not-production\nmcp_read_key: mcp-fixture-private-signing-key-not-production\nmcp_scopes: [read:status]\nmcp_listen: 0.0.0.0:8767\n")
	if err := cfg.ValidateStartup(); err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("expected loopback rejection, got %v", err)
	}
}

func TestValidateMCPRejectsReusedLegacyToken(t *testing.T) {
	cfg := loadMCPConfig(t, "mcp_enabled: true\nmcp_token: t\nmcp_scopes: [read:status]\n")
	if err := cfg.ValidateStartup(); err == nil || !strings.Contains(err.Error(), "mcp_token must differ") {
		t.Fatalf("expected reused-token rejection, got %v", err)
	}
}

func TestValidateMCPRejectsUnknownScope(t *testing.T) {
	cfg := loadMCPConfig(t, "mcp_enabled: true\nmcp_token: mcp-fixture-auth-secret-not-production\nmcp_read_key: mcp-fixture-private-signing-key-not-production\nmcp_scopes: [read:all]\n")
	if err := cfg.ValidateStartup(); err == nil || !strings.Contains(err.Error(), "unknown mcp scope") {
		t.Fatalf("expected unknown scope rejection, got %v", err)
	}
}

func TestValidateMCPAcceptsValidLoopbackConfig(t *testing.T) {
	// Provide the optional executables ValidateStartup probes so this test
	// isolates MCP validation from environment tool availability.
	dir := t.TempDir()
	stub := filepath.Join(dir, "stub")
	if err := os.WriteFile(stub, []byte("x"), 0o700); err != nil {
		t.Fatal(err)
	}
	extra := "mcp_enabled: true\nmcp_token: mcp-fixture-auth-secret-not-production\nmcp_read_key: mcp-fixture-private-signing-key-not-production\nmcp_scopes: [read:status, read:tasks]\nmcp_listen: 127.0.0.1:8767\n" +
		"missav_helper_path: " + stub + "\nmissav_browser_runner: " + stub + "\n" +
		"gallery_dl_path: " + stub + "\nyt_dlp_path: " + stub + "\n" +
		"ffmpeg_path: " + stub + "\nffprobe_path: " + stub + "\n"
	cfg := loadMCPConfig(t, extra)
	if err := cfg.ValidateStartup(); err != nil {
		t.Fatalf("valid MCP config rejected: %v", err)
	}
}
