package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestY2AUploaderOptionsAreOptInAndLoadable(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(configPath, []byte("state_dir: ./state\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Y2ABilibiliEnabled || cfg.Y2AAcfunEnabled {
		t.Fatal("Y2A uploaders must remain disabled by default")
	}

	contents := "y2a_bilibili_enabled: true\ny2a_acfun_enabled: true\ny2a_python_path: /opt/tg-bot-go/y2a-venv/bin/python\ny2a_bridge_path: /opt/tg-bot-go/y2a_bridge/bridge.py\ny2a_cookie_root: /opt/tg-bot-go/y2a-private/cookies\n"
	if err := os.WriteFile(configPath, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err = Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Y2ABilibiliEnabled || !cfg.Y2AAcfunEnabled || cfg.Y2APythonPath != "/opt/tg-bot-go/y2a-venv/bin/python" ||
		cfg.Y2ABridgePath != "/opt/tg-bot-go/y2a_bridge/bridge.py" || cfg.Y2ACookieRoot != "/opt/tg-bot-go/y2a-private/cookies" {
		t.Fatalf("Y2A config did not load exactly: %#v", cfg)
	}
	cfg.Token = "test-token"
	cfg.APIID = 12345
	cfg.APIHash = "test-hash"
	err = cfg.ValidateStartup()
	if err == nil || !strings.Contains(err.Error(), "Y2A Bilibili") {
		t.Fatalf("ValidateStartup() = %v, want rejection for y2a_bilibili_enabled=true", err)
	}
}
