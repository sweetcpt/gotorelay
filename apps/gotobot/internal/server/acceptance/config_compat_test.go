package acceptance

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gotobot/internal/config"
)

func TestConfigCompatibilityWithExampleAndLegacyLayouts(t *testing.T) {
	examplePath := filepath.Join("..", "..", "..", "..", "..", "configs", "examples", "go.yaml")
	exampleCfg, err := config.Load(examplePath)
	if err != nil {
		t.Fatalf("load example go.yaml: %v", err)
	}
	if exampleCfg.QueueBackend != "local" || exampleCfg.RouteAuthority != "legacy_first" {
		t.Fatalf("example defaults drifted: queue=%q route_authority=%q", exampleCfg.QueueBackend, exampleCfg.RouteAuthority)
	}
	if exampleCfg.MCPEnabled || exampleCfg.MCPWriteEnabled {
		t.Fatalf("example config must keep MCP disabled by default")
	}
	if err := exampleCfg.ValidateStartup(); err == nil || !strings.Contains(err.Error(), "missing required config") {
		t.Fatalf("example config should fail closed without credentials, got: %v", err)
	}

	dir := t.TempDir()
	stateDir := filepath.Join(dir, "state")
	tool := filepath.Join(dir, "tool")
	if err := os.WriteFile(tool, []byte("stub"), 0o700); err != nil {
		t.Fatal(err)
	}

	legacyPath := filepath.Join(dir, "legacy.yaml")
	legacyYAML := strings.Join([]string{
		"token: \"legacy-token\"",
		"api_id: 12345",
		"api_hash: \"legacy-hash\"",
		"state_dir: " + stateDir,
		"ops_username: admin",
		"ops_password_sha256: " + strings.Repeat("a", 64),
		"gallery_dl_path: " + tool,
		"yt_dlp_path: " + tool,
		"ffmpeg_path: " + tool,
		"ffprobe_path: " + tool,
		"youtube_js_runtime_path: " + tool,
		"missav_helper_path: " + tool,
	}, "\n") + "\n"
	if err := os.WriteFile(legacyPath, []byte(legacyYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	legacyCfg, err := config.Load(legacyPath)
	if err != nil {
		t.Fatalf("load legacy config: %v", err)
	}
	if err := legacyCfg.ValidateStartup(); err != nil {
		t.Fatalf("legacy config ValidateStartup failed: %v", err)
	}
	if legacyCfg.QueueBackend != "sqlite" || legacyCfg.RouteAuthority != "legacy_first" {
		t.Fatalf("implicit SQLite queue or legacy route default changed: queue=%q route=%q", legacyCfg.QueueBackend, legacyCfg.RouteAuthority)
	}
	if legacyCfg.ShowroomBilibiliViaGotoBot || legacyCfg.ShowroomOpenListViaGotoBot || legacyCfg.MCPEnabled {
		t.Fatalf("legacy config enabled opt-in features unexpectedly: %#v", legacyCfg)
	}
	if !legacyCfg.OpsLoginConfigured() || legacyCfg.OpsPasswordCredential() != strings.Repeat("a", 64) {
		t.Fatalf("legacy ops_password_sha256 compatibility broken")
	}

	upgradedPath := filepath.Join(dir, "upgraded.yaml")
	upgradedYAML := legacyYAML + "ops_password_hash: \"$argon2id$v=19$m=65536,t=1,p=4$c2FsdA$aGFzaA\"\n"
	if err := os.WriteFile(upgradedPath, []byte(upgradedYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	upgradedCfg, err := config.Load(upgradedPath)
	if err != nil {
		t.Fatalf("load upgraded config: %v", err)
	}
	if !strings.HasPrefix(upgradedCfg.OpsPasswordCredential(), "$argon2id$") {
		t.Fatalf("ops_password_hash must take precedence over ops_password_sha256, got %q", upgradedCfg.OpsPasswordCredential())
	}
}
