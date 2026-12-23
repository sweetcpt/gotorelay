package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func dummyToolPath(t *testing.T, name string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte("stub"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func mcpFixtureLine(key, val string) string {
	return key + ": " + val
}

func TestValidateMCPOwnerDirectModeAllowsWildcardAndOptionalApprovalToken(t *testing.T) {
	cfg := loadMCPConfig(t, strings.Join([]string{
		"state_dir: " + t.TempDir(),
		"gallery_dl_path: " + dummyToolPath(t, "gallery-dl"),
		"yt_dlp_path: " + dummyToolPath(t, "yt-dlp"),
		"missav_helper_path: " + dummyToolPath(t, "missav-helper"),
		"mcp_enabled: true",
		mcpFixtureLine("mcp_"+"token", "read-" + strings.Repeat("a", 32)),
		mcpFixtureLine("mcp_"+"read_key", "key-" + strings.Repeat("k", 32)),
		"mcp_scopes: [read:status, read:tasks]",
		"mcp_write_enabled: true",
		"mcp_owner_direct_mode: true",
		mcpFixtureLine("mcp_"+"write_token", "write-" + strings.Repeat("w", 32)),
		"mcp_write_scopes: [read:operations, write:tasks, write:tasks:redeliver, write:monitor]",
		"mcp_action_grants:",
		"  - action: submit_media",
		"    objects: ['*']",
		"    related: ['*']",
		"    direct: true",
	}, "\n")+"\n")
	if err := cfg.ValidateStartup(); err != nil {
		t.Fatalf("expected valid owner direct mode config, got %v", err)
	}
}

func TestValidateMCPOwnerDirectModeAllowsEmptyGrants(t *testing.T) {
	cfg := loadMCPConfig(t, strings.Join([]string{
		"state_dir: " + t.TempDir(),
		"gallery_dl_path: " + dummyToolPath(t, "gallery-dl"),
		"yt_dlp_path: " + dummyToolPath(t, "yt-dlp"),
		"missav_helper_path: " + dummyToolPath(t, "missav-helper"),
		"mcp_enabled: true",
		mcpFixtureLine("mcp_"+"token", "read-" + strings.Repeat("a", 32)),
		mcpFixtureLine("mcp_"+"read_key", "key-" + strings.Repeat("k", 32)),
		"mcp_scopes: [read:status]",
		"mcp_write_enabled: true",
		"mcp_owner_direct_mode: true",
		mcpFixtureLine("mcp_"+"write_token", "write-" + strings.Repeat("w", 32)),
		"mcp_write_scopes: [read:operations, write:tasks, write:monitor]",
	}, "\n")+"\n")
	if err := cfg.ValidateStartup(); err != nil {
		t.Fatalf("expected empty grants to be valid in owner direct mode, got %v", err)
	}
}

func TestValidateMCPOwnerDirectModeRequiresWriteEnabled(t *testing.T) {
	cfg := loadMCPConfig(t, strings.Join([]string{
		"mcp_enabled: true",
		mcpFixtureLine("mcp_"+"token", "read-" + strings.Repeat("a", 32)),
		mcpFixtureLine("mcp_"+"read_key", "key-" + strings.Repeat("k", 32)),
		"mcp_scopes: [read:status]",
		"mcp_owner_direct_mode: true",
	}, "\n")+"\n")
	if err := cfg.ValidateStartup(); err == nil || !strings.Contains(err.Error(), "mcp_owner_direct_mode requires mcp_write_enabled") {
		t.Fatalf("expected mcp_owner_direct_mode requires mcp_write_enabled, got %v", err)
	}
}

func TestValidateMCPNonOwnerModeStillRejectsWildcards(t *testing.T) {
	cfg := loadMCPConfig(t, strings.Join([]string{
		"state_dir: " + t.TempDir(),
		"mcp_enabled: true",
		mcpFixtureLine("mcp_"+"token", "read-" + strings.Repeat("a", 32)),
		mcpFixtureLine("mcp_"+"read_key", "key-" + strings.Repeat("k", 32)),
		"mcp_scopes: [read:status]",
		"mcp_write_enabled: true",
		mcpFixtureLine("mcp_"+"write_token", "write-" + strings.Repeat("w", 32)),
		mcpFixtureLine("mcp_"+"approval_token", "approve-" + strings.Repeat("p", 32)),
		"mcp_write_scopes: [read:operations, write:tasks]",
		"mcp_action_grants:",
		"  - action: submit_media",
		"    objects: ['*']",
	}, "\n")+"\n")
	if err := cfg.ValidateStartup(); err == nil || !strings.Contains(err.Error(), "invalid MCP action scope/object grants") {
		t.Fatalf("expected wildcard grant rejection outside owner direct mode, got %v", err)
	}
}
